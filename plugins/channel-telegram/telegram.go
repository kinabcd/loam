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
)

var tagTelegram = slog.String("tag", "telegram")

// draftKeepAliveInterval is how long a draft can go unrefreshed before
// TelegramChannel resends it on the draft owner's behalf. Telegram clears a
// message draft that isn't refreshed within a few seconds (observed ~4s).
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

// TelegramChannel is a Channel backed by the Telegram Bot API. A single
// instance can serve any number of chats; allowedChatIDs is a fail-closed
// allowlist - an empty list rejects every chat.
type TelegramChannel struct {
	name           string
	allowedChatIDs map[string]struct{}

	bot      *bot.Bot
	callback func(gateway.InboundMessage)

	draftsMu sync.Mutex
	drafts   map[string]*draftKeepAlive // draftID -> keep-alive loop
}

// NewTelegramChannel creates a TelegramChannel. allowedChatIDs is fail-closed:
// empty means no chat is allowed to talk to this bot at all.
func NewTelegramChannel(name, token string, allowedChatIDs []string) (*TelegramChannel, error) {
	tc := &TelegramChannel{
		name:           name,
		allowedChatIDs: make(map[string]struct{}, len(allowedChatIDs)),
		drafts:         make(map[string]*draftKeepAlive),
	}
	for _, id := range allowedChatIDs {
		tc.allowedChatIDs[id] = struct{}{}
	}

	b, err := bot.New(token, bot.WithDefaultHandler(tc.handler))
	if err != nil {
		return nil, fmt.Errorf("failed to create telegram bot: %w", err)
	}
	tc.bot = b
	return tc, nil
}

func (c *TelegramChannel) Name() string { return c.name }

func (c *TelegramChannel) isAllowed(chatID string) bool {
	_, ok := c.allowedChatIDs[chatID]
	return ok
}

func (c *TelegramChannel) Listen(ctx context.Context, callback func(gateway.InboundMessage)) error {
	if c.callback != nil {
		return fmt.Errorf("channel already listening")
	}
	c.callback = callback

	me, err := c.bot.GetMe(ctx)
	if err != nil {
		return fmt.Errorf("failed to start long polling: %w", err)
	}
	slog.Info("telegram bot connected", tagTelegram, "username", me.Username)
	go c.bot.Start(ctx)
	return nil
}

func (c *TelegramChannel) Send(ctx context.Context, target string, msg gateway.OutboundMessage) error {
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

	if _, err := c.bot.SendMessage(ctx, tgMsg); err != nil {
		slog.Info("telegram markdown send failed, falling back to plain text", tagTelegram, "error", err)
		_, err = c.bot.SendMessage(ctx, &bot.SendMessageParams{ChatID: chatID, Text: msg.Content})
		return err
	}
	return nil
}

// SendTyping sends a typing indicator immediately and then every
// typingInterval until the returned cancel function is called or ctx is
// done.
func (c *TelegramChannel) SendTyping(ctx context.Context, target string) (func(), error) {
	chatID, err := parseChatID(target)
	if err != nil {
		return nil, err
	}
	if _, err := c.bot.SendChatAction(ctx, &bot.SendChatActionParams{ChatID: chatID, Action: models.ChatActionTyping}); err != nil {
		return nil, err
	}

	stopCh := make(chan struct{})
	go func() {
		ticker := time.NewTicker(typingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopCh:
				return
			case <-ticker.C:
				if _, err := c.bot.SendChatAction(ctx, &bot.SendChatActionParams{ChatID: chatID, Action: models.ChatActionTyping}); err != nil {
					slog.Warn("telegram typing refresh failed", tagTelegram, "error", err)
				}
			}
		}
	}()
	return func() { close(stopCh) }, nil
}

func (c *TelegramChannel) SendDraft(ctx context.Context, target, draftID, text string) error {
	chatID, err := parseChatID(target)
	if err != nil {
		return err
	}

	c.draftsMu.Lock()
	ka, ok := c.drafts[draftID]
	if !ok {
		ka = &draftKeepAlive{ctx: ctx, stop: make(chan struct{}), done: make(chan struct{})}
		c.drafts[draftID] = ka
		go c.runDraftKeepAlive(chatID, draftID, ka)
	}
	c.draftsMu.Unlock()

	ka.mu.Lock()
	ka.text = text
	ka.lastSent = time.Time{}
	ka.mu.Unlock()
	return nil
}

// runDraftKeepAlive resends ka's current text every draftKeepAliveInterval
// of silence, until ClearDraft(draftID) stops it or ka.ctx ends.
func (c *TelegramChannel) runDraftKeepAlive(chatID int64, draftID string, ka *draftKeepAlive) {
	defer close(ka.done)
	defer func() {
		c.draftsMu.Lock()
		if c.drafts[draftID] == ka {
			delete(c.drafts, draftID)
		}
		c.draftsMu.Unlock()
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
			if err := c.sendMessageDraft(ka.ctx, chatID, draftID, text); err != nil {
				slog.Debug("telegram draft keep-alive failed", tagTelegram, "error", err)
				continue
			}
			ka.mu.Lock()
			ka.lastSent = time.Now()
			ka.mu.Unlock()
		}
	}
}

