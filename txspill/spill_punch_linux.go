//go:build linux

package txspill

import (
	"os"

	"golang.org/x/sys/unix"
)

// PunchSpill deallocates [off, off+length) of file, keeping its size. The
// range reads back as zeros.
func PunchSpill(file *os.File, off, length uint64) error {
	return unix.Fallocate(int(file.Fd()), unix.FALLOC_FL_PUNCH_HOLE|unix.FALLOC_FL_KEEP_SIZE,
		int64(off), int64(length))
}
