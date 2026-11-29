//go:build linux

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// dropAmbientCapabilities clears the ambient capability set of all hyved
// threads.
//
// When hyved runs as an unprivileged user, systemd grants it CAP_NET_ADMIN
// through AmbientCapabilities= (see hyved.service). Ambient capabilities
// are inherited across execve, so without this every QEMU, qemu-img and
// xorriso process would get CAP_NET_ADMIN as well. Clearing the ambient set
// keeps the capability in hyved's permitted and effective sets, but child
// processes start without capabilities.
//
// Capabilities are per thread, so the prctl must run on every thread. Go
// only supports that without cgo, which is why hyved is built with
// CGO_ENABLED=0.
func dropAmbientCapabilities() error {
	ambient, err := ambientCapabilities()
	if err != nil {
		return err
	}

	if ambient == 0 {
		return nil
	}

	_, _, errno := syscall.AllThreadsSyscall(
		unix.SYS_PRCTL,
		unix.PR_CAP_AMBIENT,
		unix.PR_CAP_AMBIENT_CLEAR_ALL,
		0,
	)
	if errno != 0 {
		if errors.Is(errno, syscall.ENOTSUP) {
			return fmt.Errorf("cannot clear ambient capabilities in a " +
				"cgo build; build hyved with CGO_ENABLED=0 (make build)")
		}

		return fmt.Errorf("clear ambient capabilities: %w", errno)
	}

	ambient, err = ambientCapabilities()
	if err != nil {
		return err
	}

	if ambient != 0 {
		return fmt.Errorf("ambient capabilities still set: %#x", ambient)
	}

	return nil
}

// ambientCapabilities returns the union of the ambient capability sets of
// all threads of the process.
func ambientCapabilities() (uint64, error) {
	statusFiles, err := filepath.Glob("/proc/self/task/*/status")
	if err != nil {
		return 0, err
	}

	if len(statusFiles) == 0 {
		statusFiles = []string{"/proc/self/status"}
	}

	var ambient uint64

	for _, path := range statusFiles {
		file, err := os.Open(path)
		if err != nil {
			// The thread exited in the meantime.
			if errors.Is(err, os.ErrNotExist) {
				continue
			}

			return 0, err
		}

		caps, err := parseCapAmb(file)
		_ = file.Close()

		if err != nil {
			return 0, fmt.Errorf("%s: %w", path, err)
		}

		ambient |= caps
	}

	return ambient, nil
}

// parseCapAmb reads the CapAmb line of a /proc/<pid>/status file. Kernels
// without ambient capabilities (before 4.3) have no such line.
func parseCapAmb(status io.Reader) (uint64, error) {
	scanner := bufio.NewScanner(status)

	for scanner.Scan() {
		value, ok := strings.CutPrefix(scanner.Text(), "CapAmb:")
		if !ok {
			continue
		}

		caps, err := strconv.ParseUint(strings.TrimSpace(value), 16, 64)
		if err != nil {
			return 0, fmt.Errorf("parse CapAmb: %w", err)
		}

		return caps, nil
	}

	return 0, scanner.Err()
}

// restrictUmask keeps VM disks, definitions and sockets private to the
// hyved user and group, also when hyved is started by hand. QEMU runs as
// other users and gets its files as descriptors only.
func restrictUmask() {
	syscall.Umask(0o027)
}
