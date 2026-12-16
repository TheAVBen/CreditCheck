//go:build linux

package udptest

import (
	"net"
	"syscall"
	"time"
	"unsafe"
)

// soTimestampNS is SO_TIMESTAMPNS / SCM_TIMESTAMPNS on the generic Linux ABI
// (amd64, arm64, arm, 386, riscv64).
const soTimestampNS = 0x23

// KernelTimestamps reports whether receive timestamps come from the kernel.
const KernelTimestamps = true

// EnableRxTimestamps asks the kernel to stamp each datagram on arrival, so
// the timing excludes Go scheduler and netpoller wake-up latency.
func EnableRxTimestamps(c *net.UDPConn) error {
	rc, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var serr error
	err = rc.Control(func(fd uintptr) {
		serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, soTimestampNS, 1)
	})
	if err != nil {
		return err
	}
	return serr
}

// ReadTS reads one datagram and returns its arrival time in Unix ns.
func ReadTS(c *net.UDPConn, b, oob []byte) (int, *net.UDPAddr, int64, error) {
	n, oobn, _, addr, err := c.ReadMsgUDP(b, oob)
	if err != nil {
		return n, addr, 0, err
	}
	if oobn > 0 {
		if msgs, perr := syscall.ParseSocketControlMessage(oob[:oobn]); perr == nil {
			for _, m := range msgs {
				if m.Header.Level == syscall.SOL_SOCKET && m.Header.Type == soTimestampNS && len(m.Data) >= int(unsafe.Sizeof(syscall.Timespec{})) {
					ts := (*syscall.Timespec)(unsafe.Pointer(&m.Data[0]))
					return n, addr, ts.Nano(), nil
				}
			}
		}
	}
	return n, addr, time.Now().UnixNano(), nil
}
