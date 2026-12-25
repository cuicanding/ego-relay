package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"ego-relay/internal/agent"
	"ego-relay/internal/connector"
	"ego-relay/internal/relay"
)

const version = "0.2.0"

func main() {
	os.Exit(realMain())
}

func realMain() int {
	base := strings.ToLower(filepath.Base(os.Args[0]))
	if strings.HasPrefix(base, "ego-browser") {
		return runAgent(os.Args[1:])
	}
	if len(os.Args) < 2 {
		usage()
		return 2
	}
	switch os.Args[1] {
	case "serve":
		return runServe(os.Args[2:])
	case "connector":
		return runConnector(os.Args[2:])
	case "agent":
		return runAgent(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Println(version)
		return 0
	case "help", "--help", "-h":
		usage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage()
		return 2
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `ego-relay %s

Usage:
  ego-relay serve     --config /path/config.json
  ego-relay connector --config /path/connector.json
  ego-relay agent     [--config /path/agent.json]

For the home Linux agent, link this binary as "ego-browser":
  ln -s /path/to/ego-relay ~/.local/bin/ego-browser

When invoked as ego-browser, the agent shim forwards stdin and argv to the
mapped remote browser and streams its output back.
`, version)
}

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	cfgPath := fs.String("config", "config.json", "relay config file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := relay.LoadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ego-relay: load config: %v\n", err)
		return 1
	}
	r, err := relay.NewRelay(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ego-relay: init: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := r.ListenAndServe(ctx); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "ego-relay: serve: %v\n", err)
		return 1
	}
	return 0
}

func runConnector(args []string) int {
	fs := flag.NewFlagSet("connector", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	cfgPath := fs.String("config", "connector.json", "connector config file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := connector.LoadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ego-relay connector: load config: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := connector.Run(ctx, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "ego-relay connector: %v\n", err)
		return 1
	}
	return 0
}

func runAgent(args []string) int {
	// The shim must accept the same argv as ego-browser. A --config flag is
	// intentionally not parsed because it would collide with upstream argv.
	_ = args
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return agent.Run(ctx, args)
}
