package media

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// ImageExtensions maps lowercased file extensions to image media types.
var ImageExtensions = map[string]string{
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".png":  "image/png",
	".gif":  "image/gif",
	".webp": "image/webp",
}

// AudioExtensions maps lowercased file extensions to audio media types.
var AudioExtensions = map[string]string{
	".mp3":  "audio/mpeg",
	".wav":  "audio/wav",
	".ogg":  "audio/ogg",
	".m4a":  "audio/mp4",
	".flac": "audio/flac",
	".aac":  "audio/aac",
	".wma":  "audio/x-ms-wma",
}

// Kind is the kind of media a file holds.
type Kind string

const (
	KindUnknown Kind = ""
	KindImage   Kind = "image"
	KindAudio   Kind = "audio"
)

// MediaTypeForExt returns the media type and kind for a lowercased file
// extension, or KindUnknown when the extension is not supported.
func MediaTypeForExt(ext string) (mediaType string, kind Kind) {
	if mt, found := ImageExtensions[ext]; found {
		return mt, KindImage
	}
	if mt, found := AudioExtensions[ext]; found {
		return mt, KindAudio
	}
	return "", KindUnknown
}

func ResizeWithMaxDim(src image.Image, maxDim int) image.Image {
	bounds := src.Bounds()
	origWidth := bounds.Dx()
	origHeight := bounds.Dy()

	if origWidth <= maxDim && origHeight <= maxDim {
		return src
	}

	var newWidth, newHeight int
	if origWidth > origHeight {
		newWidth = maxDim
		newHeight = (origHeight * maxDim) / origWidth
	} else {
		newHeight = maxDim
		newWidth = (origWidth * maxDim) / origHeight
	}

	dst := image.NewRGBA(image.Rect(0, 0, newWidth, newHeight))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, bounds, draw.Over, nil)

	return dst
}

// LocalFileAsBase64 reads a local file into a data: URI. The media type is
// derived from the file extension; image files are decoded and resized via
// LocalImageAsBase64, other media (e.g. audio) are read as raw bytes.
func LocalFileAsBase64(path string) (string, error) {
	mediaType, kind := MediaTypeForExt(strings.ToLower(filepath.Ext(path)))
	if kind == KindUnknown {
		return "", fmt.Errorf("unsupported media type: %s", path)
	}
	if kind == KindImage {
		return LocalImageAsBase64(path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		slog.Warn("Fail to read file", "err", err)
		return "", err
	}
	return fmt.Sprintf("data:%s;base64,%s", mediaType, base64.StdEncoding.EncodeToString(data)), nil
}

func LocalImageAsBase64(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		slog.Warn("Fail to open file", "err", err)
		return "", err
	}
	defer file.Close()
	img, _, err := image.Decode(file)
	if err != nil {
		slog.Warn("Fail to decode file", "err", err)
		return "", err
	}
	scaledImg := ResizeWithMaxDim(img, 1024)
	mimeType, _ := MediaTypeForExt(strings.ToLower(filepath.Ext(path)))
	bs := &bytes.Buffer{}
	if err := encodeImage(bs, scaledImg, mimeType); err != nil {
		// Fall back to JPEG when the original format can't encode.
		mimeType = "image/jpeg"
		bs.Reset()
		if err := jpeg.Encode(bs, scaledImg, &jpeg.Options{Quality: 85}); err != nil {
			slog.Warn("Fail to encode file", "err", err)
			return "", err
		}
	}

	base64Data := base64.StdEncoding.EncodeToString(bs.Bytes())
	dataURI := fmt.Sprintf("data:%s;base64,%s", mimeType, base64Data)

	return dataURI, nil
}

// encodeImage encodes img into bs using the encoder matching mimeType.
func encodeImage(w io.Writer, img image.Image, mimeType string) error {
	switch mimeType {
	case "image/png":
		return png.Encode(w, img)
	case "image/gif":
		return gif.Encode(w, img, nil)
	default:
		return jpeg.Encode(w, img, &jpeg.Options{Quality: 85})
	}
}
