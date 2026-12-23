//go:build !windows

package subconscious

import (
	"os"
	"os/exec"
	"syscall"
)

// openStateLock opens the handle that lockState locks: the state directory itself.
func openStateLock(dir string) (*os.File, error) { return os.Open(dir) }

func lockExclusive(file *os.File) error {
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			return err
		}
	}
}

// processGone reports whether no process with this PID exists.
func processGone(pid int) bool { return syscall.Kill(pid, 0) == syscall.ESRCH }

// detach starts the child in its own session so it outlives the hook.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func hideWindow(*exec.Cmd) {}

// lowerPriority is best effort. On Linux it covers the calling thread and the
// threads it starts, not the whole process.
func lowerPriority() { _ = syscall.Setpriority(syscall.PRIO_PROCESS, 0, 10) }

// signalExit returns the negated signal number when the process was killed by a signal.
func signalExit(exit *exec.ExitError) (int, bool) {
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return -int(status.Signal()), true
	}
	return 0, false
}

// readOnlyFlags keeps a FIFO or device from blocking the open.
const readOnlyFlags = os.O_RDONLY | syscall.O_NONBLOCK

// replaceExecutable moves the new binary over the old one in a single rename.
func replaceExecutable(newPath, exe string) error { return os.Rename(newPath, exe) }

func tryLockExclusive(file *os.File) (bool, error) { return tryLock(file, syscall.LOCK_EX) }

// tryLockShared fails while another process holds file exclusively, and never
// because of another shared lock.
func tryLockShared(file *os.File) (bool, error) { return tryLock(file, syscall.LOCK_SH) }

func tryLock(file *os.File, how int) (bool, error) {
	for {
		err := syscall.Flock(int(file.Fd()), how|syscall.LOCK_NB)
		switch err {
		case nil:
			return true, nil
		case syscall.EWOULDBLOCK:
			return false, nil
		case syscall.EINTR:
			continue
		default:
			return false, err
		}
	}
}

func cleanupOldExecutable() {}
