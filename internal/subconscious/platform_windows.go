//go:build windows

package subconscious

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx       = kernel32.NewProc("LockFileEx")
	procSetPriorityClass = kernel32.NewProc("SetPriorityClass")
)

const (
	lockfileExclusiveLock   = 0x2
	lockfileFailImmediately = 0x1
	errorLockViolation      = syscall.Errno(33)
	stillActive             = 259
	processQueryLimited     = 0x1000

	createNoWindow = 0x08000000

	belowNormalPriority = 0x4000
)

// openStateLock opens the handle that lockState locks. Windows cannot lock a
// directory handle, so it locks a file inside the state directory instead.
func openStateLock(dir string) (*os.File, error) {
	return os.OpenFile(filepath.Join(dir, ".state.lock"), os.O_CREATE|os.O_RDWR, 0600)
}

// lockExclusive blocks until it holds an exclusive lock on the whole file.
// Closing the file releases it.
func lockExclusive(file *os.File) error {
	return lockFile(file, lockfileExclusiveLock)
}

func tryLockExclusive(file *os.File) (bool, error) {
	return tryLock(file, lockfileExclusiveLock|lockfileFailImmediately)
}

// tryLockShared fails while another process holds file exclusively, and never
// because of another shared lock.
func tryLockShared(file *os.File) (bool, error) { return tryLock(file, lockfileFailImmediately) }

func tryLock(file *os.File, flags uintptr) (bool, error) {
	err := lockFile(file, flags)
	if err == errorLockViolation {
		return false, nil
	}
	return err == nil, err
}

func lockFile(file *os.File, flags uintptr) error {
	var overlapped syscall.Overlapped
	r, _, err := procLockFileEx.Call(file.Fd(), flags, 0,
		0xffffffff, 0xffffffff, uintptr(unsafe.Pointer(&overlapped)))
	if r == 0 {
		return err
	}
	return nil
}

// processGone reports whether no running process has this PID.
func processGone(pid int) bool {
	handle, err := syscall.OpenProcess(processQueryLimited, false, uint32(pid))
	if err != nil {
		// Access denied means the process exists but belongs to someone else.
		return err != syscall.ERROR_ACCESS_DENIED
	}
	defer syscall.CloseHandle(handle)
	var code uint32
	if syscall.GetExitCodeProcess(handle, &code) != nil {
		return false
	}
	return code != stillActive
}

// detach starts the child outside the hook's process group with a hidden
// console, so it outlives the hook and the tools it runs open no windows.
func detach(cmd *exec.Cmd) {
	hideWindow(cmd)
	cmd.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP
}

func hideWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createNoWindow
	cmd.SysProcAttr.HideWindow = true
}

// lowerPriority is best effort.
func lowerPriority() {
	if self, err := syscall.GetCurrentProcess(); err == nil {
		_, _, _ = procSetPriorityClass.Call(uintptr(self), belowNormalPriority)
	}
}

// signalExit never applies on Windows: processes end with an exit code.
func signalExit(*exec.ExitError) (int, bool) { return 0, false }

const readOnlyFlags = os.O_RDONLY

// replaceExecutable swaps in the new binary. Windows will not overwrite a
// running .exe, but it will rename one, so the old binary moves aside and is
// removed on the next start (cleanupOldExecutable).
func replaceExecutable(newPath, exe string) error {
	old := exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return err
	}
	if err := os.Rename(newPath, exe); err != nil {
		_ = os.Rename(old, exe)
		return err
	}
	return nil
}

// cleanupOldExecutable removes the binary a Windows update renamed aside.
func cleanupOldExecutable() {
	if exe, err := executablePath(); err == nil {
		_ = os.Remove(exe + ".old")
	}
}
