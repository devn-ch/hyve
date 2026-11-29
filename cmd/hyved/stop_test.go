package main

import (
	"bufio"
	"encoding/json"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/devn-ch/hyve/internal/qemu"
	"github.com/devn-ch/hyve/internal/vm"
)

// fakeGuestQMP serves QMP connections. system_powerdown is acknowledged but
// only shuts the "VM" down if honorPowerdown is set (like a guest without
// acpid); quit always does.
func fakeGuestQMP(t *testing.T, honorPowerdown bool, done chan struct{}) (string, func() []string) {
	t.Helper()

	socket := filepath.Join(t.TempDir(), "qmp.sock")

	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { listener.Close() })

	var (
		mu       sync.Mutex
		commands []string
		once     sync.Once
	)

	exit := func() { once.Do(func() { close(done) }) }

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			go func(conn net.Conn) {
				defer conn.Close()

				write := func(s string) { _, _ = conn.Write([]byte(s + "\n")) }
				write(`{"QMP":{"version":{"qemu":{"major":9}},"capabilities":[]}}`)

				reader := bufio.NewReader(conn)

				for {
					line, err := reader.ReadBytes('\n')
					if err != nil {
						return
					}

					var request struct {
						Execute string `json:"execute"`
					}

					_ = json.Unmarshal(line, &request)

					mu.Lock()
					commands = append(commands, request.Execute)
					mu.Unlock()

					write(`{"return":{}}`)

					switch request.Execute {
					case "system_powerdown":
						if honorPowerdown {
							exit()
						}
					case "quit":
						exit()
					}
				}
			}(conn)
		}
	}()

	return socket, func() []string {
		mu.Lock()
		defer mu.Unlock()

		return append([]string(nil), commands...)
	}
}

func newStopTestManager(t *testing.T, honorPowerdown bool) (*VMManager, func() []string) {
	t.Helper()

	done := make(chan struct{})
	socket, commands := fakeGuestQMP(t, honorPowerdown, done)

	m := &VMManager{vms: map[string]*managedVM{
		"alpine": {
			info:      vm.VM{Name: "alpine", State: vm.StateRunning},
			qemu:      qemu.New(),
			qmpSocket: socket,
			done:      done,
		},
	}}

	return m, commands
}

func withStopTimeouts(t *testing.T, grace, force time.Duration) {
	t.Helper()

	oldGrace, oldForce := stopGracePeriod, stopForcePeriod
	stopGracePeriod, stopForcePeriod = grace, force

	t.Cleanup(func() { stopGracePeriod, stopForcePeriod = oldGrace, oldForce })
}

func TestStopGraceful(t *testing.T) {
	withStopTimeouts(t, 2*time.Second, time.Second)

	m, commands := newStopTestManager(t, true)

	if err := m.Stop("alpine", false); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	for _, c := range commands() {
		if c == "quit" {
			t.Fatalf("unexpected quit for a guest honoring ACPI: %v", commands())
		}
	}
}

func TestStopEscalatesWhenGuestIgnoresACPI(t *testing.T) {
	withStopTimeouts(t, 100*time.Millisecond, time.Second)

	m, commands := newStopTestManager(t, false)

	start := time.Now()

	if err := m.Stop("alpine", false); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Stop took %s", elapsed)
	}

	got := commands()
	if len(got) == 0 || got[len(got)-1] != "quit" {
		t.Fatalf("expected QMP quit after ignored powerdown, got %v", got)
	}
}

func TestStopForcesWhenAlreadyStopping(t *testing.T) {
	withStopTimeouts(t, time.Hour, time.Second)

	m, commands := newStopTestManager(t, false)
	m.vms["alpine"].info.State = vm.StateStopping

	if err := m.Stop("alpine", false); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	for _, c := range commands() {
		if c == "system_powerdown" {
			t.Fatalf("forced stop must not wait for ACPI: %v", commands())
		}
	}
}

func TestStopForceSkipsGracefulShutdown(t *testing.T) {
	withStopTimeouts(t, time.Hour, time.Second)

	m, commands := newStopTestManager(t, true)

	if err := m.Stop("alpine", true); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	got := commands()
	if len(got) == 0 || got[len(got)-1] != "quit" {
		t.Fatalf("expected QMP quit, got %v", got)
	}

	for _, c := range got {
		if c == "system_powerdown" {
			t.Fatalf("forced stop must not send ACPI: %v", got)
		}
	}
}
