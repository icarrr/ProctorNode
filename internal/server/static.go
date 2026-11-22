package server

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
)

const notBuiltPage = `<!doctype html><meta charset="utf-8"><title>ProctorNode</title>
<body style="font-family:system-ui;padding:2rem"><h1>ProctorNode console is running</h1>
<p>The web UI is not built into this binary. Run <code>make web</code> and rebuild.</p></body>`

// staticHandler serves the built SPA. Unknown paths fall back to index.html
// so client-side routes survive a reload. Hashed assets are cached forever.
func staticHandler(root fs.FS) http.Handler {
	fileServer := http.FileServerFS(root)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		if _, err := fs.Stat(root, p); err != nil {
			p = "index.html"
		}
		if _, err := fs.Stat(root, "index.html"); err != nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(notBuiltPage))
			return
		}
		if strings.HasPrefix(p, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/" + p
		if p == "index.html" {
			r2.URL.Path = "/" // FileServer redirects explicit /index.html
		}
		fileServer.ServeHTTP(w, r2)
	})
}
