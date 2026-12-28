//go:build darwin

package transport

import (
	"syscall"
)

const (
	darwinSoNetServiceType = 0x1116
	darwinNetServiceTypeVO = 4 // NET_SERVICE_TYPE_VO: highest Wi-Fi WMM interactive priority
	dscpEF                 = 0xB8 // DSCP 46 (Expedited Forwarding) << 2
)

// applyLowLatencyQoS marks interactive mouse/control sockets with DSCP EF and macOS
// WMM interactive service class so Wi-Fi drivers & routers prioritize input over bulk traffic.
func applyLowLatencyQoS(sc syscall.Conn) {
	if sc == nil {
		return
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return
	}
	_ = raw.Control(func(fd uintptr) {
		_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_TOS, dscpEF)
		_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, darwinSoNetServiceType, darwinNetServiceTypeVO)
	})
}
