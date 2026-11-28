//go:build linux

package probe

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// ownNetNS is the inode of ducknetview's own network namespace.
func ownNetNS() (uint64, error) {
	return netNSOf("/proc", "self")
}

// namedNetNS maps namespace inodes to their `ip netns` names. A missing
// directory is the normal case and yields an empty map.
func namedNetNS(dir string) map[uint64]string {
	out := map[uint64]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		fi, err := os.Stat(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			out[st.Ino] = e.Name()
		}
	}
	return out
}

// errNetNSPrivilege is returned when this process may not enter another
// namespace, which needs CAP_SYS_ADMIN.
var errNetNSPrivilege = errors.New("entering another network namespace needs root")

// nsSockStats fetches the sock_diag counters of the namespace pid lives in.
// sock_diag only reports the namespace its socket was created in, so the
// netlink socket is opened after setns on a locked OS thread; the thread then
// returns to its own namespace before the (slower) dump runs. If it cannot
// return, the thread is left locked so the Go runtime retires it with the
// goroutine instead of handing a thread in the wrong namespace to other code.
func nsSockStats(pid int32) (map[string]SockStat, error) {
	if os.Geteuid() != 0 {
		return nil, errNetNSPrivilege
	}

	type result struct {
		fds []int
		err error
	}
	ch := make(chan result, 1)
	go func() {
		runtime.LockOSThread()
		fds, restored, err := openDiagSocketsIn(pid, 2)
		if restored {
			runtime.UnlockOSThread()
		}
		ch <- result{fds, err}
	}()
	r := <-ch
	if r.err != nil {
		return nil, r.err
	}
	defer func() {
		for _, fd := range r.fds {
			syscall.Close(fd)
		}
	}()

	// One socket per family: a dump that ends early leaves the rest of its
	// reply queued, and a second request on the same socket would then be
	// refused (EBUSY) or read the first dump's tail.
	out := make(map[string]SockStat, 32)
	var firstErr error
	for i, family := range []uint8{syscall.AF_INET, syscall.AF_INET6} {
		if err := dumpTCPDiagOn(r.fds[i], family, out); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// openDiagSocketsIn opens n sock_diag sockets inside pid's network namespace.
// It must run on a locked OS thread. restored reports whether the thread is
// back in its original namespace (true when it never left).
func openDiagSocketsIn(pid int32, n int) (fds []int, restored bool, err error) {
	self, err := os.Open("/proc/thread-self/ns/net")
	if err != nil {
		return nil, true, err
	}
	defer self.Close()
	target, err := os.Open("/proc/" + strconv.Itoa(int(pid)) + "/ns/net")
	if err != nil {
		return nil, true, err
	}
	defer target.Close()

	if err := unix.Setns(int(target.Fd()), unix.CLONE_NEWNET); err != nil {
		if errors.Is(err, syscall.EPERM) {
			err = errNetNSPrivilege
		}
		return nil, true, err
	}
	for i := 0; i < n && err == nil; i++ {
		var fd int
		if fd, err = openDiagSocket(); err == nil {
			fds = append(fds, fd)
		}
	}
	closeAll := func() {
		for _, fd := range fds {
			syscall.Close(fd)
		}
	}
	if rerr := unix.Setns(int(self.Fd()), unix.CLONE_NEWNET); rerr != nil {
		closeAll()
		return nil, false, rerr
	}
	if err != nil {
		closeAll()
		return nil, true, err
	}
	return fds, true, nil
}
