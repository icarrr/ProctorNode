package server

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// Through the tunnel, setup must use the public address and CA checks; the
// same console on the LAN keeps pinning.
func TestPublicURLSetup(t *testing.T) {
	h := newHarness(t)
	h.srv.Info = Info{Fingerprint: "AB:CD", SPKIPin: "cGlu", PublicURL: "https://p.example.com",
		URLs: []string{"https://10.0.0.5:8443"}, PlainPort: 8080}
	h.srv.ExtensionFS = fstest.MapFS{"manifest.json": {Data: []byte(`{"version":"1.0"}`)}}
	h.login()

	fetch := func(host, path string) (int, string) {
		req, _ := http.NewRequest("GET", h.ts.URL+path, nil)
		for _, c := range h.c.Jar.Cookies(req.URL) {
			req.AddCookie(c)
		}
		req.Host = host
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for _, path := range []string{"/install/linux.sh", "/install/windows.ps1", "/api/server-info", "/", "/chromebook", "/install/chromebook.json"} {
		code, body := fetch("P.example.com", path)
		if code != 200 || strings.Contains(body, "AB:CD") || strings.Contains(body, "cGlu") || strings.Contains(body, "10.0.0.5") {
			t.Errorf("public %s: %d %s", path, code, body)
		}
		if path != "/install/chromebook.json" && !strings.Contains(body, "https://p.example.com") {
			t.Errorf("public %s lacks the public address", path)
		}
	}
	for _, path := range []string{"/install/linux.sh", "/install/windows.ps1"} {
		if _, body := fetch("p.example.com", path); !strings.Contains(body, "'public-ca'") {
			t.Errorf("public %s lacks public-ca", path)
		}
	}
	for _, path := range []string{"/install/linux.sh", "/api/server-info", "/"} {
		if _, body := fetch("10.0.0.5:8443", path); !strings.Contains(body, "AB:CD") || strings.Contains(body, "p.example.com") || strings.Contains(body, "public-ca") {
			t.Errorf("LAN %s changed: %s", path, body)
		}
	}

	// HTTPS from cloudflared must not be sent to the plain listener.
	for host, want := range map[string]int{"p.example.com": 200, "10.0.0.5:8443": http.StatusTemporaryRedirect} {
		r := httptest.NewRequest("GET", "/chromebook", nil)
		r.Host, r.TLS = host, &tls.ConnectionState{}
		w := httptest.NewRecorder()
		h.srv.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("chromebook on %s: %d, want %d", host, w.Code, want)
		}
	}
}

func TestClientIPBehindTunnel(t *testing.T) {
	s := &Server{Info: Info{PublicURL: "https://p.example.com"}}
	for _, c := range []struct{ host, peer, header, want string }{
		{"p.example.com", "127.0.0.1:5", "203.0.113.9", "203.0.113.9"},
		{"p.example.com", "[::1]:5", "2001:db8::1", "2001:db8::1"},
		{"p.example.com", "127.0.0.1:5", "junk", "127.0.0.1"},
		{"p.example.com", "127.0.0.1:5", "", "127.0.0.1"},
		{"p.example.com", "10.0.0.7:5", "203.0.113.9", "10.0.0.7"}, // LAN peer forging the header
		{"localhost:8443", "127.0.0.1:5", "203.0.113.9", "127.0.0.1"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host, r.RemoteAddr = c.host, c.peer
		r.Header.Set("CF-Connecting-IP", c.header)
		if got := s.clientIP(r); got != c.want {
			t.Errorf("%+v: got %s", c, got)
		}
	}
}
