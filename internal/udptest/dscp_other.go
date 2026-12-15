//go:build !unix

package udptest

import "net"

func SetDSCP(c *net.UDPConn, dscp int) error { return nil }
