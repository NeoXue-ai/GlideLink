//go:build windows

package transport

import (
	"syscall"
)

const dscpEF = 0xB8 // DSCP 46 (Expedited Forwarding) << 2

// applyLowLatencyQoS marks interactive mouse/control sockets with DSCP EF where permitted.
func applyLowLatencyQoS(sc syscall.Conn) {
	if sc == nil {
		return
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return
	}
	_ = raw.Control(func(fd uintptr) {
		_ = syscall.SetsockoptInt(syscall.Handle(fd), syscall.IPPROTO_IP, syscall.IP_TOS, dscpEF)
	})
}
