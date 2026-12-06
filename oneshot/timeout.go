package oneshot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"time"

	"github.com/zendev-sh/goai/provider"
)

// Defaults of ProviderConfig.ResponseTimeout and IdleTimeout. llama.cpp
// starts its response only after it has processed the whole prompt, images
// included, which can take minutes.
const (
	DefaultResponseTimeout = 10 * time.Minute
	DefaultIdleTimeout     = 5 * time.Minute
)

func (p ProviderConfig) responseTimeout() time.Duration {
	if p.ResponseTimeout > 0 {
		return time.Duration(p.ResponseTimeout) * time.Second
	}
	return DefaultResponseTimeout
}

func (p ProviderConfig) idleTimeout() time.Duration {
	if p.IdleTimeout > 0 {
		return time.Duration(p.IdleTimeout) * time.Second
	}
	return DefaultIdleTimeout
}

// httpClient returns a client whose requests fail when the server does not
// start its response within timeout.
func httpClient(timeout time.Duration) *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = timeout
	return &http.Client{Transport: tracingTransport{t}}
}

// tracingTransport logs when a request gets its connection and when its body
// is fully sent, so a slow upload can be told apart from a slow server.
type tracingTransport struct {
	base http.RoundTripper
}

func (t tracingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	host := req.URL.Host
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			slog.Debug("http connected", "host", host, "reused", info.Reused, "wait", time.Since(start).Round(time.Millisecond))
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			attrs := []any{"host", host, "bytes", req.ContentLength, "upload", time.Since(start).Round(time.Millisecond)}
			if info.Err != nil {
				attrs = append(attrs, "error", info.Err)
			}
			slog.Debug("http request sent", attrs...)
		},
	}
	return t.base.RoundTrip(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
}

// timeoutModel ends a model call the server stops answering, so the turn
// fails instead of waiting forever.
type timeoutModel struct {
	provider.LanguageModel
	response time.Duration // how long the response may take to start
	idle     time.Duration // how long a started stream may go without a chunk
}

func (m *timeoutModel) Capabilities() provider.ModelCapabilities {
	return provider.ModelCapabilitiesOf(m.LanguageModel)
}

func (m *timeoutModel) DoStream(ctx context.Context, params provider.GenerateParams) (*provider.StreamResult, error) {
	ctx, cancel := context.WithCancel(ctx)
	sr, err := m.LanguageModel.DoStream(ctx, params)
	if err != nil {
		var ne net.Error
		if ctx.Err() == nil && errors.As(err, &ne) && ne.Timeout() {
			slog.Warn("model did not start responding", "model", m.ModelID(), "timeout", m.response, "messages", len(params.Messages))
			err = fmt.Errorf("模型超過 %s 沒有開始回應：%w", m.response, err)
		}
		cancel()
		return nil, err
	}
	out := make(chan provider.StreamChunk)
	go m.relay(cancel, sr.Stream, out)
	res := *sr
	res.Stream = out
	return &res, nil
}

// relay forwards the chunks of in to out until in ends, and ends out with an
// error when in goes idle.
func (m *timeoutModel) relay(cancel context.CancelFunc, in <-chan provider.StreamChunk, out chan<- provider.StreamChunk) {
	defer close(out)
	defer cancel()
	timer := time.NewTimer(m.idle)
	defer timer.Stop()
	for {
		select {
		case chunk, ok := <-in:
			if !ok {
				return
			}
			out <- chunk
			if chunk.Type == provider.ChunkError {
				// the reader stops at an error, so the rest is not forwarded
				go drain(in)
				return
			}
			timer.Reset(m.idle)
		case <-timer.C:
			slog.Warn("model stream went idle", "model", m.ModelID(), "timeout", m.idle)
			cancel()
			go drain(in)
			out <- provider.StreamChunk{Type: provider.ChunkError, Error: fmt.Errorf("模型超過 %s 沒有輸出", m.idle)}
			return
		}
	}
}

func drain(ch <-chan provider.StreamChunk) {
	for range ch {
	}
}
