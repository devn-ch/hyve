//go:build linux

package launcher

import (
	"bufio"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// testUIDBase is far from DefaultUIDBase, so tests never collide with VMs.
const testUIDBase = 2_100_000_000

func TestIsolatedAllocate(t *testing.T) {
	l, err := NewIsolated(testUIDBase, 2)
	if err != nil {
		t.Fatal(err)
	}

	first, err := l.allocate()
	if err != nil {
		t.Fatal(err)
	}

	second, err := l.allocate()
	if err != nil {
		t.Fatal(err)
	}

	if first != testUIDBase || second != testUIDBase+1 {
		t.Fatalf("allocated %d, %d; want %d, %d", first, second, testUIDBase, testUIDBase+1)
	}

	if _, err := l.allocate(); err == nil {
		t.Fatal("allocate from a full range succeeded")
	}

	l.release(first)

	if again, err := l.allocate(); err != nil || again != first {
		t.Fatalf("allocate after release = %d, %v; want %d", again, err, first)
	}
}

func TestNewIsolatedRejectsLowBase(t *testing.T) {
	if _, err := NewIsolated(1000, 10); err == nil {
		t.Fatal("NewIsolated accepted a range of regular users")
	}
}

func TestAllowQEMU(t *testing.T) {
	for path, want := range map[string]bool{
		"qemu-system-x86_64":       true,
		"qemu-system-aarch64":      true,
		"/usr/bin/qemu-system-x86": false,
		"qemu-img":                 false,
		"sh":                       false,
		"qemu-system-x86_64 -x":    false,
	} {
		if got := AllowQEMU(path); got != want {
			t.Errorf("AllowQEMU(%q) = %v, want %v", path, got, want)
		}
	}
}

// startTestServer runs a launcher server that may start sh, as root.
func startTestServer(t *testing.T) *Client {
	t.Helper()

	if os.Geteuid() != 0 {
		t.Skip("starting processes as another user requires root")
	}

	isolated, err := NewIsolated(testUIDBase, 4)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "launcher.sock")

	listener, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: path, Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}

	server := &Server{
		Launcher:        isolated,
		AllowedUID:      os.Getuid(),
		AllowExecutable: func(p string) bool { return p == "sh" },
	}

	go func() { _ = server.Serve(listener) }()

	t.Cleanup(func() { _ = listener.Close() })

	return NewClient(path)
}

func TestClientStartsProcessAsVMUser(t *testing.T) {
	client := startTestServer(t)

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	proc, err := client.Start(Spec{
		Path:       "sh",
		Args:       []string{"-c", "id -u >&3; id -G >&3; exit 3"},
		ExtraFiles: []*os.File{writer},
	})
	_ = writer.Close()

	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	if proc.UID() != testUIDBase {
		t.Fatalf("UID() = %d, want %d", proc.UID(), testUIDBase)
	}

	scanner := bufio.NewScanner(reader)

	if !scanner.Scan() || scanner.Text() != strconv.Itoa(testUIDBase) {
		t.Fatalf("process uid = %q, want %d", scanner.Text(), testUIDBase)
	}

	if !scanner.Scan() {
		t.Fatal("process groups missing")
	}

	if groups := scanner.Text(); strings.Contains(" "+groups+" ", " 0 ") {
		t.Fatalf("process kept root group: %q", groups)
	}

	if err := proc.Wait(); err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("Wait() = %v, want exit status 3", err)
	}
}

func TestClientSignal(t *testing.T) {
	client := startTestServer(t)

	proc, err := client.Start(Spec{Path: "sh", Args: []string{"-c", "sleep 30"}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	if err := proc.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("Signal: %v", err)
	}

	select {
	case <-proc.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("process did not exit after SIGKILL")
	}

	if err := proc.Wait(); err == nil || !strings.Contains(err.Error(), "killed") {
		t.Fatalf("Wait() = %v, want killed", err)
	}
}

func TestClientRejectsOtherExecutables(t *testing.T) {
	client := startTestServer(t)

	if _, err := client.Start(Spec{Path: "sleep", Args: []string{"1"}}); err == nil {
		t.Fatal("launcher started a non-allowed executable")
	}
}

func TestDisconnectKillsProcesses(t *testing.T) {
	client := startTestServer(t)

	proc, err := client.Start(Spec{Path: "sh", Args: []string{"-c", "sleep 30"}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	pid := proc.PID()

	conn, err := client.connection()
	if err != nil {
		t.Fatal(err)
	}

	_ = conn.conn.Close()

	<-proc.Done()

	deadline := time.Now().Add(5 * time.Second)

	for syscall.Kill(pid, 0) == nil {
		// A zombie still accepts signal 0; check its state instead.
		if stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil &&
			strings.Contains(string(stat), ") Z ") {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("process survived the disconnect")
		}

		time.Sleep(20 * time.Millisecond)
	}

	// The client reconnects for the next start.
	next, err := client.Start(Spec{Path: "sh", Args: []string{"-c", "exit 0"}})
	if err != nil {
		t.Fatalf("Start after reconnect: %v", err)
	}

	if err := next.Wait(); err != nil {
		t.Fatalf("Wait after reconnect: %v", err)
	}
}
