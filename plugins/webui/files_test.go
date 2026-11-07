package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fileReq(t *testing.T, s *server, method, url, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	return rec
}

func TestFilesAPI(t *testing.T) {
	s, ga := newTestServer(t)
	ws := ga.Workspace
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(ws, "Zdir"), 0o755))
	must(os.WriteFile(filepath.Join(ws, "b.txt"), []byte("hello"), 0o644))
	must(os.WriteFile(filepath.Join(ws, "a.txt"), []byte("x"), 0o644))
	must(os.WriteFile(filepath.Join(ws, "bin"), []byte{0, 1, 2}, 0o644))
	outside := t.TempDir()
	must(os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o644))
	must(os.Symlink(outside, filepath.Join(ws, "link")))

	// directories first, then files by name; the escaping symlink is not a dir
	rec := fileReq(t, s, "GET", "/api/agents/test-agent/files", "")
	var list struct{ Entries []fileEntry }
	must(json.Unmarshal(rec.Body.Bytes(), &list))
	var names []string
	for _, e := range list.Entries {
		names = append(names, e.Name)
	}
	if got := strings.Join(names, ","); got != ".loam,Zdir,a.txt,b.txt,bin,link" {
		t.Fatalf("entries = %s", got)
	}

	// read, version, write
	rec = fileReq(t, s, "GET", "/api/agents/test-agent/file?path=b.txt", "")
	var f struct{ Content, Version string }
	must(json.Unmarshal(rec.Body.Bytes(), &f))
	if f.Content != "hello" || f.Version == "" {
		t.Fatalf("read = %+v", f)
	}
	rec = fileReq(t, s, "PUT", "/api/agents/test-agent/file?path=b.txt", `{"content":"changed!"}`)
	if rec.Code != 200 {
		t.Fatalf("write = %d %s", rec.Code, rec.Body)
	}
	if data, _ := os.ReadFile(filepath.Join(ws, "b.txt")); string(data) != "changed!" {
		t.Fatalf("file = %q", data)
	}
	rec = fileReq(t, s, "GET", "/api/agents/test-agent/file/version?path=b.txt", "")
	var v struct{ Version string }
	must(json.Unmarshal(rec.Body.Bytes(), &v))
	if v.Version == f.Version {
		t.Fatal("version did not change after write")
	}

	// refusals
	for _, c := range []struct {
		method, url string
		want        int
	}{
		{"GET", "/api/agents/test-agent/file?path=bin", http.StatusUnsupportedMediaType},
		{"GET", "/api/agents/test-agent/file?path=../x", http.StatusBadRequest},
		{"GET", "/api/agents/test-agent/file?path=link/secret", http.StatusBadRequest},
		{"GET", "/api/agents/test-agent/files?path=link", http.StatusBadRequest},
		{"GET", "/api/agents/test-agent/file?path=missing", http.StatusNotFound},
		{"PUT", "/api/agents/test-agent/file?path=missing", http.StatusNotFound},
		{"GET", "/api/agents/nope/files", http.StatusNotFound},
	} {
		body := ""
		if c.method == "PUT" {
			body = `{"content":"x"}`
		}
		if rec := fileReq(t, s, c.method, c.url, body); rec.Code != c.want {
			t.Errorf("%s %s = %d, want %d", c.method, c.url, rec.Code, c.want)
		}
	}
}
