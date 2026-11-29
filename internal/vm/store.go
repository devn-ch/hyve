package vm

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

const DefaultStateDir = "/var/lib/hyve/vms"

type DriveType string

const (
	DriveTypeDisk  DriveType = "disk"
	DriveTypeCDROM DriveType = "cdrom"
)

type Drive struct {
	Type     DriveType `json:"type"`
	Path     string    `json:"path"`
	Size     string    `json:"size,omitempty"`
	ReadOnly bool      `json:"readonly,omitempty"`
	// Image is the disk image a disk was created from (e.g. a cloud image).
	Image string `json:"image,omitempty"`
	// Seed marks the cloud-init NoCloud seed ISO created by hyve.
	Seed bool `json:"seed,omitempty"`
}

type Definition struct {
	Name    string        `json:"name"`
	CPUs    int           `json:"cpus"`
	Memory  string        `json:"memory"`
	Drives  []Drive       `json:"drives"`
	Network NetworkConfig `json:"network,omitempty"`
	// UserData is cloud-init user-data. It is written to the seed ISO
	// on create and not stored in vm.json.
	UserData string `json:"-"`
}

type Store struct {
	BaseDir string
}

func NewStore(baseDir string) *Store {
	return &Store{
		BaseDir: baseDir,
	}
}

func (s *Store) Create(def Definition) error {
	if def.Name == "" {
		return fmt.Errorf("VM name is required")
	}

	if def.CPUs < 1 {
		def.CPUs = 1
	}

	if def.Memory == "" {
		def.Memory = "512M"
	}

	if err := validateDrives(def.Drives); err != nil {
		return err
	}

	vmDir := filepath.Join(s.BaseDir, def.Name)

	if _, err := os.Stat(vmDir); err == nil {
		return fmt.Errorf("VM %q already exists", def.Name)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("check VM %q: %w", def.Name, err)
	}

	if err := os.MkdirAll(vmDir, 0755); err != nil {
		return fmt.Errorf("create VM directory: %w", err)
	}

	if err := prepareDrives(vmDir, def.Drives); err != nil {
		_ = os.RemoveAll(vmDir)
		return err
	}

	if def.UserData != "" {
		seed, err := createSeed(vmDir, def.Name, def.UserData)
		if err != nil {
			_ = os.RemoveAll(vmDir)
			return err
		}

		def.Drives = append(def.Drives, seed)
	}

	data, err := json.MarshalIndent(def, "", "  ")
	if err != nil {
		_ = os.RemoveAll(vmDir)
		return fmt.Errorf("encode VM definition: %w", err)
	}

	path := filepath.Join(vmDir, "vm.json")

	if err := os.WriteFile(path, data, 0644); err != nil {
		_ = os.RemoveAll(vmDir)
		return fmt.Errorf("write VM definition: %w", err)
	}

	return nil
}

// HasCDROM reports whether the definition contains a CD-ROM drive to boot
// from, e.g. an installer ISO. The cloud-init seed ISO is not bootable and
// does not count.
func (d Definition) HasCDROM() bool {
	for _, drive := range d.Drives {
		if drive.Type == DriveTypeCDROM && !drive.Seed {
			return true
		}
	}

	return false
}

// RemoveCDROMs removes all CD-ROM drives except the cloud-init seed ISO from
// the VM definition, so the VM boots from its disk on the next start. It
// returns the removed drives.
func (s *Store) RemoveCDROMs(name string) ([]Drive, error) {
	def, err := s.Load(name)
	if err != nil {
		return nil, err
	}

	kept := make([]Drive, 0, len(def.Drives))
	removed := make([]Drive, 0)

	for _, drive := range def.Drives {
		if drive.Type == DriveTypeCDROM && !drive.Seed {
			removed = append(removed, drive)
			continue
		}

		kept = append(kept, drive)
	}

	if len(removed) == 0 {
		return nil, fmt.Errorf("VM %q has no cdrom drive", name)
	}

	def.Drives = kept

	if err := s.save(def); err != nil {
		return nil, err
	}

	return removed, nil
}

// save atomically replaces the stored definition of an existing VM.
func (s *Store) save(def Definition) error {
	data, err := json.MarshalIndent(def, "", "  ")
	if err != nil {
		return fmt.Errorf("encode VM definition: %w", err)
	}

	path := filepath.Join(s.BaseDir, def.Name, "vm.json")
	tmp := path + ".tmp"

	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return fmt.Errorf("write VM definition: %w", err)
	}

	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("write VM definition: %w", err)
	}

	return nil
}

