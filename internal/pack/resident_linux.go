//go:build linux

package pack

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

// Resident returns how many bytes of the mapped pack are in memory right
// now, from mincore(2). The page cache holding them is not always charged
// to this process's cgroup: pages the container runtime read when it
// unpacked the image stay charged to the runtime.
func (p *Pack) Resident() (int64, error) {
	if !p.mapped || len(p.data) == 0 {
		return 0, errors.ErrUnsupported
	}
	page := os.Getpagesize()
	vec := make([]byte, (len(p.data)+page-1)/page)
	_, _, errno := syscall.Syscall(syscall.SYS_MINCORE,
		uintptr(unsafe.Pointer(&p.data[0])), uintptr(len(p.data)), uintptr(unsafe.Pointer(&vec[0])))
	if errno != 0 {
		return 0, errno
	}
	var n int64
	for _, v := range vec {
		if v&1 != 0 {
			n += int64(page)
		}
	}
	if n > int64(len(p.data)) {
		n = int64(len(p.data))
	}
	return n, nil
}
