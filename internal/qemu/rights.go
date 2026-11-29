package qemu

import (
	"os"

	"golang.org/x/sys/unix"
)

func unixRights(file *os.File) []byte {
	return unix.UnixRights(int(file.Fd()))
}
