package webui

import (
	"io/fs"

	"github.com/kinabcd/loam/plugins/webui/web"
)

// webRoot serves the built frontend from /.
var webRoot = mustSub(web.FS, "dist")

func mustSub(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(err)
	}
	return sub
}
