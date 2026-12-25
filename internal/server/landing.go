package server

import (
	"embed"
	"html/template"
	"io/fs"
	"net/http"
	"strings"
)

// The public landing page: branding, features and live setup commands for
// this console, shown at "/" to anyone without an operator session. It is
// server-rendered and needs no JS; operators reach the UI through /login.
// Styling follows the Obsidian design system; assets live in landing/ and
// are served at /brand/.

//go:embed landing
var landingFS embed.FS

var (
	brandFS      = mustSub(landingFS, "landing")
	landingTmpl  = template.Must(template.ParseFS(landingFS, "landing/landing.html.tmpl"))
	brandHandler = http.StripPrefix("/brand/", http.FileServerFS(brandFS))
)

func mustSub(f fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(f, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

type landingData struct {
	Version, Fingerprint, Address, Chromebook, Missing string
	Setup                                              *SetupCommands
}

func (s *Server) handleBrand(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, ".tmpl") || strings.HasSuffix(r.URL.Path, "/") {
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/brand/fonts/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	brandHandler.ServeHTTP(w, r)
}

// handleLanding serves "/" exactly: the operator UI for a signed-in
// operator, the landing page for everyone else.
func (s *Server) handleLanding(w http.ResponseWriter, r *http.Request) {
	if s.WebFS != nil {
		if c, err := r.Cookie(sessionCookie); err == nil {
			if _, err := s.Auth.SessionUser(r.Context(), c.Value); err == nil {
				staticHandler(s.WebFS).ServeHTTP(w, r)
				return
			}
		}
	}

	d := landingData{Version: s.Info.Version, Fingerprint: s.Info.Fingerprint}
	if s.ExtensionFS != nil {
		d.Chromebook = s.info().chromebookURL()
	}
	// Commands point at the address this visitor used, which is the one
	// that is reachable from their network.
	if s.isPublic(r) {
		d.Address, d.Fingerprint = s.Info.PublicURL, "" // agents verify the public certificate instead
		if s.ExtensionFS != nil {
			d.Chromebook = d.Address + "/chromebook"
		}
		c := BuildSetupCommands(d.Address, "", "")
		d.Setup = &c
	} else if validHost.MatchString(r.Host) {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		d.Address = scheme + "://" + r.Host
		c := BuildSetupCommands(d.Address, s.Info.Fingerprint, s.Info.SPKIPin)
		if r.TLS != nil {
			c.Windows7 = s.windows7SetupCommand(d.Address) // needs the HTTPS address for --server
		}
		d.Setup = &c
	}
	var missing []string
	have := strings.Join(s.installPlatforms(), " ")
	for _, os := range []string{"Linux", "Windows"} {
		if !strings.Contains(have, strings.ToLower(os)+"-") {
			missing = append(missing, os)
		}
	}
	d.Missing = strings.Join(missing, " or ")

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	if err := landingTmpl.ExecuteTemplate(w, "landing.html.tmpl", d); err != nil {
		s.Log.Error("render landing page", "err", err)
	}
}
