// Command proxy-replay serves verified HTTP inputs for one unchanged command.
// Exit codes: 0 clean replay, 1 violation or setup failure, 2 invalid arguments;
// otherwise it preserves the child command's nonzero exit status.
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
	status := proxyreplay.ExecuteReplay(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}
