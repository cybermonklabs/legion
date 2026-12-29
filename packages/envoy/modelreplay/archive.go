package modelreplay

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

const TraceArchivesEnv = "LEGION_TEST_MODEL_TRACE_ARCHIVES"

const archiveDir = "/model-traces/"

var archiveBase = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*\.tar$`)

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
	dir := ""
	for _, name := range archives {
		if !filepath.IsLocal(name) || path.Clean(name) != name || !strings.HasPrefix(name, "_main/") ||
			!strings.HasSuffix(path.Dir(name)+"/", archiveDir) || !archiveBase.MatchString(path.Base(name)) {
			t.Fatalf("model replay unavailable: %s names %q, want a runfiles path _main/<package>%s<name>.tar", TraceArchivesEnv, name, archiveDir)
		}
		if dir == "" {
			dir = path.Dir(name)
		} else if path.Dir(name) != dir {
			t.Fatalf("model replay unavailable: %s names archives in %s and in %s, want one package's archives", TraceArchivesEnv, dir, path.Dir(name))
		}
	}
	want := archiveOptions(opts, q.version, q.evaluator)
	var sameOptions, found, others []string
	for _, name := range archives {
		file := filepath.Join(srcdir, name)
		_, err := q.readArchive(file, opts.Main, want, opts.Models, false)
		if errors.Is(err, errOtherOptions) {
			continue
		}
		sameOptions = append(sameOptions, name)
		if errors.Is(err, errOtherModel) {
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
	case opts.Archive != "" && found[0] != opts.Archive:
		t.Fatalf("model replay unavailable: the archive of %q is %s, want the runfiles path %s", want, found[0], opts.Archive)
	}
	traces, err := q.readArchive(filepath.Join(srcdir, found[0]), opts.Main, want, opts.Models, true)
	if err != nil {
		t.Fatalf("model replay unavailable: %v", err)
	}
	if len(traces) != opts.Traces {
		t.Fatalf("model replay unavailable: %s holds %d traces, want %d", found[0], len(traces), opts.Traces)
	}
	for _, trace := range traces {
		var i int
		if _, err := fmt.Sscanf(trace.Name, "trace_%d.itf.json", &i); err != nil || i < 0 || i >= opts.Traces || fmt.Sprintf("trace_%d.itf.json", i) != trace.Name {
			t.Fatalf("model replay unavailable: %s holds %s, want trace_0.itf.json to trace_%d.itf.json", found[0], trace.Name, opts.Traces-1)
		}
	}
	t.Logf("Quint traces of %s %s (seed %s) read from %s", opts.Main, opts.Module, opts.Seed, found[0])
	for _, trace := range traces {
		t.Logf("read %s: %d states", trace.Name, len(trace.States))
	}
	return traces
}

var (
	errOtherModel   = errors.New("holds another model")
	errOtherOptions = errors.New("holds another run")
)

func (q QuintRunner) readArchive(file, main, options string, models []string, decode bool) ([]Trace, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	reader := tar.NewReader(f)
	if header, err := reader.Next(); err != nil {
		return nil, fmt.Errorf("read %s options.txt: %w", file, err)
	} else if header.Name != "options.txt" || header.Typeflag != tar.TypeReg {
		return nil, fmt.Errorf("%s starts with %q, want the regular file options.txt", file, header.Name)
	}
	if raw, err := io.ReadAll(reader); err != nil {
		return nil, fmt.Errorf("read %s options.txt: %w", file, err)
	} else if string(raw) != options {
		return nil, fmt.Errorf("%s %w", file, errOtherOptions)
	}
	seen := map[string]bool{"options.txt": true}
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
		if seen[name] {
			return nil, fmt.Errorf("%s holds %s twice", file, name)
		}
		seen[name] = true
		if !strings.Contains(name, "/") && strings.HasPrefix(name, "trace_") && strings.HasSuffix(name, ".itf.json") {
			if len(sources) == 0 {
				return nil, fmt.Errorf("%s holds %s before any model file", file, name)
			}
			if !sources[main] {
				return nil, fmt.Errorf("%s holds no %s", file, main)
			}
			if len(models) != 0 && !sameFiles(sources, models) {
				return nil, fmt.Errorf("%s holds the model files %q, want exactly %q", file, sortedFiles(sources), models)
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
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s %w: its %s is absent under %s", file, errOtherModel, name, q.root)
		} else if err != nil {
			return nil, fmt.Errorf("read %s for %s: %w", name, file, err)
		}
		if !bytes.Equal(built, current) {
			return nil, fmt.Errorf("%s %w: its %s differs from the one under %s", file, errOtherModel, name, q.root)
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

func sameFiles(got map[string]bool, want []string) bool {
	wanted := map[string]bool{}
	for _, name := range want {
		if !got[name] {
			return false
		}
		wanted[name] = true
	}
	return len(wanted) == len(got)
}

func sortedFiles(files map[string]bool) []string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
