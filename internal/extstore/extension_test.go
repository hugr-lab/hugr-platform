package extstore

import (
	"bytes"
	"compress/gzip"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"os"
	"testing"
	"time"
)

// testKey is one RSA 2048 key per test binary: generating it is the slow part
var testKey = func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}()

func publicOf(t testing.TB, k *rsa.PrivateKey) Key {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ParseKey(Key{DER: der}.Base64())
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func sign(t testing.TB, k *rsa.PrivateKey, data []byte) []byte {
	t.Helper()
	digest := Digest(data)
	sig, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	out, err := Resign(data, sig)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// extension is a synthetic extension of size bytes before its footer, its footer as given, signed by k
func extension(t testing.TB, k *rsa.PrivateKey, platform, duckdb, version, abi string, size int) []byte {
	t.Helper()
	body := make([]byte, size)
	_, _ = rand.Read(body)
	fields := [8]string{magic, platform, duckdb, version, abi}
	meta := make([]byte, FooterSize-SignatureSize)
	for i := 0; i < 8; i++ {
		copy(meta[(7-i)*fieldSize:], fields[i])
	}
	data := append(append(body, meta...), make([]byte, SignatureSize)...)
	return sign(t, k, data)
}

func TestFooter(t *testing.T) {
	data := extension(t, testKey, "linux_amd64", "v2.0.1", "6a7b8c9", "", 1000)
	f, err := ParseFooter(data)
	if err != nil {
		t.Fatal(err)
	}
	if f != (Footer{Platform: "linux_amd64", DuckDB: "v2.0.1", Version: "6a7b8c9", ABI: ABICPP}) {
		t.Errorf("footer: %+v", f)
	}
	if err := f.CheckTarget("v2.0.1", "linux_amd64"); err != nil {
		t.Errorf("its own target: %v", err)
	}
	if f.CheckTarget("v2.0.1", "linux_arm64") == nil || f.CheckTarget("v2.0.0", "linux_amd64") == nil {
		t.Error("another platform or duckdb version is refused")
	}
	capi := extension(t, testKey, "linux_amd64", "v1.2.0", "1", ABICStruct, 100)
	if f, _ := ParseFooter(capi); f.CheckTarget("v2.0.1", "linux_amd64") != nil {
		t.Error("a C API v1 extension is the node's to judge")
	}
	if _, err := ParseFooter(make([]byte, 600)); err == nil {
		t.Error("no magic, no footer")
	}
	if _, err := ParseFooter(make([]byte, 100)); err == nil {
		t.Error("too short")
	}
}

func TestVerifyAndResign(t *testing.T) {
	// past two 1 MiB chunks, so the digest's chunking is exercised
	data := extension(t, testKey, "linux_amd64", "v2.0.1", "1", "", 2<<20+123)
	key := publicOf(t, testKey)
	fp, err := Verify(data, []Key{key})
	if err != nil || fp != key.Fingerprint {
		t.Fatalf("the source's signature: %q %v", fp, err)
	}
	flipped := bytes.Clone(data)
	flipped[1<<20+7] ^= 1
	if _, err := Verify(flipped, []Key{key}); !errors.Is(err, ErrSignature) {
		t.Errorf("a flipped byte: %v", err)
	}
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	resigned := sign(t, other, data)
	if _, err := Verify(resigned, []Key{key}); !errors.Is(err, ErrSignature) {
		t.Error("the re-signed file still verifies with the source's key")
	}
	if fp, err := Verify(resigned, []Key{key, publicOf(t, other)}); err != nil || fp != publicOf(t, other).Fingerprint {
		t.Errorf("the re-signed file by the platform's key: %q %v", fp, err)
	}
	if !bytes.Equal(resigned[:len(resigned)-SignatureSize], data[:len(data)-SignatureSize]) {
		t.Error("re-signing changed more than the signature")
	}
	if _, err := Resign(data, make([]byte, 255)); err == nil {
		t.Error("a signature that is not 256 bytes")
	}
}

func TestDuckDBsKeys(t *testing.T) {
	core, community := CoreKeys(), CommunityKeys()
	if len(core) != 20 || len(community) != 19 {
		t.Errorf("duckdb v2.0.1 trusts 20 core and 19 community keys: %d %d", len(core), len(community))
	}
	if _, err := ParseKey("not a key"); err == nil {
		t.Error("not a key")
	}
	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	der, _ := x509.MarshalPKIXPublicKey(&small.PublicKey)
	if _, err := ParseKey(Key{DER: der}.Base64()); err == nil {
		t.Error("an RSA 1024 key is refused: duckdb reads 256-byte signatures")
	}
}

// the .info's bytes equal what duckdb v2.0.1's own INSTALL wrote for the same entry (testdata, from its CLI)
func TestInfoIsDuckDBs(t *testing.T) {
	want, err := os.ReadFile("testdata/acl.duckdb_extension.info")
	if err != nil {
		t.Fatal(err)
	}
	info := Info{RepositoryURL: "repo", RepositoryName: "platform", DuckDB: "8d78114e90", Platform: "osx_arm64",
		Name: "acl", Version: "884330dbbb",
		Fingerprint: "sha256:5f5729b0e3d3e7b99f2b4f905f71a1137e02aeba9d43d95f75d446e35ac97b4d"}
	if got := info.Bytes(); !bytes.Equal(got, want) {
		t.Errorf("the .info differs from duckdb's:\n got %x\nwant %x", got, want)
	}
	fields, repoType, err := ParseInfo(want)
	if err != nil || fields[102] != "repo" || fields[106] != "platform" || repoType != 2 {
		t.Errorf("read back: %v %d %v", fields, repoType, err)
	}
}

// a genuine core httpfs of v2.0.1 verifies with duckdb's core keys, for both platforms the nodes run. It downloads
// from extensions.duckdb.org, so it runs only when asked: HUGR_EXTSTORE_NETWORK=1.
func TestCoreHTTPFSVerifies(t *testing.T) {
	if os.Getenv("HUGR_EXTSTORE_NETWORK") == "" {
		t.Skip("set HUGR_EXTSTORE_NETWORK=1 to fetch duckdb's httpfs")
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	for _, platform := range []string{"linux_amd64", "linux_arm64"} {
		resp, err := client.Get("https://extensions.duckdb.org/v2.0.1/" + platform + "/httpfs.duckdb_extension.gz")
		if err != nil {
			t.Fatal(err)
		}
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(gz)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		f, err := ParseFooter(data)
		if err != nil || f.CheckTarget("v2.0.1", platform) != nil {
			t.Errorf("%s: footer %+v %v", platform, f, err)
		}
		if _, err := Verify(data, CoreKeys()); err != nil {
			t.Errorf("%s: %v", platform, err)
		}
		if _, err := Verify(data, CommunityKeys()); err == nil {
			t.Errorf("%s: a core extension verifies with the community keys", platform)
		}
	}
}
