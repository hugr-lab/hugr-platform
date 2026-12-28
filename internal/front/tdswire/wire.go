// Package tdswire is what the front reads and writes of TDS, SQL Server's protocol (spec 037): packets, PRELOGIN, the
// packet size of a LOGIN7, and of a node's answer to a login whether it signed the client in, asks for a token or
// refuses. Nothing else of the protocol. Every access is checked: before the login the bytes come from anyone.
package tdswire

import (
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"unicode/utf16"

	"github.com/hugr-lab/hugr-platform/internal/front/route"
)

// Type of a packet.
type Type byte

// The packets of a sign-in.
const (
	Response Type = 4
	Token    Type = 8 // FEDAUTH_TOKEN
	Login    Type = 16
	Prelogin Type = 18
)

// ALPN is what TLS negotiates when it comes before TDS (TDS 8).
const ALPN = "tds/8.0"

// Limits of what is read from anyone.
const (
	MaxPrelogin = 4 << 10
	MaxLogin    = 128 << 10 // LOGIN7, a token, a node's answer to them
)

const (
	headerSize = 8
	lastPacket = 0x01
	// PacketSize until a login agrees on another
	PacketSize = 4096
	// maxPacket7 is the largest packet of TDS 7.x: with TLS inside the protocol a packet is one TLS record
	maxPacket7 = 16383
	loginFixed = 94 // LOGIN7 up to its first text
)

// ErrProtocol: what came is not what a sign-in needs. It never quotes a byte of it.
var ErrProtocol = errors.New("not the TDS message a sign-in needs")

// ReadMessage of this type, whole, at most `limit` bytes. What a login or a token leaves in memory is wiped by the
// caller; what this leaves behind as the message grows, here.
func ReadMessage(r io.Reader, want Type, limit int) ([]byte, error) {
	var body []byte
	fail := func(err error) ([]byte, error) {
		clear(body)
		return nil, err
	}
	for {
		var header [headerSize]byte
		if _, err := io.ReadFull(r, header[:]); err != nil {
			return fail(err)
		}
		size := int(binary.BigEndian.Uint16(header[2:])) - headerSize
		if Type(header[0]) != want || size < 0 || len(body)+size > limit {
			return fail(ErrProtocol)
		}
		at := len(body)
		if at+size > cap(body) {
			larger := make([]byte, at, 2*(at+size))
			copy(larger, body)
			clear(body)
			body = larger
		}
		body = body[:at+size]
		if _, err := io.ReadFull(r, body[at:]); err != nil {
			return fail(err)
		}
		if header[1]&lastPacket != 0 {
			return body, nil
		}
		if size == 0 {
			return fail(ErrProtocol) // or a client could keep the front reading for nothing
		}
	}
}

// ReadPacket of this type, whatever its place in a message: a TLS handshake inside PRELOGIN is a stream of them.
func ReadPacket(r io.Reader, want Type) ([]byte, error) {
	var header [headerSize]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	size := int(binary.BigEndian.Uint16(header[2:])) - headerSize
	if Type(header[0]) != want || size <= 0 {
		return nil, ErrProtocol
	}
	body := make([]byte, size)
	_, err := io.ReadFull(r, body)
	return body, err
}

// FirstPacket is the size of the first of these packets; all there is, when they are not whole ones.
func FirstPacket(packets []byte) int {
	if len(packets) < headerSize {
		return len(packets)
	}
	if size := int(binary.BigEndian.Uint16(packets[2:])); size >= headerSize && size < len(packets) {
		return size
	}
	return len(packets)
}

// WriteMessage in packets of the default size, in one write.
func WriteMessage(w io.Writer, t Type, body []byte) error {
	const payload = PacketSize - headerSize
	out := make([]byte, 0, len(body)+headerSize*(len(body)/payload+1))
	defer func() { clear(out[:cap(out)]) }() // it may be a login
	for id := byte(1); ; id++ {
		piece := body[:min(payload, len(body))]
		body = body[len(piece):]
		status := byte(0)
		if len(body) == 0 {
			status = lastPacket
		}
		size := len(piece) + headerSize
		out = append(out, byte(t), status, byte(size>>8), byte(size), 0, 0, id, 0)
		out = append(out, piece...)
		if status != 0 {
			_, err := w.Write(out)
			return err
		}
	}
}

