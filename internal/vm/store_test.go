package vm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeDefinition(t *testing.T, store *Store, def Definition) {
	t.Helper()

	dir := filepath.Join(store.BaseDir, def.Name)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}

	data, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "vm.json"), data, 0644); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveCDROMs(t *testing.T) {
	store := NewStore(t.TempDir())

	writeDefinition(t, store, Definition{
		Name:   "test",
		CPUs:   2,
		Memory: "2048M",
		Drives: []Drive{
			{Type: DriveTypeDisk, Path: "disk-0.qcow2", Size: "10G"},
			{Type: DriveTypeCDROM, Path: "/iso/installer.iso", ReadOnly: true},
		},
	})

	removed, err := store.RemoveCDROMs("test")
	if err != nil {
		t.Fatal(err)
	}

	if len(removed) != 1 || removed[0].Path != "/iso/installer.iso" {
		t.Fatalf("removed = %+v", removed)
	}

	def, err := store.Load("test")
	if err != nil {
		t.Fatal(err)
	}

	if def.HasCDROM() {
		t.Fatalf("definition still has a cdrom: %+v", def.Drives)
	}

	if len(def.Drives) != 1 || def.Drives[0].Path != "disk-0.qcow2" {
		t.Fatalf("disk drive not kept: %+v", def.Drives)
	}

	if def.CPUs != 2 || def.Memory != "2048M" {
		t.Fatalf("other settings changed: %+v", def)
	}

	if _, err := store.RemoveCDROMs("test"); err == nil {
		t.Fatal("expected error when no cdrom is left")
	}
}

func TestRemoveCDROMsUnknownVM(t *testing.T) {
	store := NewStore(t.TempDir())

	if _, err := store.RemoveCDROMs("missing"); err == nil {
		t.Fatal("expected error for unknown VM")
	}
}
