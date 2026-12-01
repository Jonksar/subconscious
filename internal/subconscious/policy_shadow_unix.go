//go:build !windows

package subconscious

import (
	"fmt"
	"os"
	"syscall"
)

func openShadowFile(path string, flags int) (*os.File, error) {
	file, err := os.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil && (!info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Nlink != 1) {
		err = fmt.Errorf("shadow log must be a private regular file")
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}
