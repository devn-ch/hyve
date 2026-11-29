// hyve-launcher starts QEMU for hyved, every VM as its own user.
//
// It runs as root with only CAP_SETUID, CAP_SETGID and CAP_KILL (see
// hyve-launcher.service), accepts connections only from the hyved user and
// starts nothing but qemu-system-* with a free UID from the VM range. hyved
// itself stays unprivileged.
package main

import (
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/devn-ch/hyve/internal/launcher"
)

func main() {
	base, err := envUint32("HYVE_VM_UID_BASE", launcher.DefaultUIDBase)
	if err != nil {
		log.Fatal(err)
	}

	count, err := envUint32("HYVE_VM_UID_COUNT", launcher.DefaultUIDCount)
	if err != nil {
		log.Fatal(err)
	}

	isolated, err := launcher.NewIsolated(base, count)
	if err != nil {
		log.Fatal(err)
	}

	clientName := envString("HYVE_LAUNCHER_USER", "hyve")

	client, err := user.Lookup(clientName)
	if err != nil {
		log.Fatalf("hyved user %q: %v", clientName, err)
	}

	clientUID, err := strconv.Atoi(client.Uid)
	if err != nil {
		log.Fatalf("hyved user %q: invalid uid %q", clientName, client.Uid)
	}

	listener, err := listen(envString("HYVE_LAUNCHER_SOCKET", launcher.DefaultSocket), clientUID)
	if err != nil {
		log.Fatal(err)
	}

	log.Printf("hyve-launcher: %s, clients: %s (uid %d)",
		isolated.Describe(), clientName, clientUID)

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		<-signals
		_ = listener.Close()
	}()

	server := &launcher.Server{
		Launcher:   isolated,
		AllowedUID: clientUID,
	}

	if err := server.Serve(listener); err != nil && !isClosed(err) {
		log.Fatal(err)
	}
}

// listen uses the socket passed by systemd (hyve-launcher.socket) or
// creates one that only the hyved user can open.
func listen(path string, clientUID int) (*net.UnixListener, error) {
	if os.Getenv("LISTEN_PID") == strconv.Itoa(os.Getpid()) &&
		os.Getenv("LISTEN_FDS") == "1" {
		file := os.NewFile(3, "hyve-launcher.socket")
		defer file.Close()

		l, err := net.FileListener(file)
		if err != nil {
			return nil, fmt.Errorf("socket from systemd: %w", err)
		}

		unixListener, ok := l.(*net.UnixListener)
		if !ok {
			_ = l.Close()
			return nil, fmt.Errorf("socket from systemd is not a unix socket")
		}

		return unixListener, nil
	}

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}

	_ = os.Remove(path)

	listener, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: path, Net: "unixpacket"})
	if err != nil {
		return nil, err
	}

	if err := os.Chown(path, clientUID, -1); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("give uid %d access to %s: %w", clientUID, path, err)
	}

	if err := os.Chmod(path, 0600); err != nil {
		_ = listener.Close()
		return nil, err
	}

	return listener, nil
}

func isClosed(err error) bool {
	return strings.Contains(err.Error(), "use of closed network connection")
}

func envString(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}

	return fallback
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
