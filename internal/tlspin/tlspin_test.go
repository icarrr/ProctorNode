package tlspin

import (
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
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
