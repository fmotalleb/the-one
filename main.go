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
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("the-one", "error", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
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
	if !validate {
		return fmt.Errorf("supervisor is unavailable")
	}
	if _, err = cfg.Prepare(true); err != nil {
		return err
	}
	fmt.Printf("valid configuration (%d active services)\n", len(cfg.Order))
	return nil
}
