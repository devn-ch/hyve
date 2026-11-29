package network

import (
	"fmt"
	"os"
)

type TAP struct {
	name string
	file *os.File
	// owned is true for TAPs HYVE created; only those are deleted on Close.
	owned bool
}

// CreateTAP creates a TAP interface managed by HYVE and keeps a descriptor
// attached to it (see File).
func CreateTAP(name string) (*TAP, error) {
	if name == "" {
		return nil, fmt.Errorf("TAP name is empty")
	}

	file, actualName, err := createTAP(name)
	if err != nil {
		return nil, err
	}

	return &TAP{
		name:  actualName,
		file:  file,
		owned: true,
	}, nil
}

// OpenTAP attaches to an existing TAP interface that HYVE does not manage.
// Close releases the descriptor but leaves the interface in place.
func OpenTAP(name string) (*TAP, error) {
	if name == "" {
		return nil, fmt.Errorf("TAP name is empty")
	}

	file, err := openTAP(name)
	if err != nil {
		return nil, err
	}

	return &TAP{
		name: name,
		file: file,
	}, nil
}

// File returns the descriptor attached to the TAP, or nil once it was
// released. It is passed to QEMU, which then needs no privileges to open
// the TAP itself.
func (t *TAP) File() *os.File {
	if t == nil {
		return nil
	}

	return t.file
}

// ReleaseFile closes HYVE's copy of the descriptor, e.g. once QEMU has
// inherited it. The interface itself is kept.
func (t *TAP) ReleaseFile() error {
	if t == nil || t.file == nil {
		return nil
	}

	err := t.file.Close()
	t.file = nil

	if err != nil {
		return fmt.Errorf("close TAP %q: %w", t.name, err)
	}

	return nil
}

func (t *TAP) Close() error {
	if t == nil {
		return nil
	}

	if err := t.ReleaseFile(); err != nil {
		return err
	}

	if t.name == "" || !t.owned {
		t.name = ""
		return nil
	}

	if err := deleteTAP(t.name); err != nil {
		return fmt.Errorf("delete TAP %q: %w", t.name, err)
	}

	t.name = ""
	return nil
}
