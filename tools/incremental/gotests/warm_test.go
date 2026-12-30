package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// These tests can run as many programs beside each other, and each would compile and analyse Go's own packages and make the proof
// about the go command (cache.go) again. So one start of this program does it for all: with GOTESTS_WARM_INTO,
// TestTheWarmDirectorySparesWork fills that directory. With GOTESTS_WARM a program begins from copies of its parts. It costs time
// where something in it is of another version of Go or of this program, and changes no result: the go command and the plug-in look
// for each thing by all that it was made from.
const (
	// warmCache is a build cache, warmProofs holds what proofFiles gives, and warmKeep is a -keep directory.
	warmCache  = "gocache"
	warmProofs = "proofs"
	warmKeep   = "keep"
)

// ownCache gives a build cache in which nothing of any project is. Go's own packages are there if the warm directory has them.
func ownCache(t *testing.T) string {
	t.Helper()
	cache := t.TempDir()
	if err := takeWarm(cache, warmCache); err != nil {
		t.Fatal(err)
	}
	return cache
}

// takeWarm copies this part of the warm directory, where there is one. The go command writes into the files of a cache, so a
// link would change what others begin from.
func takeWarm(to, part string) error {
	from := os.Getenv("GOTESTS_WARM")
	if from == "" {
		return nil
	}
	return os.CopyFS(to, os.DirFS(filepath.Join(from, part)))
}

// warmed runs the tests with a build cache that begins as a copy of the warm one.
func warmed(run func() int) (code int, err error) {
	if os.Getenv("GOTESTS_WARM") == "" {
		return run(), nil
	}
	cache, err := os.MkdirTemp("", "gocache-")
	if err != nil {
		return 1, err
	}
	defer os.RemoveAll(cache)
	if err := errors.Join(takeWarm(cache, warmCache), os.Setenv("GOCACHE", cache)); err != nil {
		return 1, err
	}
	return run(), nil
}

func TestTheWarmDirectorySparesWork(t *testing.T) {
	t.Parallel()
	const imports = "package project\n\nimport (\n\t_ \"embed\"\n\t_ \"encoding/json\"\n\t_ \"go/parser\"\n\t_ \"html/template\"\n\t_ \"log/slog\"\n\t_ \"math/rand\"\n\t_ \"math/rand/v2\"\n\t_ \"net/http\"\n\t_ \"os/exec\"\n\t_ \"os/signal\"\n\t_ \"runtime/metrics\"\n\t\"testing\"\n)\n\nfunc TestAll(t *testing.T) { t.Log(Answer()) }\n"
	run := func(t *testing.T, cache, keep string, change func(*host)) (said string) {
		h := only(t, map[string]string{"p.go": "package project\n\nfunc Answer() string { return \"" + t.Name() + "\" }\n", "p_test.go": imports})
		h.unset, h.env = append(h.unset, "GOCACHE"), append(h.env, "GOCACHE="+cache)
		if keep != "" {
			h.args = append(h.args, "-keep", keep)
		}
		// The plug-in lives on until the end of this test, so it says this in a file.
		file, err := os.Create(filepath.Join(t.TempDir(), "said"))
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		h.stderr = file
		change(h)
		got := h.settle()
		text, err := os.ReadFile(file.Name())
		if got["TestAll"] != "done" || err != nil {
			t.Fatalf("the tests ended with %v, %v\n%s", got, err, text)
		}
		return string(text)
	}
	withCgo := func(h *host) {
		needsCompiler(h.t)
		h.env = append(h.env, "CGO_ENABLED=1")
	}
	ways := []struct {
		name   string
		change func(*host)
	}{
		{"as this process is set", func(*host) {}},
		{"with C", withCgo},
		{"with the race detector", func(h *host) { withCgo(h); h.args = append([]string{"-race"}, h.args...) }},
		{"with trimmed paths", func(h *host) { h.env = append(h.env, "GOFLAGS=-trimpath") }},
	}
	if into := os.Getenv("GOTESTS_WARM_INTO"); into != "" {
		keep := filepath.Join(into, warmKeep)
		if err := os.MkdirAll(keep, 0o755); err != nil {
			t.Fatal(err)
		}
		proven(t, keep)
		t.Run("all", func(t *testing.T) {
			for i, way := range ways {
				t.Run(way.name, func(t *testing.T) {
					// The others use most of what the first one makes.
					if i > 0 {
						t.Parallel()
					}
					run(t, filepath.Join(into, warmCache), keep, way.change)
				})
			}
		})
		files, err := proofFiles()
		for name, data := range files {
			err = errors.Join(err, put(filepath.Join(into, warmProofs, name), string(data)))
		}
		if err != nil || len(files) == 0 {
			t.Fatalf("%d proofs: %v", len(files), err)
		}
		return
	}
	from := os.Getenv("GOTESTS_WARM")
	if from == "" {
		t.Skip("no GOTESTS_WARM names a warm directory")
	}
	// The proofs there are of the go command and of this program that run here.
	files, err := proofFiles()
	if err != nil {
		t.Fatal(err)
	}
	for name := range files {
		if _, err := os.Stat(filepath.Join(from, warmProofs, name)); err != nil {
			t.Errorf("a proof was made here: %v", err)
		}
	}
	there := packagesIn(t, filepath.Join(from, warmCache))
	for _, way := range ways {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			cache := ownCache(t)
			said := run(t, cache, "", way.change)
			if own := regexp.MustCompile(`: (\d+) of its \d+ packages from their source`).FindStringSubmatch(said); own == nil || len(own[1]) > 1 {
				t.Errorf("more than the project's packages were analysed from their source:\n%s", said)
			}
			// The project's package is compiled in a few forms, with its tests, and once more as it is recorded.
			if made := packagesIn(t, cache) - there; made < 1 || made > 20 {
				t.Errorf("%d packages were compiled beside the %d there, so Go's own were too, or this counts nothing", made, there)
			}
		})
	}
}

// packagesIn counts the compiled packages in a build cache.
func packagesIn(t *testing.T, cache string) (n int) {
	t.Helper()
	err := filepath.WalkDir(cache, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, "-d") {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		var begin [8]byte
		if k, _ := f.Read(begin[:]); string(begin[:k]) == "!<arch>\n" {
			n++
		}
		return f.Close()
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}
