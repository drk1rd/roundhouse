// Package web embeds the built dashboard (web/dist, made by `npm run build`).
// The directory always holds a .keep file, so the Go build works before the
// dashboard is built; the server then shows a "not built" page.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist is the built dashboard, rooted at dist/.
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
