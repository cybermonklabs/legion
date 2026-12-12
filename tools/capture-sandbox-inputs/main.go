// Command capture-sandbox-inputs records native runner observations and resolves APT
// requests inside their platform-pinned images. It runs only on native CI runners.
// Exit codes: 0 captured, 1 a request or capture failed, 2 invalid arguments/output.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := execute(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}

const usage = "usage: capture-sandbox-inputs <checkout root> <amd64|arm64> <empty output directory>"

func execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, usage)
		return 0
	}
	if len(args) != 3 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if args[1] != "amd64" && args[1] != "arm64" {
		fmt.Fprintf(stderr, "unsupported native architecture: %s\n", args[1])
		return 2
	}
	root, err := filepath.Abs(args[0])
	if err == nil {
		root, err = filepath.EvalSymlinks(root)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		fmt.Fprintf(stderr, "checkout root is not a directory: %s\n", root)
		return 2
	}
	out, err := prepareOutput(args[2])
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	r := &recorder{root: root, out: out, architecture: args[1], stdout: stdout, stderr: stderr}
	if err := r.run(ctx); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func prepareOutput(path string) (string, error) {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return "", err
	}
	out, err := filepath.Abs(path)
	if err == nil {
		out, err = filepath.EvalSymlinks(out)
	}
	if err != nil {
		return "", err
	}
	dir, err := os.Open(out)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(1)
	if len(names) != 0 {
		return "", fmt.Errorf("capture output directory is not empty: %s", out)
	}
	if !errors.Is(err, io.EOF) {
		return "", err
	}
	return out, nil
}

func (r *recorder) run(ctx context.Context) error {
	for _, name := range []string{"host", "requests"} {
		if err := os.Mkdir(filepath.Join(r.out, name), 0o755); err != nil {
			return err
		}
	}
	// A host capability failure is evidence, not a failed request. Storage failures
	// still fail the capture, since they would leave incomplete evidence.
	hostErr := r.observe(ctx, hostObservations)
	paths, discoverErr := discoverRequests(r.root)
	walk := requestWalker{root: r.root, out: r.out, architecture: r.architecture, stderr: r.stderr, generate: r.generate}
	requestErr := walk.all(ctx, paths)
	err := errors.Join(hostErr, discoverErr, requestErr, ctx.Err())
	status := "0\n"
	if err != nil {
		status = "1\n"
	}
	return errors.Join(err, os.WriteFile(filepath.Join(r.out, "capture.status"), []byte(status), 0o644))
}
