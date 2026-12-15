// The-one is a process supervisor for Linux containers.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/fmotalleb/the-one/internal/config"
	"github.com/fmotalleb/the-one/internal/supervisor"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("the-one", "error", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals := make(chan os.Signal, 2)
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
	validate := len(args) > 0 && args[0] == "validate"
	if validate {
		args = args[1:]
	}
	flags := flag.NewFlagSet("the-one", flag.ContinueOnError)
	var path string
	flags.StringVar(&path, "c", "./config.yaml", "configuration path or URL")
	flags.StringVar(&path, "config", "./config.yaml", "configuration path or URL")
	verbose := flags.Bool("v", false, "enable debug logging")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if *verbose {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}
	cfg, err := config.Load(ctx, path)
	if err != nil {
		return err
	}
	envs, err := cfg.Prepare(validate)
	if err != nil {
		return err
	}
	if !validate {
		return supervisor.New(cfg, envs).Run(ctx, signals)
	}
	fmt.Printf("valid configuration (%d active services)\n", len(cfg.Order))
	return nil
}
