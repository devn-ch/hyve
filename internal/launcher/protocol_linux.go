//go:build linux

package launcher

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// The launcher protocol runs over a SOCK_SEQPACKET unix socket: every
// message is one JSON object in one packet, file descriptors travel with
// the spawn message (SCM_RIGHTS).
//
//	client -> launcher  spawn   {id, path, args} + fds [stdout, stderr, extra...]
//	client -> launcher  signal  {id, signal}
//	launcher -> client  started {id, pid, uid}
//	launcher -> client  failed  {id, error}
//	launcher -> client  exited  {id, error}   (error empty for exit status 0)
//
// When the client disconnects, the launcher kills all its processes. This
// matches hyved's behaviour of stopping QEMU when it shuts down.
const (
	opSpawn   = "spawn"
	opSignal  = "signal"
	opStarted = "started"
	opFailed  = "failed"
	opExited  = "exited"
)

type message struct {
	Op     string   `json:"op"`
	ID     uint64   `json:"id"`
	Path   string   `json:"path,omitempty"`
	Args   []string `json:"args,omitempty"`
	PID    int      `json:"pid,omitempty"`
	UID    int      `json:"uid,omitempty"`
	Signal int      `json:"signal,omitempty"`
	Error  string   `json:"error,omitempty"`
}

const (
	// maxMessage bounds one packet; QEMU command lines are far smaller.
	maxMessage = 256 << 10
	// maxFiles is the kernel limit for descriptors per message (SCM_MAX_FD).
	maxFiles = 253
)

// filesFromRights turns the descriptors of a control message into files.
func filesFromRights(oob []byte) ([]*os.File, error) {
	if len(oob) == 0 {
		return nil, nil
	}

	messages, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return nil, fmt.Errorf("parse control message: %w", err)
	}

	var files []*os.File

	for i := range messages {
		fds, err := unix.ParseUnixRights(&messages[i])
		if err != nil {
			continue
		}

		for _, fd := range fds {
			files = append(files, os.NewFile(uintptr(fd), "passed"))
		}
	}

	return files, nil
}

func closeFiles(files []*os.File) {
	for _, file := range files {
		_ = file.Close()
	}
}
