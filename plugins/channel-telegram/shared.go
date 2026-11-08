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

// typingInterval is how often the typing hint is re-sent while a draft is
// in flight. Telegram's typing hint expires after ~5s, so re-sending every
// 4s keeps it visible without gaps.
const typingInterval = 4 * time.Second

// maxMessageLen is Telegram's hard limit on a single message's length.
const maxMessageLen = 4096

// sentChunk records a chunk that has been sent as a real message, so it can
// be edited in place when its text changes or promoted to the final message.
type sentChunk struct {
	messageID int
	text      string
}

// draftKeepAlive tracks the resend loop for one in-flight draft.
type draftKeepAlive struct {
	ctx     context.Context
	draftID string

	mu     sync.Mutex
	chunks []string
	sent   []sentChunk // real messages sent so far; a prefix of chunks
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
	drafts   map[int64]*draftKeepAlive // chatID -> in-flight draft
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
		drafts:    make(map[int64]*draftKeepAlive),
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

// setMyCommands registers the bot's slash-command menu for the given scope.
func (st *sharedTelegram) setMyCommands(ctx context.Context, scope models.BotCommandScope, cmds []models.BotCommand) error {
	_, err := st.bot.SetMyCommands(ctx, &bot.SetMyCommandsParams{Commands: cmds, Scope: scope})
	return err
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

// Send delivers the final message. If a draft is in flight for this chat,
// its already-sent chunks are edited to the final content and only the
// remaining chunks are sent fresh, so the user doesn't see the whole
// message re-sent.
func (st *sharedTelegram) Send(ctx context.Context, target string, msg gateway.OutboundMessage) error {
	chatID, err := parseChatID(target)
	if err != nil {
		return err
	}

	chunks := renderOutboundMessage(msg)

	st.draftsMu.Lock()
	ka := st.drafts[chatID]
	st.draftsMu.Unlock()

	var sent []sentChunk
	if ka != nil {
		ka.mu.Lock()
		sent = slices.Clone(ka.sent)
		ka.mu.Unlock()
	}

	if _, err = st.syncRealMessages(ctx, chatID, chunks, sent); err != nil {
		return err
	}

	// Consume the draft entry so it doesn't linger; a newer draft for the
	// same chat (if any) is left untouched.
	st.draftsMu.Lock()
	if st.drafts[chatID] == ka {
		delete(st.drafts, chatID)
	}
	st.draftsMu.Unlock()
	return nil
}

var (
	linkPreviewOffTrue = true
	linkPreviewOff     = &models.LinkPreviewOptions{IsDisabled: &linkPreviewOffTrue}
)

// sendMessage sends one chunk, falling back to plain text if the markdown
// conversion or send fails.
func (st *sharedTelegram) sendMessage(ctx context.Context, chatID int64, text string) (*models.Message, error) {
	var buf bytes.Buffer
	params := &bot.SendMessageParams{ChatID: chatID, Text: text, LinkPreviewOptions: linkPreviewOff}
	if err := tgmd.TGMD().Convert([]byte(text), &buf); err == nil {
		params.Text = buf.String()
		params.ParseMode = models.ParseModeMarkdown
	}

	msg, err := st.bot.SendMessage(ctx, params)
	if err != nil {
		slog.Info("telegram markdown send failed, falling back to plain text", tag, "error", err)
		msg, err = st.bot.SendMessage(ctx, &bot.SendMessageParams{ChatID: chatID, Text: text, LinkPreviewOptions: linkPreviewOff})
	}
	return msg, err
}

// editMessage updates a previously sent chunk, falling back to plain text
// if the markdown conversion or edit fails.
func (st *sharedTelegram) editMessage(ctx context.Context, chatID int64, messageID int, text string) error {
	var buf bytes.Buffer
	params := &bot.EditMessageTextParams{ChatID: chatID, MessageID: messageID, Text: text, LinkPreviewOptions: linkPreviewOff}
	if err := tgmd.TGMD().Convert([]byte(text), &buf); err == nil {
		params.Text = buf.String()
		params.ParseMode = models.ParseModeMarkdown
	}

	if _, err := st.bot.EditMessageText(ctx, params); err != nil {
		slog.Info("telegram markdown edit failed, falling back to plain text", tag, "error", err)
		_, err = st.bot.EditMessageText(ctx, &bot.EditMessageTextParams{ChatID: chatID, MessageID: messageID, Text: text, LinkPreviewOptions: linkPreviewOff})
		return err
	}
	return nil
}

func (st *sharedTelegram) deleteMessage(ctx context.Context, chatID int64, messageID int) error {
	_, err := st.bot.DeleteMessage(ctx, &bot.DeleteMessageParams{ChatID: chatID, MessageID: messageID})
	return err
}

// syncRealMessages reconciles the real messages (sent) with the target
// chunks: it edits existing messages whose text changed, sends new ones, and
// deletes surplus messages when chunks shrink. It stops at the first
// send/edit failure so the returned sent stays aligned with chunks.
func (st *sharedTelegram) syncRealMessages(ctx context.Context, chatID int64, chunks []string, sent []sentChunk) ([]sentChunk, error) {
	for i, text := range chunks {
		if i < len(sent) {
			if sent[i].text != text {
				if err := st.editMessage(ctx, chatID, sent[i].messageID, text); err != nil {
					return sent, err
				}
				sent[i].text = text
			}
			continue
		}
		msg, err := st.sendMessage(ctx, chatID, text)
		if err != nil {
			return sent, err
		}
		sent = append(sent, sentChunk{messageID: msg.ID, text: text})
	}

	// Delete surplus messages from the end so sent stays a contiguous
	// prefix; a failed delete keeps the rest for the next call to retry.
	for i := len(sent) - 1; i >= len(chunks); i-- {
		if err := st.deleteMessage(ctx, chatID, sent[i].messageID); err != nil {
			slog.Debug("telegram failed to delete surplus draft chunk", tag, "error", err)
			break
		}
		sent = sent[:i]
	}
	return sent, nil
}

// SendDraft updates the draft for this ctx, creating it on the first call.
// The channel generates its own draft ID, stable for the lifetime of the
// ctx; when the ctx is done the keep-alive loop stops and the draft is
// dropped.
func (st *sharedTelegram) SendDraft(ctx context.Context, target string, msg gateway.OutboundMessage) error {
	chatID, err := parseChatID(target)
	if err != nil {
		return err
	}

	st.draftsMu.Lock()
	ka, ok := st.drafts[chatID]
	if !ok {
		ka = &draftKeepAlive{ctx: ctx, draftID: fmt.Sprintf("%d", time.Now().UnixNano())}
		st.drafts[chatID] = ka
		go st.runDraftKeepAlive(chatID, ka)
	}
	st.draftsMu.Unlock()

	ka.mu.Lock()
	ka.chunks = renderOutboundMessage(msg)
	ka.mu.Unlock()
	return nil
}

// runDraftKeepAlive keeps ka's chunks in sync until ka.ctx ends. All chunks
// except the last are real messages (sent once, edited when their text
// changes); the last chunk is the draft, resent every
// draftKeepAliveInterval of silence. Real-message sends/edits/deletes run
// only when the chunks actually change; the typing hint is refreshed every
// typingInterval.
func (st *sharedTelegram) runDraftKeepAlive(chatID int64, ka *draftKeepAlive) {
	// The map entry is removed by Send (which consumes the draft's sent
	// chunks) or by the next SendDraft (which replaces it), not here: Send
	// runs after ka.ctx is cancelled and still needs the entry.
	lastSent := time.Time{}
	lastSentText := ""
	lastTyping := time.Time{}
	onTick := func() {
		ka.mu.Lock()
		chunks := slices.Clone(ka.chunks)
		sent := slices.Clone(ka.sent)
		ka.mu.Unlock()

		if time.Since(lastTyping) >= typingInterval {
			if err := st.sendTyping(ka.ctx, chatID); err != nil {
				slog.Debug("telegram typing refresh failed", tag, "error", err)
			} else {
				lastTyping = time.Now()
			}
		}
		sentRealChunks := []string{}
		for _, c := range sent {
			sentRealChunks = append(sentRealChunks, c.text)
		}
		realDraftChunks := []string{}
		draftText := ""
		if len(chunks) > 0 {
			realDraftChunks = chunks[:len(chunks)-1]
			draftText = chunks[len(chunks)-1]
		}
		if draftText != lastSentText || time.Since(lastSent) >= draftKeepAliveInterval || !slices.Equal(realDraftChunks, sentRealChunks) {
			if sent, err := st.syncRealMessages(ka.ctx, chatID, realDraftChunks, sent); err != nil {
				slog.Debug("telegram draft chunk sync failed", tag, "error", err)
			} else {
				ka.mu.Lock()
				ka.sent = sent
				ka.mu.Unlock()
				if err := st.sendMessageDraft(ka.ctx, chatID, ka.draftID, draftText); err != nil {
					slog.Debug("telegram draft keep-alive failed", tag, "error", err)
				} else {
					lastSent = time.Now()
					lastSentText = draftText
				}
			}
		}
	}

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	onTick()
	for {
		select {
		case <-ka.ctx.Done():
			return
		case <-ticker.C:
			onTick()
		}
	}
}

func (st *sharedTelegram) sendTyping(ctx context.Context, chatID int64) error {
	_, err := st.bot.SendChatAction(ctx, &bot.SendChatActionParams{ChatID: chatID, Action: models.ChatActionTyping})
	return err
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

func parseChatID(target string) (int64, error) {
	id, err := strconv.ParseInt(target, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid telegram target %q: %w", target, err)
	}
	return id, nil
}

// renderOutboundMessage renders the message into chunks, each at most
// maxMessageLen. Steps are packed in order; a step that exceeds the limit
// is split (see splitStep) and its pieces are packed the same way.
func renderOutboundMessage(msg gateway.OutboundMessage) []string {
	var chunks []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			chunks = append(chunks, cur.String())
			cur.Reset()
		}
	}
	for _, step := range msg.Content {
		s := renderStep(step)
		if len(s) <= maxMessageLen {
			if cur.Len()+len(s) <= maxMessageLen {
				cur.WriteString(s)
			} else {
				flush()
				cur.WriteString(s)
			}
		} else {
			flush()
			chunks = append(chunks, splitStep(s)...)
		}
	}
	flush()
	return chunks
}

// maxToolInputRunes caps how much of a tool call's input is shown.
const maxToolInputRunes = 50

// truncateRunes cuts s to at most n characters without splitting a multi-byte
// character, and appends "…" when it was cut.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func renderStep(step gateway.StepMessage) string {
	var b strings.Builder
	if step.Text != "" {
		fmt.Fprintf(&b, "\n%s  \n", strings.TrimSpace(step.Text))
	}
	for _, t := range step.ToolCalls {
		emoji := t.Emoji
		if emoji == "" {
			emoji = "🛠️"
		}
		fmt.Fprintf(&b, "%s **%s**  \n", emoji, t.Name)
		if t.Input != "" {
			input := truncateRunes(strings.TrimSpace(t.Input), maxToolInputRunes)
			if strings.Contains(input, "\n") {
				fmt.Fprintf(&b, "```\n%s\n```  \n", input)
			} else {
				fmt.Fprintf(&b, "▫️```%s```  \n", input)
			}
		}
	}
	return b.String()
}

