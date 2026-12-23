//go:build !windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// detached lets the daemon outlive the terminal it was started from.
func detached() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

func terminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// refused says whether nothing listens at the address that was called.
func refused(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }

// become puts the program in this one's place.
func become(exe string, args []string) error {
	return syscall.Exec(exe, append([]string{filepath.Base(exe)}, args...), os.Environ())
}

func ownWindow() bool { return false }
