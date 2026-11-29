package qemu

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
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
	cmd *exec.Cmd
	qga string
}

func New() *QEMU {
	return &QEMU{}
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

func (q *QEMU) Start(ctx context.Context, cfg Config) error {
	if cfg.CPUs < 1 {
		cfg.CPUs = 1
	}

	if cfg.Memory == "" {
		cfg.Memory = "512M"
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

	for _, drive := range cfg.Drives {
		switch drive.Type {
		case DriveTypeDisk:
			args = append(args,
				"-drive",
				fmt.Sprintf(
					"file=%s,format=qcow2,if=virtio",
					drive.Path,
				),
			)

		case DriveTypeCDROM:
			args = append(args,
				"-drive",
				fmt.Sprintf(
					"file=%s,media=cdrom,readonly=on,id=%s",
					drive.Path,
					CDROMDeviceID(cdromIndex),
				),
			)

			cdromIndex++

		default:
			return fmt.Errorf("unsupported drive type %q", drive.Type)
		}
	}

	if cfg.QMPSocket != "" {
		args = append(args,
			"-qmp",
			fmt.Sprintf("unix:%s,server=on,wait=off", cfg.QMPSocket),
			// The balloon device reports guest memory statistics via QMP.
			"-device",
			"virtio-balloon-pci,id=balloon0",
		)
	}

	switch cfg.ConsoleType {
	case ConsoleVNC:
		if cfg.ConsoleSocket == "" {
			return fmt.Errorf("VNC console requires a console socket")
		}

		args = append(args,
			"-vnc",
			"unix:"+cfg.ConsoleSocket,
		)

	case ConsoleSerial:
		if cfg.ConsoleSocket == "" {
			return fmt.Errorf("serial console requires a console socket")
		}

		args = append(args,
			"-serial",
			"unix:"+cfg.ConsoleSocket+",server=on,wait=off",
		)

	case "":
		// No console requested.

	default:
		return fmt.Errorf("unsupported console type %q", cfg.ConsoleType)
	}

	q.qga = cfg.QGASocket
	if cfg.QGASocket != "" {
		args = append(args,
			"-chardev",
			fmt.Sprintf(
				"socket,id=qga0,path=%s,server=on,wait=off",
				cfg.QGASocket,
			),
			"-device",
			"virtio-serial",
			"-device",
			"virtserialport,chardev=qga0,name=org.qemu.guest_agent.0",
		)
	}

	network, err := networkArgs(cfg.Network)
	if err != nil {
		return err
	}

	args = append(args, network...)

	q.cmd = exec.CommandContext(
		ctx,
		"qemu-system-x86_64",
		args...,
	)

	q.cmd.Stdout = os.Stdout
	q.cmd.Stderr = os.Stderr

	if cfg.Network.Mode == NetworkTAP && cfg.Network.TAPFile != nil {
		// Becomes fd 3 (tapFD) in QEMU.
		q.cmd.ExtraFiles = []*os.File{cfg.Network.TAPFile}
	}

	if err := q.cmd.Start(); err != nil {
		return fmt.Errorf("start qemu: %w", err)
	}

	return nil
}

func (q *QEMU) Stop() error {
	if q.cmd == nil || q.cmd.Process == nil {
		return nil
	}

	// Graceful process termination.
	if err := q.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop qemu: %w", err)
	}

	return nil
}

// Kill terminates the QEMU process immediately with SIGKILL.
func (q *QEMU) Kill() error {
	if q.cmd == nil || q.cmd.Process == nil {
		return nil
	}

	if err := q.cmd.Process.Kill(); err != nil {
		return fmt.Errorf("kill qemu: %w", err)
	}

	return nil
}

// PID returns the process ID of the running QEMU process, or 0.
func (q *QEMU) PID() int {
	if q.cmd == nil || q.cmd.Process == nil {
		return 0
	}

	return q.cmd.Process.Pid
}

func (q *QEMU) Wait() error {
	if q.cmd == nil {
		return fmt.Errorf("qemu is not running")
	}

	return q.cmd.Wait()
}
