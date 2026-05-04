//go:build freebsd

package lldp

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// FreeBSD ioctl numbers from <sys/ioccom.h> + <net/bpf.h>:
//   IOC_IN    = 0x80000000
//   IOC_OUT   = 0x40000000
//   IOC_INOUT = IOC_IN | IOC_OUT
//   _IOC(dir,g,n,len) = dir | ((len & 0x1fff) << 16) | (g << 8) | n
const (
	_IOC_IN    = 0x80000000
	_IOC_OUT   = 0x40000000
	_IOC_INOUT = _IOC_IN | _IOC_OUT

	// BIOCSBLEN    = _IOWR('B', 102, u_int)
	// BIOCSETIF    = _IOW ('B', 108, struct ifreq)   — IFNAMSIZ=16, total 32 bytes
	// BIOCIMMEDIATE= _IOW ('B', 112, u_int)
	_BIOCSBLEN     = _IOC_INOUT | (4 << 16) | ('B' << 8) | 102
	_BIOCSETIF     = _IOC_IN | (32 << 16) | ('B' << 8) | 108
	_BIOCIMMEDIATE = _IOC_IN | (4 << 16) | ('B' << 8) | 112
)

// bpfIoctlSetUint runs an ioctl whose argument is a single uint32.
func bpfIoctlSetUint(f *os.File, req uint32, val uint32) error {
	v := val
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL,
		f.Fd(), uintptr(req), uintptr(unsafe.Pointer(&v)))
	if errno != 0 {
		return fmt.Errorf("ioctl 0x%x: %w", req, errno)
	}
	return nil
}

// bpfIoctlSetIfReq runs BIOCSETIF with the given interface name.
// FreeBSD ifreq is a 32-byte struct: 16-byte name + 16-byte union.
func bpfIoctlSetIfReq(f *os.File, req uint32, ifname string) error {
	var ifreq [32]byte
	if len(ifname) >= 16 {
		return fmt.Errorf("interface name too long: %q", ifname)
	}
	copy(ifreq[:16], ifname)
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL,
		f.Fd(), uintptr(req), uintptr(unsafe.Pointer(&ifreq[0])))
	if errno != 0 {
		return fmt.Errorf("ioctl 0x%x: %w", req, errno)
	}
	return nil
}
