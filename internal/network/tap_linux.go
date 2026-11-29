//go:build linux

package network

import (
	"fmt"
	"os"
	"unsafe"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

const (
	tunDevice = "/dev/net/tun"

	iffTap     = 0x0002
	iffNoPI    = 0x1000
	iffVnetHdr = 0x4000
)

type ifreq struct {
	Name  [unix.IFNAMSIZ]byte
	Flags uint16
	_     [unix.IFNAMSIZ - 2 - 2]byte
}

func deleteTAP(name string) error {
	link, err := netlink.LinkByName(name)
	if err != nil {
		if _, ok := err.(netlink.LinkNotFoundError); ok {
			return nil
		}
		return err
	}

	return netlink.LinkDel(link)
}

// createTAP creates a persistent TAP interface, brings it up and returns
// an open descriptor attached to it. The descriptor is handed to QEMU, so
// QEMU needs no privileges to open the TAP device itself.
func createTAP(name string) (*os.File, string, error) {
	file, actualName, err := attachTAP(name)
	if err != nil {
		return nil, "", err
	}

	// start TAP interface
	link, err := netlink.LinkByName(actualName)
	if err != nil {
		_ = file.Close()
		return nil, "", fmt.Errorf("find TAP %q: %w", actualName, err)
	}
	if err := netlink.LinkSetUp(link); err != nil {
		_ = file.Close()
		return nil, "", fmt.Errorf("bring TAP %q up: %w", actualName, err)
	}

	// Persistent, so the interface outlives a closed descriptor and is
	// removed explicitly by deleteTAP.
	if err := unix.IoctlSetInt(
		int(file.Fd()),
		unix.TUNSETPERSIST,
		1,
	); err != nil {
		_ = file.Close()
		return nil, "", fmt.Errorf("make TAP %q persistent: %w", actualName, err)
	}

	return file, actualName, nil
}

// openTAP attaches to an existing TAP interface and returns an open
// descriptor for it.
func openTAP(name string) (*os.File, error) {
	file, _, err := attachTAP(name)
	return file, err
}

// attachTAP opens /dev/net/tun and attaches it to the named TAP interface,
// creating the interface if it does not exist. This requires CAP_NET_ADMIN
// (or ownership of an existing TAP).
//
// IFF_VNET_HDR matches what QEMU requests when it opens a TAP by name;
// QEMU detects it on a passed descriptor and enables offloads.
func attachTAP(name string) (*os.File, string, error) {
	file, err := os.OpenFile(tunDevice, os.O_RDWR, 0)
	if err != nil {
		return nil, "", fmt.Errorf("open %s: %w", tunDevice, err)
	}

	var req ifreq

	copy(req.Name[:], name)
	req.Flags = iffTap | iffNoPI | iffVnetHdr

	_, _, errno := unix.Syscall(
		unix.SYS_IOCTL,
		file.Fd(),
		uintptr(unix.TUNSETIFF),
		uintptr(unsafe.Pointer(&req)),
	)
	if errno != 0 {
		_ = file.Close()
		return nil, "", fmt.Errorf("TUNSETIFF %q: %w", name, errno)
	}

	return file, unix.ByteSliceToString(req.Name[:]), nil
}
