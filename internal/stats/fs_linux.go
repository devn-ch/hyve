//go:build linux

package stats

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// StatFS returns the usage of the filesystem containing path.
func StatFS(path string) (Filesystem, error) {
	var st unix.Statfs_t

	if err := unix.Statfs(path, &st); err != nil {
		return Filesystem{Path: path}, err
	}

	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	free := st.Bfree * bsize
	avail := st.Bavail * bsize

	return Filesystem{
		Path:  path,
		Total: total,
		Used:  total - free,
		Free:  avail,
	}, nil
}

func allocatedBytes(info os.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Blocks) * 512
	}

	return uint64(info.Size())
}