// Encryption of a PRELOGIN.
type Encryption byte

// What a side says of encryption.
const (
	EncryptionOff          Encryption = 0
	EncryptionOn           Encryption = 1
	EncryptionNotSupported Encryption = 2
	EncryptionRequired     Encryption = 3
)

const (
	optionVersion    = 0
	optionEncryption = 1
	optionInstance   = 2
	optionThread     = 3
	optionMARS       = 4
	optionFederated  = 6
	optionEnd        = 0xFF
)

// PreloginMessage is what the front reads of a PRELOGIN and says in its own.
type PreloginMessage struct {
	Encryption Encryption
	// MARS: several requests at once over the connection
	MARS bool
	// Federated is FEDAUTHREQUIRED: of a client, that it signs in by a token; of a server, that it takes one
	Federated bool
}

// ParsePrelogin of either side.
func ParsePrelogin(body []byte) (PreloginMessage, error) {
	var out PreloginMessage
	for at := 0; ; at += 5 {
		if at >= len(body) {
			return out, ErrProtocol
		}
		if body[at] == optionEnd {
			if at == 0 {
				return out, ErrProtocol
			}
			return out, nil
		}
		if at+5 > len(body) || at == 0 && body[at] != optionVersion {
			return out, ErrProtocol
		}
		offset, size := int(binary.BigEndian.Uint16(body[at+1:])), int(binary.BigEndian.Uint16(body[at+3:]))
		if offset+size > len(body) {
			return out, ErrProtocol
		}
		if size == 0 {
			continue
		}
		value := body[offset]
		switch body[at] {
		case optionEncryption:
			out.Encryption = Encryption(value & 0x03) // the high bits ask for client certificates
		case optionMARS:
			out.MARS = value == 1
		case optionFederated:
			out.Federated = value == 1
		}
	}
}

// Bytes of the front's own PRELOGIN, for a client and for a node: of the version the nodes' door has.
func (p PreloginMessage) Bytes() []byte {
	flag := func(b bool) byte {
		if b {
			return 1
		}
		return 0
	}
	type option struct {
		name  byte
		value []byte
	}
	options := []option{{optionVersion, []byte{16, 0, 0x03, 0xE8, 0, 0}}, {optionEncryption, []byte{byte(p.Encryption)}},
		{optionInstance, []byte{0}}, {optionThread, nil}, {optionMARS, []byte{flag(p.MARS)}}}
	if p.Federated {
		options = append(options, option{optionFederated, []byte{1}})
	}
	var out, values []byte
	offset := len(options)*5 + 1
	for _, o := range options {
		out = append(out, o.name, 0, byte(offset+len(values)), 0, byte(len(o.value)))
		values = append(values, o.value...)
	}
	return append(append(out, optionEnd), values...)
}

// CheckLogin says whether a LOGIN7 has the length it states, and keeps the packets it asks for to those of TDS 7.x
// unless its client speaks TDS 8 itself: the node, which the front reaches over TDS 8, would grant larger ones.
func CheckLogin(login []byte, strict bool) error {
	if len(login) < loginFixed || uint64(binary.LittleEndian.Uint32(login)) != uint64(len(login)) {
		return ErrProtocol
	}
	if size := binary.LittleEndian.Uint32(login[8:]); !strict && size > maxPacket7 {
		binary.LittleEndian.PutUint32(login[8:], maxPacket7)
	}
	return nil
}

// The tokens of an answer to a login.
const (
	tokenError      = 0xAA
	tokenInfo       = 0xAB
	tokenLoginAck   = 0xAD
	tokenFeatureAck = 0xAE
	tokenEnvChange  = 0xE3
	tokenFedAuth    = 0xEE
	tokenDone       = 0xFD
	featureEnd      = 0xFF
)

