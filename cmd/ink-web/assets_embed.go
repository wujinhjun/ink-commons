//go:build (linux || darwin) && embed_web

package main

import (
	"io/fs"

	webassets "github.com/wujinhjun/ink-commons/web"
)

func assets() fs.FS { return webassets.Assets }
