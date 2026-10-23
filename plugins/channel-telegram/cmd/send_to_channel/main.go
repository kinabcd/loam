// Command send_to_channel sends a one-off message through a TelegramChannel,
// for manual testing. The message is either the literal argument or the
// contents of a file when it starts with "@". With -draft the message is first
// shown as a draft (kept alive until Enter is pressed) and then promoted to a
// real message; without it the message is sent directly.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/kinabcd/loam/gateway"
	channeltelegram "github.com/kinabcd/loam/plugins/channel-telegram"
)

func main() {
	fs := flag.NewFlagSet("send_to_channel", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: %s [-draft] -token <token> -chat_id <id> [<msg>|@<file_name>]\n", os.Args[0])
		fs.PrintDefaults()
	}
	draft := fs.Bool("draft", false, "show as a draft first; press Enter to send it as a real message")
	token := fs.String("token", "", "Telegram bot token (required)")
	chatID := fs.String("chat_id", "", "target chat ID (required)")
	fs.Parse(os.Args[1:])

	if *token == "" || *chatID == "" || fs.NArg() != 1 {
		fs.Usage()
		os.Exit(2)
	}

	text := fs.Arg(0)
	if strings.HasPrefix(text, "@") {
		b, err := os.ReadFile(strings.TrimPrefix(text, "@"))
		if err != nil {
			fatal("read file: %v", err)
		}
		text = string(b)
	}

	ch, err := channeltelegram.NewTelegramChannel("send_to_channel", *token, []string{*chatID})
	if err != nil {
		fatal("create channel: %v", err)
	}
	msg := gateway.OutboundMessage{Content: []gateway.StepMessage{{Text: text}}}

	ctx := context.Background()
	if *draft {
		draftCtx, cancelDraft := context.WithCancel(ctx)
		if err := ch.SendDraft(draftCtx, *chatID, msg); err != nil {
			fatal("send draft: %v", err)
		}
		fmt.Fprintln(os.Stderr, "draft shown; press Enter to send it as a real message")
		fmt.Scanln()
		cancelDraft()
	}
	if err := ch.Send(ctx, *chatID, msg); err != nil {
		fatal("send: %v", err)
	}
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "send_to_channel: "+format+"\n", args...)
	os.Exit(1)
}
