package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Keep jq as the runner's existing index decoder. The same command and its
// outputs remain evidence; the slim-image helpers need neither jq nor Go.
const nativeManifestQuery = `
    [.manifests[] | select(.platform.os == "linux" and .platform.architecture == $arch) | .digest]
    | if length == 1 and (.[0] | test("^sha256:[0-9a-f]{64}$")) then .[0]
      else error("expected exactly one native linux/" + $arch + " platform digest") end
  `

type request struct {
	path          string
	stem          string
	base          string
	architectures []string
	after         []string
}

type requestState uint8

const (
	visiting requestState = iota + 1
	done
	skipped
	failed
)

type requestWalker struct {
	root         string
	out          string
	architecture string
	stderr       io.Writer
	states       map[string]requestState
	generate     func(context.Context, request) error
}

func discoverRequests(root string) ([]string, error) {
	var paths []string
	var problems []error
	for _, pkg := range []string{"envoy", "daemon"} {
		pattern := filepath.Join(root, "packages", pkg, "docker", "apt", "*.request")
		matches, err := filepath.Glob(pattern)
		if err == nil && len(matches) == 0 {
			err = fmt.Errorf("no APT requests found: %s", pattern)
		}
		paths = append(paths, matches...)
		problems = append(problems, err)
	}
	return paths, errors.Join(problems...)
}

func (w *requestWalker) all(ctx context.Context, paths []string) error {
	w.states = make(map[string]requestState)
	var problems []error
	for _, path := range paths {
		if ctx.Err() != nil {
			break
		}
		if err := w.visit(ctx, path); err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(append(problems, ctx.Err())...)
}

func (w *requestWalker) visit(ctx context.Context, path string) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	path = filepath.Clean(path)
	switch w.states[path] {
	case done, skipped:
		return nil
	case failed:
		return fmt.Errorf("request failed: %s", path)
	case visiting:
		return fmt.Errorf("cyclic after relationship: %s", path)
	}
	w.states[path] = visiting
	defer func() {
		if err != nil {
			w.states[path] = failed
		}
	}()
	stem := strings.TrimSuffix(filepath.Base(path), ".request")
	metadata := filepath.Join(w.out, "requests", stem+".metadata")
	req, err := readRequest(ctx, w.root, path, metadata, w.stderr)
	if err != nil {
		return err
	}
	if !slices.Contains(req.architectures, w.architecture) {
		w.states[path] = skipped
		return nil
	}
	for _, earlier := range req.after {
		if err := w.visit(ctx, filepath.Join(filepath.Dir(path), earlier+".request")); err != nil {
			return err
		}
	}
	if err := w.generate(ctx, req); err != nil {
		return err
	}
	w.states[path] = done
	return nil
}

func readRequest(ctx context.Context, root, path, metadata string, stderr io.Writer) (request, error) {
	req := request{path: path, stem: strings.TrimSuffix(filepath.Base(path), ".request")}
	out, err := os.Create(metadata)
	if err != nil {
		return req, err
	}
	// apt_metadata is the only request-language parser. Its stdout goes straight
	// to .metadata, without reserializing or normalizing any of its bytes.
	diagnostics, err := os.CreateTemp(filepath.Dir(metadata), ".metadata-stderr-")
	if err != nil {
		out.Close()
		return req, err
	}
	defer os.Remove(diagnostics.Name())
	defer diagnostics.Close()
	status, runErr := runProcess(ctx, root, out, diagnostics,
		"sh", "-c", `. "$1"; apt_metadata request "$2"`, "sh", filepath.Join(root, "scripts", "apt-lock-lib.sh"), path)
	closeErr := out.Close()
	_, seekErr := diagnostics.Seek(0, io.SeekStart)
	_, copyErr := io.Copy(stderr, diagnostics)
	if err := errors.Join(runErr, closeErr, seekErr, copyErr); err != nil {
		return req, err
	}
	if status != 0 {
		return req, fmt.Errorf("request metadata exited %d: %s", status, path)
	}
	data, err := os.ReadFile(metadata)
	if err != nil {
		return req, err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		key, value, _ := strings.Cut(line, ": ")
		switch key {
		case "base":
			req.base = value
		case "architectures":
			req.architectures = strings.Fields(value)
		case "after":
			req.after = strings.Fields(value)
		}
	}
	return req, nil
}

func (r *recorder) platform(ctx context.Context, stem string) (string, error) {
	status, err := r.capture(ctx, "requests", stem+"-platform", "jq", "-er", "--arg", "arch", r.architecture,
		nativeManifestQuery, filepath.Join(r.out, "requests", stem+"-index.stdout"))
	if err != nil {
		return "", err
	}
	if status != 0 {
		return "", fmt.Errorf("native manifest selection exited %d: %s", status, stem)
	}
	data, err := os.ReadFile(filepath.Join(r.out, "requests", stem+"-platform.stdout"))
	return strings.TrimRight(string(data), "\n"), err
}

func (r *recorder) generate(ctx context.Context, req request) error {
	status, err := r.capture(ctx, "requests", req.stem+"-index", "docker", "buildx", "imagetools", "inspect", "--raw", req.base)
	if err != nil {
		return err
	}
	if status != 0 {
		return fmt.Errorf("index inspection exited %d: %s", status, req.stem)
	}
	platform, err := r.platform(ctx, req.stem)
	if err != nil {
		return err
	}
	image, index, _ := strings.Cut(req.base, "@")
	relative, err := filepath.Rel(r.root, req.path)
	if err != nil {
		return err
	}
	name := "sandbox-inputs-" + rand.Text()
	// Killing a Docker client cannot stop its daemon-owned container. Remove
	// only this invocation's random name, including anonymous volumes, using
	// a fresh bounded context even when the capture was interrupted.
	defer func() {
		if status == 0 && ctx.Err() == nil {
			return // --rm already removed the completed container and its volumes.
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := r.capture(cleanup, "requests", req.stem+"-cleanup", "docker", "rm", "-f", "-v", name)
		if err != nil {
			fmt.Fprintln(r.stderr, err)
		}
	}()
	status, err = r.capture(ctx, "requests", req.stem+"-run", "docker", "run", "--rm", "--name", name,
		"--cpus", "2", "--memory", "2g", "--platform", "linux/"+r.architecture,
		"-v", r.root+":/src:ro", "-v", r.out+":/out", image+"@"+platform,
		"sh", "/src/scripts/apt-lock.sh", "/src/"+filepath.ToSlash(relative), r.architecture, index, platform, "/out")
	if err != nil {
		return err
	}
	if status != 0 {
		return fmt.Errorf("APT generation exited %d: %s", status, req.stem)
	}
	// docker run pulled this exact image into the local store. Host observation
	// failures, including inspection, do not change request success semantics.
	return r.observe(ctx, []observation{{req.stem + "-image-inspect", []string{"docker", "image", "inspect", image + "@" + platform}}})
}
