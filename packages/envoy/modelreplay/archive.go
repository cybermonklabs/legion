package modelreplay

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

const TraceArchivesEnv = "LEGION_TEST_MODEL_TRACE_ARCHIVES"

const archiveDir = "/model-traces/"

func archiveOptions(opts RunOptions, version, evaluator string) string {
	module := ""
	if opts.Module != "" {
		module = " --main=" + opts.Module
	}
	return fmt.Sprintf("%s%s --n-traces=%d --max-samples=%d --max-steps=%d --seed=%s --mbt --n-threads=1 --backend=rust --verbosity=1\nquint %s\nquint-evaluator %s\n",
		opts.Main, module, opts.Traces, opts.Samples, opts.Steps, opts.Seed, version, evaluator)
}

func archivedQuint() (QuintRunner, error) {
	root, err := RepoRoot()
	if err != nil {
		return QuintRunner{}, err
	}
	version, evaluator, err := readQuintPins(root)
	if err != nil {
		return QuintRunner{}, err
	}
	return QuintRunner{root: root, version: version, evaluator: evaluator}, nil
}

func (q QuintRunner) archived(t testing.TB, names string, opts RunOptions) []Trace {
	t.Helper()
	srcdir := os.Getenv("TEST_SRCDIR")
	if !filepath.IsAbs(srcdir) {
		t.Fatalf("model replay unavailable: %s names archives in the Bazel runfiles, and TEST_SRCDIR %q is not an absolute path", TraceArchivesEnv, srcdir)
	}
	archives := strings.Fields(names)
	if len(archives) == 0 {
		t.Fatalf("model replay unavailable: %s is set and names no archive", TraceArchivesEnv)
	}
	want := archiveOptions(opts, q.version, q.evaluator)
	var sameOptions, found, others []string
	for _, name := range archives {
		if !filepath.IsLocal(name) || path.Clean(name) != name || !strings.HasPrefix(name, "_main/") ||
			!strings.Contains(name, archiveDir) || !strings.HasSuffix(name, ".tar") {
			t.Fatalf("model replay unavailable: %s names %q, want a runfiles path _main/<package>%s<name>.tar", TraceArchivesEnv, name, archiveDir)
		}
		file := filepath.Join(srcdir, name)
		options, err := readArchiveOptions(file)
		if err != nil {
			t.Fatalf("model replay unavailable: %v", err)
		}
		if options != want {
			continue
		}
		sameOptions = append(sameOptions, name)
		if _, err := q.readArchive(file, opts.Main, false); errors.Is(err, errOtherModel) {
			others = append(others, err.Error())
			continue
		} else if err != nil {
			t.Fatalf("model replay unavailable: %v", err)
		}
		found = append(found, name)
	}
	switch {
	case len(sameOptions) == 0:
		t.Fatalf("model replay unavailable: %s names no archive of %q: %q", TraceArchivesEnv, want, archives)
	case len(found) == 0:
		t.Fatalf("model replay unavailable: %s names archives of %q, and none holds the current model files under %s:\n%s",
			TraceArchivesEnv, want, q.root, strings.Join(others, "\n"))
	case len(found) > 1:
		t.Fatalf("model replay unavailable: %s names %d archives of %q with the current model files, want one: %q", TraceArchivesEnv, len(found), want, found)
	}
	traces, err := q.readArchive(filepath.Join(srcdir, found[0]), opts.Main, true)
	if err != nil {
		t.Fatalf("model replay unavailable: %v", err)
	}
	t.Logf("Quint traces of %s %s (seed %s) read from %s", opts.Main, opts.Module, opts.Seed, found[0])
	for _, trace := range traces {
		t.Logf("read %s: %d states", trace.Name, len(trace.States))
	}
	return traces
}

var errOtherModel = errors.New("holds another model")

func readArchiveOptions(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	reader := tar.NewReader(f)
	header, err := reader.Next()
	if err != nil {
		return "", fmt.Errorf("read %s options.txt: %w", file, err)
	}
	if header.Name != "options.txt" {
		return "", fmt.Errorf("%s starts with %q, want options.txt", file, header.Name)
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		return "", fmt.Errorf("read %s options.txt: %w", file, err)
	}
	return string(raw), nil
}

func (q QuintRunner) readArchive(file, main string, decode bool) ([]Trace, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	reader := tar.NewReader(f)
	if _, err := reader.Next(); err != nil {
		return nil, fmt.Errorf("read %s options.txt: %w", file, err)
	}
	sources := map[string]bool{}
	var traces []Trace
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", file, err)
		}
		name := header.Name
		if header.Typeflag != tar.TypeReg || !filepath.IsLocal(name) || path.Clean(name) != name {
			return nil, fmt.Errorf("%s holds %q, want only regular files at local paths", file, name)
		}
		if !strings.Contains(name, "/") && strings.HasPrefix(name, "trace_") && strings.HasSuffix(name, ".itf.json") {
			if len(sources) == 0 {
				return nil, fmt.Errorf("%s holds %s before any model file", file, name)
			}
			if !sources[main] {
				return nil, fmt.Errorf("%s holds no %s", file, main)
			}
			if !decode {
				return nil, nil
			}
			trace, err := ReadITF(reader)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", file, name, err)
			}
			trace.Name = name
			traces = append(traces, trace)
			continue
		}
		if len(traces) != 0 {
			return nil, fmt.Errorf("%s holds %s after its traces, want model files first", file, name)
		}
		built, err := io.ReadAll(reader)
		if err != nil {
			return nil, fmt.Errorf("read %s %s: %w", file, name, err)
		}
		current, err := os.ReadFile(filepath.Join(q.root, filepath.FromSlash(name)))
		if err != nil || !bytes.Equal(built, current) {
			return nil, fmt.Errorf("%s %w: its %s is not the one under %s (%v)", file, errOtherModel, name, q.root, err)
		}
		sources[name] = true
	}
	if !sources[main] {
		return nil, fmt.Errorf("%s holds no %s", file, main)
	}
	if len(traces) == 0 {
		return nil, fmt.Errorf("%s holds no trace_*.itf.json", file)
	}
	return traces, nil
}
