package webui

import (
	"embed"
	"io/fs"
)

// webFS holds the static web assets (index.html and the vendored
// Alpine.js).
//
//go:embed web/*
var webFS embed.FS

// webRoot is webFS rooted at web/ so the assets are served from /.
var webRoot = mustSub(webFS, "web")

func mustSub(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(err)
	}
	return sub
}
