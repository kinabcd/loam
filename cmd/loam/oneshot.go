package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/kinabcd/loam/internal/slogext"
	"github.com/kinabcd/loam/oneshot"
)

func runOneshot(ctx context.Context, args []string) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		slog.Error("Error getting user config dir", "err", err)
		os.Exit(1)
	}
	loamConfigDir := filepath.Join(configDir, "loam")

	fs := flag.NewFlagSet("loam", flag.ExitOnError)
	configDirFlag := fs.String("config_dir", loamConfigDir, "Path to config directory")
	versionFlag := fs.Bool("version", false, "Print version information")
	debugFlag := fs.Bool("debug", false, "Enable debug mode")
	workspaceFlag := fs.String("workspace", "", "Path to the workspace directory (default: current directory)")
	loamPathFlag := fs.String("loam-path", "", "Path to loam's state directory - sessions, MEMORY.md, memory/, SOUL.md, skills (default: <workspace>/.loam)")
	modelFlag := fs.String("model", "", "Model to use, as <provider>/<model> (default: the \"model\" field in config.json)")
	modeFlag := fs.String("mode", "text", "Output mode: text, json, or stream-jsonl")
	sessionFlag := fs.String("session", "", "Session ID to use or create")
	continueFlag := fs.Bool("c", false, "Continue the last-used session")
	listFlag := fs.Bool("r", false, "List sessions and exit")
	fs.Parse(args)

	if *versionFlag {
		printVersion()
		fs.Usage()
		os.Exit(0)
	}

	var logLevel slog.Level = slog.LevelInfo
	if *debugFlag {
		logLevel = slog.LevelDebug
		slog.Info("🔍 Debug mode enabled")
	}
	slog.SetDefault(slog.New(slogext.NewTagHandler(os.Stderr, logLevel)))

	exclusive := 0
	for _, set := range []bool{*sessionFlag != "", *continueFlag, *listFlag} {
		if set {
			exclusive++
		}
	}
	if exclusive > 1 {
		fatal("error: -session, -c, and -r are mutually exclusive")
	}
	switch *modeFlag {
	case "text", "json", "stream-jsonl":
	default:
		fatal("error: -mode must be one of: text, json, stream-jsonl")
	}

	if err := oneshot.Run(ctx, oneshot.Options{
		ConfigDir: *configDirFlag,
		Workspace: *workspaceFlag,
		LoamPath:  *loamPathFlag,
		Model:     *modelFlag,
		Mode:      *modeFlag,
		Session:   *sessionFlag,
		Continue:  *continueFlag,
		List:      *listFlag,
		Args:      fs.Args(),
	}); err != nil {
		fatal("error: %v", err)
	}
}