// The errors the front goes by, and the one of its own.
const (
	errorOtherGroup = 50100 // duckdb-tsql's: the login belongs to another resource group
	errorBusy       = 40501
	stateNoRoom     = 2 // of errorBusy: this node is full, another one may not be
	// ErrorUnavailable is Azure SQL's of a database that sleeps: drivers try the login again after it
	ErrorUnavailable = 40613
)

// Answer of a node to a login.
type Answer struct {
	SignedIn   bool
	NeedsToken bool // FEDAUTHINFO: the node waits for the client's token
	// Refusal the front may act on, and the groups it names
	Refusal route.Refusal
	Groups  []string
}

// ParseAnswer of a node to a LOGIN7 or a token.
func ParseAnswer(body []byte) (Answer, error) {
	var out Answer
	for at := 0; at < len(body); {
		token := body[at]
		at++
		size := 0
		switch token {
		case tokenDone:
			size = 12
		case tokenFedAuth:
			if at+4 > len(body) {
				return Answer{}, ErrProtocol
			}
			length := binary.LittleEndian.Uint32(body[at:])
			if uint64(length) > uint64(len(body)) {
				return Answer{}, ErrProtocol
			}
			size, at = int(length), at+4
			out.NeedsToken = true
		case tokenFeatureAck:
			for {
				if at >= len(body) {
					return Answer{}, ErrProtocol
				}
				feature := body[at]
				at++
				if feature == featureEnd {
					break
				}
				if at+4 > len(body) {
					return Answer{}, ErrProtocol
				}
				length := binary.LittleEndian.Uint32(body[at:])
				if uint64(length) > uint64(len(body)) {
					return Answer{}, ErrProtocol
				}
				at += 4 + int(length)
			}
		case tokenError, tokenInfo, tokenLoginAck, tokenEnvChange:
			if at+2 > len(body) {
				return Answer{}, ErrProtocol
			}
			size, at = int(binary.LittleEndian.Uint16(body[at:])), at+2
		default:
			return Answer{}, ErrProtocol
		}
		if at+size > len(body) {
			return Answer{}, ErrProtocol
		}
		switch token {
		case tokenLoginAck:
			out.SignedIn = true
		case tokenError:
			if err := out.refused(body[at : at+size]); err != nil {
				return Answer{}, err
			}
		}
		at += size
	}
	if out.SignedIn {
		out.Refusal, out.Groups = route.None, nil
	}
	return out, nil
}

// refused by this error: its number and state, and the groups after the last blank of its text.
func (a *Answer) refused(e []byte) error {
	if len(e) < 8 {
		return ErrProtocol
	}
	number, state, units := binary.LittleEndian.Uint32(e), e[4], int(binary.LittleEndian.Uint16(e[6:]))
	if 8+2*units > len(e) {
		return ErrProtocol
	}
	switch {
	case number == errorOtherGroup:
		text := make([]uint16, units)
		for i := range text {
			text[i] = binary.LittleEndian.Uint16(e[8+2*i:])
		}
		all := string(utf16.Decode(text))
		if groups := route.Groups(all[strings.LastIndexByte(all, ' ')+1:]); len(groups) > 0 {
			a.Refusal, a.Groups = route.WrongGroup, groups
		}
	case number == errorBusy && state == stateNoRoom && a.Refusal == route.None:
		a.Refusal = route.Busy
	}
	return nil
}

// ErrorAnswer is the front's own refusal of a login.
func ErrorAnswer(number uint32, text string) []byte {
	const severity, server = 17, "hugr"
	units := utf16.Encode([]rune(text))
	e := binary.LittleEndian.AppendUint32(nil, number)
	e = append(e, 1, severity)
	e = binary.LittleEndian.AppendUint16(e, uint16(len(units)))
	for _, u := range units {
		e = binary.LittleEndian.AppendUint16(e, u)
	}
	e = append(e, byte(len(server)))
	for _, c := range []byte(server) {
		e = append(e, c, 0)
	}
	e = append(e, 0, 1, 0, 0, 0) // no procedure, line 1
	out := binary.LittleEndian.AppendUint16([]byte{tokenError}, uint16(len(e)))
	out = append(out, e...)
	return append(out, tokenDone, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0) // DONE with an error
}
