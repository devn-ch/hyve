//go:build linux

package launcher

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"regexp"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// qemuExecutable matches the only programs hyve-launcher starts.
var qemuExecutable = regexp.MustCompile(`^qemu-system-[A-Za-z0-9_]+$`)

// AllowQEMU reports whether path names a QEMU system emulator.
func AllowQEMU(path string) bool {
	return qemuExecutable.MatchString(path)
}

// Server is the privileged side of hyve-launcher.
type Server struct {
	Launcher Launcher
	// AllowedUID is the only peer (besides root) that may connect,
	// normally the user hyve.
	AllowedUID int
	// AllowExecutable restricts what can be started; nil means AllowQEMU.
	AllowExecutable func(path string) bool
}

// Serve accepts clients until the listener is closed.
func (s *Server) Serve(listener *net.UnixListener) error {
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			return err
		}

		go s.handle(conn)
	}
}

func peerUID(conn *net.UnixConn) (int, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return -1, err
	}

	var cred *unix.Ucred
	var credErr error

	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return -1, err
	}

	if credErr != nil {
		return -1, credErr
	}

	return int(cred.Uid), nil
}

// session is one connected client and the processes it started.
type session struct {
	server *Server
	conn   *net.UnixConn

	writeMu sync.Mutex

	mu    sync.Mutex
	procs map[uint64]Process
}

func (s *Server) handle(conn *net.UnixConn) {
	defer conn.Close()

	uid, err := peerUID(conn)
	if err != nil {
		log.Printf("launcher: peer credentials: %v", err)
		return
	}

	if uid != 0 && uid != s.AllowedUID {
		log.Printf("launcher: rejected client with uid %d", uid)
		return
	}

	sess := &session{
		server: s,
		conn:   conn,
		procs:  make(map[uint64]Process),
	}

	defer sess.killAll()

	buf := make([]byte, maxMessage)
	oob := make([]byte, unix.CmsgSpace(maxFiles*4))

	for {
		n, oobn, flags, _, err := conn.ReadMsgUnix(buf, oob)
		if err != nil || (n == 0 && oobn == 0) {
			return
		}

		files, err := filesFromRights(oob[:oobn])
		if err != nil {
			log.Printf("launcher: %v", err)
			return
		}

		if flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 {
			closeFiles(files)
			log.Printf("launcher: message truncated")
			return
		}

		var msg message

		if err := json.Unmarshal(buf[:n], &msg); err != nil {
			closeFiles(files)
			log.Printf("launcher: decode message: %v", err)
			return
		}

		switch msg.Op {
		case opSpawn:
			sess.spawn(msg, files)

		case opSignal:
			closeFiles(files)
			sess.signal(msg)

		default:
			closeFiles(files)
			log.Printf("launcher: unknown operation %q", msg.Op)
		}
	}
}

func (s *session) send(msg message) {
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	_, _ = s.conn.Write(data)
}

func (s *session) spawn(msg message, files []*os.File) {
	// The launcher holds its copies only until the process is started.
	defer closeFiles(files)

	allow := s.server.AllowExecutable
	if allow == nil {
		allow = AllowQEMU
	}

	fail := func(err error) {
		s.send(message{Op: opFailed, ID: msg.ID, Error: err.Error()})
	}

	if !allow(msg.Path) {
		fail(fmt.Errorf("executable %q is not allowed", msg.Path))
		return
	}

	if len(files) < 2 {
		fail(fmt.Errorf("spawn needs stdout and stderr descriptors"))
		return
	}

	s.mu.Lock()
	_, exists := s.procs[msg.ID]
	s.mu.Unlock()

	if exists {
		fail(fmt.Errorf("process id %d is in use", msg.ID))
		return
	}

	proc, err := s.server.Launcher.Start(Spec{
		Path:       msg.Path,
		Args:       msg.Args,
		Stdout:     files[0],
		Stderr:     files[1],
		ExtraFiles: files[2:],
	})
	if err != nil {
		fail(err)
		return
	}

	s.mu.Lock()
	s.procs[msg.ID] = proc
	s.mu.Unlock()

	log.Printf("launcher: started %s as uid %d (pid %d)",
		msg.Path, proc.UID(), proc.PID())

	s.send(message{Op: opStarted, ID: msg.ID, PID: proc.PID(), UID: proc.UID()})

	go func() {
		err := proc.Wait()

		s.mu.Lock()
		delete(s.procs, msg.ID)
		s.mu.Unlock()

		exited := message{Op: opExited, ID: msg.ID}
		if err != nil {
			exited.Error = err.Error()
		}

		log.Printf("launcher: pid %d exited: %v", proc.PID(), err)

		s.send(exited)
	}()
}

func (s *session) signal(msg message) {
	sig := syscall.Signal(msg.Signal)

	switch sig {
	case syscall.SIGTERM, syscall.SIGKILL, syscall.SIGINT:
	default:
		log.Printf("launcher: signal %d is not allowed", msg.Signal)
		return
	}

	s.mu.Lock()
	proc, ok := s.procs[msg.ID]
	s.mu.Unlock()

	if !ok {
		return
	}

	if err := proc.Signal(sig); err != nil && err != ErrProcessDone {
		log.Printf("launcher: signal pid %d: %v", proc.PID(), err)
	}
}

func (s *session) killAll() {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, proc := range s.procs {
		_ = proc.Signal(syscall.SIGKILL)
	}
}
