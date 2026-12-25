// Package tlspin implements certificate pinning for the console's
// self-signed certificate. Agents trust exactly one certificate, identified by
// its SHA-256 fingerprint, instead of a CA chain.
package tlspin

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Fingerprint formats the SHA-256 of a DER certificate as "AB:CD:…".
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	parts := make([]string, 0, len(h)/2)
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

// Normalize makes fingerprints comparable regardless of case, colons or spaces.
func Normalize(fp string) string {
	r := strings.NewReplacer(":", "", " ", "", "-", "")
	return strings.ToLower(r.Replace(strings.TrimSpace(fp)))
}

// Equal compares two fingerprints in any accepted format.
func Equal(a, b string) bool {
	na, nb := Normalize(a), Normalize(b)
	return na != "" && na == nb
}

// ErrMismatch is returned when the server presents a different certificate.
var ErrMismatch = errors.New("console certificate does not match the pinned fingerprint")

// PublicCA is stored in place of a fingerprint when the console sits behind a
// public hostname (public_url, e.g. a Cloudflare Tunnel). That certificate
// rotates, so it is checked against the system CAs and hostname, not pinned.
const PublicCA = "public-ca"

// Config returns a TLS config that accepts only the certificate whose
// fingerprint is pin. If pin is empty, any certificate is accepted (trust on
// first use) and onFirstUse is called with its fingerprint so the caller can
// store it. PublicCA selects ordinary CA verification and never falls back to
// trust on first use.
func Config(pin string, onFirstUse func(fingerprint string)) *tls.Config {
	if pin == PublicCA {
		return &tls.Config{MinVersion: tls.VersionTLS12}
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		// Chain verification is replaced by the pin check below; the console
		// certificate is self-signed by design.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("server sent no certificate")
			}
			got := Fingerprint(cs.PeerCertificates[0].Raw)
			if pin == "" {
				if onFirstUse != nil {
					onFirstUse(got)
				}
				return nil
			}
			if !Equal(got, pin) {
				return fmt.Errorf("%w (got %s)", ErrMismatch, got)
			}
			return nil
		},
	}
}

// FromCert returns the fingerprint of a loaded certificate's leaf.
func FromCert(c tls.Certificate) (string, error) {
	if len(c.Certificate) == 0 {
		return "", errors.New("empty certificate")
	}
	if _, err := x509.ParseCertificate(c.Certificate[0]); err != nil {
		return "", err
	}
	return Fingerprint(c.Certificate[0]), nil
}

// SPKIPin returns the base64 SHA-256 of a certificate's public key
// (SubjectPublicKeyInfo), the format curl's --pinnedpubkey "sha256//…" takes.
func SPKIPin(der []byte) (string, error) {
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return base64.StdEncoding.EncodeToString(sum[:]), nil
}

// Hex returns a fingerprint as upper-case hex without separators, the form
// .NET's certificate hash strings use.
func Hex(fp string) string { return strings.ToUpper(Normalize(fp)) }
