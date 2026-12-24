package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "report" {
		os.Exit(report(os.Args[2:], os.Stdout))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(exitCode(err))
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: ci-webhook-replay replay|observe|verify|keeper|report [flags]")
	}
	switch args[0] {
	case "replay":
		return replay(ctx, args[1:])
	case "observe":
		return observe(ctx, args[1:])
	case "verify":
		return verifyCmd(ctx, args[1:])
	case "keeper":
		return keeper(args[1:], os.Stdout)
	}
	return fmt.Errorf("unknown command %q: want replay, observe, verify, keeper or report", args[0])
}
