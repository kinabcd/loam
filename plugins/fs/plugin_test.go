package fs

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestEditToolRequiresUniqueMatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	os.WriteFile(path, []byte("foo bar foo"), 0o644)

	tool := newEditTool("")
	_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","old_string":"foo","new_string":"baz"}`))
	if err == nil || !strings.Contains(err.Error(), "not unique") {
		t.Fatalf("expected not-unique error, got %v", err)
	}
}

func TestEditToolReplaceAll(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	os.WriteFile(path, []byte("foo bar foo"), 0o644)

	tool := newEditTool("")
	_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","old_string":"foo","new_string":"baz","replace_all":true}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "baz bar baz" {
		t.Fatalf("got %q, want %q", got, "baz bar baz")
	}
}

func TestEditToolUniqueMatchSucceeds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	os.WriteFile(path, []byte("hello world"), 0o644)

	tool := newEditTool("")
	_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","old_string":"world","new_string":"there"}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "hello there" {
		t.Fatalf("got %q, want %q", got, "hello there")
	}
}

func TestEditToolNotFound(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	os.WriteFile(path, []byte("hello world"), 0o644)

	tool := newEditTool("")
	_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","old_string":"nope","new_string":"there"}`))
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not-found error, got %v", err)
	}
}

func TestWriteToolCreatesParentDirs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "sub", "f.txt")

	tool := newWriteTool("")
	_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","text":"hi","mode":"Create"}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected file to exist: %v", err)
	}
	if string(got) != "hi" {
		t.Fatalf("got %q, want %q", got, "hi")
	}
}

func TestWriteToolModes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	tool := newWriteTool("")
	run := func(mode, content string) error {
		_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","text":"`+content+`","mode":"`+mode+`"}`))
		return err
	}
	read := func() string {
		b, _ := os.ReadFile(path)
		return string(b)
	}

	if run("Override", "x") == nil || run("Append", "x") == nil {
		t.Fatal("Override/Append on missing file should fail")
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("failed writes must not create the file")
	}
	if err := run("Create", "a"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if run("Create", "b") == nil || read() != "a" {
		t.Fatalf("Create on existing file should fail without writing, got %q", read())
	}
	if err := run("Append", "b"); err != nil || read() != "a\nb" {
		t.Fatalf("Append: err=%v got %q", err, read())
	}
	if err := run("Override", "c"); err != nil || read() != "c" {
		t.Fatalf("Override: err=%v got %q", err, read())
	}
	if run("Bogus", "d") == nil {
		t.Fatal("invalid mode should fail")
	}
	os.Remove(path)
	if run("", "e") == nil {
		t.Fatal("omitted mode should fail")
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("omitted mode must not create the file")
	}
}

func TestEditToolRegexMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	os.WriteFile(path, []byte("a1 b22 c333\n"), 0o644)

	tool := newEditTool("")
	out, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","old_string":"[a-c]\\d+","new_string":"X","mode":"regex","replace_all":true}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "X X X\n" {
		t.Fatalf("got %q, want %q", got, "X X X\n")
	}
	for _, want := range []string{"Replaced 3 occurrence(s)", "line 1: 2 -> 1 chars", "line 1: 3 -> 1 chars"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
}

func TestEditToolRegexMaxLength(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	os.WriteFile(path, []byte("a1 b222\n"), 0o644)

	tool := newEditTool("")
	out, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","old_string":"[a-b]\\d+","new_string":"X","mode":"regex","replace_all":true,"max_length":3}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "X b222\n" {
		t.Fatalf("got %q, want %q", got, "X b222\n")
	}
	for _, want := range []string{"1 skipped, too long", "line 1: 2 -> 1 chars", "line 1: 4 chars, too long (max 3)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
}

func TestEditToolRegexRequiresUniqueMatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	os.WriteFile(path, []byte("a1 b2\n"), 0o644)

	tool := newEditTool("")
	_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","old_string":"[a-b]\\d","new_string":"X","mode":"regex"}`))
	if err == nil || !strings.Contains(err.Error(), "not unique") {
		t.Fatalf("expected not-unique error, got %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "a1 b2\n" {
		t.Fatalf("file should be unchanged, got %q", got)
	}
}

func TestEditToolRegexUniqueWithinMaxLength(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	os.WriteFile(path, []byte("a1 b2222\n"), 0o644)

	tool := newEditTool("")
	out, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","old_string":"[a-b]\\d+","new_string":"X","mode":"regex","max_length":3}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "X b2222\n" {
		t.Fatalf("got %q, want %q", got, "X b2222\n")
	}
	if !strings.Contains(out, "line 1: 5 chars, too long (max 3), not replaced") {
		t.Fatalf("output missing too-long report:\n%s", out)
	}
}

func TestEditToolRegexAllTooLong(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	os.WriteFile(path, []byte("a1234\n"), 0o644)

	tool := newEditTool("")
	_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","old_string":"[a-z]\\d+","new_string":"X","mode":"regex","max_length":3}`))
	if err == nil || !strings.Contains(err.Error(), "exceeded max_length") {
		t.Fatalf("expected max_length error, got %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "a1234\n" {
		t.Fatalf("file should be unchanged, got %q", got)
	}
}

func TestEditToolInvalidMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	os.WriteFile(path, []byte("hello\n"), 0o644)

	tool := newEditTool("")
	_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","old_string":"hello","new_string":"there","mode":"fuzzy"}`))
	if err == nil || !strings.Contains(err.Error(), "invalid mode") {
		t.Fatalf("expected invalid mode error, got %v", err)
	}
}

func TestGrepToolMatchesLines(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nfunc foo() {}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "sub", "b.go"), []byte("package sub\n\nfunc bar() {}\n"), 0o644)

	tool := newGrepTool(dir)
	out, err := tool.Execute(context.Background(), []byte(`{"pattern":"func (foo|bar)"}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for _, want := range []string{"a.go:3:func foo() {}", "sub/b.go:3:func bar() {}"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
}

func TestGrepToolGlobFilter(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("needle\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("needle\n"), 0o644)

	tool := newGrepTool(dir)
	out, err := tool.Execute(context.Background(), []byte(`{"pattern":"needle","glob":"**/*.go"}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(out, "a.go:1:needle") || strings.Contains(out, "a.txt") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestGrepToolSkipsBinary(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "bin.dat"), []byte{0, 1, 2, 3, 0, 5}, 0o644)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644)

	tool := newGrepTool(dir)
	out, err := tool.Execute(context.Background(), []byte(`{"pattern":"hello"}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "a.txt:1:hello" {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestGrepToolInvalidPattern(t *testing.T) {
	dir := t.TempDir()

	tool := newGrepTool(dir)
	_, err := tool.Execute(context.Background(), []byte(`{"pattern":"("}`))
	if err == nil || !strings.Contains(err.Error(), "invalid pattern") {
		t.Fatalf("expected invalid pattern error, got %v", err)
	}
}

func TestReadToolRejectsBinary(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bin.dat")
	os.WriteFile(path, []byte{0, 1, 2, 3, 0, 5}, 0o644)

	tool := newReadTool("")
	_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`"}`))
	if err == nil || !strings.Contains(err.Error(), "binary") {
		t.Fatalf("expected binary file error, got %v", err)
	}
}

func TestToolsResolveRelativePathAgainstWorkingDir(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	if _, err := newWriteTool(dir).Execute(ctx, []byte(`{"path":"sub/a.txt","text":"hello","mode":"Create"}`)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "sub", "a.txt")); err != nil || string(data) != "hello" {
		t.Fatalf("file not written under working dir: %q %v", data, err)
	}
	if _, err := newEditTool(dir).Execute(ctx, []byte(`{"path":"sub/a.txt","old_string":"hello","new_string":"bye"}`)); err != nil {
		t.Fatalf("edit: %v", err)
	}
	out, err := newReadTool(dir).Execute(ctx, []byte(`{"path":"sub/a.txt"}`))
	if err != nil || strings.TrimSpace(out) != "bye" {
		t.Fatalf("read = %q, %v", out, err)
	}
}

