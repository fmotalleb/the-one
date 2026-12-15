// The-one is a process supervisor for Linux containers.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/fmotalleb/the-one/internal/api"
	"github.com/fmotalleb/the-one/internal/config"
	"github.com/fmotalleb/the-one/internal/supervisor"
)

const validateCommand = "validate"

var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("the-one", "error", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const signalBuffer = 2
	signals := make(chan os.Signal, signalBuffer)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() {
		select {
		case <-signals:
			cancel()
		case <-ctx.Done():
			return
		}
	}()
	command := "run"
	if len(args) > 0 && (args[0] == validateCommand || args[0] == "status") {
		command = args[0]
		args = args[1:]
	}
	flags := flag.NewFlagSet("the-one", flag.ContinueOnError)
	var path string
	flags.StringVar(&path, "c", "./config.yaml", "configuration path or URL")
	flags.StringVar(&path, "config", "./config.yaml", "configuration path or URL")
	verbose := flags.Bool("v", false, "enable debug logging")
	flags.BoolVar(verbose, "verbose", false, "enable debug logging")
	showVersion := flags.Bool("version", false, "print version")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: the-one [validate|status] [options]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if *showVersion {
		fmt.Println(version)
		return nil
	}
	if *verbose {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug})))
	} else {
		slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	}
	return execute(ctx, signals, command, path)
}

func execute(ctx context.Context, signals <-chan os.Signal, command, path string) error {
	cfg, err := config.Load(ctx, path)
	if err != nil {
		return err
	}
	if command == "status" {
		return api.Status(ctx, cfg, os.Stdout)
	}
	envs, err := cfg.Prepare(command == validateCommand)
	if err != nil {
		return err
	}
	if command == validateCommand {
		fmt.Printf("valid configuration (%d active services)\n", len(cfg.Order))
		return nil
	}
	manager := supervisor.New(cfg, envs)
	if cfg.API.Enabled {
		srv, err := api.Start(ctx, cfg.API.Listen, version, manager.Snapshot)
		if err != nil {
			return fmt.Errorf("start API: %w", err)
		}
		defer srv.Close()
	}
	return manager.Run(ctx, signals)
}
