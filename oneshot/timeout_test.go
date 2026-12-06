package oneshot

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zendev-sh/goai/provider"
	"github.com/zendev-sh/goai/provider/compat"
)

func TestTimeoutModelResponseTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	inner := compat.Chat("m", compat.WithBaseURL(srv.URL), compat.WithHTTPClient(httpClient(100*time.Millisecond)))
	m := &timeoutModel{LanguageModel: inner, response: 100 * time.Millisecond, idle: time.Minute}

	_, err := m.DoStream(context.Background(), provider.GenerateParams{})
	if err == nil || !strings.Contains(err.Error(), "沒有開始回應") {
		t.Fatalf("err = %v, want a response timeout", err)
	}
}

// stallModel streams chunks, then stays silent until its context ends.
type stallModel struct {
	provider.LanguageModel
	chunks    []provider.StreamChunk
	stall     bool
	cancelled chan struct{}
}

func (m *stallModel) ModelID() string { return "stall" }

func (m *stallModel) DoStream(ctx context.Context, _ provider.GenerateParams) (*provider.StreamResult, error) {
	ch := make(chan provider.StreamChunk)
	go func() {
		defer close(ch)
		for _, c := range m.chunks {
			ch <- c
		}
		if m.stall {
			<-ctx.Done()
			close(m.cancelled)
		}
	}()
	return &provider.StreamResult{Stream: ch}, nil
}

func collect(t *testing.T, ch <-chan provider.StreamChunk) []provider.StreamChunk {
	t.Helper()
	var got []provider.StreamChunk
	timeout := time.After(5 * time.Second)
	for {
		select {
		case c, ok := <-ch:
			if !ok {
				return got
			}
			got = append(got, c)
		case <-timeout:
			t.Fatal("stream did not end")
		}
	}
}

func TestTimeoutModelIdle(t *testing.T) {
	inner := &stallModel{
		chunks:    []provider.StreamChunk{{Type: provider.ChunkText, Text: "hi"}},
		stall:     true,
		cancelled: make(chan struct{}),
	}
	m := &timeoutModel{LanguageModel: inner, response: time.Minute, idle: 100 * time.Millisecond}

	sr, err := m.DoStream(context.Background(), provider.GenerateParams{})
	if err != nil {
		t.Fatal(err)
	}
	got := collect(t, sr.Stream)
	if len(got) != 2 || got[0].Text != "hi" || got[1].Type != provider.ChunkError || !strings.Contains(got[1].Error.Error(), "沒有輸出") {
		t.Fatalf("chunks = %+v, want the text then an idle error", got)
	}
	select {
	case <-inner.cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the stalled request was not cancelled")
	}
}

func TestTimeoutModelPassesChunks(t *testing.T) {
	inner := &stallModel{chunks: []provider.StreamChunk{
		{Type: provider.ChunkText, Text: "a"},
		{Type: provider.ChunkFinish, FinishReason: provider.FinishStop},
	}}
	m := &timeoutModel{LanguageModel: inner, response: time.Minute, idle: time.Minute}

	sr, err := m.DoStream(context.Background(), provider.GenerateParams{})
	if err != nil {
		t.Fatal(err)
	}
	got := collect(t, sr.Stream)
	if len(got) != 2 || got[0].Text != "a" || got[1].FinishReason != provider.FinishStop {
		t.Fatalf("chunks = %+v", got)
	}
}
