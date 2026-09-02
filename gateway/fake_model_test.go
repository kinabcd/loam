package gateway

import (
	"context"
	"sync"

	"github.com/zendev-sh/goai/provider"
)

// fakeModel is a minimal provider.LanguageModel that always returns reply,
// used so gateway-level tests never need a real API call. It implements
// both DoGenerate and DoStream since replyTo (see router.go) uses StreamText
// whenever the channel supports drafts (channels.ConsoleChannel does). It
// also records every call's params, so tests can assert on what was
// actually sent to the model (e.g. media attachments) - MemoryPlugin's async
// flush sub-agent (see plugin_memory.go) can share the same fakeModel and
// issue its own call after the main turn, so a single "most recent" slot
// isn't safe to assert on.
type fakeModel struct {
	reply string

	mu  sync.Mutex
	all []provider.GenerateParams
}

func (m *fakeModel) ModelID() string { return "fake" }

func (m *fakeModel) allParams() []provider.GenerateParams {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]provider.GenerateParams(nil), m.all...)
}

func (m *fakeModel) DoGenerate(ctx context.Context, params provider.GenerateParams) (*provider.GenerateResult, error) {
	m.mu.Lock()
	m.all = append(m.all, params)
	m.mu.Unlock()
	return &provider.GenerateResult{
		Text:         m.reply,
		FinishReason: provider.FinishStop,
		Usage:        provider.Usage{InputTokens: 1, OutputTokens: 1, TotalTokens: 2},
	}, nil
}

func (m *fakeModel) DoStream(ctx context.Context, params provider.GenerateParams) (*provider.StreamResult, error) {
	m.mu.Lock()
	m.all = append(m.all, params)
	m.mu.Unlock()
	ch := make(chan provider.StreamChunk, 2)
	go func() {
		defer close(ch)
		ch <- provider.StreamChunk{Type: provider.ChunkText, Text: m.reply}
		ch <- provider.StreamChunk{
			Type:         provider.ChunkFinish,
			FinishReason: provider.FinishStop,
			Usage:        provider.Usage{InputTokens: 1, OutputTokens: 1, TotalTokens: 2},
		}
	}()
	return &provider.StreamResult{Stream: ch}, nil
}
