package channeltelegram

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	tgmd "github.com/Mad-Pixels/goldmark-tgmd"
	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/kinabcd/loam/gateway"
	"github.com/kinabcd/loam/internal/media"
)

// draftKeepAliveInterval is how long a draft can go unrefreshed before
// the shared channel resends it on the draft owner's behalf. Telegram
// clears a message draft that isn't refreshed within a few seconds
// (observed ~4s).
const draftKeepAliveInterval = 3 * time.Second

// typingInterval is how often the typing indicator is re-sent while a
// message is being processed. Telegram's typing hint expires after ~5s,
// so re-sending every 4s keeps it visible without gaps.
const typingInterval = 4 * time.Second

// draftKeepAlive tracks the resend loop for one in-flight draft.
type draftKeepAlive struct {
	ctx context.Context

	mu       sync.Mutex
	text     string
	lastSent time.Time

	stop chan struct{}
	done chan struct{}
}

// sharedTelegramCache is the process-wide registry of shared bot clients,
// keyed by token. The Bot API only allows one client per token, so every
// wrapper created with the same token shares one sharedTelegram.
var (
	sharedTelegramMu    sync.Mutex
	sharedTelegramCache = make(map[string]*sharedTelegram)

	tag = slog.String("tag", "telegram")
)

func getSharedTelegram(token string) (*sharedTelegram, error) {
	sharedTelegramMu.Lock()
	defer sharedTelegramMu.Unlock()
	if st, ok := sharedTelegramCache[token]; ok {
		return st, nil
	}
	st, err := newSharedTelegram(token)
	if err != nil {
		return nil, err
	}
	sharedTelegramCache[token] = st
	return st, nil
}

// sharedTelegram owns one bot client (one long-polling connection) and
// dispatches every inbound update to all registered callbacks. It is
// shared across every TelegramChannel wrapper created with the same
// token, because the Bot API only allows one client per token.
type sharedTelegram struct {
	token string
	bot   *bot.Bot

	mu        sync.Mutex
	callbacks map[int]callback
	nextID    int
	running   bool
	ctx       context.Context
	cancel    context.CancelFunc

	draftsMu sync.Mutex
	drafts   map[string]*draftKeepAlive // draftID -> keep-alive loop
}

// callback pairs a Listen callback with the channel name and fail-closed
// allowlist that registered it, so the shared handler can filter by
// allowlist (before downloading media) and stamp ChannelName per callback.
type callback struct {
	name           string
	allowedChatIDs map[string]struct{}
	fn             func(gateway.InboundMessage)
}

func newSharedTelegram(token string) (*sharedTelegram, error) {
	st := &sharedTelegram{
		token:     token,
		callbacks: make(map[int]callback),
		drafts:    make(map[string]*draftKeepAlive),
	}
	b, err := bot.New(token, bot.WithDefaultHandler(st.handler))
	if err != nil {
		return nil, fmt.Errorf("failed to create telegram bot: %w", err)
	}
	st.bot = b
	return st, nil
}

// listen registers cb and starts the bot on the first call. When ctx is
// done, cb is removed; when the last callback is removed the bot is
// stopped.
func (st *sharedTelegram) listen(ctx context.Context, cb callback) error {
	st.mu.Lock()
	id := st.nextID
	st.nextID++
	st.callbacks[id] = cb
	started := !st.running
	if started {
		st.running = true
		st.ctx, st.cancel = context.WithCancel(context.Background())
	}
	botCtx := st.ctx
	st.mu.Unlock()

	if started {
		me, err := st.bot.GetMe(ctx)
		if err != nil {
			st.removeCallback(id)
			return fmt.Errorf("failed to start long polling: %w", err)
		}
		slog.Info("telegram bot connected", tag, "username", me.Username)
		go st.bot.Start(botCtx)
	}

	go func() {
		<-ctx.Done()
		st.removeCallback(id)
	}()
	return nil
}

func (st *sharedTelegram) removeCallback(id int) {
	st.mu.Lock()
	delete(st.callbacks, id)
	if len(st.callbacks) == 0 {
		st.stopLocked()
	}
	st.mu.Unlock()
}

// stopLocked cancels the bot's context to stop it, if one is running.
// Callers must hold st.mu.
func (st *sharedTelegram) stopLocked() {
	if st.running {
		st.running = false
		st.cancel()
	}
}

