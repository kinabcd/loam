package fs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/kinabcd/loam/agent"
)

const (
	searchResultLimit = 500
	// searchOutputLimit 為 grep 輸出的總位元組上限，避免撐爆上下文。
	searchOutputLimit = 20000
	// searchLineLimit 為單行輸出的位元組上限（例如 minified 檔案的超長行）。
	searchLineLimit = 300
	// searchLineMaxLen 為單行搜尋的位元組上限，超過的部分不搜尋。
	searchLineMaxLen = 64 << 20
)

var errSearchFull = errors.New("search result limit reached")

func truncateLine(s string) string {
	if len(s) <= searchLineLimit {
		return s
	}
	cut := searchLineLimit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("...[%d bytes truncated]", len(s)-cut)
}

// matchGlobSegments matches path segments against pattern segments, where a
// "**" pattern segment matches zero or more path segments and every other
// segment is matched with filepath.Match (supporting *, ?, [...]).
func matchGlobSegments(patternSegs, pathSegs []string) bool {
	if len(patternSegs) == 0 {
		return len(pathSegs) == 0
	}
	if patternSegs[0] == "**" {
		if matchGlobSegments(patternSegs[1:], pathSegs) {
			return true
		}
		if len(pathSegs) == 0 {
			return false
		}
		return matchGlobSegments(patternSegs, pathSegs[1:])
	}
	if len(pathSegs) == 0 {
		return false
	}
	ok, err := filepath.Match(patternSegs[0], pathSegs[0])
	if err != nil || !ok {
		return false
	}
	return matchGlobSegments(patternSegs[1:], pathSegs[1:])
}

func matchGlob(pattern, relPath string) bool {
	return matchGlobSegments(strings.Split(pattern, "/"), strings.Split(relPath, "/"))
}

func resolveBase(workingDir, path string) string {
	if path == "" {
		return workingDir
	}
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(workingDir, path)
}

func walkFiles(base string, fn func(relPath string, d fs.DirEntry) error) error {
	return filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(base, path)
		if err != nil {
			return nil
		}
		return fn(filepath.ToSlash(rel), d)
	})
}

type grepInput struct {
	Pattern string `json:"pattern" jsonschema:"description=Regular expression to search for in file contents"`
	Path    string `json:"path,omitempty" jsonschema:"description=Base directory to search from (relative or absolute; default: the working directory)"`
	Glob    string `json:"glob,omitempty" jsonschema:"description=Optional glob pattern to filter which files are searched; matched against the path relative to the base directory. Empty (default) searches all files. * matches files in the base directory only; */*.go matches exactly one level deep; **/*.go matches all levels"`
}

func newGrepTool(workingDir string) agent.Tool {
	tool := agent.NewTool("grep", "Search file contents for a regular expression, returning matching lines as file:line:content. Skips binary files and .git directories.", "🔍",
		func(ctx context.Context, in grepInput) (string, error) {
			if in.Pattern == "" {
				return "", fmt.Errorf("pattern is required")
			}
			re, err := regexp.Compile(in.Pattern)
			if err != nil {
				return "", fmt.Errorf("invalid pattern: %w", err)
			}
			base := resolveBase(workingDir, in.Path)

			var results []string
			size := 0
			full := false
			err = walkFiles(base, func(rel string, d fs.DirEntry) error {
				if in.Glob != "" && !matchGlob(in.Glob, rel) {
					return nil
				}
				f, err := os.Open(filepath.Join(base, rel))
				if err != nil {
					return nil
				}
				defer f.Close()
				if isBinary, err := isBinaryFile(f); err != nil || isBinary {
					return nil
				}
				if _, err := f.Seek(0, io.SeekStart); err != nil {
					return nil
				}
				r := bufio.NewReaderSize(f, 64*1024)
				for lineNum := 1; ; lineNum++ {
					text, _, err := readLine(r, searchLineMaxLen)
					if err != nil {
						// 讀完或讀取錯誤都只結束該檔案，不中止整個搜尋。
						return nil
					}
					if !re.Match(text) {
						continue
					}
					line := fmt.Sprintf("%s:%d:%s", rel, lineNum, truncateLine(string(text)))
					if len(results) >= searchResultLimit || size+len(line) > searchOutputLimit {
						full = true
						return errSearchFull
					}
					results = append(results, line)
					size += len(line) + 1
				}
			})
			if err != nil && !errors.Is(err, errSearchFull) {
				return "", fmt.Errorf("failed to search %s: %w", base, err)
			}

			truncatedNote := ""
			if full {
				truncatedNote = "\n...[results truncated; narrow the pattern, path or glob]"
			}
			return strings.Join(results, "\n") + truncatedNote, nil
		})
	tool.ResolveInput = agent.ResolveInputThen("grep", func(ctx context.Context, in grepInput) (string, error) {
		return in.Pattern, nil
	})
	return tool
}
