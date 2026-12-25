package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/record"
)

var recordedFixture = map[string]string{
	"go.mod":           "module example.com/fixture\n\ngo 1.27\n",
	"lib/lib.go":       "package lib\n\nfunc Name() string { return \"one\" }\n",
	"lib/data/one.txt": "one\n",
	"lib/lib_test.go": `package lib

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFailFlag(t *testing.T) {
	if _, err := os.Stat("fail.flag"); err == nil {
		t.Fatal("fail.flag present")
	}
}

func TestRuntimePath(t *testing.T) {
	if _, err := os.ReadFile(filepath.Join("data", Name()+".txt")); err != nil {
		t.Fatal(err)
	}
}

func TestList(t *testing.T) {
	if entries, err := os.ReadDir("data"); err != nil || len(entries) == 0 {
		t.Fatal(entries, err)
	}
}

func TestNothing(t *testing.T) {}
`,
}

type repo struct {
	t    *testing.T
	root string
}

func (r *repo) run(dir string, name string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *repo) write(name, body string) {
	r.t.Helper()
	path := filepath.Join(r.root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) commit(message string) string {
	r.t.Helper()
	r.run(r.root, "git", "add", "-A")
	r.run(r.root, "git", "commit", "-q", "-m", message)
	return r.run(r.root, "git", "rev-parse", "HEAD")
}

func (r *repo) explainAt(against, at string, extra ...string) string {
	r.t.Helper()
	var out, errs bytes.Buffer
	args := append(append([]string{"-against", against, "-at", at}, extra...), "./lib")
	if err := explainCommand(context.Background(), r.root, args, &out, &errs); err != nil {
		r.t.Fatalf("explain %v: %v\n%s", args, err, errs.String())
	}
	return out.String()
}

func changedTests(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if name, ok := strings.CutSuffix(line, ": key changed"); ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// TestARecordedRunMakesATestsKeyCoverTheFilesItUsed records the fixture's tests under strace and
// edits the files they used, one commit at a time. Each edit must change the keys of exactly the
// tests in its row, and explain must name the file; the static key alone sees none of them.
func TestARecordedRunMakesATestsKeyCoverTheFilesItUsed(t *testing.T) {
	strace := os.Getenv("LEGION_PREPUSH_STRACE")
	if strace == "" {
		t.Fatal("LEGION_PREPUSH_STRACE names no strace: the target declares the prepush_strace tool")
	}
	cache := os.Getenv("GOCACHE")
	if cache == "" {
		cache = filepath.Join(t.TempDir(), "build")
	}
	gopath := t.TempDir()
	for name, value := range map[string]string{
		"GOWORK": "off", "GOFLAGS": "", "GOPROXY": "off", "GOTOOLCHAIN": "local", "GOENV": "off", "CGO_ENABLED": "0",
		"GOCACHE": cache, "GOPATH": gopath, "GOMODCACHE": filepath.Join(gopath, "mod"),
	} {
		t.Setenv(name, value)
	}
	r := &repo{t: t, root: t.TempDir()}
	for name, body := range recordedFixture {
		r.write(name, body)
	}
	r.run(r.root, "git", "init", "-q", "-b", "main")
	before := r.commit("fixture")

	bin := filepath.Join(t.TempDir(), "lib.test")
	r.run(r.root, "go", "test", "-c", "-o", bin, "./lib")
	records := filepath.Join(t.TempDir(), "records.json")
	t.Chdir(filepath.Join(r.root, "lib"))
	var out, errs bytes.Buffer
	if err := recordCommand(context.Background(), r.root, []string{"-strace", strace, "-o", records, "--", bin}, &out, &errs); err != nil {
		t.Fatalf("record: %v\n%s%s", err, out.String(), errs.String())
	}
	recs, err := record.Read(records)
	if err != nil {
		t.Fatal(err)
	}
	for test, want := range map[string]map[string]string{
		"TestFailFlag":    {"lib/fail.flag": "absent"},
		"TestRuntimePath": {"lib/data/one.txt": "file:"},
		"TestList":        {"lib/data": "list:"},
		"TestNothing":     {},
	} {
		in := recs.Tests[test]
		if in == nil || !in.Complete {
			t.Fatalf("the record of %s is %+v, want a complete one", test, in)
		}
		for _, path := range []string{"lib/fail.flag", "lib/data/one.txt", "lib/data"} {
			state := ""
			for _, f := range in.Files {
				if f.Path == path {
					state = f.State
				}
			}
			if prefix, ok := want[path]; ok != (state != "") || ok && !strings.HasPrefix(state, prefix) {
				t.Fatalf("%s recorded %s as %q, want %q", test, path, state, prefix)
			}
		}
	}

	r.write("lib/fail.flag", "")
	appeared := r.commit("fail.flag appears")
	if got := changedTests(r.explainAt(before, appeared)); len(got) != 0 {
		t.Fatalf("without the records, the static keys of %v changed, want none: the commit adds no code", got)
	}
	text := r.explainAt(before, appeared, "-records", records)
	if got := changedTests(text); !slices.Equal(got, []string{"TestFailFlag"}) {
		t.Fatalf("a new lib/fail.flag changed the keys of %v, want TestFailFlag:\n%s", got, text)
	}
	if !strings.Contains(text, "  file lib/fail.flag: absent -> file:") {
		t.Fatalf("explain does not name the new file:\n%s", text)
	}
	cmd := exec.Command(bin, "-test.run", "^TestFailFlag$")
	if err := cmd.Run(); err == nil {
		t.Fatal("TestFailFlag passed with lib/fail.flag present")
	}

	for _, edit := range []struct {
		file, body, test, named string
	}{
		{"lib/data/one.txt", "uno\n", "TestRuntimePath", "  file lib/data/one.txt: file:"},
		{"lib/data/two.txt", "two\n", "TestList", "  file lib/data: list:"},
	} {
		r.run(r.root, "git", "checkout", "-q", "--detach", before)
		r.write(edit.file, edit.body)
		at := r.commit("edit " + edit.file)
		text := r.explainAt(before, at, "-records", records)
		if got := changedTests(text); !slices.Equal(got, []string{edit.test}) {
			t.Fatalf("an edit of %s changed the keys of %v, want %s:\n%s", edit.file, got, edit.test, text)
		}
		if !strings.Contains(text, edit.named) {
			t.Fatalf("explain does not name what changed for %s (%q):\n%s", edit.file, edit.named, text)
		}
	}
}