// splitStep splits s (a single step that exceeds maxMessageLen) into chunks
// of at most maxMessageLen. It tries, in order, to break the text at "# "
// lines, "## " lines, "### " lines, blank lines, and finally every newline;
// a method is rejected if any of its pieces still exceeds the limit, in which
// case the original text is retried with the next method. The pieces of the
// first successful method are packed to fill each chunk as much as possible.
// If every method fails (a single line exceeds the limit), the text is
// hard-split by byte offset.
func splitStep(s string) []string {
	methods := []func(line, prev string) bool{
		func(line, _ string) bool { return strings.HasPrefix(line, "# ") },
		func(line, _ string) bool { return strings.HasPrefix(line, "## ") },
		func(line, _ string) bool { return strings.HasPrefix(line, "### ") },
		func(_, prev string) bool { return prev == "" },
		func(_, _ string) bool { return true },
	}
	for _, brk := range methods {
		if chunks := splitAndPack(s, brk); chunks != nil {
			return chunks
		}
	}
	var chunks []string
	for i := 0; i < len(s); i += maxMessageLen {
		chunks = append(chunks, s[i:min(i+maxMessageLen, len(s))])
	}
	return chunks
}

// splitAndPack splits s into pieces at the lines where brk reports a break,
// and packs the pieces (joined by "\n") into chunks of at most maxMessageLen.
// It returns nil if any piece exceeds the limit, so the caller can fall back
// to a coarser method.
func splitAndPack(s string, brk func(line, prev string) bool) []string {
	lines := strings.Split(s, "\n")
	var pieces []string
	var cur []string
	prev := ""
	for i, line := range lines {
		if i > 0 && brk(line, prev) {
			pieces = append(pieces, strings.Join(cur, "\n"))
			cur = nil
		}
		cur = append(cur, line)
		prev = line
	}
	pieces = append(pieces, strings.Join(cur, "\n"))

	for _, p := range pieces {
		if len(p) > maxMessageLen {
			return nil
		}
	}

	var chunks []string
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			chunks = append(chunks, b.String())
			b.Reset()
		}
	}
	for _, p := range pieces {
		if b.Len() > 0 && b.Len()+len(p)+1 > maxMessageLen {
			flush()
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(p)
	}
	flush()
	return chunks
}
