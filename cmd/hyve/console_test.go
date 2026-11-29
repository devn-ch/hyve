package main

import (
	"strings"
	"testing"
)

func TestParseConsoleArgs(t *testing.T) {
	tests := []struct {
		args    []string
		name    string
		listen  string
		viewer  viewerMode
		wantErr bool
	}{
		{args: []string{"mint"}, name: "mint", viewer: viewerAuto},
		{args: []string{"mint", "--no-viewer"}, name: "mint", viewer: viewerOff},
		{args: []string{"mint", "--viewer"}, name: "mint", viewer: viewerOn},
		{args: []string{"--no-viewer", "--listen", "0.0.0.0:5901", "mint"}, name: "mint", listen: "0.0.0.0:5901", viewer: viewerOff},
		{args: []string{"mint", "--listen=:5902"}, name: "mint", listen: ":5902"},
		{args: []string{}, wantErr: true},
		{args: []string{"mint", "other"}, wantErr: true},
		{args: []string{"mint", "--listen"}, wantErr: true},
		{args: []string{"mint", "--listen", "nope"}, wantErr: true},
		{args: []string{"mint", "--bogus"}, wantErr: true},
	}

	for _, tt := range tests {
		opts, err := parseConsoleArgs(tt.args)
		if tt.wantErr {
			if err == nil {
				t.Errorf("%v: expected error, got %+v", tt.args, opts)
			}
			continue
		}

		if err != nil {
			t.Errorf("%v: unexpected error: %v", tt.args, err)
			continue
		}

		if opts.name != tt.name || opts.listen != tt.listen || opts.viewer != tt.viewer {
			t.Errorf("%v: got %+v", tt.args, opts)
		}
	}
}

func TestConsoleViewerDefault(t *testing.T) {
	tests := []struct {
		viewer     viewerMode
		listen     string
		hasDisplay bool
		withViewer bool
		addr       string
	}{
		// Server/container without display: serve only on the fixed port.
		{viewer: viewerAuto, hasDisplay: false, withViewer: false, addr: "127.0.0.1:5900"},
		// Desktop: open remote-viewer on a random local port.
		{viewer: viewerAuto, hasDisplay: true, withViewer: true, addr: "127.0.0.1:0"},
		{viewer: viewerOff, hasDisplay: true, withViewer: false, addr: "127.0.0.1:5900"},
		{viewer: viewerOn, hasDisplay: false, withViewer: true, addr: "127.0.0.1:0"},
		{viewer: viewerAuto, listen: "0.0.0.0:5905", hasDisplay: false, withViewer: false, addr: "0.0.0.0:5905"},
	}

	for _, tt := range tests {
		opts := consoleOptions{name: "mint", viewer: tt.viewer, listen: tt.listen}

		withViewer := opts.useViewer(tt.hasDisplay)
		if withViewer != tt.withViewer {
			t.Errorf("%+v display=%v: useViewer = %v", opts, tt.hasDisplay, withViewer)
		}

		if addr := opts.listenAddr(withViewer); addr != tt.addr {
			t.Errorf("%+v display=%v: listenAddr = %q, want %q", opts, tt.hasDisplay, addr, tt.addr)
		}
	}
}

func TestViewerEnvReplacesIdentity(t *testing.T) {
	env := viewerEnv(
		[]string{"HOME=/root", "USER=root", "DISPLAY=:0", "XAUTHORITY=/root/.Xauthority"},
		4242, "alice", "/home/alice",
	)

	got := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}

	if got["HOME"] != "/home/alice" || got["USER"] != "alice" || got["LOGNAME"] != "alice" {
		t.Errorf("identity not replaced: %v", env)
	}

	if got["DISPLAY"] != ":0" {
		t.Errorf("DISPLAY lost: %v", env)
	}

	if _, ok := got["XAUTHORITY"]; ok {
		t.Errorf("root XAUTHORITY kept: %v", env)
	}
}
