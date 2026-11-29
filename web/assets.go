//go:build (linux || darwin) && embed_web

package webassets

import (
	"embed"
	"io/fs"
)

//go:embed dist
var embedded embed.FS

var Assets, _ = fs.Sub(embedded, "dist")