func (c *TelegramChannel) sendMessageDraft(ctx context.Context, chatID int64, draftID, text string) error {
	var buf bytes.Buffer
	params := &bot.SendMessageDraftParams{ChatID: chatID, DraftID: draftID, Text: text}
	if err := tgmd.TGMD().Convert([]byte(text), &buf); err == nil {
		params.Text = buf.String()
		params.ParseMode = models.ParseModeMarkdown
	}
	_, err := c.bot.SendMessageDraft(ctx, params)
	return err
}

// ClearDraft stops this draft's keep-alive resend loop. It does not call the
// Bot API: an empty-text SendMessageDraft renders as a bare "..." placeholder
// instead of disappearing, so the real answer sent via Send supersedes the draft on its own once the keep-alive loop stops refreshing it.
func (c *TelegramChannel) ClearDraft(ctx context.Context, target, draftID string) error {
	c.draftsMu.Lock()
	ka, ok := c.drafts[draftID]
	if ok {
		delete(c.drafts, draftID)
	}
	c.draftsMu.Unlock()
	if ok {
		close(ka.stop)
		<-ka.done
	}
	return nil
}

func (c *TelegramChannel) handler(ctx context.Context, b *bot.Bot, update *models.Update) {
	message := update.Message
	if message == nil {
		return
	}
	user := message.From
	if user == nil {
		return
	}

	chatIDStr := strconv.FormatInt(message.Chat.ID, 10)
	if !c.isAllowed(chatIDStr) {
		slog.Debug("telegram message rejected by allowlist", tagTelegram, "chat_id", chatIDStr)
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
				slog.Info("telegram failed to cleanup temp file", tagTelegram, "file", file, "error", err.Error())
			}
		}
	}()

	content = append(content, message.Text, message.Caption)

	if len(message.Photo) > 0 {
		photo := message.Photo[len(message.Photo)-1]
		if photoPath := c.downloadFile(ctx, photo.FileID, ".jpg"); photoPath != "" {
			localFiles = append(localFiles, photoPath)
			if b64, err := LocalImageAsBase64(photoPath); err == nil {
				mediaPaths = append(mediaPaths, b64)
			}
		}
	}
	if message.Voice != nil {
		if voicePath := c.downloadFile(ctx, message.Voice.FileID, ".ogg"); voicePath != "" {
			localFiles = append(localFiles, voicePath)
			if b64, err := LocalFileAsBase64(voicePath, "audio/ogg"); err == nil {
				mediaPaths = append(mediaPaths, b64)
			}
			content = append(content, fmt.Sprintf("[voice](%s)", voicePath))
		}
	}
	if message.Audio != nil {
		if audioPath := c.downloadFile(ctx, message.Audio.FileID, ".mp3"); audioPath != "" {
			localFiles = append(localFiles, audioPath)
			if b64, err := LocalFileAsBase64(audioPath, "audio/mpeg"); err == nil {
				mediaPaths = append(mediaPaths, b64)
			}
			content = append(content, fmt.Sprintf("[audio](%s)", audioPath))
		}
	}
	if message.Document != nil {
		if docPath := c.downloadFile(ctx, message.Document.FileID, ""); docPath != "" {
			localFiles = append(localFiles, docPath)
			if b64, err := LocalImageAsBase64(docPath); err == nil {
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
		ChannelName: c.name,
		Sender:      sender,
		Target:      chatIDStr,
		Content:     strings.Join(content, "\n"),
		Media:       mediaPaths,
		Metadata: map[string]string{
			"message_id": strconv.Itoa(message.ID),
			"user_id":    senderID,
			"username":   user.Username,
			"first_name": user.FirstName,
			"is_group":   strconv.FormatBool(message.Chat.Type != "private"),
		},
	}

	if c.callback != nil {
		c.callback(inbound)
	}
}

func (c *TelegramChannel) downloadFile(ctx context.Context, fileID, ext string) string {
	file, err := c.bot.GetFile(ctx, &bot.GetFileParams{FileID: fileID})
	if err != nil {
		slog.Error("telegram failed to get file", tagTelegram, "error", err, "file_id", fileID)
		return ""
	}
	if file.FilePath == "" {
		return ""
	}
	url := c.bot.FileDownloadLink(file)
	filename := file.FilePath + ext
	return DownloadFile(ctx, url, filename, DownloadOptions{LoggerPrefix: "telegram"})
}

func parseChatID(target string) (int64, error) {
	id, err := strconv.ParseInt(target, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid telegram target %q: %w", target, err)
	}
	return id, nil
}
