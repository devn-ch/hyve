package main

import (
	"reflect"
	"testing"

	"github.com/devn-ch/hyve/internal/qemu"
)

func TestEjectableCDROMsSkipsSeed(t *testing.T) {
	drives := []qemu.Drive{
		{Type: qemu.DriveTypeDisk},
		{Type: qemu.DriveTypeCDROM, Path: "seed.iso", Seed: true},
		{Type: qemu.DriveTypeCDROM, Path: "/iso/installer.iso"},
	}

	// Device IDs follow the CD-ROM order on the QEMU command line.
	if got, want := ejectableCDROMs(drives), []string{"cdrom1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ejectableCDROMs = %v, want %v", got, want)
	}

	if got := ejectableCDROMs(drives[:2]); len(got) != 0 {
		t.Fatalf("seed only: ejectableCDROMs = %v, want none", got)
	}
}
