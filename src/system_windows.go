package main

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// detached lets the daemon outlive the terminal it was started from.
func detached() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
}

// terminal says whether f is a console window, and switches its colours on.
func terminal(f *os.File) bool {
	h := windows.Handle(f.Fd())
	var mode uint32
	return windows.GetConsoleMode(h, &mode) == nil &&
		windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil
}

// refused says whether nothing listens at the address that was called. The code decides, not the text of the error:
// Windows writes that in the language of the system.
func refused(err error) bool { return errors.Is(err, windows.WSAECONNREFUSED) }

// become runs the program in this window and ends with it, as Windows can't replace a running program.
func become(exe string, args []string) error {
	signal.Notify(make(chan os.Signal, 1), os.Interrupt) // Ctrl+C is for the program, not for us
	c := exec.Command(exe, args...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := c.Run()
	if e := (&exec.ExitError{}); errors.As(err, &e) {
		os.Exit(e.ExitCode())
	}
	return err
}

// ownWindow says whether this program was double-clicked, so that its window closes together with it.
func ownWindow() bool {
	var ids [2]uint32
	n, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&ids[0])), 2)
	return n == 1
}
