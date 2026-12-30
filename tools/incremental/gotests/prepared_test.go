package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// These tests are about a prepared binary: the plug-in in a place that has neither the sources nor the go command.

// prepared builds the binary of the project as it is now, and makes it what the plug-in is started with.
func (h *host) prepared(tests ...string) {
	h.t.Helper()
	out := h.t.TempDir()
	binary, analysis := filepath.Join(out, "test"), filepath.Join(out, "analysis")
	rewriter := h.args[1]
	if h.rewriter != "" {
		rewriter = h.rewriter
	}
	if err := h.prepare("-rewrite", rewriter, "-binary", binary, "-analysis", analysis); err != nil {
		h.t.Fatal(err)
	}
	h.rewriter, h.args = rewriter, append([]string{"-binary", binary, "-analysis", analysis}, tests...)
}

// prepare runs gotests prepare for the package at the root, in a process of its own.
func (h *host) prepare(args ...string) error {
	cmd := exec.Command(os.Args[0], slices.Concat([]string{"prepare"}, args, []string{"."})...)
	cmd.Dir, cmd.Env = h.root, append(h.environ(), "GOTESTS_PLUGIN=1")
	if said, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w\n%s", err, said)
	}
	return nil
}

// There is no go command, no home directory and no source below the project here, as in a test action of Bazel.
func TestAPreparedBinaryKeepsAndRunsWithNoGoCommand(t *testing.T) {
	t.Parallel()
	engine := program(t)
	h := only(t, map[string]string{
		"p.go":      "package project\n\nimport \"os\"\n\nfunc Words() string {\n\tdata, _ := os.ReadFile(\"words.txt\")\n\treturn string(data) + os.Getenv(\"READER_ACTION\")\n}\n",
		"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestWords(t *testing.T) { t.Log(Words()) }\n\nfunc TestNothing(t *testing.T) {}\n",
	})
	store, elsewhere, variable := t.TempDir(), t.TempDir(), ""
	if err := os.WriteFile(filepath.Join(elsewhere, "words.txt"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, one := range []struct {
		what, want string
		edit       func()
	}{
		{"the first run", "run", func() {}},
		{"no edit", "keep", func() {}},
		{"an edit to a function", "run", func() { h.edit("p.go", "return string", "return \"not \" + string") }},
		{"no edit again", "keep", func() {}},
		{"an edit to a file", "run", func() {
			if err := os.WriteFile(filepath.Join(elsewhere, "words.txt"), []byte("two"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"no edit a third time", "keep", func() {}},
		{"a variable", "run", func() { variable = "set" }},
	} {
		one.edit()
		h.prepared()
		there := *h
		there.root = elsewhere
		there.unset = append(there.unset, "HOME", "GOCACHE", "GOMODCACHE", "GOPATH", "GOROOT", "XDG_CONFIG_HOME")
		there.env = []string{"PATH=" + elsewhere}
		if variable != "" {
			there.env = append(there.env, "READER_ACTION="+variable)
		}
		listed := strings.Join(there.listed(engine, store), " ")
		ran, _ := there.engine(engine, store)
		if got := map[bool]string{true: "run", false: "keep"}[strings.Contains(strings.Join(ran, " "), "TestWords")]; got != one.want {
			t.Errorf("after %s the engine says %s of TestWords, want %s", one.what, got, one.want)
		}
		if one.what != "the first run" && one.what != "a variable" && listed != strings.Join(ran, " ") {
			t.Errorf("after %s the list says %q, and %q ran", one.what, listed, ran)
		}
	}
}

// listed gives the tests that would run, as the engine lists them without running any.
func (h *host) listed(engine, store string) (tests []string) {
	h.t.Helper()
	lines, said, err := h.try("status", engine, store)
	if err != nil {
		h.t.Fatalf("the engine: %v\n%s", err, said)
	}
	for _, line := range lines {
		if words := strings.Fields(line); words[0] != "holds" {
			tests = append(tests, strings.TrimSuffix(words[2], ":"))
		}
	}
	return tests
}

// A shard names its tests, and the next shard others: neither may take the list of the first for its own.
func TestAPreparedBinaryRunsTheTestsThatAreNamed(t *testing.T) {
	t.Parallel()
	engine := program(t)
	h := only(t, map[string]string{
		"p.go":      "package project\n",
		"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {}\n\nfunc TestTwo(t *testing.T) {}\n",
	})
	store := t.TempDir()
	h.prepared()
	all := h.args
	for _, one := range []struct{ shard, want string }{{"TestOne", "TestOne"}, {"TestTwo", "TestTwo"}, {"TestOne", ""}, {"", ""}} {
		h.args = all
		if one.shard != "" {
			h.args = append(all[:len(all):len(all)], one.shard)
		}
		if ran, _ := h.engine(engine, store); strings.Join(ran, " ") != one.want {
			t.Errorf("of the shard %q %q ran, want %q", one.shard, ran, one.want)
		}
	}
}

// go test gives its binary -test.paniconexit0, so a test that ends the process with 0 fails.
func TestAPreparedTestThatEndsTheProcessWithNoughtFails(t *testing.T) {
	t.Parallel()
	engine := program(t)
	for _, code := range []string{"3", "0"} {
		t.Run(code, func(t *testing.T) {
			h := only(t, map[string]string{
				"p.go":      "package project\n",
				"p_test.go": "package project\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestEnds(t *testing.T) { os.Exit(" + code + ") }\n",
			})
			h.prepared()
			if lines, _, err := h.try("run", engine, t.TempDir()); err == nil {
				t.Errorf("a test that ends the process with %s passes: %q", code, lines)
			}
		})
	}
}

// The binary and its analysis come as two files, and only together do they say anything. A name can be one of a test that
// is gone.
func TestTheWrongFilesOfAPreparedBinaryAreRefused(t *testing.T) {
	t.Parallel()
	engine := program(t)
	h := only(t, map[string]string{
		"p.go":      "package project\n\nfunc Answer() int { return 42 }\n",
		"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestAnswer(t *testing.T) { t.Log(Answer()) }\n",
	})
	h.prepared()
	first := h.args
	h.edit("p.go", "42", "43")
	h.prepared()
	second := h.args
	for _, one := range []struct {
		what string
		args []string
		want string
	}{
		{"the binary with its analysis", first, ""},
		{"the binary with another analysis", []string{first[0], first[1], second[2], second[3]}, "was not made with the analysis"},
		{"a test that the binary does not have", append(first[:4:4], "TestGone"), "has no test TestGone"},
	} {
		h.args = one.args
		lines, said, err := h.try("run", engine, t.TempDir())
		if (err == nil) != (one.want == "") || !strings.Contains(said, one.want) {
			t.Errorf("with %s the engine says %q and ends with %v: %s", one.what, lines, err, said)
		}
	}
}
