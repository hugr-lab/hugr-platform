// Package extstore is the platform's extension store (spec 021): a duckdb extension checked as duckdb's INSTALL checks
// it - its footer, its signature by the source's keys - re-signed with the platform's key through tresor, and written
// into the store's sets in duckdb's own extension-directory layout, with the .info duckdb would write.
package extstore

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// The footer: the last 512 bytes of an extension are 8 fields of 32 bytes in reverse order, then its 256-byte
// signature (duckdb's ExtensionHelper::ParseExtensionMetaData).
const (
	FooterSize    = 512
	SignatureSize = 256
	fieldSize     = 32
	magic         = "4"
)

// The ABI types a footer names.
const (
	ABICPP             = "CPP"
	ABICStruct         = "C_STRUCT"
	ABICStructUnstable = "C_STRUCT_UNSTABLE"
)

// Footer is what an extension's footer says of it.
type Footer struct {
	Platform string
	// DuckDB is the duckdb version it was built for (CPP, C_STRUCT_UNSTABLE), or the C API version (C_STRUCT)
	DuckDB  string
	Version string
	ABI     string
}

// ParseFooter reads the footer of an extension's bytes.
func ParseFooter(data []byte) (Footer, error) {
	if len(data) < FooterSize {
		return Footer{}, errors.New("shorter than a duckdb extension's footer")
	}
	meta := data[len(data)-FooterSize : len(data)-SignatureSize]
	var fields [8]string
	for i := 0; i < 8; i++ {
		fields[7-i] = strings.TrimRight(string(meta[i*fieldSize:(i+1)*fieldSize]), "\x00")
	}
	if fields[0] != magic {
		return Footer{}, errors.New("no duckdb extension footer")
	}
	f := Footer{Platform: fields[1], DuckDB: fields[2], Version: fields[3], ABI: fields[4]}
	if f.ABI == "" {
		f.ABI = ABICPP
	}
	return f, nil
}

var capiVersion = regexp.MustCompile(`^v1\.[0-9]+\.[0-9]+$`)

// CheckTarget says whether an extension built so loads on duckdb at version duckdb (its version directory: v2.0.1)
// and platform: duckdb's own metadata check. A C API extension's minor is the node's to judge at its load.
func (f Footer) CheckTarget(duckdb, platform string) error {
	if f.Platform != platform {
		return fmt.Errorf("built for the platform %q, not %q", f.Platform, platform)
	}
	switch f.ABI {
	case ABICPP, ABICStructUnstable:
		if f.DuckDB != duckdb {
			return fmt.Errorf("built for duckdb %q, not %q", f.DuckDB, duckdb)
		}
	case ABICStruct:
		if !capiVersion.MatchString(f.DuckDB) {
			return fmt.Errorf("built for the C API %q, which duckdb %q does not load", f.DuckDB, duckdb)
		}
	default:
		return fmt.Errorf("an ABI duckdb does not know: %q", f.ABI)
	}
	return nil
}

// Digest is what an extension's signature signs: SHA-256 over the file without its signature in 1 MiB chunks, then
// SHA-256 of the concatenated digests (duckdb's ComputeSHA256 of the chunk hashes).
func Digest(data []byte) [32]byte {
	body := data[:len(data)-SignatureSize]
	const chunk = 1 << 20
	hashes := make([]byte, 0, (len(body)/chunk+1)*sha256.Size)
	for i := 0; i < len(body); i += chunk {
		end := min(i+chunk, len(body))
		h := sha256.Sum256(body[i:end])
		hashes = append(hashes, h[:]...)
	}
	return sha256.Sum256(hashes)
}

// Key is a public key that signs extensions: RSA 2048, as duckdb verifies.
type Key struct {
	Public      *rsa.PublicKey
	DER         []byte // SubjectPublicKeyInfo
	Fingerprint string // sha256:<hex of the DER>, as duckdb and tresor name it
}

// Base64 is the key as a discovery document writes it.
func (k Key) Base64() string { return base64.StdEncoding.EncodeToString(k.DER) }

// Fingerprint names a key by its DER: sha256:<hex>.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ParseKey reads a key from PEM or from base64 DER (a discovery document's form).
func ParseKey(text string) (Key, error) {
	der := []byte(nil)
	if block, _ := pem.Decode([]byte(strings.TrimSpace(text))); block != nil {
		der = block.Bytes
	} else {
		d, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
		if err != nil {
			return Key{}, errors.New("a key that is neither PEM nor base64 DER")
		}
		der = d
	}
	pub, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return Key{}, errors.New("a key that is not a SubjectPublicKeyInfo")
	}
	rsaKey, ok := pub.(*rsa.PublicKey)
	if !ok || rsaKey.N.BitLen() != 2048 {
		return Key{}, errors.New("a key that is not RSA 2048: duckdb verifies 256-byte signatures")
	}
	return Key{Public: rsaKey, DER: der, Fingerprint: Fingerprint(der)}, nil
}

// ParseKeys reads keys, refusing the list when one does not parse.
func ParseKeys(texts []string) ([]Key, error) {
	keys := make([]Key, 0, len(texts))
	for i, t := range texts {
		k, err := ParseKey(t)
		if err != nil {
			return nil, fmt.Errorf("key %d: %w", i, err)
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// CoreKeys are the keys duckdb v2.0.1 trusts for its core repository.
func CoreKeys() []Key { return mustKeys(coreKeys) }

// CommunityKeys are the keys duckdb v2.0.1 trusts for its community repository.
func CommunityKeys() []Key { return mustKeys(communityKeys) }

func mustKeys(texts []string) []Key {
	keys, err := ParseKeys(texts)
	if err != nil {
		panic("extstore: duckdb's own keys: " + err.Error())
	}
	return keys
}

// ErrSignature: the file's signature is made by none of the keys.
var ErrSignature = errors.New("the signature is made by none of the source's keys")

// Verify checks the extension's signature against the keys, as duckdb does (RSA PKCS#1 v1.5 over the digest), and
// answers the fingerprint of the key that made it.
func Verify(data []byte, keys []Key) (string, error) {
	if len(data) < FooterSize {
		return "", errors.New("shorter than a duckdb extension's footer")
	}
	digest := Digest(data)
	signature := data[len(data)-SignatureSize:]
	for _, k := range keys {
		if rsa.VerifyPKCS1v15(k.Public, crypto.SHA256, digest[:], signature) == nil {
			return k.Fingerprint, nil
		}
	}
	return "", ErrSignature
}

// Resign is the extension with its signature replaced (the input is not changed).
func Resign(data, signature []byte) ([]byte, error) {
	if len(signature) != SignatureSize {
		return nil, fmt.Errorf("a signature of %d bytes: duckdb reads %d", len(signature), SignatureSize)
	}
	out := make([]byte, len(data))
	copy(out, data[:len(data)-SignatureSize])
	copy(out[len(data)-SignatureSize:], signature)
	return out, nil
}
