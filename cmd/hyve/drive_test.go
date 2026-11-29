package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/devn-ch/hyve/internal/qemu"
)

func TestParseDrive(t *testing.T) {
	image := filepath.Join(t.TempDir(), "alpine.qcow2")
	if err := os.WriteFile(image, nil, 0644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		value   string
		want    qemu.Drive
		wantErr bool
	}{
		{value: "disk:10G", want: qemu.Drive{Type: qemu.DriveTypeDisk, Size: "10G"}},
		{value: "disk:512m", want: qemu.Drive{Type: qemu.DriveTypeDisk, Size: "512m"}},
		{value: "disk:" + image, want: qemu.Drive{Type: qemu.DriveTypeDisk, Image: image}},
		{value: "disk:" + image + ",size=10G", want: qemu.Drive{Type: qemu.DriveTypeDisk, Image: image, Size: "10G"}},
		{value: "disk:" + image + ",size=big", wantErr: true},
		{value: "disk:" + image + ",format=raw", wantErr: true},
		{value: "disk:/does/not/exist.qcow2", wantErr: true},
		{value: "cdrom:" + image, want: qemu.Drive{Type: qemu.DriveTypeCDROM, Path: image, ReadOnly: true}},
		{value: "disk:", wantErr: true},
		{value: "floppy:x", wantErr: true},
	}

	for _, tt := range tests {
		got, err := parseDrive(tt.value)

		if tt.wantErr {
			if err == nil {
				t.Errorf("parseDrive(%q): expected error, got %+v", tt.value, got)
			}

			continue
		}

		if err != nil {
			t.Errorf("parseDrive(%q): %v", tt.value, err)
			continue
		}

		if got != tt.want {
			t.Errorf("parseDrive(%q) = %+v, want %+v", tt.value, got, tt.want)
		}
	}
}

func TestParseDriveRelativeImage(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	if err := os.WriteFile("alpine.qcow2", nil, 0644); err != nil {
		t.Fatal(err)
	}

	got, err := parseDrive("disk:alpine.qcow2,size=2G")
	if err != nil {
		t.Fatal(err)
	}

	if want := filepath.Join(dir, "alpine.qcow2"); got.Image != want {
		t.Fatalf("Image = %q, want absolute %q", got.Image, want)
	}
}
