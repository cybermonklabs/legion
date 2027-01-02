package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/legion/tools/legion-cli-release/internal/release"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := release.Execute(ctx, os.Args[1:], os.Stdout, os.Stderr, nil)
	stop()
	os.Exit(code)
}
