package agent

import (
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestImage(t *testing.T, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, image.NewNRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
}

func TestParseArgsSplitsTextAndAttachments(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "photo.png")
	writeTestImage(t, imgPath)

	userInput, attachments, err := ParseArgs([]string{"@" + imgPath, "what is this"})
	if err != nil {
		t.Fatalf("ParseArgs: %v", err)
	}
	if userInput != "what is this" {
		t.Fatalf("userInput = %q, want %q", userInput, "what is this")
	}
	if len(attachments) != 1 || attachments[0].Path != imgPath || attachments[0].Kind != attachmentKindImage {
		t.Fatalf("unexpected attachments: %+v", attachments)
	}
}

func TestParseArgsAttachmentPathWithSpaces(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "my photo.png")
	writeTestImage(t, imgPath)

	_, attachments, err := ParseArgs([]string{"@" + imgPath})
	if err != nil {
		t.Fatalf("ParseArgs: %v", err)
	}
	if len(attachments) != 1 || attachments[0].Path != imgPath {
		t.Fatalf("expected attachment path with spaces preserved, got %+v", attachments)
	}
}

func TestParseArgsOnlyAttachmentsYieldsEmptyText(t *testing.T) {
	dir := t.TempDir()
	audioPath := filepath.Join(dir, "clip.mp3")
	os.WriteFile(audioPath, []byte("x"), 0o644)

	userInput, attachments, err := ParseArgs([]string{"@" + audioPath})
	if err != nil {
		t.Fatal(err)
	}
	if userInput != "" {
		t.Fatalf("userInput = %q, want empty", userInput)
	}
	if len(attachments) != 1 || attachments[0].Kind != attachmentKindFile {
		t.Fatalf("unexpected attachments: %+v", attachments)
	}
}

func TestParseAttachmentUnsupportedExtension(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file.xyz")
	os.WriteFile(path, []byte("x"), 0o644)

	if _, err := ParseAttachment(path); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("expected unsupported attachment type error, got %v", err)
	}
}

func TestParseAttachmentMissingFile(t *testing.T) {
	if _, err := ParseAttachment("/nonexistent/does-not-exist.jpg"); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestParseAttachmentRejectsDirectory(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "dir.jpg")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseAttachment(sub); err == nil {
		t.Fatal("expected error for directory attachment")
	}
}

func TestAttachmentToPartImage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.png")
	writeTestImage(t, path)

	att, err := ParseAttachment(path)
	if err != nil {
		t.Fatal(err)
	}
	part, err := att.toPart()
	if err != nil {
		t.Fatal(err)
	}
	if part.Type != PartImage {
		t.Fatalf("expected PartImage, got %v", part.Type)
	}
	if !strings.HasPrefix(part.URL, "data:image/png;base64,") {
		t.Fatalf("unexpected data URI: %s", part.URL)
	}
}

func TestAttachmentToPartAudio(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.mp3")
	os.WriteFile(path, []byte("mp3data"), 0o644)

	att, err := ParseAttachment(path)
	if err != nil {
		t.Fatal(err)
	}
	part, err := att.toPart()
	if err != nil {
		t.Fatal(err)
	}
	if part.Type != PartFile || part.MediaType != "audio/mpeg" || part.Filename != "a.mp3" {
		t.Fatalf("unexpected part: %+v", part)
	}
	if !strings.HasPrefix(part.URL, "data:audio/mpeg;base64,") {
		t.Fatalf("unexpected data URI: %s", part.URL)
	}
}

func TestFilePartStoredByPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.png")
	writeTestImage(t, path)

	var msgs Messages
	if err := msgs.AppendUser("look", Attachment{Path: path, Kind: attachmentKindImage}); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(msgs)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "base64") {
		t.Fatalf("stored the data URI: %s", data)
	}
	var loaded Messages
	if err := json.Unmarshal(data, &loaded); err != nil {
		t.Fatal(err)
	}
	if loaded[0].Content[1].URL != "" {
		t.Fatal("URL survived storage")
	}

	got := loaded.loadFiles()
	if p := got[0].Content[1]; p.Type != PartImage || p.Path != path || !strings.HasPrefix(p.URL, "data:image/png;base64,") {
		t.Fatalf("loaded part = %+v", p)
	}
	if loaded[0].Content[1].URL != "" {
		t.Fatal("loadFiles changed its input")
	}

	os.Remove(path)
	if p := loaded.loadFiles()[0].Content[1]; p.Type != PartText || !strings.Contains(p.Text, path) {
		t.Fatalf("missing file part = %+v", p)
	}
}

func TestMediaToAttachmentsAcceptsPaths(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.png")
	writeTestImage(t, path)
	atts := MediaToAttachments([]string{path, "data:image/png;base64,AAAA", filepath.Join(dir, "missing.png"), "data:bad"})
	if len(atts) != 2 || atts[0].Path != path || atts[1].DataURI == "" {
		t.Fatalf("attachments = %+v", atts)
	}
}
