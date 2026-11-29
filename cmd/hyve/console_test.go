package main

import "testing"

func TestParseConsoleArgs(t *testing.T) {
	tests := []struct {
		args     []string
		name     string
		listen   string
		noViewer bool
		wantErr  bool
	}{
		{args: []string{"mint"}, name: "mint", listen: "127.0.0.1:0"},
		{args: []string{"mint", "--no-viewer"}, name: "mint", listen: "127.0.0.1:5900", noViewer: true},
		{args: []string{"--no-viewer", "--listen", "0.0.0.0:5901", "mint"}, name: "mint", listen: "0.0.0.0:5901", noViewer: true},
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

		if opts.name != tt.name || opts.listen != tt.listen || opts.noViewer != tt.noViewer {
			t.Errorf("%v: got %+v", tt.args, opts)
		}
	}
}
