package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
)

var (
	version   = "dev"
	gitCommit string
	buildTime string
	goVersion string
)

func printVersion() {
	v := version
	if gitCommit != "" {
		v += fmt.Sprintf(" (git: %s)", gitCommit)
	}
	fmt.Printf("%s\n", v)
	if buildTime != "" {
		fmt.Printf("  Build: %s\n", buildTime)
	}
	if goVersion != "" {
		fmt.Printf("  Go: %s\n", goVersion)
	}
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	// --gateway must be the very first argument; it switches to an entirely
	// different flag set and run mode (see specs/gateway.md 8).
	if len(os.Args) > 1 && os.Args[1] == "--gateway" {
		runGateway(ctx, os.Args[2:])
		return
	}
	runOneshot(ctx, os.Args[1:])
}
