package tdsproxy

import (
	"bytes"
	"crypto/tls"
	"net"

	"github.com/hugr-lab/hugr-platform/internal/front/tdswire"
)

// peeked is a connection whose first bytes were read already.
type peeked struct {
	net.Conn
	first []byte
}

func (c *peeked) Read(b []byte) (int, error) {
	if len(c.first) > 0 {
		n := copy(b, c.first)
		c.first = c.first[n:]
		return n, nil
	}
	return c.Conn.Read(b)
}

// insidePrelogin carries a TLS handshake in PRELOGIN packets, as TDS 7.x does; after it the bytes go as they are. The
// handshake is over before anybody else reads or writes.
type insidePrelogin struct {
	net.Conn
	over     bool
	received bytes.Reader
}

func (c *insidePrelogin) Read(b []byte) (int, error) {
	if c.over {
		return c.Conn.Read(b)
	}
	if c.received.Len() == 0 {
		piece, err := tdswire.ReadPacket(c.Conn, tdswire.Prelogin)
		if err != nil {
			return 0, err
		}
		c.received.Reset(piece)
	}
	return c.received.Read(b)
}

func (c *insidePrelogin) Write(b []byte) (int, error) {
	if c.over {
		return c.Conn.Write(b)
	}
	if err := tdswire.WriteMessage(c.Conn, tdswire.Prelogin, b); err != nil {
		return 0, err
	}
	return len(b), nil
}

// A packet for the client is one TLS record, neither split nor with another: a linked server of SQL Server 2022 hangs up on a
// record with two. The nodes send them so, pump keeps their records, and these configurations do not size them anew.

// first is the TLS of TDS 8, before everything else and with its own ALPN; inside the one of TDS 7.x, which is TLS 1.2:
// 1.3 has a message after the handshake, when the packets are over.
func (p *Proxy) first() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{tdswire.ALPN},
		GetCertificate: p.Certificate, SessionTicketsDisabled: true, DynamicRecordSizingDisabled: true}
}

func (p *Proxy) inside() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12,
		GetCertificate: p.Certificate, SessionTicketsDisabled: true, DynamicRecordSizingDisabled: true}
}
