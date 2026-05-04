//go:build !freebsd

package lldp

import (
	"fmt"
	"os"
)

// On non-FreeBSD hosts we don't have a BPF implementation. The listener
// will refuse to start; pfSense (FreeBSD) is the deployment target.

const (
	_BIOCSBLEN     = 0
	_BIOCSETIF     = 0
	_BIOCIMMEDIATE = 0
)

func bpfIoctlSetUint(*os.File, uint32, uint32) error {
	return fmt.Errorf("LLDP via BPF is only implemented on FreeBSD")
}

func bpfIoctlSetIfReq(*os.File, uint32, string) error {
	return fmt.Errorf("LLDP via BPF is only implemented on FreeBSD")
}
