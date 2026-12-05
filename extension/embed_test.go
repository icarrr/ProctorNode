package extension

import (
	"encoding/json"
	"io/fs"
	"testing"
)

// Every file the manifest points at must be embedded, or the zip handed to
// Chromebooks fails to load.
func TestEmbedHasManifestFiles(t *testing.T) {
	b, err := fs.ReadFile(Files, "manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Background struct {
			ServiceWorker string `json:"service_worker"`
		} `json:"background"`
		Storage struct {
			ManagedSchema string `json:"managed_schema"`
		} `json:"storage"`
		WebAccessible []struct {
			Resources []string `json:"resources"`
		} `json:"web_accessible_resources"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	want := []string{m.Background.ServiceWorker, m.Storage.ManagedSchema, "lock.html", "lock.js", "blocked.js", "update.html", "update.js", "notify.html", "notify.js", "src/selfupdate.js"}
	for _, w := range m.WebAccessible {
		want = append(want, w.Resources...)
	}
	for _, p := range want {
		if _, err := fs.Stat(Files, p); err != nil {
			t.Errorf("%s not embedded: %v", p, err)
		}
	}
}
