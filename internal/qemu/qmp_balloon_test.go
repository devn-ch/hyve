package qemu

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"sync"
	"testing"
)

// fakeQMP serves a single QMP connection and answers balloon queries.
func fakeQMP(t *testing.T, statsJSON string) (string, func() []string) {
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
	)

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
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

			switch request.Execute {
			case "qom-get":
				// An async event before the response must be skipped.
				write(`{"event":"BALLOON_CHANGE","data":{"actual":1}}`)
				write(`{"return":` + statsJSON + `}`)
			default:
				write(`{"return":{}}`)
			}
		}
	}()

	return socket, func() []string {
		mu.Lock()
		defer mu.Unlock()

		return append([]string(nil), commands...)
	}
}

func TestGuestMemoryStats(t *testing.T) {
	socket, _ := fakeQMP(t, `{"stats":{"stat-total-memory":2147483648,"stat-available-memory":536870912,"stat-free-memory":268435456},"last-update":1700000000}`)

	client, err := ConnectQMP(socket)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	stats, err := client.GuestMemoryStats()
	if err != nil {
		t.Fatal(err)
	}

	if stats.Total != 2<<30 || stats.Available != 512<<20 || stats.Free != 256<<20 {
		t.Errorf("unexpected stats: %+v", stats)
	}
}

func TestGuestMemoryStatsEnablesPolling(t *testing.T) {
	socket, commands := fakeQMP(t, `{"stats":{"stat-total-memory":-1},"last-update":0}`)

	client, err := ConnectQMP(socket)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	if _, err := client.GuestMemoryStats(); !errors.Is(err, ErrGuestMemoryStatsUnavailable) {
		t.Fatalf("err = %v, want ErrGuestMemoryStatsUnavailable", err)
	}

	client.Close()

	got := commands()
	want := []string{"qmp_capabilities", "qom-get", "qom-set"}

	if len(got) != len(want) {
		t.Fatalf("commands = %v, want %v", got, want)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("commands = %v, want %v", got, want)
		}
	}
}
