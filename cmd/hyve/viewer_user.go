package main

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// runAsInvokingUser makes cmd run as the user who called sudo instead of
// root. hyve needs root to reach the hyved socket, but a GUI program running
// as root is rejected by the user's X/Xwayland server ("Authorization
// required, but no authorization protocol specified"). Without sudo, or when
// SUDO_UID is missing, cmd is left untouched.
func runAsInvokingUser(cmd *exec.Cmd) {
	if os.Geteuid() != 0 {
		return
	}

	uid, err := strconv.ParseUint(os.Getenv("SUDO_UID"), 10, 32)
	if err != nil || uid == 0 {
		return
	}

	gid, err := strconv.ParseUint(os.Getenv("SUDO_GID"), 10, 32)
	if err != nil {
		return
	}

	cred := &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}

	home := ""
	name := os.Getenv("SUDO_USER")

	if u, err := user.LookupId(strconv.FormatUint(uid, 10)); err == nil {
		home = u.HomeDir
		name = u.Username

		if ids, err := u.GroupIds(); err == nil {
			for _, g := range ids {
				if n, err := strconv.ParseUint(g, 10, 32); err == nil {
					cred.Groups = append(cred.Groups, uint32(n))
				}
			}
		}
	}

	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
	cmd.Env = viewerEnv(os.Environ(), uint32(uid), name, home)
}

// viewerEnv returns the environment for a GUI program running as the given
// user: identity variables are replaced and the session variables sudo
// usually strips (XDG_RUNTIME_DIR, XAUTHORITY, WAYLAND_DISPLAY) are restored
// from the user's runtime directory when they are missing.
func viewerEnv(base []string, uid uint32, name, home string) []string {
	env := map[string]string{}
	order := []string{}

	for _, kv := range base {
		k, v, _ := strings.Cut(kv, "=")
		if _, seen := env[k]; !seen {
			order = append(order, k)
		}
		env[k] = v
	}

	set := func(k, v string) {
		if _, seen := env[k]; !seen {
			order = append(order, k)
		}
		env[k] = v
	}

	setDefault := func(k, v string) {
		if env[k] == "" && v != "" {
			set(k, v)
		}
	}

	if name != "" {
		set("USER", name)
		set("LOGNAME", name)
	}

	if home != "" {
		set("HOME", home)
	}

	runtimeDir := filepath.Join("/run/user", strconv.FormatUint(uint64(uid), 10))
	if fi, err := os.Stat(runtimeDir); err == nil && fi.IsDir() {
		// root's XDG_RUNTIME_DIR would be unusable for the user.
		set("XDG_RUNTIME_DIR", runtimeDir)

		if env["DISPLAY"] == "" {
			if _, err := os.Stat(filepath.Join(runtimeDir, "wayland-0")); err == nil {
				setDefault("WAYLAND_DISPLAY", "wayland-0")
			}
		}

		// GNOME/mutter Xwayland and GDM keep their X auth file here.
		for _, pattern := range []string{".mutter-Xwaylandauth.*", "xauth_*", "gdm/Xauthority"} {
			if m, _ := filepath.Glob(filepath.Join(runtimeDir, pattern)); len(m) > 0 {
				setDefault("XAUTHORITY", m[0])
				break
			}
		}
	}

	if home != "" {
		if _, err := os.Stat(filepath.Join(home, ".Xauthority")); err == nil {
			setDefault("XAUTHORITY", filepath.Join(home, ".Xauthority"))
		}
	}

	// A root-owned XAUTHORITY passed through sudo would not be readable.
	if xa := env["XAUTHORITY"]; strings.HasPrefix(xa, "/root/") {
		delete(env, "XAUTHORITY")
	}

	out := make([]string, 0, len(order))
	for _, k := range order {
		if v, ok := env[k]; ok {
			out = append(out, k+"="+v)
		}
	}

	return out
}
