package fs

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/internal/media"
)

// NewPlugin returns a Plugin exposing the "read", "write", "edit" and "grep"
// tools; relative paths are resolved against workingDir and auto-executed with no confirmation.
func NewPlugin(workingDir string) *agent.Plugin {
	return &agent.Plugin{
		Tools: func() []agent.Tool {
			return []agent.Tool{newReadTool(workingDir), newWriteTool(workingDir), newEditTool(workingDir), newGrepTool(workingDir)}
		},
	}
}

func isBinaryFile(f *os.File) (bool, error) {
	buf := make([]byte, 512)
	n, err := f.Read(buf)
	if err != nil && err != io.EOF {
		return false, err
	}
	return bytes.IndexByte(buf[:n], 0) != -1, nil
}

// readLine reads the next line without its line ending, or returns io.EOF
// when there is none. A line longer than maxLen is cut, but always to more
// than maxLen bytes.
//   - size: the line's full length in bytes
func readLine(r *bufio.Reader, maxLen int) (line []byte, size int, err error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		size += len(frag)
		// room for a line ending after a line of maxLen
		buf = append(buf, frag[:min(len(frag), maxLen+2-len(buf))]...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil && (err != io.EOF || size == 0) {
			return nil, 0, err
		}
		if err == nil {
			size--
		}
		break
	}
	if len(buf) > size {
		buf = buf[:size]
		if size > 0 && buf[size-1] == '\r' {
			size--
			buf = buf[:size]
		}
	}
	return buf, size, nil
}

type readInput struct {
	Path        string `json:"path" jsonschema:"description=Path to the file to read (relative paths are resolved against the working directory)"`
	Offset      int    `json:"offset,omitempty" jsonschema:"description=Number of lines to skip before reading (0 = start from the beginning)"`
	Limit       int    `json:"limit,omitempty" jsonschema:"description=Maximum number of lines to read"`
	LineNumbers bool   `json:"line_numbers,omitempty" jsonschema:"description=Prefix each line with its 1-based line number and a tab"`
}

const (
	// readOutputLimit 為單次 read 輸出的總位元組上限，超過時需用 offset 分段讀取。
	readOutputLimit = 10000
	// readAudioLimit 為 read 可讀取的音訊檔大小上限（位元組）。
	readAudioLimit = 10 << 20
	// editReportLimit 為 edit 結果最多列出的匹配數。
	editReportLimit = 50
)

