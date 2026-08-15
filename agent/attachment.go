package agent

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zendev-sh/goai/provider"
)

// Attachment is a single @file reference parsed from CLI arguments (see spec
// 7.6), to be turned into a multi-modal provider.Part when the round's user
// message is built.
type Attachment struct {
	Path      string
	MediaType string // e.g. "image/jpeg", "audio/mpeg"; derived from the file extension
	Kind      string // "image" or "file", maps to provider.PartImage / provider.PartFile
}

const (
	attachmentKindImage = "image"
	attachmentKindFile  = "file"
)

var imageExtensions = map[string]string{
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".png":  "image/png",
	".gif":  "image/gif",
	".webp": "image/webp",
}

var audioExtensions = map[string]string{
	".mp3":  "audio/mpeg",
	".wav":  "audio/wav",
	".ogg":  "audio/ogg",
	".m4a":  "audio/mp4",
	".flac": "audio/flac",
	".aac":  "audio/aac",
	".wma":  "audio/x-ms-wma",
}

// ParseArgs splits CLI positional arguments into a text prompt and a list of
// @file attachments (see spec 7.6). Arguments beginning with "@" are treated
// as attachments (the rest of the argument, verbatim, is the file path);
// everything else is joined with spaces, in order, to form userInput.
//
// Each attachment is validated eagerly (extension recognized, file exists,
// readable, not a directory) so that CLI callers can fail fast before any
// LLM call is made.
func ParseArgs(args []string) (userInput string, attachments []Attachment, err error) {
	var textParts []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "@") {
			path := arg[1:]
			att, err := ParseAttachment(path)
			if err != nil {
				return "", nil, err
			}
			attachments = append(attachments, att)
			continue
		}
		textParts = append(textParts, arg)
	}
	return strings.Join(textParts, " "), attachments, nil
}

// ParseAttachment validates a single @file path: its extension must be a
// recognized image or audio type, and the file must exist, be readable, and
// not be a directory.
func ParseAttachment(path string) (Attachment, error) {
	ext := strings.ToLower(filepath.Ext(path))
	var kind, mediaType string
	if mt, ok := imageExtensions[ext]; ok {
		kind, mediaType = attachmentKindImage, mt
	} else if mt, ok := audioExtensions[ext]; ok {
		kind, mediaType = attachmentKindFile, mt
	} else {
		return Attachment{}, fmt.Errorf("unsupported attachment type: %s", path)
	}

	info, err := os.Stat(path)
	if err != nil {
		return Attachment{}, fmt.Errorf("cannot read attachment %s: %w", path, err)
	}
	if info.IsDir() {
		return Attachment{}, fmt.Errorf("cannot read attachment %s: is a directory", path)
	}

	return Attachment{Path: path, MediaType: mediaType, Kind: kind}, nil
}

// toPart reads the attachment's file contents and builds the corresponding
// multi-modal provider.Part (see spec 3.1 / 7.6).
func (a Attachment) toPart() (provider.Part, error) {
	data, err := os.ReadFile(a.Path)
	if err != nil {
		return provider.Part{}, fmt.Errorf("cannot read attachment %s: %w", a.Path, err)
	}
	dataURI := "data:" + a.MediaType + ";base64," + base64.StdEncoding.EncodeToString(data)

	switch a.Kind {
	case attachmentKindImage:
		return provider.Part{Type: provider.PartImage, URL: dataURI}, nil
	default:
		return provider.Part{
			Type:      provider.PartFile,
			MediaType: a.MediaType,
			Filename:  filepath.Base(a.Path),
			URL:       dataURI,
		}, nil
	}
}
