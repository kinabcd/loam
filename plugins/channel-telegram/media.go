package channeltelegram

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"uuid"

	"golang.org/x/image/draw"

	"image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/webp"
)

// IsAudioFile checks if a file is an audio file based on its filename extension and content type.
func IsAudioFile(filename, contentType string) bool {
	audioExtensions := []string{".mp3", ".wav", ".ogg", ".m4a", ".flac", ".aac", ".wma"}
	audioTypes := []string{"audio/", "application/ogg", "application/x-ogg"}

	for _, ext := range audioExtensions {
		if strings.HasSuffix(strings.ToLower(filename), ext) {
			return true
		}
	}

	for _, audioType := range audioTypes {
		if strings.HasPrefix(strings.ToLower(contentType), audioType) {
			return true
		}
	}

	return false
}

// SanitizeFilename removes potentially dangerous characters from a filename
// and returns a safe version for local filesystem storage.
func SanitizeFilename(filename string) string {
	// Get the base filename without path
	base := filepath.Base(filename)

	// Remove any directory traversal attempts
	base = strings.ReplaceAll(base, "..", "")
	base = strings.ReplaceAll(base, "/", "_")
	base = strings.ReplaceAll(base, "\\", "_")

	return base
}

// DownloadOptions holds optional parameters for downloading files
type DownloadOptions struct {
	Timeout      time.Duration
	ExtraHeaders map[string]string
	LoggerPrefix string
}

// DownloadFile downloads a file from URL to a local temp directory.
// Returns the local file path or empty string on error.
func DownloadFile(ctx context.Context, url, filename string, opts DownloadOptions) string {
	tag := slog.String("tag", opts.LoggerPrefix)
	// Set defaults
	if opts.Timeout == 0 {
		opts.Timeout = 60 * time.Second
	}
	if opts.LoggerPrefix == "" {
		opts.LoggerPrefix = "utils"
	}

	mediaDir := filepath.Join(os.TempDir(), "loam", "media")
	if err := os.MkdirAll(mediaDir, 0700); err != nil {
		slog.Error("Failed to create media directory", tag, "error", err)
		return ""
	}

	// Generate unique filename with UUID prefix to prevent conflicts
	safeName := SanitizeFilename(filename)
	localPath := filepath.Join(mediaDir, uuid.New().String()[:8]+"_"+safeName)

	// Create HTTP request
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		slog.Error("Failed to create download request", tag, "error", err)
		return ""
	}

	// Add extra headers (e.g., Authorization for Slack)
	for key, value := range opts.ExtraHeaders {
		req.Header.Set(key, value)
	}

	client := &http.Client{Timeout: opts.Timeout}
	resp, err := client.Do(req)
	if err != nil {
		slog.Error("Failed to download file", tag, "error", err, "url", url)
		return ""
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		slog.Error("File download returned non-200 status", tag, "status", resp.StatusCode, "url", url)
		return ""
	}

	out, err := os.Create(localPath)
	if err != nil {
		slog.Error("Failed to create local file", tag, "error", err)
		return ""
	}
	defer out.Close()

	if _, err := io.Copy(out, resp.Body); err != nil {
		out.Close()
		os.Remove(localPath)
		slog.Error("Failed to write file", tag, "error", err)
		return ""
	}
	slog.Debug("File downloaded successfully", tag, "path", localPath)

	return localPath
}

func ResizeMax1024(src image.Image) image.Image {
	// 1. 取得原圖的邊界與長寬
	bounds := src.Bounds()
	origWidth := bounds.Dx()
	origHeight := bounds.Dy()

	// 2. 如果原圖的長跟寬都已經小於或等於 1024，就不需要縮放，直接回傳原圖
	maxDim := 1024
	if origWidth <= maxDim && origHeight <= maxDim {
		return src
	}

	// 3. 計算等比例縮放後的目標新長寬
	var newWidth, newHeight int
	if origWidth > origHeight {
		// 寬度比較長：以寬度為 1024 基準，等比例計算高度
		newWidth = maxDim
		newHeight = (origHeight * maxDim) / origWidth
	} else {
		// 高度比較長（或正方形）：以高度為 1024 基準，等比例計算寬度
		newHeight = maxDim
		newWidth = (origWidth * maxDim) / origHeight
	}

	// 4. 建立一塊全新的目標大小空白畫布 (RGBA 格式)
	dst := image.NewRGBA(image.Rect(0, 0, newWidth, newHeight))

	// 5. 使用 x/image/draw 的 CatmullRom 演算法進行高品質縮放
	// CatmullRom 縮放後的文字與邊緣非常清晰，最適合用來處理 AI 辨識或 UI 截圖
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, bounds, draw.Over, nil)

	return dst
}

// LocalFileAsBase64 reads a local file's raw bytes into a data: URI tagged
// with mediaType. Unlike LocalImageAsBase64, it does no image decode/resize,
// so it's for non-image media (e.g. voice/audio) where the bytes are sent
// through as-is.
func LocalFileAsBase64(path, mediaType string) (string, error) {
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
	scaledImg := ResizeMax1024(img)
	bs := &bytes.Buffer{}
	err = jpeg.Encode(bs, scaledImg, &jpeg.Options{Quality: 85})
	if err != nil {
		slog.Warn("Fail to encode file", "err", err)
		return "", err
	}
	mimeType := "image/jpeg"

	base64Data := base64.StdEncoding.EncodeToString(bs.Bytes())
	dataURI := fmt.Sprintf("data:%s;base64,%s", mimeType, base64Data)

	return dataURI, nil
}
