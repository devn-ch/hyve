package qemu

import (
	"slices"
	"testing"
)

func TestSandboxArgs(t *testing.T) {
	tests := []struct {
		name    string
		env     string
		display string
		want    []string
	}{
		{
			name:    "headless denies spawn",
			display: "none",
			want: []string{
				"-sandbox",
				"on,obsolete=deny,elevateprivileges=deny,spawn=deny,resourcecontrol=deny",
			},
		},
		{
			name:    "local display allows spawn",
			display: "spice-app",
			want: []string{
				"-sandbox",
				"on,obsolete=deny,elevateprivileges=deny,spawn=allow,resourcecontrol=deny",
			},
		},
		{
			name:    "disabled",
			env:     "off",
			display: "none",
			want:    nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(SandboxEnv, tt.env)

			if got := sandboxArgs(tt.display); !slices.Equal(got, tt.want) {
				t.Fatalf("sandboxArgs(%q) = %#v, want %#v", tt.display, got, tt.want)
			}
		})
	}
}