func newReadTool(workingDir string) agent.Tool {
	tool := agent.NewTool("read", "Read the contents of a file. Supports text files, images, and audio (returned as base64). Binary files are not supported.", "📖",
		func(ctx context.Context, in readInput) (string, error) {
			in.Path = resolveBase(workingDir, in.Path)
			if _, kind := media.MediaTypeForExt(strings.ToLower(filepath.Ext(in.Path))); kind != media.KindUnknown {
				if kind == media.KindAudio {
					info, err := os.Stat(in.Path)
					if err != nil {
						return "", fmt.Errorf("failed to read %s: %w", in.Path, err)
					}
					if info.Size() > readAudioLimit {
						return "", fmt.Errorf("audio file %s is too large to read: %d bytes (max %d); split or compress it first", in.Path, info.Size(), readAudioLimit)
					}
				}
				dataURI, err := media.LocalFileAsBase64(in.Path)
				if err != nil {
					return "", fmt.Errorf("failed to read %s: %w", in.Path, err)
				}
				return dataURI, nil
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
			r := bufio.NewReaderSize(f, 64*1024)
			lineNum := 0
			for limit > 0 {
				text, size, err := readLine(r, readOutputLimit)
				if err == io.EOF {
					break
				}
				if err != nil {
					return "", fmt.Errorf("failed to read %s: %w", in.Path, err)
				}
				lineNum++
				if offset > 0 {
					offset--
					continue
				}
				line := string(text)
				if in.LineNumbers {
					line = strconv.Itoa(lineNum) + "\t" + line
				}
				if s.Len()+len(line)+1 > readOutputLimit {
					if s.Len() == 0 {
						return "", fmt.Errorf("line %d of %s is too long to read (%d bytes); use offset=%d to skip it, or another tool to read part of it", lineNum, in.Path, size, lineNum)
					}
					fmt.Fprintf(s, "...[output truncated at line %d; use offset=%d to continue reading]\n", lineNum-1, lineNum-1)
					return s.String(), nil
				}
				s.WriteString(line)
				s.WriteString("\n")
				limit--
			}
			return s.String(), nil
		})
	tool.ResolveInput = agent.ResolveInputThen("read", func(ctx context.Context, in readInput) (string, error) {
		return in.Path, nil
	})
	return tool
}

type writeInput struct {
	Mode string `json:"mode" jsonschema:"description=Create: new file (fails if it exists); Override: replace an existing file (fails if missing); Append: add to the end of an existing file (fails if missing), enum=Create|Override|Append"`
	Path string `json:"path" jsonschema:"description=Path to the file to write (relative or absolute)"`
	Text string `json:"text" jsonschema:"description=Text to write to the file"`
}

func newWriteTool(workingDir string) agent.Tool {
	tool := agent.NewTool("write", "Write text to a file. mode is required: Create makes a new file (and any parent directories) and fails if it already exists; Override replaces an existing file and fails if it does not exist; Append adds to the end of an existing file and fails if it does not exist.", "📝",
		func(ctx context.Context, in writeInput) (string, error) {
			if in.Path == "" {
				return "", fmt.Errorf("path is required")
			}
			in.Path = resolveBase(workingDir, in.Path)
			switch in.Mode {
			case "Create":
				if err := os.MkdirAll(filepath.Dir(in.Path), 0o755); err != nil {
					return "", fmt.Errorf("failed to create directory for %s: %w", in.Path, err)
				}
				f, err := os.OpenFile(in.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
				if err != nil {
					if errors.Is(err, os.ErrExist) {
						return "", fmt.Errorf("%s already exists; to replace it, call write again with \"mode\": \"Override\" (or \"mode\": \"Append\" to add to the end)", in.Path)
					}
					return "", fmt.Errorf("failed to create %s: %w", in.Path, err)
				}
				defer f.Close()
				if _, err := f.WriteString(in.Text); err != nil {
					return "", fmt.Errorf("failed to write %s: %w", in.Path, err)
				}
				return fmt.Sprintf("Created %s with %d bytes", in.Path, len(in.Text)), nil
			case "Override":
				f, err := openExisting(in.Path, os.O_WRONLY|os.O_TRUNC)
				if err != nil {
					return "", err
				}
				defer f.Close()
				if _, err := f.WriteString(in.Text); err != nil {
					return "", fmt.Errorf("failed to write %s: %w", in.Path, err)
				}
				return fmt.Sprintf("Overwrote %s with %d bytes", in.Path, len(in.Text)), nil
			case "Append":
				f, err := openExisting(in.Path, os.O_RDWR)
				if err != nil {
					return "", err
				}
				defer f.Close()
				if size, err := f.Seek(0, io.SeekEnd); err != nil {
					return "", err
				} else if size > 0 {
					if _, err := f.Seek(size-1, io.SeekStart); err != nil {
						return "", err
					}
					var last [1]byte
					if _, err := f.Read(last[:]); err != nil {
						return "", err
					}
					if last[0] != '\n' {
						if _, err := f.WriteString("\n"); err != nil {
							return "", fmt.Errorf("failed to write %s: %w", in.Path, err)
						}
					}
				}
				if _, err := f.WriteString(in.Text); err != nil {
					return "", fmt.Errorf("failed to write %s: %w", in.Path, err)
				}
				return fmt.Sprintf("Appended %d bytes to %s", len(in.Text), in.Path), nil
			case "":
				return "", fmt.Errorf("mode is required: call write again with \"mode\" set to \"Create\" (new file), \"Override\" (replace an existing file) or \"Append\" (add to the end)")
			default:
				return "", fmt.Errorf("invalid mode %q: must be \"Create\", \"Override\" or \"Append\"", in.Mode)
			}
		})
	tool.ResolveInput = agent.ResolveInputThen("write", func(ctx context.Context, in writeInput) (string, error) {
		return in.Path, nil
	})
	return tool
}

// openExisting opens an existing file and fails if it does not exist.
func openExisting(path string, flag int) (*os.File, error) {
	f, err := os.OpenFile(path, flag, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s does not exist; to create it, call write again with \"mode\": \"Create\"", path)
		}
		return nil, fmt.Errorf("failed to open %s: %w", path, err)
	}
	return f, nil
}

type editInput struct {
	Path       string `json:"path" jsonschema:"description=Path to the file to edit (relative paths are resolved against the working directory)"`
	OldString  string `json:"old_string" jsonschema:"description=Text to find and replace; exact text in plain mode and regular expression in regex mode"`
	NewString  string `json:"new_string" jsonschema:"description=Replacement text"`
	ReplaceAll bool   `json:"replace_all,omitempty" jsonschema:"description=Replace all occurrences instead of requiring exactly one match"`
	Mode       string `json:"mode,omitempty" jsonschema:"description=Search mode for old_string: plain (default) or regex, enum=plain|regex"`
	MaxLength  int    `json:"max_length,omitempty" jsonschema:"description=Regex mode only: matches longer than this many characters are not replaced but reported"`
}

func lineAt(content string, offset int) int {
	return strings.Count(content[:offset], "\n") + 1
}

func newEditTool(workingDir string) agent.Tool {
	tool := agent.NewTool("edit", "Replace text in a file. old_string must match exactly once unless replace_all is set; in regex mode old_string is a regular expression and matches longer than max_length are skipped but reported.", "✏️",
		func(ctx context.Context, in editInput) (string, error) {
			in.Path = resolveBase(workingDir, in.Path)
			data, err := os.ReadFile(in.Path)
			if err != nil {
				return "", fmt.Errorf("failed to open %s: %w", in.Path, err)
			}
			content := string(data)

			var updated string
			var report []string
			switch in.Mode {
			case "regex":
				updated, report, err = editRegex(content, in)
			case "", "plain":
				updated, report, err = editPlain(content, in)
			default:
				return "", fmt.Errorf("invalid mode %q: must be plain or regex", in.Mode)
			}
			if err != nil {
				return "", err
			}
			if err := os.WriteFile(in.Path, []byte(updated), 0o644); err != nil {
				return "", fmt.Errorf("failed to write %s: %w", in.Path, err)
			}
			return formatEditReport(report), nil
		})
	tool.ResolveInput = agent.ResolveInputThen("edit", func(ctx context.Context, in editInput) (string, error) {
		return in.Path, nil
	})
	return tool
}

