//go:build !windows

package traffic

import "golang.org/x/sys/unix"

func availableDiskSpace(path string) (uint64, error) {
	var st unix.Statfs_t
	if e := unix.Statfs(path, &st); e != nil {
		return 0, e
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}
