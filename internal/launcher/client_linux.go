//go:build linux

package launcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// DefaultSocket is where hyve-launcher listens (hyve-launcher.socket).
const DefaultSocket = "/run/hyve-launcher/launcher.sock"

// errConnectionLost is the exit error of processes whose launcher
// connection broke; the launcher kills them in that case.
var errConnectionLost = errors.New("connection to hyve-launcher lost")

// Client starts processes through hyve-launcher. It reconnects on the next
// Start when the connection was lost.
type Client struct {
	path string

	mu   sync.Mutex
	conn *clientConn
}

// NewClient returns a client for the launcher socket at path.
func NewClient(path string) *Client {
	return &Client{path: path}
}

func (c *Client) Describe() string {
	return "every VM runs as its own user (via hyve-launcher at " + c.path + ")"
}

// Check connects to the launcher, so a missing launcher is noticed early.
func (c *Client) Check() error {
	_, err := c.connection()
	return err
}

func (c *Client) connection() (*clientConn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.conn != nil && !c.conn.isClosed() {
		return c.conn, nil
	}

	conn, err := net.DialUnix("unixpacket", nil, &net.UnixAddr{Name: c.path, Net: "unixpacket"})
	if err != nil {
		return nil, fmt.Errorf("connect to hyve-launcher: %w", err)
	}

	c.conn = newClientConn(conn)

	return c.conn, nil
}

func (c *Client) Start(spec Spec) (Process, error) {
	conn, err := c.connection()
	if err != nil {
		return nil, err
	}

	return conn.start(spec)
}

// clientConn is one connection to the launcher.
type clientConn struct {
	conn *net.UnixConn

	writeMu sync.Mutex

	mu      sync.Mutex
	closed  bool
	nextID  uint64
	pending map[uint64]chan startResult
	procs   map[uint64]*remoteProcess
}

type startResult struct {
	proc *remoteProcess
	err  error
}

func newClientConn(conn *net.UnixConn) *clientConn {
	c := &clientConn{
		conn:    conn,
		pending: make(map[uint64]chan startResult),
		procs:   make(map[uint64]*remoteProcess),
	}

	go c.read()

	return c
}

func (c *clientConn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.closed
}

func (c *clientConn) write(msg message, files []*os.File) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}

	var oob []byte

	if len(files) > 0 {
		fds := make([]int, len(files))
		for i, file := range files {
			fds[i] = int(file.Fd())
		}

		oob = unix.UnixRights(fds...)
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	_, _, err = c.conn.WriteMsgUnix(data, oob, nil)

	return err
}

func (c *clientConn) start(spec Spec) (Process, error) {
	if len(spec.ExtraFiles)+2 > maxFiles {
		return nil, fmt.Errorf("too many descriptors for hyve-launcher")
	}

	var devNull *os.File

	output := func(file *os.File) (*os.File, error) {
		if file != nil {
			return file, nil
		}

		if devNull == nil {
			var err error
			if devNull, err = os.OpenFile(os.DevNull, os.O_WRONLY, 0); err != nil {
				return nil, err
			}
		}

		return devNull, nil
	}

	defer func() {
		if devNull != nil {
			_ = devNull.Close()
		}
	}()

	stdout, err := output(spec.Stdout)
	if err != nil {
		return nil, err
	}

	stderr, err := output(spec.Stderr)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()

	if c.closed {
		c.mu.Unlock()
		return nil, errConnectionLost
	}

	c.nextID++
	id := c.nextID
	result := make(chan startResult, 1)
	c.pending[id] = result

	c.mu.Unlock()

	files := append([]*os.File{stdout, stderr}, spec.ExtraFiles...)

	if err := c.write(message{
		Op:   opSpawn,
		ID:   id,
		Path: spec.Path,
		Args: spec.Args,
	}, files); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()

		return nil, fmt.Errorf("send to hyve-launcher: %w", err)
	}

	select {
	case res := <-result:
		if res.err != nil {
			return nil, res.err
		}

		return res.proc, nil

	case <-time.After(30 * time.Second):
		return nil, fmt.Errorf("hyve-launcher did not answer")
	}
}

func (c *clientConn) read() {
	buf := make([]byte, maxMessage)

	for {
		n, err := c.conn.Read(buf)
		if err != nil || n == 0 {
			c.fail()
			return
		}

		var msg message

		if err := json.Unmarshal(buf[:n], &msg); err != nil {
			c.fail()
			return
		}

		c.dispatch(msg)
	}
}

func (c *clientConn) dispatch(msg message) {
	c.mu.Lock()
	defer c.mu.Unlock()

	switch msg.Op {
	case opStarted:
		proc := &remoteProcess{
			conn: c,
			id:   msg.ID,
			pid:  msg.PID,
			uid:  msg.UID,
			done: make(chan struct{}),
		}
		c.procs[msg.ID] = proc

		if result, ok := c.pending[msg.ID]; ok {
			delete(c.pending, msg.ID)
			result <- startResult{proc: proc}
		}

	case opFailed:
		if result, ok := c.pending[msg.ID]; ok {
			delete(c.pending, msg.ID)
			result <- startResult{err: fmt.Errorf("hyve-launcher: %s", msg.Error)}
		}

	case opExited:
		if proc, ok := c.procs[msg.ID]; ok {
			delete(c.procs, msg.ID)

			if msg.Error != "" {
				proc.err = errors.New(msg.Error)
			}

			close(proc.done)
		}
	}
}

// fail marks the connection as lost: pending starts fail, and running
// processes count as exited (the launcher kills them).
func (c *clientConn) fail() {
	_ = c.conn.Close()

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return
	}

	c.closed = true

	for id, result := range c.pending {
		delete(c.pending, id)
		result <- startResult{err: errConnectionLost}
	}

	for id, proc := range c.procs {
		delete(c.procs, id)
		proc.err = errConnectionLost
		close(proc.done)
	}
}

type remoteProcess struct {
	conn *clientConn
	id   uint64
	pid  int
	uid  int
	done chan struct{}
	err  error
}

func (p *remoteProcess) PID() int              { return p.pid }
func (p *remoteProcess) UID() int              { return p.uid }
func (p *remoteProcess) Done() <-chan struct{} { return p.done }

func (p *remoteProcess) Signal(sig syscall.Signal) error {
	select {
	case <-p.done:
		return ErrProcessDone
	default:
	}

	return p.conn.write(message{Op: opSignal, ID: p.id, Signal: int(sig)}, nil)
}

func (p *remoteProcess) Wait() error {
	<-p.done
	return p.err
}