func TestReadToolLineNumbers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	os.WriteFile(path, []byte("a\nb\nc\nd\n"), 0o644)

	out, err := newReadTool("").Execute(context.Background(), []byte(`{"path":"`+path+`","offset":1,"limit":2,"line_numbers":true}`))
	if err != nil || out != "2\tb\n3\tc\n" {
		t.Fatalf("read = %q, %v", out, err)
	}
	out, err = newReadTool("").Execute(context.Background(), []byte(`{"path":"`+path+`","limit":1}`))
	if err != nil || out != "a\n" {
		t.Fatalf("read without line numbers = %q, %v", out, err)
	}
}

func TestEditToolLimitsReport(t *testing.T) {
	for _, mode := range []string{"plain", "regex"} {
		for _, c := range []struct {
			matches int
			lines   int
			omitted string
		}{
			{editReportLimit, editReportLimit + 1, ""},
			{editReportLimit + 7, editReportLimit + 2, "7 more match(es) not listed"},
		} {
			path := filepath.Join(t.TempDir(), "f.txt")
			os.WriteFile(path, []byte(strings.Repeat("foo\n", c.matches)), 0o644)

			out, err := newEditTool("").Execute(context.Background(), []byte(`{"path":"`+path+`","old_string":"foo","new_string":"baz","replace_all":true,"mode":"`+mode+`"}`))
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			lines := strings.Split(out, "\n")
			if len(lines) != c.lines || !strings.Contains(lines[len(lines)-1], c.omitted) {
				t.Errorf("%s, %d matches: got %d lines ending in %q", mode, c.matches, len(lines), lines[len(lines)-1])
			}
			if got, _ := os.ReadFile(path); strings.Count(string(got), "baz") != c.matches {
				t.Errorf("%s: expected all %d matches replaced", mode, c.matches)
			}
		}
	}
}

func TestReadToolRejectsLargeAudio(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.mp3")
	read := func(size int64) (string, error) {
		os.WriteFile(path, nil, 0o644)
		if err := os.Truncate(path, size); err != nil {
			t.Fatal(err)
		}
		return newReadTool("").Execute(context.Background(), []byte(`{"path":"`+path+`"}`))
	}

	if out, err := read(readAudioLimit); err != nil || !strings.HasPrefix(out, "data:audio/mpeg;base64,") {
		t.Fatalf("expected audio at the limit to be read, got err=%v", err)
	}
	if _, err := read(readAudioLimit + 1); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("expected a too-large error, got %v", err)
	}
}

func TestEditToolOverlappingMatches(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.txt")
	os.WriteFile(path, []byte("aaaaa"), 0o644)
	edit := func(args string) (string, error) {
		return newEditTool("").Execute(context.Background(), []byte(`{"path":"`+path+`",`+args+`}`))
	}

	if _, err := edit(`"old_string":"aaaa","new_string":"b"`); err == nil || !strings.Contains(err.Error(), "not unique") {
		t.Fatalf("expected overlapping matches to be ambiguous, got %v", err)
	}
	if _, err := edit(`"old_string":"","new_string":"b","replace_all":true`); err == nil || !strings.Contains(err.Error(), "required") {
		t.Fatalf("expected an empty old_string to be rejected, got %v", err)
	}
	out, err := edit(`"old_string":"aa","new_string":"b","replace_all":true`)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "bba" || !strings.Contains(out, "Replaced 2 occurrence(s)") {
		t.Fatalf("got %q, report %q", got, out)
	}
}

func TestReadToolReportsTooLongLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.txt")
	os.WriteFile(path, []byte("first\n"+strings.Repeat("x", readOutputLimit)+"\nlast\n"), 0o644)
	read := func(args string) (string, error) {
		return newReadTool("").Execute(context.Background(), []byte(`{"path":"`+path+`"`+args+`}`))
	}

	if out, err := read(""); err != nil || !strings.HasPrefix(out, "first\n") || !strings.Contains(out, "use offset=1 ") {
		t.Fatalf("expected the lines before the long one, got %q, err=%v", out, err)
	}
	_, err := read(`,"offset":1`)
	if err == nil || !strings.Contains(err.Error(), "line 2 of ") || !strings.Contains(err.Error(), "too long to read (10000 bytes); use offset=2 to skip") {
		t.Fatalf("expected a too-long error, got %v", err)
	}
	if out, err := read(`,"offset":2`); err != nil || out != "last\n" {
		t.Fatalf("expected the line after the long one, got %q, err=%v", out, err)
	}
}

func TestReadToolSkipsHugeLine(t *testing.T) {
	const huge = 5 << 20
	path := filepath.Join(t.TempDir(), "f.txt")
	os.WriteFile(path, []byte("first\n"+strings.Repeat("x", huge)+"\nlast"), 0o644)
	read := func(args string) (string, error) {
		return newReadTool("").Execute(context.Background(), []byte(`{"path":"`+path+`"`+args+`}`))
	}

	if out, err := read(""); err != nil || !strings.HasPrefix(out, "first\n") {
		t.Fatalf("expected the lines before the huge one, got %q, err=%v", out, err)
	}
	if _, err := read(`,"offset":1`); err == nil || !strings.Contains(err.Error(), "(5242880 bytes)") {
		t.Fatalf("expected a too-long error, got %v", err)
	}
	if out, err := read(`,"offset":2`); err != nil || out != "last\n" {
		t.Fatalf("expected the line after the huge one, got %q, err=%v", out, err)
	}
}

func TestReadLine(t *testing.T) {
	type line struct {
		text string
		size int
	}
	cases := []struct {
		in   string
		want []line
	}{
		{"", nil},
		{"\n", []line{{"", 0}}},
		{"a\n\nb", []line{{"a", 1}, {"", 0}, {"b", 1}}},
		{"a\r\nb\r\n", []line{{"a", 1}, {"b", 1}}},
		{"\r\n", []line{{"", 0}}},
		{"abcde\r\nx\n", []line{{"abcde", 5}, {"x", 1}}},
		{"abcdef\nx", []line{{"abcdef", 6}, {"x", 1}}},
		{strings.Repeat("a", 40) + "\nx", []line{{"aaaaaaa", 40}, {"x", 1}}},
	}
	for _, c := range cases {
		// the smallest buffer makes long lines arrive in several pieces
		r := bufio.NewReaderSize(strings.NewReader(c.in), 16)
		var got []line
		for {
			text, size, err := readLine(r, 5)
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, line{string(text), size})
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%q: got %v, want %v", c.in, got, c.want)
		}
	}
}

func TestGrepToolSearchesPastHugeLine(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "f.txt"), []byte("first\n"+strings.Repeat("x", 5<<20)+"needle\nneedle last\n"), 0o644)

	out, err := newGrepTool(dir).Execute(context.Background(), []byte(`{"pattern":"needle"}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	lines := strings.Split(out, "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "f.txt:2:xxx") || len(lines[0]) > 400 || lines[1] != "f.txt:3:needle last" {
		t.Fatalf("got %d lines: %.500q", len(lines), out)
	}
}

func BenchmarkGrepTool(b *testing.B) {
	dir := b.TempDir()
	content := []byte(strings.Repeat("some ordinary line of source code here\n", 50000))
	for i := range 20 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.txt", i)), content, 0o644); err != nil {
			b.Fatal(err)
		}
	}
	tool := newGrepTool(dir)
	b.SetBytes(int64(20 * len(content)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := tool.Execute(context.Background(), []byte(`{"pattern":"nothing"}`)); err != nil {
			b.Fatal(err)
		}
	}
}
