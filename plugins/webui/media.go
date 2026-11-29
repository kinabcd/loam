package webui

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/gateway"
	"github.com/kinabcd/loam/internal/media"
	"github.com/kinabcd/loam/plugins/show"
)

// maxUploadSize is the largest file the upload API accepts.
const maxUploadSize = 50 << 20

// handleUpload saves the request body as a new file in the agent's media
// directory under the name given by the name parameter, and returns its
// absolute {path}.
func (s *server) handleUpload(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("agent")
	ga, ok := s.agentByID(agentID)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+agentID)
		return
	}
	dir, err := media.Dir(ga.LoamPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	path, err := media.Save(dir, r.URL.Query().Get("name"), http.MaxBytesReader(w, r.Body, maxUploadSize))
	if err != nil {
		if mbe := (*http.MaxBytesError)(nil); errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "file too large")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to save file: "+err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"path": path})
}

// handleMedia serves a file of the agent's media directory, given by its
// absolute path. Only images are shown inline; anything else is a download,
// so a page in the directory cannot run as part of the web UI.
func (s *server) handleMedia(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("agent")
	ga, ok := s.agentByID(agentID)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+agentID)
		return
	}
	dir, err := media.Dir(ga.LoamPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	p := filepath.Clean(r.URL.Query().Get("path"))
	if filepath.Dir(p) != dir {
		writeError(w, http.StatusBadRequest, "not a media file")
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		writeError(w, http.StatusNotFound, "file not found")
		return
	}
	defer root.Close()
	f, err := root.Open(filepath.Base(p))
	if err != nil {
		writeError(w, http.StatusNotFound, "file not found")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		writeError(w, http.StatusNotFound, "file not found")
		return
	}
	name := info.Name()
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if media.IsImage(name) {
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	}
	http.ServeContent(w, r, name, info.ModTime(), f)
}

// viewShown is a file the agent showed to the user (see plugins/show).
type viewShown struct {
	Path  string `json:"path"`
	Image bool   `json:"image"`
}

// shownFile is the file a tool call showed to the user, or nil when it is
// not a successful show call.
func shownFile(tool, output string, isError bool) *viewShown {
	if tool != show.ToolName || isError {
		return nil
	}
	p, ok := show.ParseOutput(output)
	if !ok {
		return nil
	}
	return &viewShown{Path: p, Image: media.IsImage(p)}
}

// imageAttachments turns paths of uploaded images into attachments. Every
// path must be an image in the agent's media directory.
func imageAttachments(ga *gateway.Agent, paths []string) ([]agent.Attachment, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	dir, err := media.Dir(ga.LoamPath)
	if err != nil {
		return nil, err
	}
	out := make([]agent.Attachment, 0, len(paths))
	for _, p := range paths {
		if filepath.Dir(filepath.Clean(p)) != dir {
			return nil, fmt.Errorf("not an uploaded file: %s", p)
		}
		if !media.IsImage(p) {
			return nil, fmt.Errorf("not an image: %s", p)
		}
		att, err := agent.ParseAttachment(p)
		if err != nil {
			return nil, err
		}
		out = append(out, att)
	}
	return out, nil
}
