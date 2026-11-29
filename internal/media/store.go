package media

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Dir is where an agent keeps the files sent in its conversations, as an
// absolute path.
func Dir(loamPath string) (string, error) {
	return filepath.Abs(filepath.Join(loamPath, "media"))
}

// Create creates a new file in dir named after name (its base name only,
// prefixed with the current time), numbering the name when it is taken.
// dir is created when missing.
func Create(dir, name string) (*os.File, string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, "", err
	}
	name = time.Now().Format("20060102-150405-") + safeName(name)
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; ; i++ {
		n := name
		if i > 0 {
			n = fmt.Sprintf("%s-%d%s", stem, i, ext)
		}
		path := filepath.Join(dir, n)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return f, path, err
	}
}

// Save copies r into a new file created by Create and returns its path. The
// file is removed when copying fails.
func Save(dir, name string, r io.Reader) (string, error) {
	f, path, err := Create(dir, name)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

// safeName turns a client-supplied file name into a base name that stays in
// its directory.
func safeName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.TrimLeft(name, ".")
	if name == "" || name == "/" {
		name = "file"
	}
	return name
}

// IsImage reports whether path has the extension of an image type that can
// be attached to a message.
func IsImage(path string) bool {
	_, ok := ImageExtensions[strings.ToLower(filepath.Ext(path))]
	return ok
}
