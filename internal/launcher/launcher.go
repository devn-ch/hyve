// Package launcher starts QEMU processes.
//
// hyved itself runs as the unprivileged user hyve. To give every VM its own
// user, QEMU is started by a small privileged helper (hyve-launcher) that
// holds only CAP_SETUID, CAP_SETGID and CAP_KILL. It assigns each process a
// free UID from a dedicated range, so a guest that escapes into QEMU can
// neither access other VMs nor HYVE's files. QEMU receives everything it
// needs (disks, sockets, TAP) as file descriptors from hyved.
//
// Launchers:
//
//   - Local starts processes as the current user (no per-VM user).
//   - Isolated starts each process with its own UID; it needs CAP_SETUID
//     and CAP_SETGID and is used by hyve-launcher and by hyved as root.
//   - Client asks a hyve-launcher over its socket.
package launcher

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// Spec describes a process to start.
type Spec struct {
	// Path is the executable, e.g. "qemu-system-x86_64".
	Path string
	// Args are the arguments without the program name.
	Args []string

	// Stdout and Stderr receive the process output; nil means /dev/null.
	Stdout *os.File
	Stderr *os.File

	// ExtraFiles become file descriptors 3, 4, ... in the process.
	ExtraFiles []*os.File
}

// Process is a started process.
type Process interface {
	PID() int
	// UID is the user the process runs as.
	UID() int
	Signal(sig syscall.Signal) error
	// Done is closed when the process has exited.
	Done() <-chan struct{}
	// Wait blocks until the process has exited. It returns nil for exit
	// status 0 and an error otherwise.
	Wait() error
}

// Launcher starts processes.
type Launcher interface {
	Start(spec Spec) (Process, error)
	// Describe says how processes are started, for the log.
	Describe() string
}

// Local starts processes as the current user.
type Local struct{}

func (Local) Describe() string {
	return "QEMU runs as the hyved user (no per-VM user)"
}

func (Local) Start(spec Spec) (Process, error) {
	cmd := exec.Command(spec.Path, spec.Args...)
	setOutput(cmd, spec)
	cmd.ExtraFiles = spec.ExtraFiles

	return startExec(cmd, os.Getuid(), func() {})
}

func setOutput(cmd *exec.Cmd, spec Spec) {
	// Assign only non-nil files: a typed nil *os.File in the io.Writer
	// interface would not be treated as "no output".
	if spec.Stdout != nil {
		cmd.Stdout = spec.Stdout
	}

	if spec.Stderr != nil {
		cmd.Stderr = spec.Stderr
	}
}

// execProcess is a Process backed by exec.Cmd.
type execProcess struct {
	cmd  *exec.Cmd
	uid  int
	done chan struct{}
	err  error
}

// startExec starts cmd and calls release once the process has exited (or
// failed to start).
func startExec(cmd *exec.Cmd, uid int, release func()) (*execProcess, error) {
	if err := cmd.Start(); err != nil {
		release()
		return nil, err
	}

	p := &execProcess{
		cmd:  cmd,
		uid:  uid,
		done: make(chan struct{}),
	}

	go func() {
		p.err = cmd.Wait()
		release()
		close(p.done)
	}()

	return p, nil
}

func (p *execProcess) PID() int              { return p.cmd.Process.Pid }
func (p *execProcess) UID() int              { return p.uid }
func (p *execProcess) Done() <-chan struct{} { return p.done }

func (p *execProcess) Signal(sig syscall.Signal) error {
	select {
	case <-p.done:
		return ErrProcessDone
	default:
	}

	return p.cmd.Process.Signal(sig)
}

func (p *execProcess) Wait() error {
	<-p.done
	return p.err
}

// ErrProcessDone is returned when signalling a process that has exited.
var ErrProcessDone = errors.New("process already finished")
