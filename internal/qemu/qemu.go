package qemu

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"

	"github.com/devn-ch/hyve/internal/launcher"
)

// DisplayEnv names the environment variable that selects the QEMU display
// backend (e.g. "spice-app", "gtk", "sdl"). Defaults to "none", which works
// on headless hosts without the qemu-system-gui package; the VM console is
// always reachable via VNC.
const DisplayEnv = "HYVE_QEMU_DISPLAY"

func qemuDisplay() string {
	if d := strings.TrimSpace(os.Getenv(DisplayEnv)); d != "" {
		return d
	}
	return "none"
}

type DriveType string

const (
	DriveTypeDisk  DriveType = "disk"
	DriveTypeCDROM DriveType = "cdrom"
)

type Drive struct {
	Type     DriveType
	Path     string
	Size     string
	ReadOnly bool
	// Image is a disk image (e.g. a cloud image) the disk is created from.
	Image string `json:",omitempty"`
	// Seed marks the cloud-init seed ISO, which hyve eject keeps.
	Seed bool `json:",omitempty"`
}

// CDROMDeviceID returns the block device ID of the n-th CD-ROM drive
// (counted from 0). It is used to eject the medium via QMP.
func CDROMDeviceID(n int) string {
	return fmt.Sprintf("cdrom%d", n)
}

type ConsoleType string

const (
	ConsoleVNC    ConsoleType = "vnc"
	ConsoleSerial ConsoleType = "serial"
)

type Config struct {
	Name          string
	CPUs          int
	Memory        string
	Drives        []Drive
	BootFromCDROM bool

	// UserData is cloud-init user-data. When set, hyve creates a NoCloud
	// seed ISO for the VM on create.
	UserData string `json:",omitempty"`

	Network NetworkConfig

	QMPSocket     string
	QGASocket     string
	ConsoleType   ConsoleType
	ConsoleSocket string
}

type QEMU struct {
	launcher launcher.Launcher
	proc     launcher.Process
	qga      string
	vnc      *net.UnixListener
}

// New returns a QEMU that runs as the current user.
func New() *QEMU {
	return NewWithLauncher(launcher.Local{})
}

// NewWithLauncher returns a QEMU started by l, e.g. as its own user.
func NewWithLauncher(l launcher.Launcher) *QEMU {
	return &QEMU{launcher: l}
}

// SandboxEnv names the environment variable that disables QEMU's seccomp
// sandbox when set to "off", e.g. for QEMU builds without seccomp support.
const SandboxEnv = "HYVE_QEMU_SANDBOX"

// sandboxArgs returns the -sandbox option. QEMU's seccomp filter blocks
// obsolete system calls, privilege changes (setuid etc.), process spawning
// and resource control, which limits what an attacker can do after a
// guest escape into the QEMU process. Spawning stays allowed for local
// display backends such as spice-app, which start a viewer process.
func sandboxArgs(display string) []string {
	if strings.EqualFold(strings.TrimSpace(os.Getenv(SandboxEnv)), "off") {
		return nil
	}

	spawn := "deny"
	if display != "none" {
		spawn = "allow"
	}

	return []string{
		"-sandbox",
		"on,obsolete=deny,elevateprivileges=deny,spawn=" + spawn +
			",resourcecontrol=deny",
	}
}

func qemuBaseArgs() []string {
	display := qemuDisplay()

	args := []string{
		"-display", display,
		"-monitor", "none",
		"-device", "virtio-vga",
		"-cpu", "host",
	}

	args = append(args, sandboxArgs(display)...)

	if kvmAvailable() {
		args = append([]string{
			"-machine", "q35,accel=kvm",
		}, args...)
	} else {
		args = append([]string{
			"-machine", "q35",
		}, args...)
	}

	return args
}

func kvmAvailable() bool {
	_, err := os.Stat("/dev/kvm")
	return err == nil
}

