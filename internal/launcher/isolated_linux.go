//go:build linux

package launcher

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const (
	// DefaultUIDBase is the first UID (and GID) given to VMs. The range
	// lies above the ranges common tools allocate for users, subordinate
	// IDs and containers (systemd-nspawn uses up to 1879048191).
	DefaultUIDBase = 2_000_000_000
	// DefaultUIDCount is the number of VMs that can run at the same time.
	DefaultUIDCount = 65536

	// minUIDBase keeps the range away from regular and system users.
	minUIDBase = 65536

	defaultSearchPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
)

// Isolated starts every process with its own UID and GID from a range
// reserved for VMs. The UID is free again once the process has exited.
// It needs CAP_SETUID and CAP_SETGID; signalling needs CAP_KILL.
type Isolated struct {
	base  uint32
	count uint32
	// groups are supplementary groups, e.g. kvm for /dev/kvm.
	groups []uint32

	mu   sync.Mutex
	used map[uint32]bool
}

// NewIsolated creates a launcher for the UID range [base, base+count).
// Members of the group kvm can open /dev/kvm, so the processes get it as
// supplementary group when it exists.
func NewIsolated(base, count uint32) (*Isolated, error) {
	if base < minUIDBase {
		return nil, fmt.Errorf("VM UID base %d is below %d", base, minUIDBase)
	}

	if count == 0 || uint64(base)+uint64(count) > 1<<32-1 {
		return nil, fmt.Errorf("invalid VM UID range %d+%d", base, count)
	}

	l := &Isolated{
		base:  base,
		count: count,
		used:  make(map[uint32]bool),
	}

	if group, err := user.LookupGroup("kvm"); err == nil {
		gid, err := strconv.ParseUint(group.Gid, 10, 32)
		if err == nil {
			l.groups = []uint32{uint32(gid)}
		}
	}

	return l, nil
}

func (l *Isolated) Describe() string {
	return fmt.Sprintf("every VM runs as its own user (UIDs %d-%d)",
		l.base, l.base+l.count-1)
}

// allocate returns the lowest free UID of the range. UIDs that belong to
// an existing user are skipped.
func (l *Isolated) allocate() (uint32, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	for i := uint32(0); i < l.count; i++ {
		uid := l.base + i

		if l.used[uid] {
			continue
		}

		if _, err := user.LookupId(strconv.FormatUint(uint64(uid), 10)); err == nil {
			continue
		}

		l.used[uid] = true

		return uid, nil
	}

	return 0, fmt.Errorf("no free VM user ID in %d-%d", l.base, l.base+l.count-1)
}

func (l *Isolated) release(uid uint32) {
	l.mu.Lock()
	defer l.mu.Unlock()

	delete(l.used, uid)
}

func (l *Isolated) Start(spec Spec) (Process, error) {
	path, err := lookPath(spec.Path)
	if err != nil {
		return nil, err
	}

	uid, err := l.allocate()
	if err != nil {
		return nil, err
	}

	cmd := exec.Command(path, spec.Args...)
	cmd.Args[0] = spec.Path
	// A minimal environment: nothing from the launcher leaks into QEMU.
	cmd.Env = []string{"PATH=" + defaultSearchPath}
	cmd.Dir = "/"
	setOutput(cmd, spec)
	cmd.ExtraFiles = spec.ExtraFiles
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{
			Uid:    uid,
			Gid:    uid,
			Groups: l.groups,
		},
		// Do not leave VMs behind when the launcher dies.
		Pdeathsig: syscall.SIGKILL,
	}

	return startExec(cmd, int(uid), func() { l.release(uid) })
}

// lookPath resolves a program name in PATH (or a default path). The search
// path comes from the launcher's own environment, never from the client.
func lookPath(name string) (string, error) {
	if strings.Contains(name, "/") {
		return "", fmt.Errorf("executable %q must be a name, not a path", name)
	}

	searchPath := os.Getenv("PATH")
	if searchPath == "" {
		searchPath = defaultSearchPath
	}

	for _, dir := range filepath.SplitList(searchPath) {
		if !filepath.IsAbs(dir) {
			continue
		}

		path := filepath.Join(dir, name)

		if info, err := os.Stat(path); err == nil &&
			info.Mode().IsRegular() && info.Mode()&0111 != 0 {
			return path, nil
		}
	}

	return "", fmt.Errorf("executable %q not found", name)
}
