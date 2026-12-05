// Package extension embeds the ChromeOS agent extension, so the console can
// hand out a preconfigured copy at /install/chromebook.zip.
package extension

import "embed"

// Files holds the extension as it is loaded into Chrome (no tests, no docs).
//
//go:embed manifest.json managed_schema.json lock.html lock.js blocked.html blocked.js update.html update.js notify.html notify.js keepalive.html keepalive.js src
var Files embed.FS
