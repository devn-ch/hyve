package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// connectError explains how to get access when the hyved socket refuses
// the user.
func connectError(err error) string {
	if errors.Is(err, syscall.EACCES) {
		return fmt.Sprintf("connect to hyved: %v\n"+
			"hyve: use sudo, or ask an administrator to add you to the group "+
			"hyve (sudo usermod -aG hyve $USER, then log in again)", err)
	}

	return fmt.Sprintf("connect to hyved: %v", err)
}

// dialConsole asks hyved for a connection to the VNC console of a VM.
// hyved opens it and passes the descriptor over the hyved socket, so the
// CLI needs no access to the console sockets in /run/hyve/console.
func dialConsole(name string) (net.Conn, error) {
	conn, err := net.Dial("unix", socketPath)
	if err != nil {
		return nil, errors.New(connectError(err))
	}
	defer conn.Close()

	request := Request{Command: "console-connect"}
	request.Config.Name = name

	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}

	buf := make([]byte, 64<<10)
	oob := make([]byte, unix.CmsgSpace(4))

	n, oobn, _, _, err := conn.(*net.UnixConn).ReadMsgUnix(buf, oob)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	file, err := receivedFile(oob[:oobn])
	if err != nil {
		return nil, err
	}

	var response Response

	if err := json.Unmarshal(buf[:n], &response); err != nil {
		if file != nil {
			_ = file.Close()
		}
		return nil, fmt.Errorf("read response: %w", err)
	}

	if !response.OK {
		if file != nil {
			_ = file.Close()
		}
		return nil, errors.New(response.Error)
	}

	if file == nil {
		return nil, fmt.Errorf("hyved sent no console connection")
	}
	defer file.Close()

	return net.FileConn(file)
}

// receivedFile returns the descriptor passed with SCM_RIGHTS, or nil.
func receivedFile(oob []byte) (*os.File, error) {
	if len(oob) == 0 {
		return nil, nil
	}

	messages, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return nil, fmt.Errorf("parse control message: %w", err)
	}

	var file *os.File

	for i := range messages {
		fds, err := unix.ParseUnixRights(&messages[i])
		if err != nil {
			continue
		}

		for _, fd := range fds {
			// Keep the first descriptor, close any unexpected extras.
			if file == nil {
				file = os.NewFile(uintptr(fd), "console")
			} else {
				_ = unix.Close(fd)
			}
		}
	}

	return file, nil
}
