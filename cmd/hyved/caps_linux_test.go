//go:build linux

package main

import (
	"strings"
	"testing"
)

func TestParseCapAmb(t *testing.T) {
	tests := []struct {
		name   string
		status string
		want   uint64
	}{
		{
			name:   "net_admin",
			status: "Name:\thyved\nCapPrm:\t0000000000001000\nCapAmb:\t0000000000001000\n",
			want:   1 << 12,
		},
		{
			name:   "empty",
			status: "Name:\thyved\nCapAmb:\t0000000000000000\n",
			want:   0,
		},
		{
			name:   "old kernel without CapAmb",
			status: "Name:\thyved\nCapEff:\t0000000000000000\n",
			want:   0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCapAmb(strings.NewReader(tt.status))
			if err != nil {
				t.Fatalf("parseCapAmb: %v", err)
			}

			if got != tt.want {
				t.Fatalf("parseCapAmb = %#x, want %#x", got, tt.want)
			}
		})
	}
}