// Start launches QEMU for cfg.
//
// QEMU does not open any path itself: hyved opens disks, ISOs and the TAP,
// creates the QMP, QGA and serial console sockets and passes them all as
// file descriptors. VNC clients are handed to QEMU through QMP. This lets
// QEMU run as a user without any file access (one user per VM, see package
// launcher), and those socket files belong to hyved.
func (q *QEMU) Start(ctx context.Context, cfg Config) error {
	if cfg.CPUs < 1 {
		cfg.CPUs = 1
	}

	if cfg.Memory == "" {
		cfg.Memory = "512M"
	}

	files := &passedFiles{}
	defer files.close()

	var listeners []*net.UnixListener

	// QEMU holds its own copies after the start; hyved's listener copies
	// are closed again (the socket files stay).
	defer func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
	}()

	listen := func(path string) (int, error) {
		listener, file, err := listenUnix(path)
		if err != nil {
			return 0, err
		}

		listeners = append(listeners, listener)

		return files.add(file, true), nil
	}

	args := qemuBaseArgs()

	args = append(args,
		"-name", cfg.Name,
		"-m", cfg.Memory,
		"-smp", fmt.Sprintf("%d", cfg.CPUs),
	)

	if cfg.BootFromCDROM {
		args = append(args,
			"-boot",
			"order=d",
		)
	}

	cdromIndex := 0
	fdset := 0

	// addFdset passes the image as an fdset and returns its path for QEMU.
	// Disks get a read-write and a read-only descriptor, so QEMU can also
	// reopen the image read-only.
	addFdset := func(path string, flags ...int) (string, error) {
		fdset++

		for _, flag := range flags {
			file, err := os.OpenFile(path, flag, 0)
			if err != nil {
				return "", fmt.Errorf("open drive: %w", err)
			}

			args = append(args,
				"-add-fd",
				fmt.Sprintf("fd=%d,set=%d", files.add(file, true), fdset),
			)
		}

		return fmt.Sprintf("/dev/fdset/%d", fdset), nil
	}

	for _, drive := range cfg.Drives {
		switch drive.Type {
		case DriveTypeDisk:
			image, err := addFdset(drive.Path, os.O_RDWR, os.O_RDONLY)
			if err != nil {
				return err
			}

			args = append(args,
				"-drive",
				fmt.Sprintf(
					"file=%s,format=qcow2,if=virtio",
					image,
				),
			)

		case DriveTypeCDROM:
			image, err := addFdset(drive.Path, os.O_RDONLY)
			if err != nil {
				return err
			}

			args = append(args,
				"-drive",
				fmt.Sprintf(
					"file=%s,media=cdrom,readonly=on,id=%s",
					image,
					CDROMDeviceID(cdromIndex),
				),
			)

			cdromIndex++

		default:
			return fmt.Errorf("unsupported drive type %q", drive.Type)
		}
	}

	if cfg.QMPSocket != "" {
		fd, err := listen(cfg.QMPSocket)
		if err != nil {
			return fmt.Errorf("create QMP socket: %w", err)
		}

		args = append(args,
			"-chardev",
			fmt.Sprintf("socket,id=qmp0,fd=%d,server=on,wait=off", fd),
			"-mon",
			"chardev=qmp0,mode=control",
			// The balloon device reports guest memory statistics via QMP.
			"-device",
			"virtio-balloon-pci,id=balloon0",
		)
	}

	var vnc *net.UnixListener

	switch cfg.ConsoleType {
	case ConsoleVNC:
		if cfg.ConsoleSocket == "" {
			return fmt.Errorf("VNC console requires a console socket")
		}

		if cfg.QMPSocket == "" {
			return fmt.Errorf("VNC console requires a QMP socket")
		}

		// VNC without a listener of its own: hyved accepts connections
		// on the console socket and hands them to QEMU via QMP.
		listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: cfg.ConsoleSocket, Net: "unix"})
		if err != nil {
			return fmt.Errorf("create console socket: %w", err)
		}

		vnc = listener
		args = append(args, "-vnc", "none")

	case ConsoleSerial:
		if cfg.ConsoleSocket == "" {
			return fmt.Errorf("serial console requires a console socket")
		}

		fd, err := listen(cfg.ConsoleSocket)
		if err != nil {
			return fmt.Errorf("create console socket: %w", err)
		}

		args = append(args,
			"-chardev",
			fmt.Sprintf("socket,id=serial0,fd=%d,server=on,wait=off", fd),
			"-serial",
			"chardev:serial0",
		)

	case "":
		// No console requested.

	default:
		return fmt.Errorf("unsupported console type %q", cfg.ConsoleType)
	}

	closeVNC := func() {
		if vnc != nil {
			_ = vnc.Close()
		}
	}

	q.qga = cfg.QGASocket
	if cfg.QGASocket != "" {
		fd, err := listen(cfg.QGASocket)
		if err != nil {
			closeVNC()
			return fmt.Errorf("create QGA socket: %w", err)
		}

		args = append(args,
			"-chardev",
			fmt.Sprintf("socket,id=qga0,fd=%d,server=on,wait=off", fd),
			"-device",
			"virtio-serial",
			"-device",
			"virtserialport,chardev=qga0,name=org.qemu.guest_agent.0",
		)
	}

	tapFD := 0
	if cfg.Network.Mode == NetworkTAP && cfg.Network.TAPFile != nil {
		// The caller owns the TAP descriptor.
		tapFD = files.add(cfg.Network.TAPFile, false)
	}

	network, err := networkArgs(cfg.Network, tapFD)
	if err != nil {
		closeVNC()
		return err
	}

	args = append(args, network...)

	proc, err := q.launcher.Start(launcher.Spec{
		Path:       "qemu-system-x86_64",
		Args:       args,
		Stdout:     os.Stdout,
		Stderr:     os.Stderr,
		ExtraFiles: files.files,
	})
	if err != nil {
		closeVNC()
		return fmt.Errorf("start qemu: %w", err)
	}

	q.proc = proc
	q.vnc = vnc

	if vnc != nil {
		go serveVNC(vnc, cfg.QMPSocket)
	}

	// Like exec.CommandContext: stop QEMU when ctx is cancelled.
	go func() {
		select {
		case <-ctx.Done():
			_ = proc.Signal(syscall.SIGKILL)
		case <-proc.Done():
		}
	}()

	return nil
}

func (q *QEMU) Stop() error {
	if q.proc == nil {
		return nil
	}

	// Graceful process termination.
	if err := q.proc.Signal(syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop qemu: %w", err)
	}

	return nil
}

// Kill terminates the QEMU process immediately with SIGKILL.
func (q *QEMU) Kill() error {
	if q.proc == nil {
		return nil
	}

	if err := q.proc.Signal(syscall.SIGKILL); err != nil {
		return fmt.Errorf("kill qemu: %w", err)
	}

	return nil
}

// PID returns the process ID of the running QEMU process, or 0.
func (q *QEMU) PID() int {
	if q.proc == nil {
		return 0
	}

	return q.proc.PID()
}

// UID returns the user the QEMU process runs as, or -1.
func (q *QEMU) UID() int {
	if q.proc == nil {
		return -1
	}

	return q.proc.UID()
}

func (q *QEMU) Wait() error {
	if q.proc == nil {
		return fmt.Errorf("qemu is not running")
	}

	err := q.proc.Wait()

	if q.vnc != nil {
		_ = q.vnc.Close()
	}

	return err
}
