package agent

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/kinabcd/loam/internal/media"

	"github.com/zendev-sh/goai/provider"
)

// Attachment is a multi-modal input turned into a provider.Part when the
// round's user message is built. Exactly one of Path or DataURI is set.
type Attachment struct {
	Path      string
	DataURI   string // pre-built "data:<mediatype>;base64,..."; takes priority over Path when set
	MediaType string // e.g. "image/jpeg", "audio/mpeg"; derived from the file extension
	Kind      string // "image" or "file", maps to provider.PartImage / provider.PartFile
}

const (
	attachmentKindImage = "image"
	attachmentKindFile  = "file"
)

// ParseArgs splits CLI positional arguments into a text prompt and a list of
// @file attachments. Arguments beginning with "@" are treated as attachments
// (the rest of the argument, verbatim, is the file path); the rest form the prompt.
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

// ParseAttachment reads a single @file path into an Attachment. The file's
// extension must be a recognized image or audio type, and the file must
// exist and be readable.
func ParseAttachment(path string) (Attachment, error) {
	dataURI, err := media.LocalFileAsBase64(path)
	if err != nil {
		return Attachment{}, fmt.Errorf("cannot read attachment %s: %w", path, err)
	}
	att, ok := MediaToAttachment(dataURI)
	if !ok {
		return Attachment{}, fmt.Errorf("unsupported attachment type: %s", path)
	}
	att.Path = path
	return att, nil
}

// toPart builds the attachment's corresponding multi-modal provider.Part,
// reading the attachment's file contents unless
// DataURI was already provided.
func (a Attachment) toPart() (provider.Part, error) {
	dataURI := a.DataURI
	if dataURI == "" {
		var err error
		dataURI, err = media.LocalFileAsBase64(a.Path)
		if err != nil {
			return provider.Part{}, fmt.Errorf("cannot read attachment %s: %w", a.Path, err)
		}
	}

	switch a.Kind {
	case attachmentKindImage:
		return provider.Part{Type: provider.PartImage, URL: dataURI}, nil
	default:
		var filename string
		if a.Path != "" {
			filename = filepath.Base(a.Path)
		}
		return provider.Part{
			Type:      provider.PartFile,
			MediaType: a.MediaType,
			Filename:  filename,
			URL:       dataURI,
		}, nil
	}
}

// MediaToAttachment converts a single data: URI into an Attachment.
// ok is false if the entry isn't well-formed.
func MediaToAttachment(media string) (Attachment, bool) {
	mediaType, b64, ok := strings.Cut(strings.TrimPrefix(media, "data:"), ";base64,")
	if !ok || b64 == "" {
		return Attachment{}, false
	}
	kind := attachmentKindFile
	if strings.HasPrefix(mediaType, "image/") {
		kind = attachmentKindImage
	}
	return Attachment{DataURI: media, MediaType: mediaType, Kind: kind}, true
}

// MediaToAttachments skips entries that aren't well-formed data URIs
// rather than failing the whole message over them.
func MediaToAttachments(media []string) []Attachment {
	var out []Attachment
	for _, m := range media {
		if att, ok := MediaToAttachment(m); ok {
			out = append(out, att)
		} else {
			slog.Warn("agent: skipping malformed media entry")
		}
	}
	return out
}
