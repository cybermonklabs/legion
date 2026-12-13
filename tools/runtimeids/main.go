// Command runtimeids measures the requested host runtime inputs, without changing
// their installations or environment. These values are not test-result input keys.
// Exit codes: 0 measured, 1 a measurement failed, 2 invalid arguments.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
)

const usage = "usage: runtimeids NAME... (DOCKER_SERVER BUILDX BUILDKIT COMPOSE SKOPEO LOCALE PULUMI PULUMI_DOCKER_PLUGIN CLAUDE_CODE CODEX ZSH TMUX COREUTILS USER GH PYTHON LIBPQ PERL OPENSSL NAMESPACES KERNEL BUSYBOX DISPATCH_WEB_DIST)"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := execute(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}

func execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, usage)
		return 0
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	// Validate the entire request before even resolving a tool.
	for _, name := range args {
		switch name {
		case "DOCKER_SERVER", "BUILDX", "BUILDKIT", "COMPOSE", "SKOPEO", "LOCALE", "PULUMI", "PULUMI_DOCKER_PLUGIN", "CLAUDE_CODE", "CODEX", "ZSH", "TMUX", "COREUTILS", "USER",
			"GH", "PYTHON", "LIBPQ", "PERL", "OPENSSL", "NAMESPACES", "KERNEL", "BUSYBOX", "DISPATCH_WEB_DIST":
		default:
			fmt.Fprintf(stderr, "runtimeids: unknown identity %q\n%s\n", name, usage)
			return 2
		}
	}
	names := slices.Clone(args)
	slices.Sort(names)
	names = slices.Compact(names)
	m, err := newMeasurement()
	if err != nil {
		fmt.Fprintf(stderr, "runtimeids: %v\n", err)
		return 1
	}
	var batch strings.Builder
	for _, name := range names {
		value, err := m.measure(ctx, name)
		if err != nil {
			fmt.Fprintf(stderr, "runtimeids: %s: %v\n", name, err)
			return 1
		}
		identity, err := inputidentity.Identity(value)
		if err != nil {
			fmt.Fprintf(stderr, "runtimeids: %s: %v\n", name, err)
			return 1
		}
		fmt.Fprintf(&batch, "LEGION_ID_%s=%s\n", name, identity)
	}
	// No successful prefix is emitted when a later measurement fails.
	if _, err := io.WriteString(stdout, batch.String()); err != nil {
		fmt.Fprintf(stderr, "runtimeids: write identities: %v\n", err)
		return 1
	}
	return 0
}
