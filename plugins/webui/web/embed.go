// Package web holds the web UI's frontend: TypeScript sources in src, the
// vendored npm packages in vendor, and the bundle built into dist.
package web

import "embed"

// The frontend tools are declared in tools.mod to keep them out of go.mod.
//
//go:generate go tool -modfile=tools.mod tsgo -p .
//go:generate go tool -modfile=tools.mod esbuild src/main.ts src/index.html src/icon.svg --bundle --minify --format=esm --target=es2022 --platform=browser --loader:.html=copy --loader:.svg=copy --outbase=src --outdir=dist --log-level=warning
//go:embed dist
var FS embed.FS
