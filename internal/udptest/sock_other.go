//go:build !linux

package udptest

import (
	"net"
	"time"
)

const KernelTimestamps = false

func EnableRxTimestamps(c *net.UDPConn) error { return nil }

func ReadTS(c *net.UDPConn, b, oob []byte) (int, *net.UDPAddr, int64, error) {
	n, addr, err := c.ReadFromUDP(b)
	return n, addr, time.Now().UnixNano(), err
}
