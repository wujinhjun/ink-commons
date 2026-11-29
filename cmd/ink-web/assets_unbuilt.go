//go:build (linux || darwin) && !embed_web

package main

import "io/fs"

func assets() fs.FS { return nil }
