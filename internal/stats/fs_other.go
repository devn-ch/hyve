//go:build !linux

package stats

import (
	"fmt"
	"os"
)

// StatFS is only implemented on Linux.
func StatFS(path string) (Filesystem, error) {
	return Filesystem{Path: path}, fmt.Errorf("statfs not supported on this platform")
}

func allocatedBytes(info os.FileInfo) uint64 {
	return uint64(info.Size())
}
