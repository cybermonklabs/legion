// Command proxy-record captures the HTTP inputs of one unchanged command.
// Exit codes: 0 recorded, 1 capture or command failure, 2 invalid arguments.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/legion/tools/proxyreplay"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := proxyreplay.ExecuteRecord(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}
