package vm

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const testUserData = `#cloud-config
packages:
  - qemu-guest-agent
`

func requireCommand(t *testing.T, name string) {
	t.Helper()

	if _, err := exec.LookPath(name); err != nil {
		t.Skipf("%s not installed", name)
	}
}

func virtualSize(t *testing.T, path string) int64 {
	t.Helper()

	out, err := exec.Command("qemu-img", "info", "--output=json", path).Output()
	if err != nil {
		t.Fatalf("qemu-img info %s: %v", path, err)
	}

	var info struct {
		VirtualSize int64  `json:"virtual-size"`
		Format      string `json:"format"`
	}

	if err := json.Unmarshal(out, &info); err != nil {
		t.Fatal(err)
	}

	if info.Format != "qcow2" {
		t.Fatalf("%s: format %q, want qcow2", path, info.Format)
	}

	return info.VirtualSize
}

func TestCreateDiskFromImage(t *testing.T) {
	requireCommand(t, "qemu-img")

	image := filepath.Join(t.TempDir(), "cloud.qcow2")
	if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", image, "200M").CombinedOutput(); err != nil {
		t.Fatalf("create image: %v: %s", err, out)
	}

	store := NewStore(t.TempDir())

	err := store.Create(Definition{
		Name: "alpine",
		Drives: []Drive{
			{Type: DriveTypeDisk, Image: image, Size: "1G"},
			{Type: DriveTypeDisk, Image: image},
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	vmDir := filepath.Join(store.BaseDir, "alpine")

	if got := virtualSize(t, filepath.Join(vmDir, "disk-0.qcow2")); got != 1<<30 {
		t.Errorf("disk-0 size = %d, want 1G", got)
	}

	if got := virtualSize(t, filepath.Join(vmDir, "disk-1.qcow2")); got != 200<<20 {
		t.Errorf("disk-1 size = %d, want image size 200M", got)
	}

	// The VM disk must not depend on the source image.
	if err := os.Remove(image); err != nil {
		t.Fatal(err)
	}

	if out, err := exec.Command("qemu-img", "check", filepath.Join(vmDir, "disk-0.qcow2")).CombinedOutput(); err != nil {
		t.Fatalf("disk depends on removed image: %v: %s", err, out)
	}

	def, err := store.Load("alpine")
	if err != nil {
		t.Fatal(err)
	}

	if def.Drives[0].Path != "disk-0.qcow2" || def.Drives[0].Image != image {
		t.Errorf("unexpected stored drive: %+v", def.Drives[0])
	}

	if def.BootFromCDROM() {
		t.Error("image VM without CD-ROM must not boot from CD-ROM")
	}
}

func TestCreateWithCloudInit(t *testing.T) {
	requireCommand(t, "qemu-img")
	requireCommand(t, "xorriso")

	store := NewStore(t.TempDir())

	err := store.Create(Definition{
		Name:     "alpine",
		Drives:   []Drive{{Type: DriveTypeDisk, Size: "64M"}},
		UserData: testUserData,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	vmDir := filepath.Join(store.BaseDir, "alpine")

	def, err := store.Load("alpine")
	if err != nil {
		t.Fatal(err)
	}

	if len(def.Drives) != 2 {
		t.Fatalf("drives = %+v, want disk + seed", def.Drives)
	}

	seed := def.Drives[1]
	if seed.Type != DriveTypeCDROM || !seed.Seed || seed.Path != SeedFile {
		t.Fatalf("unexpected seed drive: %+v", seed)
	}

	if def.BootFromCDROM() {
		t.Error("seed ISO must not be used as boot CD-ROM")
	}

	// user-data must not leak into vm.json.
	raw, err := os.ReadFile(filepath.Join(vmDir, "vm.json"))
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(raw), "qemu-guest-agent") {
		t.Error("vm.json contains user-data")
	}

	iso := filepath.Join(vmDir, SeedFile)

	out, err := exec.Command("xorriso", "-indev", iso, "-pvd_info").CombinedOutput()
	if err != nil {
		t.Fatalf("read seed ISO: %v: %s", err, out)
	}

	if !strings.Contains(string(out), "Volume Id    : cidata") {
		t.Errorf("seed ISO volume id is not cidata:\n%s", out)
	}

	extract := t.TempDir()

	for _, file := range []string{"user-data", "meta-data"} {
		target := filepath.Join(extract, file)

		if out, err := exec.Command("xorriso", "-osirrox", "on", "-indev", iso, "-extract", "/"+file, target).CombinedOutput(); err != nil {
			t.Fatalf("extract %s: %v: %s", file, err, out)
		}
	}

	userData, _ := os.ReadFile(filepath.Join(extract, "user-data"))
	if string(userData) != testUserData {
		t.Errorf("user-data = %q", userData)
	}

	metaData, _ := os.ReadFile(filepath.Join(extract, "meta-data"))
	if !strings.Contains(string(metaData), "local-hostname: alpine") {
		t.Errorf("meta-data = %q", metaData)
	}
}

func TestCreateRejectsInvalidUserData(t *testing.T) {
	requireCommand(t, "qemu-img")

	store := NewStore(t.TempDir())

	err := store.Create(Definition{
		Name:     "alpine",
		Drives:   []Drive{{Type: DriveTypeDisk, Size: "64M"}},
		UserData: "packages:\n  - qemu-guest-agent\n",
	})
	if err == nil {
		t.Fatal("expected error for user-data without #cloud-config")
	}

	if _, statErr := os.Stat(filepath.Join(store.BaseDir, "alpine")); !os.IsNotExist(statErr) {
		t.Error("VM directory left behind after failed create")
	}
}

func TestBootFromCDROM(t *testing.T) {
	def := Definition{Drives: []Drive{
		{Type: DriveTypeDisk},
		{Type: DriveTypeCDROM, Path: "/iso/alpine.iso"},
	}}

	if !def.BootFromCDROM() {
		t.Error("installer ISO must be bootable")
	}
}
