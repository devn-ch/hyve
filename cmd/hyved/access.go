package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"os/user"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// SocketGroupEnv names the environment variable that selects the group
// allowed to use the hyved socket. Defaults to "hyve".
const SocketGroupEnv = "HYVE_SOCKET_GROUP"

func socketGroup() string {
	if group, ok := os.LookupEnv(SocketGroupEnv); ok {
		return strings.TrimSpace(group)
	}

	return "hyve"
}

// shareSocketWithGroup gives the socket group read/write access to the
// hyved socket, so its members can use the hyve CLI without sudo.
//
// Access to the socket means full control over all VMs: treat membership
// in this group like administrative access to HYVE.
func shareSocketWithGroup(path string) error {
	if err := os.Chmod(path, 0660); err != nil {
		return err
	}

	name := socketGroup()
	if name == "" {
		return nil
	}

	group, err := user.LookupGroup(name)
	if err != nil {
		log.Printf("socket group %q not found, %s is only accessible to "+
			"its owner (create the group or set %s)", name, path, SocketGroupEnv)
		return nil
	}

	gid, err := strconv.Atoi(group.Gid)
	if err != nil {
		return fmt.Errorf("group %q: invalid gid %q", name, group.Gid)
	}

	if err := os.Chown(path, -1, gid); err != nil {
		return fmt.Errorf("give group %q access to %s: %w", name, path, err)
	}

	log.Printf("members of group %q can use %s", name, path)

	return nil
}

// sendConsoleConnection connects to the VNC socket of a VM and passes the
// connection to the client as a file descriptor (SCM_RIGHTS). The CLI thus
// needs no access to /run/hyve/console, whose sockets belong to the user
// QEMU runs as.
func sendConsoleConnection(conn net.Conn, consoleSocket string) error {
	client, ok := conn.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("console connections need a unix socket client")
	}

	console, err := net.Dial("unix", consoleSocket)
	if err != nil {
		return fmt.Errorf("connect to console socket: %w", err)
	}
	defer console.Close()

	file, err := console.(*net.UnixConn).File()
	if err != nil {
		return fmt.Errorf("console descriptor: %w", err)
	}
	defer file.Close()

	data, err := json.Marshal(Response{OK: true})
	if err != nil {
		return err
	}

	data = append(data, '\n')

	if _, _, err := client.WriteMsgUnix(
		data,
		unix.UnixRights(int(file.Fd())),
		nil,
	); err != nil {
		return fmt.Errorf("send console descriptor: %w", err)
	}

	return nil
}
