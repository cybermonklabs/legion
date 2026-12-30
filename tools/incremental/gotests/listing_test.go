package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

// standIn puts a shell program of this name before all others on the path. It gives the directory that the program has as $here.
func standIn(t *testing.T, name, script string) string {
	t.Helper()
	here := t.TempDir()
	text := fmt.Sprintf("#!/bin/sh\nhere='%s'\n%s", here, script)
	if err := os.WriteFile(filepath.Join(here, name), []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", here+string(filepath.ListSeparator)+os.Getenv("PATH"))
	return here
}

// tree writes these files into a new directory.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		if err := put(filepath.Join(root, name), text); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const passes = "import \"testing\"\n\nfunc TestPasses(t *testing.T) {}\n"

// In a large repository git takes seconds to say what changed, and the plug-in lists the packages in each run.
func TestTheListOfPackagesAsksGitNothing(t *testing.T) {
	root := tree(t, map[string]string{
		"go.mod":                "module example.com/project\n\ngo 1.24\n",
		"program/main.go":       "package main\n\nfunc main() {}\n",
		"program/main_test.go":  "package main\n\n" + passes,
		"library/one.go":        "package library\n",
		"library/one_test.go":   "package library\n\n" + passes,
		"untested/untested.go":  "package untested\n",
		".git/HEAD":             "ref: refs/heads/main\n",
		".git/objects/.nothing": "",
		".git/refs/.nothing":    "",
	})
	t.Setenv("GOFLAGS", "-buildvcs=auto")
	asked := filepath.Join(standIn(t, "git", "echo \"$*\" >> \"$here/asked\"\n"), "asked")

	// The same list without the plug-in's flag: this go command does ask, and the stand-in hears it.
	list := exec.Command("go", "list", "-f", "{{.ImportPath}}", "./...")
	list.Dir = root
	out, listed := list.CombinedOutput()
	if _, err := os.Stat(asked); err != nil {
		t.Fatalf("UNKNOWN: go list asks git nothing here, so this test can't tell: %v\n%s", listed, out)
	}
	if err := os.Remove(asked); err != nil {
		t.Fatal(err)
	}

	a := answering{plugin: &plugin{root: root}, ctx: context.Background()}
	got, err := a.packages([]string{"./..."})
	if want := []string{"example.com/project/library", "example.com/project/program"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("the packages with tests are %q (%v), want %q", got, err, want)
	}
	if said, err := os.ReadFile(asked); err == nil {
		t.Errorf("the list of the packages asked git:\n%s", said)
	}
}

// A look at a package is mostly go commands that wait for files, so the looks that one request needs go beside each other. Here the
// looks at two packages each wait until the other one has begun. The first look goes alone: it finds out what the others share.
func TestPackagesAreLookedAtBesideEachOther(t *testing.T) {
	goCommand, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"go.mod": "module example.com/project\n\ngo 1.24\n"}
	var names []string
	for _, name := range []string{"first", "second", "third"} {
		files[name+"/one.go"], files[name+"/one_test.go"] = "package "+name+"\n", "package "+name+"\n\n"+passes
		names = append(names, "example.com/project/"+name)
	}
	root, keep := tree(t, files), t.TempDir()
	proven(t, keep)
	here := standIn(t, "go", `
for last; do :; done
wait_for() {
	: > "$here/$1.began"
	tries=0
	while [ ! -e "$here/$2.began" ]; do
		tries=$((tries + 1))
		if [ $tries -gt 200 ]; then : > "$here/$1.alone"; return; fi
		sleep 0.05
	done
}
case "$last" in
*/second) wait_for second third ;;
*/third) wait_for third second ;;
esac
exec '`+goCommand+`' "$@"
`)
	p := &plugin{root: root, keep: keep, last: map[string]*analysed{}, looking: map[string]*sync.Mutex{}}
	a := answering{plugin: p, ctx: context.Background(), got: map[string]*analysed{}}
	if err := a.getAll(names); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(a.got)); !slices.Equal(got, names) {
		t.Fatalf("looked at %q, want %q", got, names)
	}
	for i, name := range []string{"second", "third"} {
		if _, err := os.Stat(filepath.Join(here, name+".began")); err != nil {
			t.Errorf("UNKNOWN: no go command named %s last, so this test can't tell", names[i+1])
		}
		if _, err := os.Stat(filepath.Join(here, name+".alone")); err == nil {
			t.Errorf("the look at %s waited 10 s for the other one to begin", names[i+1])
		}
	}
}