func validateDrives(drives []Drive) error {
	if len(drives) == 0 {
		return fmt.Errorf("at least one --drive is required")
	}

	hasDisk := false

	for _, drive := range drives {
		switch drive.Type {
		case DriveTypeDisk:
			if drive.Size == "" && drive.Image == "" {
				return fmt.Errorf("disk drive requires a size or an image")
			}

			hasDisk = true

		case DriveTypeCDROM:
			if drive.Path == "" {
				return fmt.Errorf("cdrom drive requires a path")
			}

		default:
			return fmt.Errorf("unsupported drive type %q", drive.Type)
		}
	}

	if !hasDisk {
		return fmt.Errorf("at least one disk drive is required")
	}

	return nil
}

func prepareDrives(vmDir string, drives []Drive) error {
	diskIndex := 0

	for i := range drives {
		drive := &drives[i]

		switch drive.Type {
		case DriveTypeDisk:
			filename := fmt.Sprintf("disk-%d.qcow2", diskIndex)
			diskIndex++

			drive.Path = filename

			diskPath := filepath.Join(vmDir, filename)

			if drive.Image != "" {
				if err := createDiskFromImage(diskPath, drive.Image, drive.Size); err != nil {
					return err
				}

				continue
			}

			if err := createDisk(diskPath, drive.Size); err != nil {
				return err
			}

		case DriveTypeCDROM:
			if _, err := os.Stat(drive.Path); err != nil {
				return fmt.Errorf(
					"cdrom %q: %w",
					drive.Path,
					err,
				)
			}

			drive.ReadOnly = true
		}
	}

	return nil
}

func createDisk(path string, size string) error {
	cmd := exec.Command(
		"qemu-img",
		"create",
		"-f", "qcow2",
		path,
		size,
	)

	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf(
			"create disk %q: %w: %s",
			path,
			err,
			string(output),
		)
	}

	return nil
}

// createDiskFromImage copies a disk image (any format qemu-img reads, e.g. a
// qcow2 cloud image) into a standalone qcow2 disk of the VM and optionally
// grows it to size. The source image is left untouched and may be removed
// afterwards.
func createDiskFromImage(path, image, size string) error {
	if _, err := os.Stat(image); err != nil {
		return fmt.Errorf("disk image %q: %w", image, err)
	}

	output, err := exec.Command(
		"qemu-img",
		"convert",
		"-O", "qcow2",
		image,
		path,
	).CombinedOutput()
	if err != nil {
		return fmt.Errorf(
			"copy disk image %q: %w: %s",
			image,
			err,
			string(output),
		)
	}

	if size == "" {
		return nil
	}

	output, err = exec.Command(
		"qemu-img",
		"resize",
		path,
		size,
	).CombinedOutput()
	if err != nil {
		return fmt.Errorf(
			"resize disk %q to %s: %w: %s",
			path,
			size,
			err,
			string(output),
		)
	}

	return nil
}

func (s *Store) Load(name string) (Definition, error) {
	path := filepath.Join(s.BaseDir, name, "vm.json")

	data, err := os.ReadFile(path)
	if err != nil {
		return Definition{}, fmt.Errorf("read VM %q: %w", name, err)
	}

	var def Definition

	if err := json.Unmarshal(data, &def); err != nil {
		return Definition{}, fmt.Errorf("decode VM %q: %w", name, err)
	}

	return def, nil
}

func (s *Store) List() ([]Definition, error) {
	entries, err := os.ReadDir(s.BaseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []Definition{}, nil
		}

		return nil, fmt.Errorf("read VM directory: %w", err)
	}

	result := make([]Definition, 0)

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		def, err := s.Load(entry.Name())
		if err != nil {
			return nil, err
		}

		result = append(result, def)
	}

	return result, nil
}

func (s *Store) Delete(name string) error {
	vmDir := filepath.Join(s.BaseDir, name)

	if _, err := os.Stat(vmDir); os.IsNotExist(err) {
		return fmt.Errorf("VM %q does not exist", name)
	}

	if err := os.RemoveAll(vmDir); err != nil {
		return fmt.Errorf("delete VM %q: %w", name, err)
	}

	return nil
}
