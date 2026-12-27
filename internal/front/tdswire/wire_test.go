package tdswire

import (
	"bytes"
	"encoding/binary"
	"io"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/hugr-lab/hugr-platform/internal/front/route"
)

func TestMessages(t *testing.T) {
	for _, size := range []int{0, 1, PacketSize - headerSize, PacketSize - headerSize + 1, 100000} {
		body := bytes.Repeat([]byte{7}, size)
		var wire bytes.Buffer
		if err := WriteMessage(&wire, Login, body); err != nil {
			t.Fatal(err)
		}
		got, err := ReadMessage(&wire, Login, MaxLogin)
		if err != nil || !bytes.Equal(got, body) || wire.Len() != 0 {
			t.Errorf("%d bytes: %d back, %d left, %v", size, len(got), wire.Len(), err)
		}
	}
	whole := func(t Type, body string) string {
		var b bytes.Buffer
		_ = WriteMessage(&b, t, []byte(body))
		return b.String()
	}
	for name, c := range map[string]struct {
		wire string
		want error
	}{
		"another type":      {whole(Token, "x"), ErrProtocol},
		"too long":          {whole(Login, strings.Repeat("x", 11)), ErrProtocol},
		"too long in parts": {"\x10\x00\x00\x0e\x00\x00\x01\x00abcdef" + whole(Login, "ghijk"), ErrProtocol},
		"a size below 8":    {"\x10\x01\x00\x07\x00\x00\x01\x00", ErrProtocol},
		"empty, not last":   {"\x10\x00\x00\x08\x00\x00\x01\x00", ErrProtocol},
		"nothing":           {"", io.EOF},
		"half a header":     {"\x10\x01", io.ErrUnexpectedEOF},
		"half a body":       {whole(Login, "abcdef")[:10], io.ErrUnexpectedEOF},
	} {
		if _, err := ReadMessage(strings.NewReader(c.wire), Login, 10); err != c.want {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

func TestPrelogin(t *testing.T) {
	for _, p := range []PreloginMessage{{}, {Encryption: EncryptionOn, MARS: true}, {Encryption: EncryptionRequired, Federated: true}} {
		if got, err := ParsePrelogin(p.Bytes()); err != nil || got != p {
			t.Errorf("%+v came back as %+v, %v", p, got, err)
		}
	}
	for name, body := range map[string]string{
		"empty": "", "no version first": "\x01\x00\x06\x00\x01\xff\x00", "only an end": "\xff", "no end": "\x00\x00\x00\x00\x00",
		"a value outside": "\x00\x00\x06\x00\x02\xff\x00", "half an option": "\x00\x00",
	} {
		if _, err := ParsePrelogin([]byte(body)); err != ErrProtocol {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func login(packet uint32) []byte {
	b := make([]byte, loginFixed)
	binary.LittleEndian.PutUint32(b, loginFixed)
	binary.LittleEndian.PutUint32(b[8:], packet)
	return b
}

func TestLogin(t *testing.T) {
	for _, c := range []struct {
		asked, want uint32
		strict      bool
	}{{0, 0, false}, {8000, 8000, false}, {32767, 16383, false}, {32767, 32767, true}} {
		l := login(c.asked)
		if err := CheckLogin(l, c.strict); err != nil || binary.LittleEndian.Uint32(l[8:]) != c.want {
			t.Errorf("%+v: %d, %v", c, binary.LittleEndian.Uint32(l[8:]), err)
		}
	}
	if CheckLogin(login(0)[:90], false) == nil || CheckLogin(append(login(0), 0), false) == nil || CheckLogin(nil, true) == nil {
		t.Error("a LOGIN7 of another length than it says")
	}
}

func refusal(number uint32, state byte, text string) []byte {
	units := utf16.Encode([]rune(text))
	e := binary.LittleEndian.AppendUint32(nil, number)
	e = append(e, state, 14)
	e = binary.LittleEndian.AppendUint16(e, uint16(len(units)))
	for _, u := range units {
		e = binary.LittleEndian.AppendUint16(e, u)
	}
	e = append(e, 0, 0, 1, 0, 0, 0)
	return append(binary.LittleEndian.AppendUint16([]byte{tokenError}, uint16(len(e))), e...)
}

var done = append([]byte{tokenDone, 2}, make([]byte, 11)...)

func TestAnswers(t *testing.T) {
	failed := refusal(18456, 1, "Login failed for user 'ann'.")
	other := "The login belongs to another resource group: "
	ack := []byte{tokenLoginAck, 1, 0, 1}
	for name, c := range map[string]struct {
		body []byte
		want Answer
	}{
		"signed in": {slices.Concat([]byte{tokenEnvChange, 2, 0, 1, 1}, []byte{tokenInfo, 1, 0, 9}, ack,
			[]byte{tokenFeatureAck, 2, 0, 0, 0, 0, 10, 1, 0, 0, 0, 1, featureEnd}, done), Answer{SignedIn: true}},
		"a wrong password": {slices.Concat(failed, done), Answer{}},
		"another group": {slices.Concat(refusal(50100, 1, other+"sales,eu%20north,%C3%A4"), failed, done),
			Answer{Refusal: route.WrongGroup, Groups: []string{"sales", "eu north", "ä"}}},
		"another group, unnamed": {slices.Concat(refusal(50100, 1, other), failed, done), Answer{}},
		"no room":                {slices.Concat(refusal(40501, 2, "busy"), done), Answer{Refusal: route.Busy}},
		"busy, here or anywhere": {slices.Concat(refusal(40501, 1, "busy"), done), Answer{}},
		"a token first":          {[]byte{tokenFedAuth, 2, 0, 0, 0, 1, 1}, Answer{NeedsToken: true}},
		"the front's own":        {ErrorAnswer(ErrorUnavailable, "later"), Answer{}},
	} {
		got, err := ParseAnswer(c.body)
		if err != nil || got.SignedIn != c.want.SignedIn || got.NeedsToken != c.want.NeedsToken ||
			got.Refusal != c.want.Refusal || !slices.Equal(got.Groups, c.want.Groups) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
		if name == "another group, unnamed" || name == "another group" {
			continue
		}
		for cut := 1; cut < len(c.body); cut++ { // cut anywhere: an error, or what whole tokens said
			if a, err := ParseAnswer(c.body[:cut]); err != nil && err != ErrProtocol || a.SignedIn && !c.want.SignedIn {
				t.Errorf("%s cut at %d: %+v, %v", name, cut, a, err)
			}
		}
	}
	for name, body := range map[string][]byte{
		"a token nobody knows": {0x42}, "an error longer than its token": {tokenError, 8, 0, 1, 0, 0, 0, 1, 14, 200, 0},
		"a length past everything": {tokenFedAuth, 0xff, 0xff, 0xff, 0xff}, "a feature past everything": {tokenFeatureAck, 2, 0xff, 0xff, 0xff, 0xff},
	} {
		if _, err := ParseAnswer(body); err != ErrProtocol {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func FuzzRead(f *testing.F) {
	f.Add(PreloginMessage{MARS: true, Federated: true}.Bytes())
	f.Add(login(32767))
	f.Add(slices.Concat(refusal(50100, 1, "x a,b"), done))
	f.Fuzz(func(t *testing.T, b []byte) {
		_, _ = ParsePrelogin(b)
		_, _ = ParseAnswer(b)
		_ = CheckLogin(bytes.Clone(b), false)
		if m, err := ReadMessage(bytes.NewReader(b), Prelogin, MaxPrelogin); err == nil && len(m) > MaxPrelogin {
			t.Errorf("%d bytes read", len(m))
		}
	})
}

func TestFirstPacket(t *testing.T) {
	var two bytes.Buffer
	_ = WriteMessage(&two, Response, make([]byte, PacketSize))
	all := two.Bytes()
	for _, c := range []struct {
		packets []byte
		want    int
	}{{nil, 0}, {all, PacketSize}, {all[PacketSize:], 16}, {all[:100], 100}, {all[:3], 3}, {make([]byte, 20), 20}} {
		if got := FirstPacket(c.packets); got != c.want {
			t.Errorf("the first packet of %d bytes: %d, want %d", len(c.packets), got, c.want)
		}
	}
}
