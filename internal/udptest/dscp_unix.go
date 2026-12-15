//go:build unix

package udptest

import (
	"net"
	"syscall"
)

// SetDSCP marks every packet sent on the socket with the given DSCP value
// (e.g. 46 = EF, which Dante uses for audio).
func SetDSCP(c *net.UDPConn, dscp int) error {
	if dscp <= 0 {
		return nil
	}
	rc, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var serr error
	err = rc.Control(func(fd uintptr) {
		serr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_TOS, dscp<<2)
		if serr != nil { // IPv6 socket
			serr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IPV6, syscall.IPV6_TCLASS, dscp<<2)
		}
	})
	if err != nil {
		return err
	}
	return serr
}
