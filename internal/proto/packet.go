// Package proto defines the UDP test packet wire format shared by the server
// and the agent.
//
// Every packet starts with a fixed 32-byte header (big endian):
//
//	0  u32 magic  "SCNT"
//	4  u8  version
//	5  u8  type
//	6  u16 stream id
//	8  u32 session id
//	12 u32 reserved
//	16 u64 sequence number
//	24 i64 sender timestamp, Unix nanoseconds (CLOCK_REALTIME) taken
//	       immediately before the sendto() call
//
// The rest of the datagram is padding up to the configured packet size.
package proto

import (
	"encoding/binary"
	"errors"
)

const (
	Magic      uint32 = 0x53434e54 // "SCNT"
	Version    uint8  = 1
	HeaderSize        = 32

	// IPv4 (20) + UDP (8) header bytes. Target bitrates are expressed at the
	// IP layer, i.e. what a switch port counter sees minus Ethernet framing.
	IPUDPOverhead = 28
)

// Packet types.
const (
	TypeHello      uint8 = 1 // agent -> server: "this is my address for session X"
	TypeHelloAck   uint8 = 2 // server -> agent
	TypeLoad       uint8 = 3 // paced load / timing traffic, either direction
	TypeProbe      uint8 = 4 // agent -> server, echoed back for RTT
	TypeProbeReply uint8 = 5 // server -> agent
)

// Stream ids.
const (
	StreamUp        uint16 = 1 // agent -> server load
	StreamDown      uint16 = 2 // server -> agent load
	StreamDanteUp   uint16 = 3 // agent -> server 1 ms timing stream
	StreamDanteDown uint16 = 4 // server -> agent 1 ms timing stream
	StreamProbe     uint16 = 5
)

type Header struct {
	Type    uint8
	Stream  uint16
	Session uint32
	Seq     uint64
	SendNs  int64
}

var ErrShort = errors.New("packet too short")
var ErrMagic = errors.New("bad magic")

func (h *Header) Marshal(b []byte) {
	binary.BigEndian.PutUint32(b[0:], Magic)
	b[4] = Version
	b[5] = h.Type
	binary.BigEndian.PutUint16(b[6:], h.Stream)
	binary.BigEndian.PutUint32(b[8:], h.Session)
	binary.BigEndian.PutUint32(b[12:], 0)
	binary.BigEndian.PutUint64(b[16:], h.Seq)
	binary.BigEndian.PutUint64(b[24:], uint64(h.SendNs))
}

// PutSendNs rewrites only the timestamp field (used to stamp at the last moment).
func PutSendNs(b []byte, ns int64) { binary.BigEndian.PutUint64(b[24:], uint64(ns)) }

// PutSeq rewrites only the sequence field.
func PutSeq(b []byte, seq uint64) { binary.BigEndian.PutUint64(b[16:], seq) }

// SetType rewrites only the type field.
func SetType(b []byte, t uint8) { b[5] = t }

func Parse(b []byte) (Header, error) {
	var h Header
	if len(b) < HeaderSize {
		return h, ErrShort
	}
	if binary.BigEndian.Uint32(b[0:]) != Magic {
		return h, ErrMagic
	}
	h.Type = b[5]
	h.Stream = binary.BigEndian.Uint16(b[6:])
	h.Session = binary.BigEndian.Uint32(b[8:])
	h.Seq = binary.BigEndian.Uint64(b[16:])
	h.SendNs = int64(binary.BigEndian.Uint64(b[24:]))
	return h, nil
}

// PayloadForIPSize converts an IP-layer packet size into the UDP payload length.
func PayloadForIPSize(ipSize int) int {
	p := ipSize - IPUDPOverhead
	if p < HeaderSize {
		p = HeaderSize
	}
	return p
}
