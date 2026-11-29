package qemu

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"sync/atomic"
)

// passedFiles collects the descriptors QEMU inherits. The first file
// becomes fd 3 in QEMU.
type passedFiles struct {
	files []*os.File
	owned []*os.File
}

// add appends file and returns its descriptor number in QEMU. Owned files
// are closed by close, once QEMU has its own copies.
func (p *passedFiles) add(file *os.File, owned bool) int {
	p.files = append(p.files, file)

	if owned {
		p.owned = append(p.owned, file)
	}

	return 2 + len(p.files)
}

func (p *passedFiles) close() {
	for _, file := range p.owned {
		_ = file.Close()
	}
}

// listenUnix creates a listening unix socket at path and returns the
// listener and a duplicate of its descriptor to pass to QEMU. Closing the
// listener keeps the socket file, which QEMU continues to serve.
func listenUnix(path string) (*net.UnixListener, *os.File, error) {
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, nil, err
	}

	listener.SetUnlinkOnClose(false)

	file, err := listener.File()
	if err != nil {
		_ = listener.Close()
		_ = os.Remove(path)
		return nil, nil, err
	}

	return listener, file, nil
}

// vncClientID numbers the descriptors handed to QEMU via getfd.
var vncClientID atomic.Uint64

// serveVNC accepts console connections and hands each one to QEMU's VNC
// server (QMP getfd + add_client). hyved copies no console data; QEMU
// talks to the client directly.
func serveVNC(listener *net.UnixListener, qmpSocket string) {
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			return
		}

		go func() {
			if err := attachVNCClient(conn, qmpSocket); err != nil {
				log.Printf("console: %v", err)
			}
		}()
	}
}

func attachVNCClient(conn *net.UnixConn, qmpSocket string) error {
	file, err := conn.File()
	_ = conn.Close()

	if err != nil {
		return fmt.Errorf("console descriptor: %w", err)
	}
	defer file.Close()

	client, err := ConnectQMP(qmpSocket)
	if err != nil {
		return err
	}
	defer client.Close()

	name := fmt.Sprintf("vnc%d", vncClientID.Add(1))

	if err := client.GetFD(name, file); err != nil {
		return err
	}

	return client.AddClient("vnc", name)
}

// GetFD passes file to QEMU under name (QMP getfd).
func (c *QMPClient) GetFD(name string, file *os.File) error {
	unixConn, ok := c.conn.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("getfd needs a unix socket QMP connection")
	}

	data, err := json.Marshal(map[string]interface{}{
		"execute":   "getfd",
		"arguments": map[string]string{"fdname": name},
	})
	if err != nil {
		return err
	}

	data = append(data, '\n')

	if _, _, err := unixConn.WriteMsgUnix(data, unixRights(file), nil); err != nil {
		return fmt.Errorf("send QMP getfd: %w", err)
	}

	_, err = c.readResponse("getfd")

	return err
}

// AddClient connects a descriptor passed with GetFD to a QEMU display
// server, e.g. protocol "vnc".
func (c *QMPClient) AddClient(protocol, fdname string) error {
	_, err := c.executeWithArgs("add_client", map[string]interface{}{
		"protocol": protocol,
		"fdname":   fdname,
	})

	return err
}