// formatEditReport joins an edit's report, a summary line followed by one
// line per match, listing at most editReportLimit matches.
func formatEditReport(report []string) string {
	if omitted := len(report) - 1 - editReportLimit; omitted > 0 {
		report = append(report[:1+editReportLimit:1+editReportLimit], fmt.Sprintf("...[%d more match(es) not listed]", omitted))
	}
	return strings.Join(report, "\n")
}

func editPlain(content string, in editInput) (string, []string, error) {
	if in.OldString == "" {
		return "", nil, fmt.Errorf("old_string is required")
	}
	if in.OldString == in.NewString {
		return "", nil, fmt.Errorf("old_string and new_string must differ")
	}
	// overlapping matches make a single replacement ambiguous, but cannot all
	// be replaced
	advance := 1
	if in.ReplaceAll {
		advance = len(in.OldString)
	}
	var starts []int
	for i := 0; ; {
		idx := strings.Index(content[i:], in.OldString)
		if idx < 0 {
			break
		}
		starts = append(starts, i+idx)
		i += idx + advance
	}
	if len(starts) == 0 {
		return "", nil, fmt.Errorf("old_string not found in %s", in.Path)
	}
	if !in.ReplaceAll && len(starts) > 1 {
		return "", nil, fmt.Errorf("old_string is not unique in %s: %d matches found; pass replace_all=true or provide more surrounding context", in.Path, len(starts))
	}
	count := len(starts)
	if !in.ReplaceAll {
		count = 1
	}

	var b strings.Builder
	report := make([]string, 0, count+1)
	last := 0
	for _, start := range starts[:count] {
		b.WriteString(content[last:start])
		b.WriteString(in.NewString)
		report = append(report, fmt.Sprintf("line %d: %d -> %d chars", lineAt(content, start), len(in.OldString), len(in.NewString)))
		last = start + len(in.OldString)
	}
	b.WriteString(content[last:])
	report = append([]string{fmt.Sprintf("Replaced %d occurrence(s) in %s:", count, in.Path)}, report...)
	return b.String(), report, nil
}

func editRegex(content string, in editInput) (string, []string, error) {
	re, err := regexp.Compile(in.OldString)
	if err != nil {
		return "", nil, fmt.Errorf("invalid regex: %w", err)
	}
	matches := re.FindAllStringIndex(content, -1)
	if len(matches) == 0 {
		return "", nil, fmt.Errorf("old_string not found in %s", in.Path)
	}

	// eligible marks matches within max_length; the uniqueness rule applies
	// to these, so too-long matches don't block a unique short one.
	eligible := make([]bool, len(matches))
	eligibleCount := 0
	for i, m := range matches {
		if in.MaxLength > 0 && m[1]-m[0] > in.MaxLength {
			continue
		}
		eligible[i] = true
		eligibleCount++
	}
	if !in.ReplaceAll {
		if eligibleCount == 0 {
			return "", nil, fmt.Errorf("no matches replaced in %s: all %d match(es) exceeded max_length %d", in.Path, len(matches), in.MaxLength)
		}
		if eligibleCount > 1 {
			return "", nil, fmt.Errorf("old_string is not unique in %s: %d match(es) within max_length; pass replace_all=true or provide more surrounding context", in.Path, eligibleCount)
		}
	}

	var b strings.Builder
	report := make([]string, 0, len(matches)+1)
	last := 0
	replaced, skipped := 0, 0
	for i, m := range matches {
		start, end := m[0], m[1]
		if !eligible[i] {
			report = append(report, fmt.Sprintf("line %d: %d chars, too long (max %d), not replaced", lineAt(content, start), end-start, in.MaxLength))
			skipped++
			continue
		}
		b.WriteString(content[last:start])
		b.WriteString(in.NewString)
		report = append(report, fmt.Sprintf("line %d: %d -> %d chars", lineAt(content, start), end-start, len(in.NewString)))
		last = end
		replaced++
	}
	if replaced == 0 {
		return "", nil, fmt.Errorf("no matches replaced in %s: all %d match(es) exceeded max_length %d", in.Path, skipped, in.MaxLength)
	}
	b.WriteString(content[last:])

	summary := fmt.Sprintf("Replaced %d occurrence(s) in %s:", replaced, in.Path)
	if skipped > 0 {
		summary = fmt.Sprintf("Replaced %d occurrence(s) in %s (%d skipped, too long):", replaced, in.Path, skipped)
	}
	report = append([]string{summary}, report...)
	return b.String(), report, nil
}
