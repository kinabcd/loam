package gateway

import (
	"context"

	"github.com/zendev-sh/goai/provider"
)

// fakeModel is a minimal provider.LanguageModel that always returns reply,
// used so gateway-level tests never need a real API call. It implements
// both DoGenerate and DoStream since replyTo (see router.go) uses StreamText
// whenever the channel supports drafts (channels.ConsoleChannel does).
type fakeModel struct {
	reply string
}

func (m *fakeModel) ModelID() string { return "fake" }

func (m *fakeModel) DoGenerate(ctx context.Context, params provider.GenerateParams) (*provider.GenerateResult, error) {
	return &provider.GenerateResult{
		Text:         m.reply,
		FinishReason: provider.FinishStop,
		Usage:        provider.Usage{InputTokens: 1, OutputTokens: 1, TotalTokens: 2},
	}, nil
}

func (m *fakeModel) DoStream(ctx context.Context, params provider.GenerateParams) (*provider.StreamResult, error) {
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
