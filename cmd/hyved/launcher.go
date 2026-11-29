package main

import (
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"

	"github.com/devn-ch/hyve/internal/launcher"
	"github.com/devn-ch/hyve/internal/qemu"
)

// Environment variables that configure how QEMU is started.
const (
	// LauncherSocketEnv is the hyve-launcher socket.
	LauncherSocketEnv = "HYVE_LAUNCHER_SOCKET"
	// VMUIDBaseEnv and VMUIDCountEnv set the UID range for VMs when hyved
	// runs as root and starts QEMU itself.
	VMUIDBaseEnv  = "HYVE_VM_UID_BASE"
	VMUIDCountEnv = "HYVE_VM_UID_COUNT"
)

// selectLauncher decides how QEMU processes are started:
//
//   - as root, hyved gives every VM its own user itself,
//   - otherwise through hyve-launcher, which does the same,
//   - without a launcher, QEMU runs as the hyved user.
func selectLauncher() (launcher.Launcher, error) {
	if display := os.Getenv(qemu.DisplayEnv); display != "" && display != "none" {
		// A local display window needs the desktop user's session, which
		// a VM user cannot access.
		log.Printf("warning: %s=%s, VMs do not get their own user", qemu.DisplayEnv, display)
		return launcher.Local{}, nil
	}

	if os.Geteuid() == 0 {
		base, err := envUint32(VMUIDBaseEnv, launcher.DefaultUIDBase)
		if err != nil {
			return nil, err
		}

		count, err := envUint32(VMUIDCountEnv, launcher.DefaultUIDCount)
		if err != nil {
			return nil, err
		}

		return launcher.NewIsolated(base, count)
	}

	path := strings.TrimSpace(os.Getenv(LauncherSocketEnv))
	if path == "" {
		path = launcher.DefaultSocket
	}

	client := launcher.NewClient(path)

	if err := client.Check(); err != nil {
		log.Printf("warning: %v; VMs do not get their own user "+
			"(start hyve-launcher.socket)", err)
		return launcher.Local{}, nil
	}

	return client, nil
}

func envUint32(name string, fallback uint32) (uint32, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}

	n, err := strconv.ParseUint(value, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}

	return uint32(n), nil
}
