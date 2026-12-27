package platform

import (
	"os"

	"golang.org/x/sys/unix"
)

// Android app sandboxes can deny hard links even within private storage.
// Both names are in one directory. Never overwrite a concurrent writer.
func publishIdentity(from, to string) error {
	return unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
}

func publishFile(root *os.Root, from, to string) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	fd := int(dir.Fd())
	return unix.Renameat2(fd, from, fd, to, unix.RENAME_NOREPLACE)
}
