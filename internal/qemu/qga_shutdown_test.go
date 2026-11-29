package qemu

import (
	"bufio"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"
)

// fakeQGA accepts one connection, records the request and optionally
// answers with reply (empty = no answer, like a real guest-shutdown).
func fakeQGA(t *testing.T, reply string) (string, <-chan qgaRequest) {
	t.Helper()

	socket := filepath.Join(t.TempDir(), "qga.sock")

	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { listener.Close() })

	requests := make(chan qgaRequest, 1)

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		line, err := bufio.NewReader(conn).ReadBytes('\n')
		if err != nil {
			return
		}

		var request qgaRequest
		_ = json.Unmarshal(line, &request)
		requests <- request

		if reply != "" {
			_, _ = conn.Write([]byte(reply + "\n"))
			return
		}

		// Keep the connection open without answering.
		time.Sleep(2 * time.Second)
	}()

	return socket, requests
}

func TestGuestShutdownWithoutResponse(t *testing.T) {
	socket, requests := fakeQGA(t, "")

	q := &QEMU{qga: socket}

	start := time.Now()

	if err := q.GuestShutdown(); err != nil {
		t.Fatalf("GuestShutdown: %v", err)
	}

	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("GuestShutdown took %s", elapsed)
	}

	request := <-requests
	if request.Execute != "guest-shutdown" || request.Arguments["mode"] != "powerdown" {
		t.Fatalf("unexpected request: %+v", request)
	}
}

func TestGuestShutdownError(t *testing.T) {
	socket, _ := fakeQGA(t, `{"error":{"class":"GenericError","desc":"nope"}}`)

	q := &QEMU{qga: socket}

	if err := q.GuestShutdown(); err == nil {
		t.Fatal("expected error")
	}
}
