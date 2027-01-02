package transform_test

import (
	"context"
	"errors"
	"go/format"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

const caller = `package main

import (
	"fmt"

	"example.com/m/internal/dispatch/asks"
	"example.com/m/internal/dispatch/asks/sub"
	"example.com/m/internal/dispatch/askstats"
	"example.com/m/internal/dispatch/b"
)

func main() {
	fmt.Println(asks.Followers(), sub.N, askstats.N, b.N)
}
`

func asksMap() manifest.Manifest {
	return manifest.Manifest{
		ID: "20261201120000-asks", Kind: manifest.FileRename,
		Sources: []string{"internal/dispatch/asks"}, Destinations: []string{"internal/dispatch/modules/asks"},
		NonGoTargets: []string{"docs/**"},
		Writes:       []string{"internal/dispatch", "cmd", "docs"},
	}
}

func repo(t *testing.T, files map[string]string) (*gitx.Repo, string, string) {
	t.Helper()
	dir := testrepo.Init(t, files)
	r, err := gitx.Open(testrepo.Context(context.Background()), dir)
	if err != nil {
		t.Fatal(err)
	}
	return r, dir, testrepo.Git(t, dir, "rev-parse", "HEAD^{tree}")
}

func gofmtClean(t *testing.T, name, content string) {
	t.Helper()
	formatted, err := format.Source([]byte(content))
	if err != nil {
		t.Fatalf("%s does not parse: %v\n%s", name, err, content)
	}
	if string(formatted) != content {
		t.Fatalf("%s is not gofmt clean:\n%s\ngofmt gives:\n%s", name, content, formatted)
	}
}

func TestRenameTransform(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())
	files := map[string]string{
		"go.mod":                                 "module example.com/m\n\ngo 1.27\n",
		"internal/dispatch/asks/asks.go":         "package asks\n\nfunc Followers() int { return 1 }\n",
		"internal/dispatch/asks/new.go":          "package asks\n\n// New is a file the map's base did not have.\nfunc New() {}\n",
		"internal/dispatch/asks/sub/sub.go":      "package sub\n\nconst N = 2\n",
		"internal/dispatch/askstats/askstats.go": "package askstats\n\nconst N = 3\n",
		"internal/dispatch/b/b.go":               "package b\n\nconst N = 4\n",
		"cmd/x/main.go":                          caller,
		"docs/notes.md":                          "See internal/dispatch/asks/x.go, internal/dispatch/askstats/y.go and example.com/m/internal/dispatch/asks.Version.\n",
		"other/notes.md":                         "Not a target: internal/dispatch/asks/x.go\n",
	}

	t.Run("moves, rewrites imports and text at path boundaries", func(t *testing.T) {
		t.Parallel()
		r, dir, tree := repo(t, files)
		got, err := transform.Apply(ctx, r, tree, asksMap())
		if err != nil {
			t.Fatal(err)
		}
		paths := testrepo.Paths(t, dir, got)
		for _, p := range paths {
			if strings.HasPrefix(p, "internal/dispatch/asks/") {
				t.Fatalf("%s is still under the source directory; tree holds %v", p, paths)
			}
		}
		for _, moved := range []string{"asks.go", "new.go", "sub/sub.go"} {
			if !slices.Contains(paths, "internal/dispatch/modules/asks/"+moved) {
				t.Fatalf("internal/dispatch/asks/%s did not move to internal/dispatch/modules/asks/%s; tree holds %v", moved, moved, paths)
			}
			if want := testrepo.Git(t, dir, "rev-parse", tree+":internal/dispatch/asks/"+moved); testrepo.Git(t, dir, "rev-parse", got+":internal/dispatch/modules/asks/"+moved) != want {
				t.Fatalf("internal/dispatch/asks/%s changed content as it moved", moved)
			}
		}
		main := testrepo.Show(t, dir, got, "cmd/x/main.go") + "\n"
		for _, want := range []string{`"example.com/m/internal/dispatch/modules/asks"`, `"example.com/m/internal/dispatch/modules/asks/sub"`, `"example.com/m/internal/dispatch/askstats"`, `"example.com/m/internal/dispatch/b"`} {
			if !strings.Contains(main, want) {
				t.Fatalf("cmd/x/main.go has no import %s:\n%s", want, main)
			}
		}
		if strings.Contains(main, `"example.com/m/internal/dispatch/asks"`) || strings.Contains(main, `"example.com/m/internal/dispatch/asks/`) {
			t.Fatalf("cmd/x/main.go still imports the old path:\n%s", main)
		}
		gofmtClean(t, "cmd/x/main.go", main)
		notes := testrepo.Show(t, dir, got, "docs/notes.md")
		if want := "See internal/dispatch/modules/asks/x.go, internal/dispatch/askstats/y.go and example.com/m/internal/dispatch/modules/asks.Version."; notes != want {
			t.Fatalf("docs/notes.md = %q\nwant            %q", notes, want)
		}
		if other := testrepo.Show(t, dir, got, "other/notes.md"); other != "Not a target: internal/dispatch/asks/x.go" {
			t.Fatalf("other/notes.md, which no non_go_targets pattern selects, changed: %q", other)
		}
		again, err := transform.Apply(ctx, r, got, asksMap())
		if err != nil || again != got {
			t.Fatalf("a second application changed the tree: %s, %v; want %s", again, err, got)
		}
	})

	t.Run("a moved package's new name reaches its clause and its importers", func(t *testing.T) {
		t.Parallel()
		r, dir, tree := repo(t, map[string]string{
			"go.mod":              "module example.com/m\n\ngo 1.27\n",
			"pkg/foo/foo.go":      "package foo\n\nconst X = 1\n",
			"pkg/foo/foo_test.go": "package foo_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/pkg/foo\"\n)\n\nfunc TestX(t *testing.T) { _ = foo.X }\n",
			"use/use.go":          "package use\n\nimport \"example.com/m/pkg/foo\"\n\nvar Y = foo.X\n",
		})
		m := manifest.Manifest{ID: "20261201120000-foo", Kind: manifest.FileRename, Sources: []string{"pkg/foo"}, Destinations: []string{"pkg/bar"}, Writes: []string{"pkg", "use"}}
		got, err := transform.Apply(ctx, r, tree, m)
		if err != nil {
			t.Fatal(err)
		}
		for path, want := range map[string]string{
			"pkg/bar/foo.go":      "package bar\n\nconst X = 1",
			"pkg/bar/foo_test.go": "package bar_test\n\nimport (\n\t\"testing\"\n\n\tfoo \"example.com/m/pkg/bar\"\n)\n\nfunc TestX(t *testing.T) { _ = foo.X }",
			"use/use.go":          "package use\n\nimport foo \"example.com/m/pkg/bar\"\n\nvar Y = foo.X",
		} {
			if content := testrepo.Show(t, dir, got, path); content != want {
				t.Fatalf("%s =\n%s\nwant\n%s", path, content, want)
			}
			gofmtClean(t, path, testrepo.Show(t, dir, got, path)+"\n")
		}
	})

	t.Run("a package that keeps its import path in another module leaves its importers as they are", func(t *testing.T) {
		t.Parallel()
		use := "package use\n\nimport `example.com/m/inner/foo`\n\nvar Y = foo.X"
		r, dir, tree := repo(t, map[string]string{
			"old/go.mod":           "module example.com/m\n\ngo 1.27\n",
			"new/go.mod":           "module example.com/m/inner\n\ngo 1.27\n",
			"old/inner/foo/foo.go": "package foo\n\nconst X = 1\n",
			"old/use/use.go":       use + "\n",
		})
		m := manifest.Manifest{ID: "20261201120000-foo", Kind: manifest.FileRename, Sources: []string{"old/inner/foo"}, Destinations: []string{"new/foo"}, Writes: []string{"old", "new"}}
		got, err := transform.Apply(ctx, r, tree, m)
		if err != nil {
			t.Fatal(err)
		}
		if moved := testrepo.Show(t, dir, got, "new/foo/foo.go"); moved != "package foo\n\nconst X = 1" {
			t.Fatalf("new/foo/foo.go = %q", moved)
		}
		if content := testrepo.Show(t, dir, got, "old/use/use.go"); content != use {
			t.Fatalf("old/use/use.go =\n%s\nwant it unchanged:\n%s", content, use)
		}
	})

	t.Run("an occupied destination is refused", func(t *testing.T) {
		t.Parallel()
		occupied := map[string]string{"internal/dispatch/modules/asks/asks.go": "package asks\n\n// Another file at the destination.\n"}
		for p, c := range files {
			occupied[p] = c
		}
		r, _, tree := repo(t, occupied)
		_, err := transform.Apply(ctx, r, tree, asksMap())
		var refusal *refuse.Refusal
		const want = `"internal/dispatch/modules/asks/asks.go"`
		if !errors.As(err, &refusal) || refusal.Kind != "occupied-destination" || refusal.Subject != want || refusal.Next == "" {
			t.Fatalf("Apply = %v, want an occupied-destination refusal naming %s with a Next line", err, want)
		}
	})

	t.Run("an occupied Unicode destination is quoted in every path diagnostic", func(t *testing.T) {
		t.Parallel()
		const source = "from/name with café.txt"
		const destination = "to/name with café.txt"
		r, _, tree := repo(t, map[string]string{source: "moved\n", destination: "occupied\n"})
		m := manifest.Manifest{
			ID:           "20261201120000-quoted-destination",
			Kind:         manifest.FileRename,
			Sources:      []string{source},
			Destinations: []string{destination},
			Writes:       []string{"from", "to"},
		}
		_, err := transform.Apply(ctx, r, tree, m)
		var refusal *refuse.Refusal
		const want = `"to/name with caf\u00e9.txt"`
		if !errors.As(err, &refusal) || refusal.Subject != want || !strings.Contains(refusal.Reason, want) || !strings.Contains(refusal.Next, want) || strings.Contains(refusal.Reason, destination) || strings.Contains(refusal.Next, destination) {
			t.Fatalf("Apply = %v, want the occupied destination named as %s in every diagnostic", err, want)
		}
	})

	t.Run("a destination that already holds the moved file's bytes is the move done", func(t *testing.T) {
		t.Parallel()
		done := map[string]string{"internal/dispatch/modules/asks/asks.go": files["internal/dispatch/asks/asks.go"]}
		for p, c := range files {
			done[p] = c
		}
		r, dir, tree := repo(t, done)
		got, err := transform.Apply(ctx, r, tree, asksMap())
		if err != nil {
			t.Fatal(err)
		}
		if paths := testrepo.Paths(t, dir, got); slices.Contains(paths, "internal/dispatch/asks/asks.go") || !slices.Contains(paths, "internal/dispatch/modules/asks/asks.go") {
			t.Fatalf("tree holds %v", paths)
		}
	})

	t.Run("a kind no file has registered is refused", func(t *testing.T) {
		t.Parallel()
		r, _, tree := repo(t, files)
		m := asksMap()
		m.ID, m.Kind = "20261201120000-later", manifest.Kind("not_registered")
		_, err := transform.Apply(ctx, r, tree, m)
		var refusal *refuse.Refusal
		if !errors.As(err, &refusal) || refusal.Kind != "unsupported-kind" || refusal.Subject != "20261201120000-later" || refusal.Next == "" {
			t.Fatalf("Apply = %v, want an unsupported-kind refusal naming the map 20261201120000-later", err)
		}
	})
}

func TestRenameTransformLeavesASiblingFilesNameAlone(t *testing.T) {
	t.Parallel()
	r, dir, tree := repo(t, map[string]string{
		"go.mod":                         "module example.com/m\n\ngo 1.27\n",
		"internal/dispatch/asks/asks.go": "package asks\n",
		"internal/dispatch/asks.go":      "package dispatch\n",
		"docs/notes.md":                  "See internal/dispatch/asks.go and internal/dispatch/asks/asks.go.\n",
	})
	got, err := transform.Apply(testrepo.Context(context.Background()), r, tree, asksMap())
	if err != nil {
		t.Fatal(err)
	}
	if notes := testrepo.Show(t, dir, got, "docs/notes.md"); notes != "See internal/dispatch/asks.go and internal/dispatch/modules/asks/asks.go." {
		t.Fatalf("docs/notes.md = %q", notes)
	}
}
