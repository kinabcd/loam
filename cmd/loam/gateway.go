package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/kinabcd/loam/gateway"
	"github.com/kinabcd/loam/internal/slogext"
	channelconsole "github.com/kinabcd/loam/plugins/channel-console"
	channeltelegram "github.com/kinabcd/loam/plugins/channel-telegram"
	"github.com/kinabcd/loam/plugins/cron"
	sessioncommand "github.com/kinabcd/loam/plugins/session-command"
	"github.com/kinabcd/loam/plugins/webui"
)

// runGateway is the --gateway entry point. It uses its own flag.FlagSet,
// independent of the single-shot CLI's flags (-mode, -session, -r, ... don't
// apply to a long-running daemon).
func runGateway(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("loam --gateway", flag.ExitOnError)

	defaultConfigDir, err := os.UserConfigDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error: cannot determine user config dir:", err)
		os.Exit(1)
	}
	configDirFlag := fs.String("config_dir", filepath.Join(defaultConfigDir, "loam"), "Path to config directory (gateway.json lives here)")
	debugFlag := fs.Bool("debug", false, "Enable debug mode")
	fs.Parse(args)

	logLevel := slog.LevelInfo
	if *debugFlag {
		logLevel = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slogext.NewTagHandler(os.Stderr, logLevel)))

	cfgPath := filepath.Join(*configDirFlag, "gateway.json")
	cfg, err := gateway.LoadConfig(cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}

	gw, err := gateway.New(cfg,
		channelconsole.NewPlugin(),
		channeltelegram.NewPlugin(),
		sessioncommand.NewPlugin(),
		cron.NewPlugin(),
		webui.NewPlugin(),
	)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}

	slog.Info("gateway starting")
	if err := gw.Run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	slog.Info("gateway stopped")
}
