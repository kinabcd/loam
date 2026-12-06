package webui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/kinabcd/loam/gateway"
	"github.com/kinabcd/loam/internal/media"
)

// maxEditableSize is the largest file the editor opens or saves.
const maxEditableSize = 2 << 20

// fileEntry is one item of a directory listing.
type fileEntry struct {
	Name  string `json:"name"`
	IsDir bool   `json:"is_dir"`
}

// workspaceRoot opens the agent's workspace as a root that rejects any path
// escaping it, symlinks included. The caller closes it.
func (s *server) workspaceRoot(w http.ResponseWriter, r *http.Request) (*gateway.Agent, *os.Root, string, bool) {
	agentID := r.PathValue("agent")
	ga, ok := s.agentByID(agentID)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+agentID)
		return nil, nil, "", false
	}
	rel := strings.Trim(r.URL.Query().Get("path"), "/")
	if rel == "" {
		rel = "."
	}
	if !fs.ValidPath(rel) {
		writeError(w, http.StatusBadRequest, "invalid path")
		return nil, nil, "", false
	}
	root, err := os.OpenRoot(ga.Workspace)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cannot open workspace: "+err.Error())
		return nil, nil, "", false
	}
	return ga, root, path.Clean(rel), true
}

func fileErrorStatus(err error) int {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return http.StatusNotFound
	case errors.Is(err, fs.ErrPermission):
		return http.StatusForbidden
	default:
		return http.StatusBadRequest
	}
}

// handleListFiles lists a workspace directory, directories first.
func (s *server) handleListFiles(w http.ResponseWriter, r *http.Request) {
	_, root, rel, ok := s.workspaceRoot(w, r)
	if !ok {
		return
	}
	defer root.Close()
	entries, err := listDir(root, rel)
	if err != nil {
		writeError(w, fileErrorStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

// fileVersion identifies a file's current content for change detection.
func fileVersion(info fs.FileInfo) string {
	return fmt.Sprintf("%d-%d", info.ModTime().UnixNano(), info.Size())
}

// handleReadFile returns a text file's content; binary or oversized files
// are refused. An image gets no content but image set, to be shown through
// handleRawFile.
func (s *server) handleReadFile(w http.ResponseWriter, r *http.Request) {
	ga, root, rel, ok := s.workspaceRoot(w, r)
	if !ok {
		return
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		writeError(w, fileErrorStatus(err), err.Error())
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		writeError(w, http.StatusBadRequest, "not a file")
		return
	}
	abs, _ := filepath.Abs(filepath.Join(ga.Workspace, rel))
	if media.IsImage(rel) {
		writeJSON(w, http.StatusOK, map[string]any{"content": "", "version": fileVersion(info), "abs": abs, "image": true})
		return
	}
	if info.Size() > maxEditableSize {
		writeError(w, http.StatusRequestEntityTooLarge, "file too large")
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, maxEditableSize+1))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(data) > maxEditableSize {
		writeError(w, http.StatusRequestEntityTooLarge, "file too large")
		return
	}
	if !utf8.Valid(data) || strings.IndexByte(string(data), 0) >= 0 {
		writeError(w, http.StatusUnsupportedMediaType, "not a text file")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"content": string(data), "version": fileVersion(info), "abs": abs})
}

// handleRawFile serves an image of the workspace; other files are refused,
// so a page in the workspace cannot run as part of the web UI.
func (s *server) handleRawFile(w http.ResponseWriter, r *http.Request) {
	_, root, rel, ok := s.workspaceRoot(w, r)
	if !ok {
		return
	}
	defer root.Close()
	if !media.IsImage(rel) {
		writeError(w, http.StatusUnsupportedMediaType, "not an image")
		return
	}
	f, err := root.Open(rel)
	if err != nil {
		writeError(w, fileErrorStatus(err), err.Error())
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		writeError(w, http.StatusBadRequest, "not a file")
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

// handleWriteFile overwrites an existing text file.
func (s *server) handleWriteFile(w http.ResponseWriter, r *http.Request) {
	_, root, rel, ok := s.workspaceRoot(w, r)
	if !ok {
		return
	}
	defer root.Close()
	var body struct {
		Content string `json:"content"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4*maxEditableSize)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	if len(body.Content) > maxEditableSize {
		writeError(w, http.StatusRequestEntityTooLarge, "file too large")
		return
	}
	info, err := root.Stat(rel)
	if err != nil || info.IsDir() {
		writeError(w, http.StatusNotFound, "file not found")
		return
	}
	f, err := root.OpenFile(rel, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		writeError(w, fileErrorStatus(err), err.Error())
		return
	}
	_, err = f.WriteString(body.Content)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	info, err = root.Stat(rel)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": fileVersion(info)})
}
