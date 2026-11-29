package vm

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	// SeedFile is the cloud-init NoCloud seed ISO inside the VM directory.
	SeedFile = "seed.iso"

	// cloudInitDir keeps the files the seed ISO was built from.
	cloudInitDir = "cloud-init"

	// seedVolumeID is the volume label cloud-init's NoCloud source looks for.
	seedVolumeID = "cidata"
)

// seedTools are tried in order to build the seed ISO. All of them accept
// the mkisofs command line.
var seedTools = [][]string{
	{"xorriso", "-as", "mkisofs"},
	{"genisoimage"},
	{"mkisofs"},
}

// validateUserData performs basic checks so that obvious mistakes are
// reported on create instead of being silently ignored by cloud-init.
func validateUserData(userData string) error {
	trimmed := strings.TrimSpace(userData)

	if trimmed == "" {
		return fmt.Errorf("cloud-init user-data is empty")
	}

	// cloud-init only acts on known formats, e.g. "#cloud-config" or a
	// shell script ("#!"). Everything else is ignored by the guest.
	if !strings.HasPrefix(trimmed, "#") {
		return fmt.Errorf(
			"cloud-init user-data must start with \"#cloud-config\" or \"#!\"",
		)
	}

	return nil
}

// metaData returns the NoCloud meta-data for a VM.
func metaData(name string) string {
	return fmt.Sprintf("instance-id: hyve-%s\nlocal-hostname: %s\n", name, name)
}

// createSeed writes user-data and meta-data into the VM directory and builds
// the NoCloud seed ISO from them. It returns the CD-ROM drive to attach.
func createSeed(vmDir, name, userData string) (Drive, error) {
	if err := validateUserData(userData); err != nil {
		return Drive{}, err
	}

	dir := filepath.Join(vmDir, cloudInitDir)

	if err := os.MkdirAll(dir, 0755); err != nil {
		return Drive{}, fmt.Errorf("create cloud-init directory: %w", err)
	}

	files := map[string]string{
		"user-data": userData,
		"meta-data": metaData(name),
	}

	for file, content := range files {
		// user-data may contain passwords or keys.
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0600); err != nil {
			return Drive{}, fmt.Errorf("write cloud-init %s: %w", file, err)
		}
	}

	output := filepath.Join(vmDir, SeedFile)

	if err := buildSeedISO(
		output,
		filepath.Join(dir, "user-data"),
		filepath.Join(dir, "meta-data"),
	); err != nil {
		return Drive{}, err
	}

	if err := os.Chmod(output, 0600); err != nil {
		return Drive{}, fmt.Errorf("chmod seed ISO: %w", err)
	}

	return Drive{
		Type:     DriveTypeCDROM,
		Path:     SeedFile,
		ReadOnly: true,
		Seed:     true,
	}, nil
}

func buildSeedISO(output string, files ...string) error {
	for _, tool := range seedTools {
		if _, err := exec.LookPath(tool[0]); err != nil {
			continue
		}

		args := append([]string{}, tool[1:]...)
		args = append(args,
			"-output", output,
			"-volid", seedVolumeID,
			"-joliet",
			"-rock",
		)
		args = append(args, files...)

		out, err := exec.Command(tool[0], args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf(
				"create cloud-init seed ISO with %s: %w: %s",
				tool[0],
				err,
				strings.TrimSpace(string(out)),
			)
		}

		return nil
	}

	return errors.New(
		"create cloud-init seed ISO: none of xorriso, genisoimage or mkisofs " +
			"is installed (e.g. \"sudo dnf install xorriso\" or \"sudo apt install xorriso\")",
	)
}
