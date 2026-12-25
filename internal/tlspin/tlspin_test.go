package tlspin

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFingerprintFormatAndEqual(t *testing.T) {
	fp := Fingerprint([]byte("x"))
	if len(fp) != 32*3-1 {
		t.Fatalf("unexpected length %d: %s", len(fp), fp)
	}
	if !Equal(fp, Normalize(fp)) {
		t.Fatal("colon and plain forms should be equal")
	}
	if Equal("", "") {
		t.Fatal("empty fingerprints must not match")
	}
}

func TestConfigPinning(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	real := Fingerprint(ts.Certificate().Raw)

	get := func(cfg *tls.Config) error {
		c := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
		resp, err := c.Get(ts.URL)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}

	var seen string
	if err := get(Config("", func(fp string) { seen = fp })); err != nil {
		t.Fatal("TOFU:", err)
	}
	if seen != real {
		t.Fatalf("first-use fingerprint %q, want %q", seen, real)
	}
	if err := get(Config(real, nil)); err != nil {
		t.Fatal("pinned:", err)
	}
	err := get(Config(Fingerprint([]byte("other")), nil))
	if err == nil || !errors.Is(err, ErrMismatch) {
		t.Fatalf("mismatch: got %v", err)
	}
}

func TestConfigPublicCA(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	roots := x509.NewCertPool()
	roots.AddCert(ts.Certificate())

	get := func(roots *x509.CertPool, name string) error {
		cfg := Config(PublicCA, func(string) { t.Error("must not trust on first use") })
		cfg.RootCAs, cfg.ServerName = roots, name
		resp, err := (&http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}).Get(ts.URL)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if err := get(roots, "example.com"); err != nil {
		t.Error("trusted CA:", err)
	}
	if get(roots, "wrong.test") == nil {
		t.Error("wrong hostname accepted")
	}
	if get(x509.NewCertPool(), "example.com") == nil {
		t.Error("untrusted certificate accepted")
	}
}

func TestSPKIPinAndHex(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	cert := ts.Certificate()
	pin, err := SPKIPin(cert.Raw)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	if want := base64.StdEncoding.EncodeToString(sum[:]); pin != want {
		t.Fatalf("pin %s, want %s", pin, want)
	}
	if _, err := SPKIPin([]byte("junk")); err == nil {
		t.Fatal("junk DER should fail")
	}
	fp := Fingerprint(cert.Raw)
	h := Hex(fp)
	if len(h) != 64 || h != strings.ToUpper(h) || !Equal(h, fp) {
		t.Fatalf("bad hex %q for %s", h, fp)
	}
}
