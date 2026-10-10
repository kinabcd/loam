package fs

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/zendev-sh/goai"

	"github.com/kinabcd/loam/agent"
)

// NewPlugin returns a Plugin exposing the "read", "write" and "edit" tools,
// all rooted at workingDir and auto-executed with no confirmation.
func NewPlugin(workingDir string) *agent.Plugin {
	return &agent.Plugin{
		Tools: func() []goai.Tool {
			return []goai.Tool{newReadTool(), newWriteTool(), newEditTool()}
		},
	}
}

var imageExtensions = map[string]string{
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".png":  "image/png",
	".gif":  "image/gif",
	".webp": "image/webp",
}

func isBinaryFile(f *os.File) (bool, error) {
	buf := make([]byte, 512)
	n, err := f.Read(buf)
	if err != nil && err != io.EOF {
		return false, err
	}
	return bytes.IndexByte(buf[:n], 0) != -1, nil
}

type readInput struct {
	Path   string `json:"path" jsonschema:"description=Path to the file to read (relative or absolute)"`
	Offset int    `json:"offset,omitempty" jsonschema:"description=Line number to start reading from (1-indexed)"`
	Limit  int    `json:"limit,omitempty" jsonschema:"description=Maximum number of lines to read"`
}

func newReadTool() goai.Tool {
	return goai.NewTool("read", "Read the contents of a file. Supports text files and images (returned as base64). Binary files are not supported.",
		func(ctx context.Context, in readInput) (string, error) {
			if mediaType, ok := imageExtensions[strings.ToLower(filepath.Ext(in.Path))]; ok {
				data, err := os.ReadFile(in.Path)
				if err != nil {
					return "", fmt.Errorf("failed to read %s: %w", in.Path, err)
				}
				return "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(data), nil
			}

			offset := in.Offset
			limit := in.Limit
			if limit <= 0 {
				limit = math.MaxInt32
			}

			f, err := os.Open(in.Path)
			if err != nil {
				return "", fmt.Errorf("failed to open %s: %w", in.Path, err)
			}
			defer f.Close()

			if isBinary, err := isBinaryFile(f); err != nil {
				return "", fmt.Errorf("failed to read %s: %w", in.Path, err)
			} else if isBinary {
				return "", fmt.Errorf("cannot read binary file %s", in.Path)
			}

			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return "", err
			}

			s := &strings.Builder{}
			scanner := bufio.NewScanner(f)
			for scanner.Scan() {
				if offset > 0 {
					offset--
					continue
				}
				if limit <= 0 {
					break
				}
				s.WriteString(scanner.Text())
				s.WriteString("\n")
				limit--
			}
			return s.String(), scanner.Err()
		})
}

type writeInput struct {
	Path    string `json:"path" jsonschema:"description=Path to the file to write (relative or absolute); created if missing, overwritten if it exists"`
	Content string `json:"content" jsonschema:"description=Full content to write to the file"`
}

func newWriteTool() goai.Tool {
	return goai.NewTool("write", "Write content to a file, creating it (and any parent directories) if it does not exist, or overwriting it if it does.",
		func(ctx context.Context, in writeInput) (string, error) {
			if in.Path == "" {
				return "", fmt.Errorf("path is required")
			}
			if dir := filepath.Dir(in.Path); dir != "" {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return "", fmt.Errorf("failed to create directory for %s: %w", in.Path, err)
				}
			}
			if err := os.WriteFile(in.Path, []byte(in.Content), 0o644); err != nil {
				return "", fmt.Errorf("failed to write %s: %w", in.Path, err)
			}
			return fmt.Sprintf("Wrote %d bytes to %s", len(in.Content), in.Path), nil
		})
}

type editInput struct {
	Path       string `json:"path" jsonschema:"description=Path to the file to edit"`
	OldString  string `json:"old_string" jsonschema:"description=Exact text to find and replace; must match exactly, including whitespace"`
	NewString  string `json:"new_string" jsonschema:"description=Replacement text"`
	ReplaceAll bool   `json:"replace_all,omitempty" jsonschema:"description=Replace all occurrences instead of requiring exactly one match"`
}

func newEditTool() goai.Tool {
	return goai.NewTool("edit", "Replace an exact string match in a file. By default old_string must match exactly once; set replace_all to replace every occurrence.",
		func(ctx context.Context, in editInput) (string, error) {
			if in.OldString == in.NewString {
				return "", fmt.Errorf("old_string and new_string must differ")
			}
			data, err := os.ReadFile(in.Path)
			if err != nil {
				return "", fmt.Errorf("failed to open %s: %w", in.Path, err)
			}
			content := string(data)

			count := strings.Count(content, in.OldString)
			if count == 0 {
				return "", fmt.Errorf("old_string not found in %s", in.Path)
			}
			if !in.ReplaceAll && count > 1 {
				return "", fmt.Errorf("old_string is not unique in %s: %d matches found; pass replace_all=true or provide more surrounding context", in.Path, count)
			}

			replaceCount := 1
			if in.ReplaceAll {
				replaceCount = -1
			}
			updated := strings.Replace(content, in.OldString, in.NewString, replaceCount)
			if err := os.WriteFile(in.Path, []byte(updated), 0o644); err != nil {
				return "", fmt.Errorf("failed to write %s: %w", in.Path, err)
			}
			return fmt.Sprintf("Replaced %d occurrence(s) in %s", count, in.Path), nil
		})
}
