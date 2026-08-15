package agent

import (
	"bufio"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/zendev-sh/goai"
)

// NewSearchPlugin returns a Plugin exposing the "glob" and "grep" tools (see
// spec 5), both rooted at workingDir and auto-executed with no confirmation.
func NewSearchPlugin(workingDir string) *Plugin {
	return &Plugin{
		Tools: func() []goai.Tool {
			return []goai.Tool{newGlobTool(workingDir), newGrepTool(workingDir)}
		},
	}
}

const searchResultLimit = 500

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

type globInput struct {
	Pattern string `json:"pattern" jsonschema:"description=Glob pattern to match file paths against, e.g. \"**/*.go\" or \"src/*.ts\""`
	Path    string `json:"path,omitempty" jsonschema:"description=Base directory to search from (default: the tool's working directory)"`
}

func newGlobTool(workingDir string) goai.Tool {
	return goai.NewTool("glob", "List files whose relative path matches a glob pattern (supports * ? [...] and ** for recursive matching).",
		func(ctx context.Context, in globInput) (string, error) {
			if in.Pattern == "" {
				return "", fmt.Errorf("pattern is required")
			}
			base := resolveBase(workingDir, in.Path)

			var matches []string
			err := walkFiles(base, func(rel string, d fs.DirEntry) error {
				if matchGlob(in.Pattern, rel) {
					matches = append(matches, rel)
				}
				return nil
			})
			if err != nil {
				return "", fmt.Errorf("failed to search %s: %w", base, err)
			}

			sort.Strings(matches)
			truncatedNote := ""
			if len(matches) > searchResultLimit {
				truncatedNote = fmt.Sprintf("\n...[%d more matches truncated]", len(matches)-searchResultLimit)
				matches = matches[:searchResultLimit]
			}
			return strings.Join(matches, "\n") + truncatedNote, nil
		})
}

type grepInput struct {
	Pattern string `json:"pattern" jsonschema:"description=Regular expression to search for in file contents"`
	Path    string `json:"path,omitempty" jsonschema:"description=Base directory to search from (default: the tool's working directory)"`
	Glob    string `json:"glob,omitempty" jsonschema:"description=Optional glob pattern to filter which filenames are searched, same syntax as the glob tool"`
}

func newGrepTool(workingDir string) goai.Tool {
	return goai.NewTool("grep", "Search file contents for a regular expression, returning matching lines as file:line:content.",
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
			err = walkFiles(base, func(rel string, d fs.DirEntry) error {
				if len(results) > searchResultLimit {
					return nil
				}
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
				if _, err := f.Seek(0, 0); err != nil {
					return nil
				}
				scanner := bufio.NewScanner(f)
				lineNum := 0
				for scanner.Scan() {
					lineNum++
					if re.MatchString(scanner.Text()) {
						results = append(results, fmt.Sprintf("%s:%d:%s", rel, lineNum, scanner.Text()))
						if len(results) > searchResultLimit {
							break
						}
					}
				}
				return nil
			})
			if err != nil {
				return "", fmt.Errorf("failed to search %s: %w", base, err)
			}

			truncatedNote := ""
			if len(results) > searchResultLimit {
				truncatedNote = fmt.Sprintf("\n...[more matches truncated]")
				results = results[:searchResultLimit]
			}
			return strings.Join(results, "\n") + truncatedNote, nil
		})
}