// handler builds the InboundMessage for an update and forwards it to every
// registered callback whose allowlist admits the chat, stamped with that
// callback's channel name. The message is passed by value, so a callback
// that keeps it (e.g. in a goroutine) can't race with the next stamp.
func (st *sharedTelegram) handler(ctx context.Context, b *bot.Bot, update *models.Update) {
	message := update.Message
	if message == nil {
		return
	}
	user := message.From
	if user == nil {
		return
	}

	chatIDStr := strconv.FormatInt(message.Chat.ID, 10)

	// Filter by allowlist before downloading any media, so a chat no
	// wrapper admits costs nothing.
	st.mu.Lock()
	cbs := make([]callback, 0, len(st.callbacks))
	for _, cb := range st.callbacks {
		if _, ok := cb.allowedChatIDs[chatIDStr]; ok {
			cbs = append(cbs, cb)
		}
	}
	st.mu.Unlock()
	if len(cbs) == 0 {
		slog.Debug("telegram message rejected by allowlist", tag, "chat_id", chatIDStr)
		return
	}

	senderID := strconv.FormatInt(user.ID, 10)
	sender := senderID
	switch {
	case user.Username != "":
		sender = fmt.Sprintf("%s|%s", senderID, user.Username)
	case user.FirstName != "":
		sender = fmt.Sprintf("%s|%s", senderID, user.FirstName)
	}

	var content, mediaPaths, localFiles []string
	defer func() {
		for _, file := range localFiles {
			if err := os.Remove(file); err != nil {
				slog.Info("telegram failed to cleanup temp file", tag, "file", file, "error", err.Error())
			}
		}
	}()

	content = append(content, message.Text, message.Caption)

	if len(message.Photo) > 0 {
		photo := message.Photo[len(message.Photo)-1]
		if photoPath := st.downloadFile(ctx, photo.FileID, ".jpg"); photoPath != "" {
			localFiles = append(localFiles, photoPath)
			if b64, err := media.LocalFileAsBase64(photoPath); err == nil {
				mediaPaths = append(mediaPaths, b64)
			}
		}
	}
	if message.Voice != nil {
		if voicePath := st.downloadFile(ctx, message.Voice.FileID, ".ogg"); voicePath != "" {
			localFiles = append(localFiles, voicePath)
			if b64, err := media.LocalFileAsBase64(voicePath); err == nil {
				mediaPaths = append(mediaPaths, b64)
			}
			content = append(content, fmt.Sprintf("[voice](%s)", voicePath))
		}
	}
	if message.Audio != nil {
		if audioPath := st.downloadFile(ctx, message.Audio.FileID, ".mp3"); audioPath != "" {
			localFiles = append(localFiles, audioPath)
			if b64, err := media.LocalFileAsBase64(audioPath); err == nil {
				mediaPaths = append(mediaPaths, b64)
			}
			content = append(content, fmt.Sprintf("[audio](%s)", audioPath))
		}
	}
	if message.Document != nil {
		if docPath := st.downloadFile(ctx, message.Document.FileID, ""); docPath != "" {
			localFiles = append(localFiles, docPath)
			if b64, err := media.LocalFileAsBase64(docPath); err == nil {
				mediaPaths = append(mediaPaths, b64)
			} else {
				content = append(content, fmt.Sprintf("[file](%s)", docPath))
			}
		}
	}

	content = slices.DeleteFunc(content, func(s string) bool { return s == "" })
	if len(content) == 0 {
		content = []string{"[empty message]"}
	}

	inbound := gateway.InboundMessage{
		Sender:  sender,
		Target:  chatIDStr,
		Content: strings.Join(content, "\n"),
		Media:   mediaPaths,
		Metadata: map[string]string{
			"message_id": strconv.Itoa(message.ID),
			"user_id":    senderID,
			"username":   user.Username,
			"first_name": user.FirstName,
			"is_group":   strconv.FormatBool(message.Chat.Type != "private"),
		},
	}

	for _, cb := range cbs {
		inbound.ChannelName = cb.name
		cb.fn(inbound)
	}
}

func (st *sharedTelegram) downloadFile(ctx context.Context, fileID, ext string) string {
	file, err := st.bot.GetFile(ctx, &bot.GetFileParams{FileID: fileID})
	if err != nil {
		slog.Error("telegram failed to get file", tag, "error", err, "file_id", fileID)
		return ""
	}
	if file.FilePath == "" {
		return ""
	}
	url := st.bot.FileDownloadLink(file)
	filename := file.FilePath + ext
	return DownloadFile(ctx, url, filename, DownloadOptions{LoggerPrefix: "telegram"})
}

