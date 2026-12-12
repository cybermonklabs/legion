// Command proxy-info-lock writes the SHA-256 lock of every Go module .info file
// the worker image ships: go.sum binds each .mod and .zip, and this lock binds the
// .info files' exact bytes. Go does not store the proxy's .info response: it
// decodes it and writes its own JSON encoding into the module cache (writeDiskStat
// in cmd/go/internal/modfetch), which drops Origin's TagSum, TagPrefix and
// RepoSum, and Ref for a pseudo-version. So the lock binds the bytes the image
// ships, which depend on the proxy's Version, Time and Origin and on the Go
// version that writes them. Run it from the repository root, with the worker
// image's Go version on PATH, after any change to go.work, go.work.sum, the go.mod
// or go.sum of packages/daemon, packages/envoy or tools, or that Go version:
//
//	go run ./tools/proxyreplay/cmd/proxy-info-lock [<output lock path>]
//
// It needs network access to proxy.golang.org, and about 400 MiB of scratch under
// the temporary directory (TMPDIR). It copies those module files into a scratch
// workspace, drops ./packages/envoy/infra from its go.work as the worker image's
// go-modules stage does, and runs `go mod download` there through proxy-record
// with a fresh module cache and no inherited environment but PATH. proxy-record
// records each request's escaped path, where Go's client sends a module path's !
// escape as %21, and the cache stores the unescaped path. So for each successful
// .info response it recorded, it writes a lock row at the unescaped path, the
// path of the file Go wrote below the fresh cache's cache/download tree, with that
// file's SHA-256. It runs proxy-verify on that lock against the tree, which
// refuses a cached .info file the lock does not name, and replaces the output only
// after verification passes. Exit codes: 0 written, 1 failure, 2 invalid arguments.
package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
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

// writeInfoLock writes a candidate lock beside output with one row for each
// successful .info response the capture recorded: the response's status and
// content type, its path unescaped, which is the cache's path for that file and
// the path proxy-verify reads the row at, and the SHA-256 of the file Go wrote at
// that path below cacheRoot, since the cache holds Go's own encoding of the
// response rather than the proxy's bytes. It refuses a recorded path it cannot
// unescape and two recorded paths that unescape to one. It runs proxy-verify on
// the candidate against cacheRoot, which refuses a cached .info file the lock
// does not name, and renames the candidate over output only when that passes.
func writeInfoLock(capturePath, cacheRoot, output string, stderr io.Writer) (int, error) {
	file, err := os.Open(capturePath)
	if err != nil {
		return 0, err
	}
	record, readErr := proxyreplay.ReadRecord(file)
	if err := errors.Join(readErr, file.Close()); err != nil {
		return 0, fmt.Errorf("record %s: %w", capturePath, err)
	}
	root, err := os.OpenRoot(cacheRoot)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	lock := proxyreplay.Record{Upstream: upstream}
	recordedAt := make(map[string]string)
	for _, response := range record.Responses {
		if response.Status != 200 || !strings.HasSuffix(response.Path, ".info") {
			continue
		}
		cachePath, err := url.PathUnescape(response.Path)
		if err != nil {
			return 0, fmt.Errorf("recorded path %q: %w", response.Path, err)
		}
		if other, ok := recordedAt[cachePath]; ok {
			return 0, fmt.Errorf("recorded paths %q and %q both unescape to %q", other, response.Path, cachePath)
		}
		recordedAt[cachePath] = response.Path
		digest, err := cachedDigest(root, strings.TrimPrefix(cachePath, "/"))
		if err != nil {
			return 0, fmt.Errorf("cached file %q for recorded path %q: %w", cachePath, response.Path, err)
		}
		response.Path, response.File, response.SHA256 = cachePath, "", digest
		lock.Responses = append(lock.Responses, response)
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
		return 0, fmt.Errorf("proxy-verify exited %d: the cached .info files do not match the candidate lock", status)
	}
	if err := os.Chmod(candidate.Name(), 0o644); err != nil {
		return 0, err
	}
	if err := os.Rename(candidate.Name(), output); err != nil {
		return 0, err
	}
	return len(lock.Responses), nil
}

// cachedDigest returns the SHA-256 of the regular file name below root. It reads
// the file's mode without following a link, so a link, a fifo or a directory is
// refused before any open.
func cachedDigest(root *os.Root, name string) (string, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("not a regular file (type %s)", info.Mode().Type())
	}
	file, err := root.Open(name)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	_, copyErr := io.Copy(hash, file)
	if err := errors.Join(copyErr, file.Close()); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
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
