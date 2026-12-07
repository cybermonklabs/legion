package transform_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

// pairsMap is a file_rename of each source to its destination (pairs), read by every file of the
// tree that reads names.
func pairsMap(id string, reads []string, pairs ...string) manifest.Manifest {
	m := manifest.Manifest{ID: id, Kind: manifest.FileRename, Reads: reads}
	for i := 0; i+1 < len(pairs); i += 2 {
		m.Sources = append(m.Sources, pairs[i])
		m.Destinations = append(m.Destinations, pairs[i+1])
		m.Writes = append(m.Writes, pairs[i], pairs[i+1])
	}
	return m
}

// A file_rename refuses a tree on which a path it moves lands at or under a source of the map,
// with moved-under-source naming the path at its new place and that source, for Go files and
// every other file; the same map on a tree with no such path moves; and on a tree it moves, the
// map applied to its own result gives the same tree. Every row plants TypeScript files, which the
// specifier pass reads in one bridge for the whole test.
func TestRenameSecondApplication(t *testing.T) {
	testrepo.RequireBun(t)
	testrepo.Isolate(t)
	ctx, stop := tsbridge.With(context.Background())
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
	})

	for _, tc := range []struct {
		name          string
		files         map[string]string
		m             manifest.Manifest
		place, source string
	}{
		// a to b beside b to c: a/x.go lands at b/x.go, under the source b.
		{
			name: "chained_pairs",
			files: map[string]string{
				"a/x.go": "package a\n",
				"b/y.ts": "import { x } from \"../a/x\";\n",
			},
			m:     pairsMap("20261210130000-chain", []string{"b/**"}, "a", "b", "b", "c"),
			place: "b/x.go", source: "b",
		},
		// a/b to a on a tree that holds a/b/b/x.ts: it lands at a/b/x.ts, under the source a/b.
		{
			name:  "flatten_onto_same_name",
			files: map[string]string{"a/b/b/x.ts": "export const x = 1;\n"},
			m:     pairsMap("20261210130000-flatten", nil, "a/b", "a"),
			place: "a/b/x.ts", source: "a/b",
		},
		// a.ts to b.ts beside b.ts to a.ts: b.ts lands at a.ts, the first source; new places are
		// checked in sorted order.
		{
			name:  "swapped_files",
			files: map[string]string{"a.ts": "export const a = 1;\n", "b.ts": "export const b = 2;\n"},
			m:     pairsMap("20261210130000-swap", nil, "a.ts", "b.ts", "b.ts", "a.ts"),
			place: "a.ts", source: "a.ts",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _, tree := repo(t, tc.files)
			got, err := transform.Apply(ctx, r, tree, tc.m)
			place, source := refuse.Path(tc.place), refuse.Path(tc.source)
			var refusal *refuse.Refusal
			if !errors.As(err, &refusal) {
				t.Fatalf("Apply = %s, %v; want a moved-under-source refusal naming %s and the source %s", got, err, place, source)
			}
			if refusal.Kind != "moved-under-source" || refusal.Subject != place {
				t.Errorf("Apply refused [%s] %s, want [moved-under-source] %s", refusal.Kind, refusal.Subject, place)
			}
			var printed bytes.Buffer
			if code := refuse.Print(&printed, err); code != 1 {
				t.Errorf("refuse.Print gives exit %d, want 1", code)
			}
			prefix := "legion-carry: REFUSED [moved-under-source]: " + place + ": "
			lines := strings.Split(strings.TrimSuffix(printed.String(), "\n"), "\n")
			if len(lines) != 2 || !strings.HasPrefix(lines[0], prefix) ||
				!strings.HasPrefix(lines[1], "Next: ") || strings.TrimSpace(strings.TrimPrefix(lines[1], "Next: ")) == "" {
				t.Fatalf("refuse.Print wrote\n%s\nwant two lines: %q and a reason, then \"Next: \" and what to do", printed.String(), prefix)
			}
			reason := strings.TrimPrefix(lines[0], prefix)
			for _, name := range []string{tc.m.ID, place, source} {
				if !strings.Contains(reason, name) {
					t.Errorf("the reason %q does not name %s", reason, name)
				}
			}
		})
	}

	// a/b to a on a tree that holds no a/b/b moves, with no refusal.
	t.Run("flatten_allowed", func(t *testing.T) {
		r, dir, tree := repo(t, map[string]string{"a/b/x.ts": "export const x = 1;\n"})
		got, err := transform.Apply(ctx, r, tree, pairsMap("20261210130000-flatten", nil, "a/b", "a"))
		if err != nil {
			t.Fatalf("Apply = %v, want a/b/x.ts moved to a/x.ts", err)
		}
		if paths := testrepo.Paths(t, dir, got); !slices.Equal(paths, []string{"a/x.ts"}) {
			t.Fatalf("the moved tree holds %v, want [a/x.ts]", paths)
		}
		if content, err := r.Blob(ctx, got+":a/x.ts"); err != nil || string(content) != "export const x = 1;\n" {
			t.Fatalf("a/x.ts = %q, %v; want a/b/x.ts's bytes", content, err)
		}
	})

	// Each row that moves, with a TypeScript importer of a moved file and a Go importer of a moved
	// package: the first application rewrites the importer, and the map applied to its own result
	// gives the same tree.
	goMod := "module example.com/m\n\ngo 1.27\n"
	for _, tc := range []struct {
		name  string
		files map[string]string
		m     manifest.Manifest
		want  map[string]string
	}{
		{
			name: "second_apply/flatten_allowed",
			files: map[string]string{
				"go.mod":         goMod,
				"a/b/x.ts":       "export const x = 1;\n",
				"a/b/b.go":       "package b\n\nconst N = 1\n",
				"main.ts":        "import { x } from \"./a/b/x\";\n",
				"cmd/use/use.go": "package main\n\nimport \"example.com/m/a/b\"\n\nvar _ = b.N\n",
			},
			m:    pairsMap("20261210130000-flatten", []string{"main.ts", "a/**"}, "a/b", "a"),
			want: map[string]string{"main.ts": "import { x } from \"./a/x\";\n"},
		},
		{
			name: "second_apply/plain",
			files: map[string]string{
				"go.mod":                           goMod,
				"web/src/features/peer.ts":         "export const peer = \"peer\";\n",
				"web/src/features/shell/roving.ts": "import { peer } from \"../peer\";\n\nexport const roving = () => peer;\n",
				"web/src/features/shell/shell.go":  "package shell\n\nconst N = 1\n",
				"web/src/main.ts":                  "import { roving } from \"./features/shell/roving\";\n",
				"cmd/use/use.go":                   "package main\n\nimport \"example.com/m/web/src/features/shell\"\n\nvar _ = shell.N\n",
			},
			m: pairsMap("20261210130000-shell", []string{"web/src/**"}, "web/src/features/shell", "web/src/lib/shell"),
			want: map[string]string{
				"web/src/main.ts":             "import { roving } from \"./lib/shell/roving\";\n",
				"web/src/lib/shell/roving.ts": "import { peer } from \"../../features/peer\";\n\nexport const roving = () => peer;\n",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _, tree := repo(t, tc.files)
			once, err := transform.Apply(ctx, r, tree, tc.m)
			if err != nil {
				t.Fatalf("Apply = %v, want the moved tree", err)
			}
			for p, want := range tc.want {
				if content, err := r.Blob(ctx, once+":"+p); err != nil || string(content) != want {
					t.Errorf("%s after the first application = %q, %v; want %q", p, content, err, want)
				}
			}
			twice, err := transform.Apply(ctx, r, once, tc.m)
			if err != nil || twice != once {
				t.Fatalf("the map applied to its own result gave %s, %v; want the same tree %s", twice, err, once)
			}
		})
	}
}
