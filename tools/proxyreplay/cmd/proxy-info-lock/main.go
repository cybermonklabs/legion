// Command proxy-info-lock writes the SHA-256 lock of every Go module .info file
// the worker image ships: go.sum binds each .mod and .zip, and this lock binds the
// .info files' exact bytes (Version, Time and Origin). Run it from the repository
// root after any change to go.work, go.work.sum, or the go.mod or go.sum of
// packages/daemon, packages/envoy or tools:
//
//	go run ./tools/proxyreplay/cmd/proxy-info-lock [<output lock path>]
//
// It needs network access to proxy.golang.org, and about 400 MiB of scratch under
// the temporary directory (TMPDIR). It copies those module files into a scratch
// workspace, drops ./packages/envoy/infra from its go.work as the worker image's
// go-modules stage does, and runs `go mod download` there through proxy-record
// with a fresh module cache and no inherited environment but PATH. It writes the
// recorded successful .info rows as the lock, runs proxy-verify on that lock
// against the fresh cache's cache/download tree, and replaces the output only
// after verification passes. Exit codes: 0 written, 1 failure, 2 invalid arguments.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/tools/proxyreplay"
)

const (
	upstream      = "https://proxy.golang.org"
	defaultOutput = "packages/daemon/docker/go-proxy-info.lock"
	usage         = "usage: proxy-info-lock [<output lock path>]"
)

// moduleFiles are the files the worker image's go-modules stage copies before its download.
var moduleFiles = []string{
	"go.work", "go.work.sum",
	"packages/daemon/go.mod", "packages/daemon/go.sum",
	"packages/envoy/go.mod", "packages/envoy/go.sum",
	"tools/go.mod", "tools/go.sum",
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := execute(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}

func execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("proxy-info-lock", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, usage)
			return 0
		}
		fmt.Fprintf(stderr, "proxy-info-lock: %v\n%s\n", err, usage)
		return 2
	}
	if flags.NArg() > 1 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	output := defaultOutput
	if flags.NArg() == 1 {
		output = flags.Arg(0)
	}
	rows, err := generate(ctx, output, stdout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "proxy-info-lock: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "proxy-info-lock: wrote %d rows to %s\n", rows, output)
	return 0
}

func generate(ctx context.Context, output string, stdout, stderr io.Writer) (rows int, err error) {
	scratch, err := os.MkdirTemp("", "go-proxy-info-lock-")
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, removeScratch(scratch)) }()
	workspace := filepath.Join(scratch, "workspace")
	for _, path := range moduleFiles {
		if err := copyFile(path, filepath.Join(workspace, filepath.FromSlash(path))); err != nil {
			return 0, err
		}
	}
	recorder := filepath.Join(scratch, "proxy-record")
	if err := run(ctx, append(os.Environ(), "GOWORK=off"), stdout, stderr,
		"go", "-C", "tools", "build", "-o", recorder, "./proxyreplay/cmd/proxy-record"); err != nil {
		return 0, err
	}
	cleanEnv := []string{"PATH=" + os.Getenv("PATH"), "GOTOOLCHAIN=local", "GOENV=off", "GOFLAGS="}
	for _, name := range []string{"GOPATH", "GOMODCACHE", "GOCACHE", "HOME", "TMPDIR"} {
		dir := filepath.Join(scratch, strings.ToLower(name))
		if err := os.Mkdir(dir, 0o700); err != nil {
			return 0, err
		}
		cleanEnv = append(cleanEnv, name+"="+dir)
	}
	if err := run(ctx, cleanEnv, stdout, stderr,
		"go", "-C", workspace, "work", "edit", "-dropuse=./packages/envoy/infra"); err != nil {
		return 0, err
	}
	capture := filepath.Join(scratch, "capture")
	if err := run(ctx, cleanEnv, stdout, stderr,
		recorder, "--upstream", upstream, "--env", "GOPROXY", "--out", capture, "--",
		"go", "-C", workspace, "mod", "download"); err != nil {
		return 0, err
	}
	return writeInfoLock(filepath.Join(capture, "record.json"), filepath.Join(scratch, "gomodcache", "cache", "download"), output, stderr)
}

func run(ctx context.Context, env []string, stdout, stderr io.Writer, name string, args ...string) error {
	command := exec.CommandContext(ctx, name, args...)
	command.Env, command.Stdout, command.Stderr = env, stdout, stderr
	// An interrupt lets proxy-record stop its command's process group and finish its capture;
	// a child that outlives the delay is killed.
	command.Cancel = func() error { return command.Process.Signal(os.Interrupt) }
	command.WaitDelay = 10 * time.Second
	if err := command.Run(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func copyFile(source, destination string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	return errors.Join(copyErr, out.Close())
}

// writeInfoLock writes the capture's successful .info rows as a candidate beside
// output, runs proxy-verify on that candidate against cacheRoot, and renames it
// over output only when every cached .info file matches.
func writeInfoLock(capturePath, cacheRoot, output string, stderr io.Writer) (int, error) {
	file, err := os.Open(capturePath)
	if err != nil {
		return 0, err
	}
	record, readErr := proxyreplay.ReadRecord(file)
	if err := errors.Join(readErr, file.Close()); err != nil {
		return 0, fmt.Errorf("record %s: %w", capturePath, err)
	}
	lock := proxyreplay.Record{Upstream: upstream}
	for _, response := range record.Responses {
		if response.Status == 200 && strings.HasSuffix(response.Path, ".info") {
			response.File = ""
			lock.Responses = append(lock.Responses, response)
		}
	}
	candidate, err := os.CreateTemp(filepath.Dir(output), ".go-proxy-info-lock-")
	if err != nil {
		return 0, err
	}
	defer os.Remove(candidate.Name())
	writeErr := proxyreplay.WriteRecord(candidate, lock)
	closeErr := candidate.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return 0, err
	}
	if status := proxyreplay.ExecuteVerify([]string{"--record", candidate.Name(), "--root", cacheRoot, "--suffix", ".info"}, io.Discard, stderr); status != 0 {
		return 0, fmt.Errorf("proxy-verify exited %d: the cached .info files differ from the recorded responses", status)
	}
	if err := os.Chmod(candidate.Name(), 0o644); err != nil {
		return 0, err
	}
	if err := os.Rename(candidate.Name(), output); err != nil {
		return 0, err
	}
	return len(lock.Responses), nil
}

// removeScratch makes the read-only directories Go extracts modules into writable, then removes dir.
func removeScratch(dir string) error {
	walkErr := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.Chmod(path, 0o700)
		}
		return nil
	})
	return errors.Join(walkErr, os.RemoveAll(dir))
}