func (st *sharedTelegram) Send(ctx context.Context, target string, msg gateway.OutboundMessage) error {
	chatID, err := parseChatID(target)
	if err != nil {
		return err
	}

	var buf bytes.Buffer
	tgMsg := &bot.SendMessageParams{ChatID: chatID, Text: msg.Content}
	if err := tgmd.TGMD().Convert([]byte(msg.Content), &buf); err == nil {
		tgMsg.Text = buf.String()
		tgMsg.ParseMode = models.ParseModeMarkdown
	}

	if _, err := st.bot.SendMessage(ctx, tgMsg); err != nil {
		slog.Info("telegram markdown send failed, falling back to plain text", tag, "error", err)
		_, err = st.bot.SendMessage(ctx, &bot.SendMessageParams{ChatID: chatID, Text: msg.Content})
		return err
	}
	return nil
}

// SendTyping sends a typing indicator immediately and then every
// typingInterval until the returned cancel function is called or ctx is
// done. The cancel function is idempotent, so it is safe to call more than
// once.
func (st *sharedTelegram) SendTyping(ctx context.Context, target string) (func(), error) {
	chatID, err := parseChatID(target)
	if err != nil {
		return nil, err
	}
	if _, err := st.bot.SendChatAction(ctx, &bot.SendChatActionParams{ChatID: chatID, Action: models.ChatActionTyping}); err != nil {
		return nil, err
	}

	typingCtx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(typingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-typingCtx.Done():
				return
			case <-ticker.C:
				if _, err := st.bot.SendChatAction(ctx, &bot.SendChatActionParams{ChatID: chatID, Action: models.ChatActionTyping}); err != nil {
					slog.Warn("telegram typing refresh failed", tag, "error", err)
				}
			}
		}
	}()
	return cancel, nil
}

func (st *sharedTelegram) SendDraft(ctx context.Context, target, draftID, text string) error {
	chatID, err := parseChatID(target)
	if err != nil {
		return err
	}

	st.draftsMu.Lock()
	ka, ok := st.drafts[draftID]
	if !ok {
		ka = &draftKeepAlive{ctx: ctx, stop: make(chan struct{}), done: make(chan struct{})}
		st.drafts[draftID] = ka
		go st.runDraftKeepAlive(chatID, draftID, ka)
	}
	st.draftsMu.Unlock()

	ka.mu.Lock()
	ka.text = text
	ka.lastSent = time.Time{}
	ka.mu.Unlock()
	return nil
}

// runDraftKeepAlive resends ka's current text every draftKeepAliveInterval
// of silence, until ClearDraft(draftID) stops it or ka.ctx ends.
func (st *sharedTelegram) runDraftKeepAlive(chatID int64, draftID string, ka *draftKeepAlive) {
	defer close(ka.done)
	defer func() {
		st.draftsMu.Lock()
		if st.drafts[draftID] == ka {
			delete(st.drafts, draftID)
		}
		st.draftsMu.Unlock()
	}()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ka.ctx.Done():
			return
		case <-ka.stop:
			return
		case <-ticker.C:
			ka.mu.Lock()
			idle := time.Since(ka.lastSent) >= draftKeepAliveInterval
			text := ka.text
			ka.mu.Unlock()
			if !idle {
				continue
			}
			if err := st.sendMessageDraft(ka.ctx, chatID, draftID, text); err != nil {
				slog.Debug("telegram draft keep-alive failed", tag, "error", err)
				continue
			}
			ka.mu.Lock()
			ka.lastSent = time.Now()
			ka.mu.Unlock()
		}
	}
}

func (st *sharedTelegram) sendMessageDraft(ctx context.Context, chatID int64, draftID, text string) error {
	var buf bytes.Buffer
	params := &bot.SendMessageDraftParams{ChatID: chatID, DraftID: draftID, Text: text}
	if err := tgmd.TGMD().Convert([]byte(text), &buf); err == nil {
		params.Text = buf.String()
		params.ParseMode = models.ParseModeMarkdown
	}
	_, err := st.bot.SendMessageDraft(ctx, params)
	return err
}

// ClearDraft stops this draft's keep-alive resend loop. It does not call
// the Bot API: an empty-text SendMessageDraft renders as a bare "..."
// placeholder instead of disappearing, so the real answer sent via Send
// supersedes the draft on its own once the keep-alive loop stops
// refreshing it.
func (st *sharedTelegram) ClearDraft(ctx context.Context, target, draftID string) error {
	st.draftsMu.Lock()
	ka, ok := st.drafts[draftID]
	if ok {
		delete(st.drafts, draftID)
	}
	st.draftsMu.Unlock()
	if ok {
		close(ka.stop)
		<-ka.done
	}
	return nil
}

func parseChatID(target string) (int64, error) {
	id, err := strconv.ParseInt(target, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid telegram target %q: %w", target, err)
	}
	return id, nil
}
