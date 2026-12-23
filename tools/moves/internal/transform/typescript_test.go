package transform_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

type tsRow struct {
	name    string
	files   map[string]string
	links   map[string]string
	m       manifest.Manifest
	want    map[string]string
	again   bool
	refusal *tsRefusal
}

type tsRefusal struct {
	kind, subject string
	names         [][]string
	line          int
	holds, lacks  []string
}

type tsLab struct {
	ctx   context.Context
	r     *gitx.Repo
	empty string
}

func newTSLab(t *testing.T) *tsLab {
	t.Helper()
	return newGitTSLab(t, testrepo.Bridge(t))
}

func newGitTSLab(t *testing.T, ctx context.Context) *tsLab {
	t.Helper()
	testrepo.Isolate(t)
	r, _, _ := repo(t, nil)
	empty, err := r.Line(context.Background(), "mktree")
	if err != nil {
		t.Fatal(err)
	}
	return &tsLab{ctx: ctx, r: r, empty: empty}
}

func (l *tsLab) plant(t *testing.T, row tsRow) (string, map[string]gitx.Entry) {
	t.Helper()
	ctx := context.Background()
	modes := map[string]string{}
	contents := map[string]string{}
	for p, c := range row.files {
		modes[p], contents[p] = "100644", c
	}
	for p, c := range row.links {
		modes[p], contents[p] = "120000", c
	}
	paths := make([]string, 0, len(contents))
	for p := range contents {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	data := make([][]byte, len(paths))
	for i, p := range paths {
		data[i] = []byte(contents[p])
	}
	ids, err := l.r.HashBlobs(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	planted := make(map[string]gitx.Entry, len(paths))
	edits := make([]gitx.Edit, len(paths))
	for i, p := range paths {
		planted[p] = gitx.Entry{Mode: modes[p], Type: "blob", OID: ids[i], Path: p}
		edits[i] = gitx.Edit{Path: p, Mode: modes[p], OID: ids[i]}
	}
	tree, err := l.r.EditTree(ctx, l.empty, edits)
	if err != nil {
		t.Fatal(err)
	}
	return tree, planted
}

func (l *tsLab) run(t *testing.T, row tsRow) {
	t.Helper()
	ctx := l.ctx
	tree, planted := l.plant(t, row)
	got, err := transform.Apply(ctx, l.r, tree, row.m)
	if row.refusal != nil {
		tsRequireRefusal(t, err, row.m, *row.refusal)
		return
	}
	if err != nil {
		t.Fatalf("Apply = %v, want the moved tree", err)
	}
	tsRequireTree(t, l.r, got, row, planted)
	if row.again {
		again, err := transform.Apply(ctx, l.r, got, row.m)
		if err != nil || again != got {
			t.Fatalf("the map applied to its own result gave %s, %v; want the same tree %s", again, err, got)
		}
	}
}

func tsMoved(m manifest.Manifest, p string) string {
	for i, source := range m.Sources {
		if p == source {
			return m.Destinations[i]
		}
		if rest, ok := strings.CutPrefix(p, source+"/"); ok {
			return m.Destinations[i] + "/" + rest
		}
	}
	return p
}

func tsRequireTree(t *testing.T, r *gitx.Repo, got string, row tsRow, planted map[string]gitx.Entry) {
	t.Helper()
	ctx := context.Background()
	want := make(map[string]gitx.Entry, len(planted))
	for p, e := range planted {
		want[tsMoved(row.m, p)] = e
	}
	for p := range row.want {
		if _, ok := want[p]; !ok {
			t.Fatalf("the row requires bytes at %s, which no planted path moves to", p)
		}
	}
	entries, err := r.LsTree(ctx, got)
	if err != nil {
		t.Fatal(err)
	}
	var read []string
	for _, e := range entries {
		if _, changes := row.want[e.Path]; changes || e.OID != want[e.Path].OID {
			read = append(read, e.OID)
		}
	}
	contents, err := r.Blobs(ctx, read)
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]bool{}
	for _, e := range entries {
		held[e.Path] = true
		w, isPlanted := want[e.Path]
		content, changes := row.want[e.Path]
		switch {
		case !isPlanted:
			t.Errorf("the moved tree holds %s, which is no planted path's new place:\n%s", e.Path, contents[e.OID])
		case e.Mode != w.Mode:
			t.Errorf("%s has mode %s, want %s", e.Path, e.Mode, w.Mode)
		case changes && string(contents[e.OID]) != content:
			t.Errorf("%s =\n%s\nwant\n%s", e.Path, contents[e.OID], content)
		case !changes && e.OID != w.OID:
			t.Errorf("%s changed, and the row requires its blob %s unchanged; it holds\n%s", e.Path, w.OID, contents[e.OID])
		}
	}
	var missing []string
	for p := range want {
		if !held[p] {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		t.Errorf("the moved tree has no %s", strings.Join(missing, ", "))
	}
}

func tsRequireRefusal(t *testing.T, err error, m manifest.Manifest, want tsRefusal) {
	t.Helper()
	subject := refuse.Path(want.subject)
	var refusal *refuse.Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("Apply = %v, want the refusal %s naming %s", err, want.kind, subject)
	}
	if refusal.Kind != want.kind || refusal.Subject != subject {
		t.Errorf("Apply refused [%s] %s, want [%s] %s", refusal.Kind, refusal.Subject, want.kind, subject)
	}
	var printed bytes.Buffer
	if code := refuse.Print(&printed, err); code != 1 {
		t.Errorf("refuse.Print gives exit %d, want 1", code)
	}
	prefix := "legion-carry: REFUSED [" + want.kind + "]: " + subject + ": "
	lines := strings.Split(strings.TrimSuffix(printed.String(), "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], prefix) || len(lines[0]) == len(prefix) ||
		!strings.HasPrefix(lines[1], "Next: ") || strings.TrimSpace(strings.TrimPrefix(lines[1], "Next: ")) == "" {
		t.Fatalf("refuse.Print wrote\n%s\nwant two lines: %q and a reason, then \"Next: \" and what to do", printed.String(), prefix)
	}
	reason := strings.TrimPrefix(lines[0], prefix)
	for _, group := range want.names {
		quoted := make([]string, len(group))
		for i, name := range group {
			quoted[i] = refuse.Path(name)
		}
		if !slices.ContainsFunc(quoted, func(q string) bool { return strings.Contains(reason, q) }) {
			t.Errorf("the reason %q names none of %s", reason, strings.Join(quoted, " and "))
		}
	}
	if want.kind == "ambiguous-specifier" && !strings.Contains(reason, m.ID) {
		t.Errorf("the reason %q does not name the map %s", reason, m.ID)
	}
	if want.line > 0 && !regexp.MustCompile(fmt.Sprintf(`(?i)\bline %d\b|:%d\b`, want.line, want.line)).MatchString(reason) {
		t.Errorf("the reason %q does not name line %d", reason, want.line)
	}
	for _, text := range want.holds {
		if !strings.Contains(reason, text) {
			t.Errorf("the reason %q does not hold %q", reason, text)
		}
	}
	for _, text := range want.lacks {
		if strings.Contains(reason, text) {
			t.Errorf("the reason %q holds %q", reason, text)
		}
	}
}

func tsLines(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

func tsModule(p string) string {
	switch base := path.Base(p); {
	case strings.HasSuffix(base, ".json"):
		return "{\"a\": 1}\n"
	case strings.HasSuffix(base, ".svg"):
		return "<svg xmlns=\"http://www.w3.org/2000/svg\"/>\n"
	case strings.HasSuffix(base, ".css"):
		return ".a { color: red; }\n"
	case strings.Contains(base, ".d."):
		return "export declare const a: number;\n"
	default:
		return "export const a = 1;\n"
	}
}

func tsModules(extra map[string]string, paths ...string) map[string]string {
	files := map[string]string{}
	for _, p := range paths {
		files[p] = tsModule(p)
	}
	for p, c := range extra {
		files[p] = c
	}
	return files
}

const (
	tsRovingPath    = "web/src/features/shell/roving.ts"
	tsRoving        = "export const roving = () => \"roving\";\nexport type Roving = ReturnType<typeof roving>;\n"
	tsPane          = "web/src/features/inbox/pane.ts"
	tsTrailing      = `import { roving } from "../shell/roving";` + "\n"
	tsTrailingMoved = `import { roving } from "../../lib/shell/roving";` + "\n"
)

func tsShellMap() manifest.Manifest {
	return manifest.Manifest{
		ID: "20261210120000-shell", Kind: manifest.FileRename,
		Sources: []string{"web/src/features/shell"}, Destinations: []string{"web/src/lib/shell"},
		Reads: []string{"web/src/**"}, Writes: []string{"web/src"},
	}
}

func tsImporter(name, p, before, after string) tsRow {
	row := tsRow{name: name, m: tsShellMap(), files: map[string]string{tsRovingPath: tsRoving, p: before}}
	if after != before {
		row.want = map[string]string{p: after}
	}
	return row
}

// The rows of the specifiers the pass rewrites: each form, quote and suffix, which files are read,
// a moving file and a moving target, the form a rewrite keeps, the order of the two text passes,
// imports of files that are no module, a second application, hazards from real files and planted
// ones, and decoys that only look like a specifier.
func TestRenameTypeScript(t *testing.T) {
	lab := newTSLab(t)
	for _, rows := range [][]tsRow{
		tsForms(), tsQuotes(), tsSuffixes(), tsReads(), tsMoves(), tsForm(), tsNonGoTargets(),
		tsAssets(), tsSecondApply(), tsHazards(), tsDecoys(),
	} {
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) { lab.run(t, row) })
		}
	}
}

func tsForms() []tsRow {
	return []tsRow{
		tsImporter("forms/static_import", tsPane,
			tsLines(`import { roving } from "../shell/roving";`),
			tsLines(`import { roving } from "../../lib/shell/roving";`)),
		tsImporter("forms/import_type", tsPane,
			tsLines(`import type { Roving } from '../shell/roving';`),
			tsLines(`import type { Roving } from '../../lib/shell/roving';`)),
		tsImporter("forms/side_effect_import", tsPane,
			tsLines(`import "../shell/roving";`),
			tsLines(`import "../../lib/shell/roving";`)),
		tsImporter("forms/import_defer", tsPane,
			tsLines(`import defer * as ns from "../shell/roving";`),
			tsLines(`import defer * as ns from "../../lib/shell/roving";`)),
		tsImporter("forms/export_named", tsPane,
			tsLines(`export { roving } from "../shell/roving";`),
			tsLines(`export { roving } from "../../lib/shell/roving";`)),
		tsImporter("forms/export_type", tsPane,
			tsLines(`export type { Roving } from "../shell/roving";`),
			tsLines(`export type { Roving } from "../../lib/shell/roving";`)),
		tsImporter("forms/export_star", tsPane,
			tsLines(`export * from "../shell/roving";`),
			tsLines(`export * from "../../lib/shell/roving";`)),
		tsImporter("forms/export_star_as", tsPane,
			tsLines(`export * as shell from "../shell/roving";`),
			tsLines(`export * as shell from "../../lib/shell/roving";`)),
		tsImporter("forms/dynamic_import", tsPane,
			tsLines(
				`const m = await import("../shell/roving");`,
				`const j = import("../shell/roving", { with: { type: "json" } });`),
			tsLines(
				`const m = await import("../../lib/shell/roving");`,
				`const j = import("../../lib/shell/roving", { with: { type: "json" } });`)),
		tsImporter("forms/typeof_import", tsPane,
			tsLines(
				`type M = typeof import("../shell/roving");`,
				`let r: import("../shell/roving").Roving;`),
			tsLines(
				`type M = typeof import("../../lib/shell/roving");`,
				`let r: import("../../lib/shell/roving").Roving;`)),
		tsImporter("forms/import_equals_require", tsPane,
			tsLines(`import roving = require("../shell/roving");`),
			tsLines(`import roving = require("../../lib/shell/roving");`)),
		tsImporter("forms/require_call", tsPane,
			tsLines(`const r = require("../shell/roving");`),
			tsLines(`const r = require("../../lib/shell/roving");`)),
		tsImporter("forms/new_url_import_meta", tsPane,
			tsLines(
				`const u = new URL("../shell/roving.ts", import.meta.url);`,
				`const v = new URL(`,
				`  "../shell/roving.ts",`,
				`  import.meta.url,`,
				`);`),
			tsLines(
				`const u = new URL("../../lib/shell/roving.ts", import.meta.url);`,
				`const v = new URL(`,
				`  "../../lib/shell/roving.ts",`,
				`  import.meta.url,`,
				`);`)),
		tsImporter("forms/mock_module", tsPane,
			tsLines(`mock.module("../shell/roving", () => ({}));`),
			tsLines(`mock.module("../../lib/shell/roving", () => ({}));`)),
	}
}

func tsQuotes() []tsRow {
	return []tsRow{
		tsImporter("quotes/single", tsPane,
			tsLines(`import { roving } from '../shell/roving';`),
			tsLines(`import { roving } from '../../lib/shell/roving';`)),
		tsImporter("quotes/backtick_no_substitution", tsPane,
			tsLines("const m = await import(`../shell/roving`);"),
			tsLines("const m = await import(`../../lib/shell/roving`);")),
		tsImporter("quotes/escaped_literal", tsPane,
			tsLines(`import { roving } from "../shell/rov\x69ng";`),
			tsLines(`import { roving } from "../../lib/shell/roving";`)),
	}
}

func tsSuffixes() []tsRow {
	var rows []tsRow
	for _, suffix := range []string{".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"} {
		rows = append(rows, tsImporter("suffixes/"+suffix, "web/src/features/inbox/pane"+suffix, tsTrailing, tsTrailingMoved))
	}
	return append(rows,
		tsImporter("suffixes/css_not_read", "web/src/features/inbox/pane.css", tsTrailing, tsTrailing),
		tsImporter("suffixes/md_not_read", "web/src/features/inbox/pane.md", tsTrailing, tsTrailing),
	)
}

func tsReads() []tsRow {
	outsideReads := tsShellMap()
	outsideReads.Reads = nil
	return []tsRow{
		{
			name: "reads/moved_file_outside_reads", m: outsideReads,
			files: map[string]string{
				tsRovingPath:                  tsRoving,
				"web/src/features/peer.ts":    tsModule("peer.ts"),
				"web/src/features/shell/x.ts": tsLines(`import { peer } from "../peer";`),
			},
			want: map[string]string{"web/src/lib/shell/x.ts": tsLines(`import { peer } from "../../features/peer";`)},
		},
		tsImporter("reads/outside_reads_untouched", "other/pane.ts",
			tsLines(`import { roving } from "../web/src/features/shell/roving";`),
			tsLines(`import { roving } from "../web/src/features/shell/roving";`)),
		{
			name: "reads/symlink_not_read", m: tsShellMap(),
			files: map[string]string{tsRovingPath: tsRoving},
			links: map[string]string{"web/src/features/shell/link.ts": "'unterminated"},
		},
	}
}

func tsMoves() []tsRow {
	keyword := manifest.Manifest{
		ID: "20261210120000-use", Kind: manifest.FileRename,
		Sources: []string{"old/use.ts"}, Destinations: []string{"new/use.ts"},
		Reads: []string{"old/**", "new/**"}, Writes: []string{"old", "new"},
	}
	suffix := func(from, to string) manifest.Manifest {
		return manifest.Manifest{
			ID: "20261210120000-suffix", Kind: manifest.FileRename,
			Sources: []string{from}, Destinations: []string{to},
			Reads: []string{"src/**", "lib/**"}, Writes: []string{"src", "lib"},
		}
	}
	return []tsRow{
		{
			name: "moves/importer_moves", m: tsShellMap(),
			files: map[string]string{
				tsRovingPath:                     tsRoving,
				"web/src/features/inbox/list.ts": tsModule("list.ts"),
				"web/src/features/shell/view.ts": tsLines(`import { list } from "../inbox/list";`),
			},
			want: map[string]string{"web/src/lib/shell/view.ts": tsLines(`import { list } from "../../features/inbox/list";`)},
		},
		tsImporter("moves/target_moves", "web/src/main.ts",
			tsLines(`import { roving } from "./features/shell/roving";`, `console.log(roving());`),
			tsLines(`import { roving } from "./lib/shell/roving";`, `console.log(roving());`)),
		{
			name: "moves/keyword_property_require", m: keyword,
			files: map[string]string{
				"old/index.ts": tsLines(`export const at = "old";`),
				"new/index.ts": tsLines(`export const at = "new";`),
				"old/use.ts":   tsLines(`const ratio = obj.if(n) / require(".") / 2;`),
			},
			want: map[string]string{"new/use.ts": tsLines(`const ratio = obj.if(n) / require("../old") / 2;`)},
		},
		{
			name: "moves/unrelated_unchanged", m: tsShellMap(),
			files: map[string]string{
				tsRovingPath:                     tsRoving,
				"web/src/features/inbox/item.ts": tsModule("item.ts"),
				"web/src/features/inbox/list.ts": tsLines(`import { item } from "./item";`),
			},
		},
		{
			name: "moves/together", m: tsShellMap(),
			files: map[string]string{
				tsRovingPath:                     tsRoving,
				"web/src/features/shell/pane.ts": tsLines(`import { roving } from "./roving";`),
			},
		},
		{
			name: "moves/same_blob_two_directories", m: tsShellMap(),
			files: map[string]string{
				tsRovingPath:                    tsRoving,
				"web/src/other/shell/roving.ts": tsRoving,
				"web/src/features/inbox/a.ts":   tsTrailing,
				"web/src/other/inbox/a.ts":      tsTrailing,
			},
			want: map[string]string{"web/src/features/inbox/a.ts": tsTrailingMoved},
		},
		{
			name: "moves/ts_to_tsx", m: suffix("src/a.ts", "lib/a.tsx"),
			files: map[string]string{
				"src/a.ts": tsLines(`const x = <any>require('./x');`),
				"src/x.ts": tsModule("x.ts"),
			},
			want: map[string]string{"lib/a.tsx": tsLines(`const x = <any>require('../src/x');`)},
		},
		{
			name: "moves/jsx_js_to_ts", m: suffix("src/a.js", "lib/a.ts"),
			files: map[string]string{
				"src/a.js": tsLines(`export const e = <div>{import("./x")}</div>;`),
				"src/x.ts": tsModule("x.ts"),
			},
			want: map[string]string{"lib/a.ts": tsLines(`export const e = <div>{import("../src/x")}</div>;`)},
		},
	}
}

func tsForm() []tsRow {
	shellIndex := func(name, before, after string) tsRow {
		return tsRow{
			name: name, m: tsShellMap(),
			files: map[string]string{"web/src/features/shell/index.ts": tsLines(`export const shell = "shell";`), tsPane: before},
			want:  map[string]string{tsPane: after},
		}
	}
	return []tsRow{
		{
			name: "form/no_ending", m: tsShellMap(),
			files: map[string]string{
				"web/src/features/shell/Panel.tsx": tsLines(`export const Panel = () => null;`),
				tsPane:                             tsLines(`import { Panel } from "../shell/Panel";`),
			},
			want: map[string]string{tsPane: tsLines(`import { Panel } from "../../lib/shell/Panel";`)},
		},
		tsImporter("form/js_for_ts", tsPane,
			tsLines(`import { roving } from "../shell/roving.js";`),
			tsLines(`import { roving } from "../../lib/shell/roving.js";`)),
		shellIndex("form/directory",
			tsLines(`import { shell } from "../shell";`),
			tsLines(`import { shell } from "../../lib/shell";`)),
		shellIndex("form/trailing_slash",
			tsLines(`import { shell } from "../shell/";`),
			tsLines(`import { shell } from "../../lib/shell/";`)),
		shellIndex("form/explicit_index",
			tsLines(`import { shell } from "../shell/index";`),
			tsLines(`import { shell } from "../../lib/shell/index";`)),
		tsImporter("form/query_suffix", tsPane,
			tsLines(`import raw from "../shell/roving.ts?raw";`),
			tsLines(`import raw from "../../lib/shell/roving.ts?raw";`)),
		tsImporter("form/hash_suffix", tsPane,
			tsLines(`const u = new URL("../shell/roving.ts#top", import.meta.url);`),
			tsLines(`const u = new URL("../../lib/shell/roving.ts#top", import.meta.url);`)),
		tsImporter("form/quote", tsPane,
			tsLines(`const r = require('../shell/roving');`),
			tsLines(`const r = require('../../lib/shell/roving');`)),
		tsImporter("form/own_directory", "web/src/lib/shell/pane.ts",
			tsLines(`import { roving } from "../../features/shell/roving";`),
			tsLines(`import { roving } from "./roving";`)),
		tsImporter("form/parent_directory", "web/src/lib/shell/sub/pane.ts",
			tsLines(`import { roving } from "../../../features/shell/roving";`),
			tsLines(`import { roving } from "../roving";`)),
	}
}

func tsNonGoTargets() []tsRow {
	both := tsShellMap()
	both.Reads = []string{"web/src/**", "scripts/**"}
	both.NonGoTargets = []string{"scripts/**"}
	both.Writes = []string{"web/src", "scripts"}
	only := tsShellMap()
	only.NonGoTargets = []string{"scripts/**"}
	only.Writes = []string{"web/src", "scripts"}
	config := tsShellMap()
	config.NonGoTargets = []string{"tsconfig.json"}
	config.Writes = []string{"web/src", "tsconfig.json"}
	symbols := both
	symbols.Symbols = map[string]string{"@legion/shell-features": "@legion/shell-lib"}
	return []tsRow{
		{
			name: "non_go_targets/spelled_source_path", m: both,
			files: map[string]string{
				tsRovingPath:       tsRoving,
				"scripts/e2e/x.ts": tsLines(`import { roving } from "../../web/src/features/shell/roving";`),
			},
			want: map[string]string{"scripts/e2e/x.ts": tsLines(`import { roving } from "../../web/src/lib/shell/roving";`)},
		},
		{
			name: "non_go_targets/only", m: only,
			files: map[string]string{
				tsRovingPath: tsRoving,
				"scripts/e2e/x.ts": tsLines(
					`// roving lives in web/src/features/shell.`,
					`import { roving } from "../../web/src/features/shell/roving";`),
			},
			want: map[string]string{"scripts/e2e/x.ts": tsLines(
				`// roving lives in web/src/lib/shell.`,
				`import { roving } from "../../web/src/features/shell/roving";`)},
		},
		{
			name: "non_go_targets/bare_specifier_still_rewritten", m: symbols,
			files: map[string]string{
				tsRovingPath:       tsRoving,
				"scripts/e2e/y.ts": tsLines(`import { shell } from "@legion/shell-features";`),
			},
			want: map[string]string{"scripts/e2e/y.ts": tsLines(`import { shell } from "@legion/shell-lib";`)},
		},
		{
			name: "non_go_targets/tsconfig_resolves_the_moved_tree", m: config,
			files: map[string]string{
				"tsconfig.json":                  tsLines(`{"compilerOptions": {"rootDirs": ["web/src/features/shell", "web/gen/shell"]}}`),
				"web/src/features/shell/view.ts": tsLines(`import { a } from "./types";`),
				"web/gen/shell/types.ts":         tsModule("types.ts"),
			},
			want: map[string]string{"tsconfig.json": tsLines(`{"compilerOptions": {"rootDirs": ["web/src/lib/shell", "web/gen/shell"]}}`)},
		},
	}
}

func tsAssets() []tsRow {
	asset := func(name, file, before, after string) tsRow {
		return tsRow{
			name: name, m: tsShellMap(),
			files: map[string]string{"web/src/features/shell/" + file: tsModule(file), tsPane: before},
			want:  map[string]string{tsPane: after},
		}
	}
	return []tsRow{
		asset("assets/css", "styles.css",
			tsLines(`import "../shell/styles.css";`),
			tsLines(`import "../../lib/shell/styles.css";`)),
		asset("assets/json", "data.json",
			tsLines(`import data from "../shell/data.json" with { type: "json" };`),
			tsLines(`import data from "../../lib/shell/data.json" with { type: "json" };`)),
		asset("assets/svg_raw_hash", "icon.svg",
			tsLines(`import icon from "../shell/icon.svg?raw#top";`),
			tsLines(`import icon from "../../lib/shell/icon.svg?raw#top";`)),
		{
			name: "assets/moved_importer_of_unmoved_asset", m: tsShellMap(),
			files: map[string]string{
				"web/src/features/inbox/styles.css": tsModule("styles.css"),
				"web/src/features/shell/view.ts":    tsLines(`import "../inbox/styles.css";`),
			},
			want: map[string]string{"web/src/lib/shell/view.ts": tsLines(`import "../../features/inbox/styles.css";`)},
		},
	}
}

func tsSecondApply() []tsRow {
	targets := tsShellMap()
	targets.Reads = []string{"web/src/**", "scripts/**"}
	targets.NonGoTargets = []string{"scripts/**", "web/src/lib/**"}
	targets.Writes = []string{"web/src", "scripts"}
	return []tsRow{
		{
			name: "second_apply/plain", m: tsShellMap(), again: true,
			files: map[string]string{
				tsRovingPath:                     tsRoving,
				"web/src/features/peer.ts":       tsModule("peer.ts"),
				"web/src/features/shell/view.ts": tsLines(`import { peer } from "../peer";`),
				"web/src/main.ts":                tsLines(`import { roving } from "./features/shell/roving";`),
			},
			want: map[string]string{
				"web/src/lib/shell/view.ts": tsLines(`import { peer } from "../../features/peer";`),
				"web/src/main.ts":           tsLines(`import { roving } from "./lib/shell/roving";`),
			},
		},
		{
			name: "second_apply/with_non_go_targets", m: targets, again: true,
			files: map[string]string{
				tsRovingPath:               tsRoving,
				"web/src/features/peer.ts": tsModule("peer.ts"),
				"web/src/features/shell/view.ts": tsLines(
					`// moved from web/src/features/shell`,
					`import { peer } from "../peer";`),
				"scripts/e2e/x.ts": tsLines(`import { roving } from "../../web/src/features/shell/roving";`),
				"web/src/main.ts":  tsLines(`import { roving } from "./features/shell/roving";`),
			},
			want: map[string]string{
				"web/src/lib/shell/view.ts": tsLines(
					`// moved from web/src/lib/shell`,
					`import { peer } from "../../features/peer";`),
				"scripts/e2e/x.ts": tsLines(`import { roving } from "../../web/src/lib/shell/roving";`),
				"web/src/main.ts":  tsLines(`import { roving } from "./lib/shell/roving";`),
			},
		},
	}
}

const tsOneDefinitionMarks = "/** The four marks no page under `features/` may carry, whatever it is. */\n" +
	"const SHARED_MARKS: readonly Mark[] = [\n" +
	"  {\n" +
	"    what: 'writes a search box of its own (`type=\"search\"`) — draw `components/SearchBox.tsx`',\n" +
	"    pattern: /type\\s*[:=]\\s*(?:\\{\\s*)?[\"'`]search[\"'`]|role=(?:\\{\\s*)?[\"'`]searchbox[\"'`]/,\n" +
	"  },\n" +
	"  {\n" +
	"    what: \"writes a `<table>` of its own — draw `components/TableShell.tsx` or `components/DataTable.tsx`\",\n" +
	"    pattern:\n" +
	"      /<table(?![\\w-])|\\bcreateElement\\(\\s*[\"'`]table[\"'`]|role=(?:\\{\\s*)?[\"'`](?:table|grid)[\"'`]/,\n" +
	"  },\n" +
	"  {\n" +
	"    what: \"writes a `data-control` attribute by hand — a page draws the control, which carries its own name from `components/control-names.ts`\",\n" +
	"    pattern: /data-control|\\bdataset(?:\\.control\\b|\\[[\"']control[\"']\\])/,\n" +
	"  },\n" +
	"  {\n" +
	"    what: \"imports `components/AnchoredPanel` — open a panel through `components/PanelTrigger.tsx`, `components/DisplayMenu.tsx` or `components/MultiSelect.tsx`\",\n" +
	"    pattern: /components\\/AnchoredPanel(?:\\.js)?[\"']/,\n" +
	"  },\n" +
	"];\n"

const tsHoldLazyLoads = "/** A dynamic import of a string literal. A type's `typeof import(\"...\")` loads nothing. */\n" +
	"const LAZY_IMPORT = /(?<!typeof\\s+)(?<![\\w$.])import\\(\\s*([\"'])([^\"']+)\\1\\s*\\)/g;\n" +
	"\n" +
	"/** The extensions of a JavaScript or TypeScript file, the only files this holds. */\n" +
	"const SCRIPT_EXTENSIONS: ReadonlySet<string> = new Set([\n" +
	"  \".js\",\n" +
	"  \".mjs\",\n" +
	"  \".cjs\",\n" +
	"  \".jsx\",\n" +
	"  \".ts\",\n" +
	"  \".mts\",\n" +
	"  \".cts\",\n" +
	"  \".tsx\",\n" +
	"]);\n"

const tsCredentialRequests = `  if (status === "failed") {
    return <p className={dangerText}>Couldn't load credential requests.</p>;
  }
`

const tsDrillDown = "  if (detail.isPending) return <div className={`text-sm ${textMutedOnSurface}`}>Loading…</div>;\n" +
	"  if (detail.isError) {\n" +
	"    return <div className={`text-sm ${textMutedOnSurface}`}>The run's jobs could not be read.</div>;\n" +
	"  }\n"

const tsMultiSelectArrows = `  parent.insertBefore = <T extends Node>(node: T, child: Node | null): T => {
    blurMoved(node);
    return insertBefore.call(parent, node, child) as T;
  };
  parent.appendChild = <T extends Node>(node: T): T => {
    blurMoved(node);
    return appendChild.call(parent, node) as T;
  };
`

const tsMarkdownEngine = `import { renderAskBlockShell, renderTypedBlock } from "../doc/typed-block-drawing";
import type { ParsedBody, ParseRequest } from "./markdown-parse.worker";
import { markdownWorkerThreshold } from "./markdown-worker-threshold";
function newParseWorker(): Worker {
  return new Worker(new URL("./markdown-parse.worker.ts", import.meta.url), { type: "module" });
}
`

const tsBlockSchema = `import { askReferenceProblem, otherIssueRefusal, parseBlockPointers } from './block-pointers.js';
import { withBlockIdSpec } from './editor/schema/block-ids.js';
import { withDomAttributes } from './editor/schema/dom-attributes.js';
import { maxDirectiveNesting } from './directive-container.js';
import { markdownSource } from './typed-block-drawing.js';
`

func tsHazards() []tsRow {
	hazard := func(name, suffix, before, after string) tsRow {
		return tsImporter("hazards/"+name, "web/src/features/inbox/"+name+suffix, before+tsTrailing, after+tsTrailingMoved)
	}
	same := func(name, suffix, text string) tsRow { return hazard(name, suffix, text, text) }
	moved := func(name, suffix, text string) tsRow {
		return hazard(name, suffix, text, strings.ReplaceAll(text, `"../shell/roving`, `"../../lib/shell/roving`))
	}
	regexLine := `/'/.test("x"); import("../shell/roving"); //'`
	jsxApostrophe := "function f() {\n" + tsCredentialRequests + "}\n" + "function g() {\n" + tsDrillDown + "}\n"
	return []tsRow{
		same("regex_backtick", ".ts", tsOneDefinitionMarks),
		same("regex_import", ".ts", tsHoldLazyLoads),
		same("jsx_apostrophe", ".tsx", jsxApostrophe),
		same("tsx_generic_arrow", ".tsx", tsMultiSelectArrows),
		same("worker_url", ".ts", tsMarkdownEngine),
		same("js_for_ts", ".ts", tsBlockSchema),

		same("regex_after_if", ".ts", tsLines(`if (ok) /a'b/.test(s);`)),
		same("regex_after_for_await", ".ts", tsLines(`async function f(xs) { for await (const x of xs) /'/.test(x); }`)),
		same("division_after_call", ".ts", tsLines(
			`const q = f(ok) / 2 / x;`,
			`const half = f(ok) / 2, note = "it's a/b";`)),
		same("non_null_division", ".ts", tsLines(`const y = x! / 2;`)),
		same("jsx_attribute_backslash", ".tsx", tsLines(`const a = <a title="C:\">it's</a>;`)),
		hazard("jsx_expression", ".tsx",
			tsLines(`const e = <div>{import("../shell/roving")}</div>;`),
			tsLines(`const e = <div>{import("../../lib/shell/roving")}</div>;`)),
		hazard("template_substitution", ".ts",
			tsLines("const t = `a ${import(\"../shell/roving\")} b`;"),
			tsLines("const t = `a ${import(\"../../lib/shell/roving\")} b`;")),
		hazard("nested_template", ".ts",
			tsLines("const n = `a ${`b ${import(\"../shell/roving\")} '`} \"`;"),
			tsLines("const n = `a ${`b ${import(\"../../lib/shell/roving\")} '`} \"`;")),
		same("tsx_const_generic_arrow", ".tsx", tsLines(`const id = <const T,>(x: T) => x;`)),
		same("tsx_default_generic_arrow", ".tsx", tsLines(`const g = <T = string>(x: T) => x;`)),
		same("jsx_extends_attribute", ".tsx", tsLines(`const p = <Panel extends="yes">it's ok</Panel>;`)),
		same("type_annotation_generic", ".tsx", tsLines(`const f: <T>(x: T) => T = g;`)),
		same("hashbang", ".ts", tsLines(`#!/usr/bin/env bun`)),

		moved("jsx_after_as_and", ".tsx", tsLines(`const el = x as boolean && <p>it's {import("../shell/roving")} don't</p>;`)),
		same("jsx_after_as_logical", ".tsx", tsLines(
			`const a = x as any ?? <p>it's</p>;`,
			`const b = x as any || <p>it's</p>;`,
			`const c = x satisfies boolean && <p>it's</p>;`,
			`const d = true as const && <p>don't</p>;`)),
		moved("jsx_after_as_in_array", ".tsx", tsLines(`const xs = [x as string, <p>it's {import("../shell/roving")}</p>];`)),
		moved("jsx_after_as_in_ternary", ".tsx", tsLines(`const t = c ? x as string : <p>it's {import("../shell/roving")}</p>;`)),
		moved("jsx_after_type_alias_line_break", ".tsx", tsLines(`type T = string`, `render(<p>it's {import("../shell/roving")}</p>);`)),
		moved("export_default_jsx", ".tsx", tsLines(`export default <p>it's {import("../shell/roving")} don't</p>;`)),
		moved("export_default_object", ".tsx", tsLines(`export default { [k]: <p>it's</p>, b: () => import("../shell/roving") };`)),
		moved("division_after_as_type_args", ".ts", tsLines(
			`const r = x as N<string> / f(require("../shell/roving")) / 2;`,
			`const q = x satisfies N<string> / f(require("../shell/roving")) / 2;`)),
		moved("division_after_instantiation_expression", ".ts", tsLines(`const i = f<string> / g(require("../shell/roving")) / 2;`)),
		same("division_after_nullable_type_arguments", ".ts", tsLines(
			`const a = f<string?>`, `/'/.test(s) ? import("../shell/roving") : 0 // '`,
			`const b = f<?string>`, `/'/.test(s) ? import("../shell/roving") : 0 // '`,
			`const c = f<?>`, `/'/.test(s) ? import("../shell/roving") : 0 // '`)),
		same("division_after_nested_nullable_type_arguments", ".ts", tsLines(
			`const d = f<Map<string, number?>>`, `/'/.test(s) ? import("../shell/roving") : 0 // '`,
			`const e = f<string[]?>`, `/'/.test(s) ? import("../shell/roving") : 0 // '`,
			`const g = f<string | number?>`, `/'/.test(s) ? import("../shell/roving") : 0 // '`,
			`const h = f<[string, number]?>`, `/'/.test(s) ? import("../shell/roving") : 0 // '`)),
		same("regex_after_for_of", ".ts", tsLines(`for (const m of /'/.exec("'") ?? []) {}`)),
		moved("division_after_of_name", ".ts", tsLines(`let of = 2;`, `const h = of / f(require("../shell/roving")) / 2;`)),
		moved("regex_after_type_alias_object", ".ts", tsLines(`type T = { a: string }`, regexLine)),
		moved("division_after_function_expression", ".ts", tsLines(
			`const g = function () {} / f(require("../shell/roving")) / 2;`,
			`const k = class {} / f(require("../shell/roving")) / 2;`,
			`h(function () {} / f(require("../shell/roving")) / 2);`)),
		moved("regex_after_function_declaration", ".ts", tsLines(
			`function d() {}`, regexLine,
			`class D {}`, regexLine,
			`export default function () {}`, regexLine)),
		moved("require_type_arguments", ".ts", tsLines(
			`const r = require<Roving>("../shell/roving");`,
			`mock.module<Roving>("../shell/roving", () => ({}));`,
			`const u = new URL<Roving>("../shell/roving.ts", import.meta.url);`)),
		moved("require_type_argument_import", ".ts", tsLines(
			`const r = require<typeof import("../shell/roving")>("../shell/roving");`)),
		moved("mock_module_type_argument_import", ".ts", tsLines(
			`mock.module<typeof import("../shell/roving")>("../shell/roving", () => ({}));`)),
		moved("new_url_type_argument_import", ".ts", tsLines(
			`const u = new URL<typeof import("../shell/roving")>("../shell/roving.ts", import.meta.url);`)),
		{
			name: "hazards/nested_malformed_jsx", m: tsShellMap(),
			files: map[string]string{
				tsRovingPath: tsRoving,
				"web/src/features/inbox/nested_malformed_jsx.tsx": "const x = " + strings.Repeat("<a>{", 30) + strings.Repeat("}</b>\n", 30) + ";\n" + tsTrailing,
			},
			refusal: &tsRefusal{kind: "unscanned-module", subject: "web/src/features/inbox/nested_malformed_jsx.tsx", line: 1},
		},
		{
			name: "hazards/nested_too_deep", m: tsShellMap(),
			files: map[string]string{
				tsRovingPath: tsRoving,
				"web/src/features/inbox/nested_too_deep.ts": "export const a = " + strings.Repeat("[", 100000) + strings.Repeat("]", 100000) + ";\n" + tsTrailing,
			},
			refusal: &tsRefusal{kind: "unscanned-module", subject: "web/src/features/inbox/nested_too_deep.ts", holds: []string{"TypeScript's parser ran out of stack"}},
		},
		moved("jsx_self_closing_spaced", ".tsx", tsLines(`const a = <a title="C:\" / >;`)),
		moved("jsx_after_keyword_keys", ".tsx", tsLines(
			`const o = { class: a < b, c: <p>x's</p> }; import("../shell/roving");`,
			`const p = { function<T>() { return <p>it's</p> }, b: import("../shell/roving") };`)),
		moved("division_after_async_function_value", ".ts", tsLines(
			`const o = { run: async function () { return 1 } / 2 + import("../shell/roving") / 3 // "`,
			`};`)),
		moved("division_after_async_function_field", ".ts", tsLines(
			`class C { f = async function () { return 1 } / 2 + import("../shell/roving") / 3 // "`,
			`}`)),
		moved("division_after_field_line_break", ".ts", tsLines(
			`class C { static f =`,
			`  function () { return 1 } / 2 + import("../shell/roving") / 3 // "`,
			`}`,
			`class D { static g =`,
			`  class K { } / 2 + import("../shell/roving") / 3 // "`,
			`}`)),
		moved("division_after_ternary_line_break", ".ts", tsLines(
			`class E { h = c ?`,
			`  function () { return 1 } / 2 + import("../shell/roving") / 3 // "`,
			`  : 0`,
			`  i = c ? 0 :`,
			`  class K { } / 2 + import("../shell/roving") / 3 // "`,
			`}`)),
		moved("regex_after_as_field_line_break", ".ts", tsLines(
			`class C {`,
			`  x = y as`,
			`    T ? a < b : c`,
			`  m() { return a < b || c > /'/.test(s) ? import("../shell/roving") : 0 // '`,
			`  }`,
			`}`)),
		moved("regex_after_satisfies_field_line_break", ".ts", tsLines(
			`class C {`,
			`  x = y satisfies`,
			`    T ? a < b : c`,
			`  m() { return a < b || c > /'/.test(s) ? import("../shell/roving") : 0 // '`,
			`  }`,
			`}`)),
		moved("regex_after_keyof_field_line_break", ".ts", tsLines(
			`class C {`,
			`  x = y as keyof`,
			`    T ? a < b : c`,
			`  m() { return a < b || c > /'/.test(s) ? import("../shell/roving") : 0 // '`,
			`  }`,
			`}`)),
		moved("unicode_space_after_keyword", ".ts",
			"import\u200b(\"../shell/roving\");\nconst r = require\u0085(\"../shell/roving\");\n"),
		moved("regex_after_import_declarations", ".ts", tsLines(
			`import { roving as r1 } from "../shell/roving"`, regexLine,
			`export * from "../shell/roving"`, regexLine,
			`import r2 = require("../shell/roving")`, regexLine,
			`import r3 = ns.roving`, regexLine)),
		moved("regex_after_import_attributes", ".ts", tsLines(
			`import data from "../shell/roving" with { type: "json" }`, regexLine,
			`export { roving as r } from "../shell/roving" with { type: "json" }`, regexLine,
			`import "../shell/roving" assert { type: "json" }`, regexLine)),
		moved("jsx_after_import_attributes", ".tsx", tsLines(
			`import data from "../shell/roving" with { type: "json" }`,
			`<p>it's {import("../shell/roving")} don't</p>;`)),
		moved("regex_after_import_attribute_forms", ".ts", tsLines(
			`import * as ns from "../shell/roving" with { type: "json" }`, regexLine,
			`import r4, { roving as r5 } from "../shell/roving" assert { type: "json" }`, regexLine,
			`export * as shell from "../shell/roving" with {}`, regexLine,
			`import type { Roving as R6 } from "../shell/roving" with {`, `  "resolution-mode": "import",`, `}`, regexLine)),
		moved("regex_after_generic_heads", ".ts", tsLines(
			`interface I<T extends { a: string }> {}`, regexLine,
			`type U<T = { a: string }> = T`, regexLine,
			`type V<T = import("../shell/roving").Roving> = T`, regexLine,
			`class K<T extends { a: { b: string } }> {}`, regexLine)),
		moved("division_after_generic_function_expression", ".ts", tsLines(
			`const g = function <T extends { a: string }>(x: T) { return x } / f(require("../shell/roving")) / 2;`)),
		moved("regex_after_declarations", ".ts", tsLines(
			`let v!: string`, regexLine,
			`let a: string, b: number`, regexLine)),
		moved("regex_after_declared_name", ".ts", tsLines(
			`let v`, regexLine,
			`let w!`, regexLine,
			`var x`, regexLine)),
		same("division_after_prefix_bang", ".ts", tsLines(`let v`, `!{} /'/ + import("../shell/roving") // '`)),
		same("division_after_as_const_operator", ".ts", tsLines(
			`const k = "a" as const in {} /'/ + import("../shell/roving") // '`,
			`const j = "a" as const instanceof {} /'/ + import("../shell/roving") // '`)),
		moved("division_after_prefix_bang_call", ".ts", tsLines(`let v`, `!{} / 2 + import("../shell/roving") / '/'`)),
		moved("regex_after_declared_keyword_name", ".ts", tsLines(`let of`, regexLine)),
		moved("regex_after_class_extends", ".ts", tsLines(
			`class K extends /'/.constructor {}`, regexLine,
			`const k = class extends`, `  /'/.constructor {};`, regexLine)),
		moved("regex_after_labeled_function", ".ts", tsLines(
			`label: function lf() {}`, regexLine,
			`switch (v) {`, `  case 1: function cf() {}`, `  `+regexLine, `}`)),
		moved("regex_after_ambient_blocks", ".ts", tsLines(
			`declare global { interface W { a: string } }`, regexLine,
			`declare module "m" { export const a: string }`, regexLine)),
		moved("regex_after_type_on_new_line", ".ts", tsLines(`const g = function () {}`, `type X = string`, regexLine)),
		moved("regex_after_dotted_namespace", ".ts", tsLines(
			`namespace A.B {}`, regexLine,
			`module A.B.C {}`, regexLine,
			`declare namespace D.E { const a: string }`, regexLine,
			`const namespace = 1;`,
			`const n = namespace / f(require("../shell/roving")) / 2;`)),
		moved("regex_after_infer_conditional", ".ts", tsLines(
			`let v: infer U extends B ? C : D`, regexLine,
			`let w: A extends B ? infer U extends C ? D : E : F`, regexLine,
			`type T<A> = A extends infer U extends string ? U : never`, regexLine)),
		moved("division_after_decorated_class_expression", ".ts", tsLines(
			`f(@a.b @c(1) class {} / f(require("../shell/roving")) / 2);`,
			`class C { @dec m() {} }`,
			`const k = class {} / f(require("../shell/roving")) / 2;`)),
		moved("regex_after_decorated_class_declaration", ".ts", tsLines(
			`@dec class D {}`, regexLine,
			`@dec export class E {}`, regexLine,
			`export default @dec class {}`, regexLine)),
	}
}

func tsDecoys() []tsRow {
	decoy := func(name, p, text string) tsRow { return tsImporter("decoys/"+name, p, text, text) }
	return []tsRow{
		decoy("line_comment", tsPane, tsLines(`// import { roving } from "../shell/roving";`, `export {};`)),
		decoy("block_comment", tsPane, tsLines(`/* import("../shell/roving") */`, `export {};`)),
		decoy("string", tsPane, tsLines(`const s = 'import("../shell/roving")';`)),
		decoy("template", tsPane, tsLines("const s = `require(\"../shell/roving\")`;")),
		decoy("jsx_text", "web/src/features/inbox/pane.tsx", tsLines(`const e = <p>import "../shell/roving";</p>;`)),
		decoy("regex", tsPane, tsLines(`const re = /import("..\/shell\/roving")/;`)),
		decoy("template_with_substitution", tsPane, tsLines("const m = await import(`../shell/${name}`);")),
		decoy("new_url_other_base", tsPane, tsLines(`const u = new URL("../shell/roving.ts", base);`)),
		decoy("member_require", tsPane, tsLines(`obj.require("../shell/roving");`)),
		decoy("member_module", tsPane, tsLines(`other.module("../shell/roving", () => ({}));`)),
		decoy("bare_specifier", "web/src/features/x.ts", tsLines(`import x from "shell/roving";`)),
		decoy("division_after_export_default", tsPane, tsLines(`export default {} /'/; import("../shell/roving"); //'/ 1;`)),
		decoy("division_after_function_expression", tsPane, tsLines(
			`const g = function () {} /'/; import("../shell/roving"); //'/ 1;`,
			`x = class {} /'/; import("../shell/roving"); //'/ 1;`,
			`h(function () {} /'/; import("../shell/roving"); //'/ 1);`)),
		decoy("js_require_comparison", "web/src/features/inbox/pane.js", tsLines(`const r = require<T>("../shell/roving");`)),
		decoy("division_after_decorated_class_expression", tsPane, tsLines(
			`const v = @dec class {} /'/; import("../shell/roving"); //'/ 1;`,
			`const w = @dec() class {} /'/; import("../shell/roving"); //'/ 1;`)),
	}
}

func tsSrcMap(pairs ...string) manifest.Manifest {
	m := manifest.Manifest{ID: "20261210140000-resolve", Kind: manifest.FileRename, Reads: []string{"src/**"}, Writes: []string{"src"}}
	for i := 0; i+1 < len(pairs); i += 2 {
		m.Sources = append(m.Sources, pairs[i])
		m.Destinations = append(m.Destinations, pairs[i+1])
	}
	return m
}

// The rows of resolution: one row per form a rewrite keeps, each with only the file the specifier
// names in the tree, which TypeScript and Bun resolve it to; directories, new URLs, the second
// resolution and the nearest form; and the refusals.
func TestRenameTypeScriptResolution(t *testing.T) {
	lab := newTSLab(t)
	for _, rows := range [][]tsRow{
		tsFile(), tsStem(), tsAppended(), tsIndex(), tsPackageDirectory(),
		tsDirectories(), tsURLs(), tsNearest(), tsAmbiguous(), tsMissing(), tsUnscanned(),
		tsReadStep(), tsOccupied(),
	} {
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) { lab.run(t, row) })
		}
	}
}

func tsTarget(name, target, specifier, moved string) tsRow {
	return tsRow{
		name:  name,
		files: map[string]string{"src/" + target: tsModule(target), "src/main.ts": tsLines(`import "` + specifier + `";`)},
		m:     tsSrcMap("src/"+target, "src/moved/"+target),
		want:  map[string]string{"src/main.ts": tsLines(`import "` + moved + `";`)},
	}
}

func tsFile() []tsRow {
	return []tsRow{
		tsTarget("file/styles_css", "styles.css", "./styles.css", "./moved/styles.css"),
		tsTarget("file/data_json", "data.json", "./data.json", "./moved/data.json"),
		tsTarget("file/roving_ts", "roving.ts", "./roving.ts", "./moved/roving.ts"),
		tsTarget("file/svg_raw_hash", "icon.svg", "./icon.svg?raw#top", "./moved/icon.svg?raw#top"),
	}
}

func tsStem() []tsRow {
	return []tsRow{tsTarget("stem/js_names_ts", "a.ts", "./a.js", "./moved/a.js")}
}

func tsAppended() []tsRow {
	return []tsRow{
		tsTarget("appended/.ts", "roving.ts", "./roving", "./moved/roving"),
		tsTarget("appended/.tsx", "roving.tsx", "./roving", "./moved/roving"),
		{
			name: "appended/dotted_stem",
			files: tsModules(map[string]string{"src/main.ts": tsLines(
				`import type { ParsedBody } from "./markdown-parse.worker";`,
				`import config from "../playwright.config";`)},
				"src/markdown-parse.worker.ts", "playwright.config.ts"),
			m: tsSrcMap("src/markdown-parse.worker.ts", "src/moved/markdown-parse.worker.ts", "playwright.config.ts", "moved/playwright.config.ts"),
			want: map[string]string{"src/main.ts": tsLines(
				`import type { ParsedBody } from "./moved/markdown-parse.worker";`,
				`import config from "../moved/playwright.config";`)},
		},
		tsTarget("appended/after_named_ending", "a.js.ts", "./a.js", "./moved/a.js"),
		{
			name:  "appended/ts_beside_json",
			files: tsModules(map[string]string{"src/main.ts": tsLines(`import { a } from "./x";`)}, "src/x.ts", "src/x.json"),
			m:     tsSrcMap("src/x.ts", "src/moved/x.ts"),
			want:  map[string]string{"src/main.ts": tsLines(`import { a } from "./moved/x";`)},
		},
	}
}

func tsIndex() []tsRow {
	return []tsRow{{
		name:  "index/.ts",
		files: tsModules(map[string]string{"src/main.ts": tsLines(`import "./shell";`)}, "src/shell/index.ts"),
		m:     tsSrcMap("src/shell/index.ts", "src/moved/shell/index.ts"),
		want:  map[string]string{"src/main.ts": tsLines(`import "./moved/shell";`)},
	}}
}

func tsPackageDirectory() []tsRow {
	return []tsRow{{
		name: "package_directory",
		files: map[string]string{
			"src/pkg/package.json": tsLines(`{"name": "pkg", "main": "lib/main.js"}`),
			"src/pkg/lib/main.js":  tsLines(`module.exports = 1;`),
			"src/main.ts":          tsLines(`import pkg from "./pkg";`),
		},
		m:    tsSrcMap("src/pkg", "src/lib/pkg"),
		want: map[string]string{"src/main.ts": tsLines(`import pkg from "./lib/pkg";`)},
	}}
}

func tsDirectories() []tsRow {
	return []tsRow{
		{
			name:  "directory/trailing_slash",
			files: tsModules(map[string]string{"src/main.ts": tsLines(`import { z } from "./z/";`)}, "src/z.ts", "src/z/index.ts"),
			m:     tsSrcMap("src/z", "src/moved/z"),
			want:  map[string]string{"src/main.ts": tsLines(`import { z } from "./moved/z/";`)},
		},
		{
			name:  "directory/dot",
			files: tsModules(map[string]string{"src/main.ts": tsLines(`import { x } from ".";`)}, "src.ts", "src/index.ts"),
			m:     tsSrcMap("src/index.ts", "src/moved/index.ts"),
			want:  map[string]string{"src/main.ts": tsLines(`import { x } from "./moved";`)},
		},
		{
			name:  "directory/dotdot",
			files: tsModules(map[string]string{"src/sub/main.ts": tsLines(`import { x } from "..";`)}, "src.ts", "src/index.ts"),
			m:     tsSrcMap("src/index.ts", "src/moved/index.ts"),
			want:  map[string]string{"src/sub/main.ts": tsLines(`import { x } from "../moved";`)},
		},
		{
			name:  "directory/sub_dotdot",
			files: tsModules(map[string]string{"src/main.ts": tsLines(`import { x } from "./sub/..";`)}, "src.ts", "src/index.ts"),
			m:     tsSrcMap("src/index.ts", "src/moved/index.ts"),
			want:  map[string]string{"src/main.ts": tsLines(`import { x } from "./moved";`)},
		},
	}
}

func tsURLs() []tsRow {
	dotdot := tsSrcMap("a/b/c/main.ts", "x/y/z/main.ts")
	dotdot.Reads, dotdot.Writes = []string{"a/**"}, []string{"a", "x"}
	contracts := tsSrcMap("contracts", "api/contracts")
	contracts.Reads, contracts.Writes = []string{"web/**"}, []string{"contracts", "api", "web"}
	ancestor := tsSrcMap("src", "lib")
	ancestor.Reads, ancestor.Writes = []string{"main.ts"}, []string{"src", "lib", "main.ts"}
	return []tsRow{
		{
			name:  "url/file",
			files: tsModules(map[string]string{"src/main.ts": tsLines(`const w = new Worker(new URL("./worker.ts", import.meta.url), { type: "module" });`)}, "src/worker.ts"),
			m:     tsSrcMap("src/worker.ts", "src/moved/worker.ts"),
			want:  map[string]string{"src/main.ts": tsLines(`const w = new Worker(new URL("./moved/worker.ts", import.meta.url), { type: "module" });`)},
		},
		{
			name:  "url/dotdot_in_moved_file",
			files: tsModules(map[string]string{"a/b/c/main.ts": tsLines(`const root = new URL("../..", import.meta.url);`)}, "a/logo.svg"),
			m:     dotdot,
			want:  map[string]string{"x/y/z/main.ts": tsLines(`const root = new URL("../../../a", import.meta.url);`)},
		},
		{
			name:  "url/trailing_slash_directory",
			files: tsModules(map[string]string{"web/src/main.ts": tsLines(`const contracts = new URL("../../contracts/", import.meta.url);`)}, "contracts/schema.json"),
			m:     contracts,
			want:  map[string]string{"web/src/main.ts": tsLines(`const contracts = new URL("../../api/contracts/", import.meta.url);`)},
		},
		{
			name:  "url/ancestor_source",
			files: tsModules(map[string]string{"main.ts": tsLines(`const assets = new URL("./src/assets/", import.meta.url);`)}, "src/assets/logo.svg"),
			m:     ancestor,
			want:  map[string]string{"main.ts": tsLines(`const assets = new URL("./lib/assets/", import.meta.url);`)},
		},
		{
			name:  "url/no_file_under_directory",
			files: tsModules(map[string]string{"src/main.ts": tsLines(`const assets = new URL("./assets/", import.meta.url);`)}, "src/assets.ts"),
			m:     tsSrcMap("src/assets.ts", "src/moved/assets.ts"),
		},
	}
}

func tsNearest() []tsRow {
	return []tsRow{
		{
			name:  "nearest/index_renamed",
			files: tsModules(map[string]string{"src/main.ts": tsLines(`import { widget } from "./lib/widget";`)}, "src/lib/widget/index.ts"),
			m:     tsSrcMap("src/lib/widget/index.ts", "src/lib/entry.ts"),
			want:  map[string]string{"src/main.ts": tsLines(`import { widget } from "./lib/entry";`)},
		},
		{
			name:  "nearest/js_to_mjs",
			files: tsModules(map[string]string{"src/main.ts": tsLines(`import { a } from "./a.js";`)}, "src/a.ts"),
			m:     tsSrcMap("src/a.ts", "src/b.mts"),
			want:  map[string]string{"src/main.ts": tsLines(`import { a } from "./b.mjs";`)},
		},
		{
			name:  "nearest/own_directory",
			files: tsModules(map[string]string{"src/use.ts": tsLines(`import { widget } from "./widget";`)}, "src/widget/index.ts"),
			m:     tsSrcMap("src/use.ts", "src/widget/use.ts"),
			want:  map[string]string{"src/widget/use.ts": tsLines(`import { widget } from "./";`)},
		},
		{
			name:  "nearest/js_to_mjs_beside_d_mts",
			files: tsModules(map[string]string{"src/main.ts": tsLines(`import { a } from "./a.js";`)}, "src/a.ts", "src/b.d.mts"),
			m:     tsSrcMap("src/a.ts", "src/b.mts"),
			want:  map[string]string{"src/main.ts": tsLines(`import { a } from "./b.mjs";`)},
		},
	}
}

func tsAmbiguous() []tsRow {
	main := func(specifier string) map[string]string {
		return map[string]string{"src/main.ts": tsLines(`import { foo } from "` + specifier + `";`)}
	}
	return []tsRow{
		{
			name:  "ambiguous/pair_moves_together",
			files: tsModules(main("./ui/foo"), "src/ui/foo.ts", "src/ui/foo.tsx"),
			m:     tsSrcMap("src/ui", "src/lib/ui"),
			want:  map[string]string{"src/main.ts": tsLines(`import { foo } from "./lib/ui/foo";`)},
		},
		{
			name:  "ambiguous/pair_untouched",
			files: tsModules(main("./ui/foo"), "src/ui/foo.ts", "src/ui/foo.tsx", "src/other/x.ts"),
			m:     tsSrcMap("src/other/x.ts", "src/moved/x.ts"),
		},
		{
			name:  "ambiguous/pair_splits",
			files: tsModules(main("./ui/foo"), "src/ui/foo.ts", "src/ui/foo.tsx"),
			m:     tsSrcMap("src/ui/foo.ts", "src/lib/foo.ts"),
			refusal: &tsRefusal{kind: "ambiguous-specifier", subject: "src/main.ts",
				names: [][]string{{"./ui/foo"}, {"src/ui/foo.ts", "src/lib/foo.ts"}, {"src/ui/foo.tsx"}}},
		},
		{
			name:  "ambiguous/destination_holds_second",
			files: tsModules(main("./ui/foo"), "src/ui/foo.ts", "src/lib/foo.tsx"),
			m:     tsSrcMap("src/ui/foo.ts", "src/lib/foo.ts"),
			refusal: &tsRefusal{kind: "ambiguous-specifier", subject: "src/main.ts",
				names: [][]string{{"./ui/foo"}, {"src/lib/foo.ts", "src/ui/foo.ts"}, {"src/lib/foo.tsx"}}},
		},
		{
			name:  "ambiguous/unmoved_target_gains_second",
			files: tsModules(main("./lib/foo"), "src/lib/foo.ts", "src/ui/foo.tsx"),
			m:     tsSrcMap("src/ui/foo.tsx", "src/lib/foo.tsx"),
			refusal: &tsRefusal{kind: "ambiguous-specifier", subject: "src/main.ts",
				names: [][]string{{"./lib/foo"}, {"src/lib/foo.ts"}, {"src/lib/foo.tsx", "src/ui/foo.tsx"}}},
		},
		{
			name:  "ambiguous/no_target_gains_one",
			files: tsModules(main("./lib/foo"), "src/ui/foo.ts"),
			m:     tsSrcMap("src/ui/foo.ts", "src/lib/foo.ts"),
			refusal: &tsRefusal{kind: "ambiguous-specifier", subject: "src/main.ts",
				names: [][]string{{"./lib/foo"}, {"src/lib/foo.ts", "src/ui/foo.ts"}}},
		},
	}
}

func tsMissing() []tsRow {
	return []tsRow{{
		name:  "missing_target_unchanged",
		files: map[string]string{"src/ui/use.ts": tsLines(`import { gone } from "./gone";`)},
		m:     tsSrcMap("src/ui", "src/lib/ui"),
	}}
}

func tsUnscanned() []tsRow {
	const head = `import { foo } from "./ui/foo";` + "\nfoo;\n"
	plain := tsSrcMap("src/ui/foo.ts", "src/lib/foo.ts")
	targets := tsSrcMap("src/ui/foo.ts", "src/lib/foo.ts")
	targets.NonGoTargets, targets.Writes = []string{"scripts/**"}, []string{"src", "scripts"}
	var rows []tsRow
	for _, tc := range []struct {
		name, file, content string
		m                   manifest.Manifest
	}{
		{"block_comment", "src/bad.ts", head + "/* a comment with no end", plain},
		{"single_string", "src/bad.ts", head + "const s = 'a string a line break ends\nfoo;\n", plain},
		{"double_string", "src/bad.ts", head + "const s = \"a string a line break ends\nfoo;\n", plain},
		{"template", "src/bad.ts", head + "const t = `a template with no end", plain},
		{"template_substitution", "src/bad.ts", head + "const t = `a ${foo", plain},
		{"open_bracket", "src/bad.ts", head + "function f() { return foo;", plain},
		{"no_moved_name", "src/bad.ts", "export const a = 1;\nexport const b = 2;\nconst s = 'unterminated\n", plain},
		{"non_go_target_only", "scripts/e2e/bad.ts", `import { foo } from "../../src/ui/foo";` + "\nfoo;\nconst s = \"unterminated\n", targets},
	} {
		rows = append(rows, tsRow{
			name:    "unscanned/" + tc.name,
			files:   map[string]string{"src/ui/foo.ts": tsModule("foo.ts"), tc.file: tc.content},
			m:       tc.m,
			refusal: &tsRefusal{kind: "unscanned-module", subject: tc.file, line: 3, holds: []string{"TypeScript's parser reports: "}},
		})
	}
	return rows
}

func tsReadStep() []tsRow {
	const foo = `import { foo } from "./ui/foo";` + "\n"
	row := func(name string, files map[string]string, refusal tsRefusal) tsRow {
		files["src/ui/foo.ts"] = tsModule("foo.ts")
		refusal.kind = "unscanned-module"
		return tsRow{name: "read/" + name, files: files, m: tsSrcMap("src/ui/foo.ts", "src/lib/foo.ts"), refusal: &refusal}
	}
	return []tsRow{
		{
			name:  "read/invalid_bytes_outside_literals",
			files: map[string]string{"src/ui/foo.ts": tsModule("foo.ts"), "src/main.ts": "// caf\xff\n" + foo + "// \xff again\n"},
			m:     tsSrcMap("src/ui/foo.ts", "src/lib/foo.ts"),
			want:  map[string]string{"src/main.ts": "// caf\xff\n" + `import { foo } from "./lib/foo";` + "\n// \xff again\n"},
		},
		row("invalid_byte_in_literal", map[string]string{"src/main.ts": foo + `import { bar } from "./ui/foo` + "\xff" + `";` + "\n"},
			tsRefusal{subject: "src/main.ts", line: 2, holds: []string{"a specifier's literal holds a byte that is not valid UTF-8"}, lacks: []string{"parser", "syntax"}}),
		row("utf16le_byte_order_mark", map[string]string{"src/main.ts": "\xff\xfe" + foo},
			tsRefusal{subject: "src/main.ts", holds: []string{"it starts with the UTF-16 byte-order mark FF FE"}}),
		row("utf16be_byte_order_mark", map[string]string{"src/main.ts": "\xfe\xff" + foo},
			tsRefusal{subject: "src/main.ts", holds: []string{"it starts with the UTF-16 byte-order mark FE FF"}}),
		row("path_not_utf8", map[string]string{"src/caf\xe9.ts": foo},
			tsRefusal{subject: "src/caf\xe9.ts", names: [][]string{{"src/caf\xe9.ts"}}, holds: []string{"is not valid UTF-8"}}),
		row("first_file_refused", map[string]string{"src/a.ts": "\xff\xfe" + foo, "src/b.ts": `import { bar } from "./ui/foo` + "\xff" + `";` + "\n"},
			tsRefusal{subject: "src/a.ts", holds: []string{"UTF-16 byte-order mark"}}),
	}
}

const configReadFailure = "planted TypeScript configuration read error"

// faultConfigReader launches the real bridge with a TypeScript module that throws only when a
// config is read. Every other TypeScript export still comes from the installed module.
func faultConfigReader(t *testing.T) {
	t.Helper()
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	module := filepath.Join(dir, "config-failure.mjs")
	shim := filepath.Join(dir, "bun")
	ts := `import { pathToFileURL } from "node:url";
const module = await import(pathToFileURL(process.env.LEGION_TEST_REAL_TYPESCRIPT).href);
export default {
  ...(module.default ?? module),
  getParsedCommandLineOfConfigFile() { throw new Error(` + fmt.Sprintf("%q", configReadFailure) + `); },
};
`
	const launcher = `#!/bin/sh
if [ "$#" -eq 3 ] && [ "$1" = --no-install ]; then
  export LEGION_TEST_REAL_TYPESCRIPT="$3"
  exec "$LEGION_TEST_REAL_BUN" "$1" "$2" "$LEGION_TEST_CONFIG_FAILURE_MODULE"
fi
exec "$LEGION_TEST_REAL_BUN" "$@"
`
	if err := os.WriteFile(module, []byte(ts), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shim, []byte(launcher), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEGION_TEST_REAL_BUN", bun)
	t.Setenv("LEGION_TEST_CONFIG_FAILURE_MODULE", module)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A config-reader exception is an operational error, not a refusal about the input file.
func TestRenameTypeScriptFailsWhereTheBridgeThrows(t *testing.T) {
	lab := newTSLab(t)
	faultConfigReader(t)
	tree, _ := lab.plant(t, tsRow{files: map[string]string{
		"src/ui/foo.ts": tsModule("foo.ts"),
		"src/main.ts":   `import { foo } from "./ui/foo";` + "\n",
		"tsconfig.json": "{}\n",
	}})
	_, err := transform.Apply(lab.ctx, lab.r, tree, tsSrcMap("src/ui/foo.ts", "src/lib/foo.ts"))
	var refusal *refuse.Refusal
	if err == nil || errors.As(err, &refusal) || !strings.Contains(err.Error(), configReadFailure) {
		t.Fatalf("Apply = %v, want the config-reader failure, not a refusal", err)
	}
}

// The read-only pass reports file diagnostics without reading the config, even when the
// config reader would throw if it were called.
func TestResolveSpecifiersReadsAsApplyDoes(t *testing.T) {
	lab := newTSLab(t)
	faultConfigReader(t)
	tree, _ := lab.plant(t, tsRow{files: map[string]string{
		"src/a.ts":      `import { foo } from "./ui/foo";` + "\nconst s = \"unterminated\n",
		"src/ui/foo.ts": tsModule("foo.ts"),
		"tsconfig.json": "{}\n",
	}})
	m := tsSrcMap("src/ui/foo.ts", "src/lib/foo.ts")
	_, err := transform.Apply(lab.ctx, lab.r, tree, m)
	tsRequireRefusal(t, err, m, tsRefusal{kind: "unscanned-module", subject: "src/a.ts", line: 2})
	files, err := transform.ResolveSpecifiers(lab.ctx, lab.r, tree, func(string) bool { return true })
	if err != nil {
		t.Fatalf("ResolveSpecifiers = %v, want src/a.ts with its diagnostics", err)
	}
	if len(files) != 2 || files[0].Path != "src/a.ts" || files[1].Path != "src/ui/foo.ts" {
		t.Fatalf("ResolveSpecifiers gave %+v, want src/a.ts and src/ui/foo.ts", files)
	}
	if a := files[0]; len(a.Diagnostics) == 0 || a.Diagnostics[0].Line != 2 || len(a.Specifiers) != 0 {
		t.Errorf("src/a.ts got the diagnostics %+v and the specifiers %+v, want diagnostics from line 2 and no specifier", a.Diagnostics, a.Specifiers)
	}
	if foo := files[1]; len(foo.Diagnostics) != 0 || foo.Refused != "" || len(foo.Specifiers) != 0 {
		t.Errorf("src/ui/foo.ts got %+v, want no diagnostic, no refusal and no specifier", foo)
	}
}

func tsOccupied() []tsRow {
	importer := tsLines(`import { a } from "./a";`)
	jsonTargets := tsSrcMap("src/a", "src/b")
	jsonTargets.NonGoTargets = []string{"src/**/*.json"}
	self, done := tsLines(`import "./d";`), tsLines(`import "./e";`)
	return []tsRow{
		{
			name:    "occupied/under_a_file",
			files:   map[string]string{"src/a.ts": tsModule("a.ts"), "src/x": "a file\n", "src/b.ts": importer},
			m:       tsSrcMap("src/a.ts", "src/x/a.ts"),
			refusal: &tsRefusal{kind: "occupied-destination", subject: "src/x", names: [][]string{{"src/x"}}},
		},
		{
			name:    "occupied/a_directory_needs_it",
			files:   map[string]string{"src/a.ts": tsModule("a.ts"), "src/x/c.ts": tsModule("c.ts"), "src/b.ts": importer},
			m:       tsSrcMap("src/a.ts", "src/x"),
			refusal: &tsRefusal{kind: "occupied-destination", subject: "src/x", names: [][]string{{"src/x"}}},
		},
		{
			name: "occupied/under_a_file_beside_the_move_already_made",
			files: map[string]string{
				"src/a.ts": tsModule("a.ts"), "src/x": "a file\n", "src/b.ts": importer,
				"src/d.ts": self, "src/e.ts": done,
			},
			m:       tsSrcMap("src/a.ts", "src/x/a.ts", "src/d.ts", "src/e.ts"),
			refusal: &tsRefusal{kind: "occupied-destination", subject: "src/x", names: [][]string{{"src/x"}}, lacks: []string{refuse.Path("src/e.ts")}},
		},
		{
			name: "occupied/under_a_file_beside_other_bytes",
			files: map[string]string{
				"src/a.ts": tsModule("a.ts"), "src/x": "a file\n",
				"src/d.css": tsModule("d.css"), "src/e.css": tsLines(`.e { color: blue; }`),
			},
			m:       tsSrcMap("src/a.ts", "src/x/a.ts", "src/d.css", "src/e.css"),
			refusal: &tsRefusal{kind: "occupied-destination", subject: "src/e.css", names: [][]string{{"src/e.css"}, {"src/x"}}},
		},
		{
			name: "occupied/the_move_already_made",
			files: map[string]string{
				"src/a.ts": tsModule("a.ts"), "src/b.ts": importer,
				"src/d.ts": self, "src/e.ts": done,
			},
			m:    tsSrcMap("src/a.ts", "src/x/a.ts", "src/d.ts", "src/e.ts"),
			want: map[string]string{"src/b.ts": tsLines(`import { a } from "./x/a";`), "src/e.ts": done},
		},
		{
			name:    "occupied/other_bytes_after_the_rewrite",
			files:   map[string]string{"src/d.ts": self, "src/e.ts": tsLines(`export const e = 2;`)},
			m:       tsSrcMap("src/d.ts", "src/e.ts"),
			refusal: &tsRefusal{kind: "occupied-destination", subject: "src/e.ts", names: [][]string{{"src/e.ts"}}},
		},
		{
			name: "occupied/package_json",
			files: map[string]string{
				"src/a/package.json": tsLines(`{"main": "x.js"}`), "src/a/x.js": tsLines(`module.exports = 1;`),
				"src/b/package.json": tsLines(`{"main": "y.js"}`), "src/b/y.js": tsLines(`module.exports = 2;`),
				"src/main.ts": tsLines(`import a from "./a";`),
			},
			m:       tsSrcMap("src/a", "src/b"),
			refusal: &tsRefusal{kind: "occupied-destination", subject: "src/b/package.json", names: [][]string{{"src/b/package.json"}}},
		},
		{
			name: "occupied/package_json_non_go_target",
			files: map[string]string{
				"src/a/package.json": tsLines(`{"main": "x.js", "directory": "src/a"}`), "src/a/x.js": tsLines(`module.exports = 1;`),
				"src/b/package.json": tsLines(`{"main": "y.js"}`), "src/b/y.js": tsLines(`module.exports = 2;`),
				"src/main.ts": tsLines(`import a from "./a";`),
			},
			m:       jsonTargets,
			refusal: &tsRefusal{kind: "occupied-destination", subject: "src/b/package.json", names: [][]string{{"src/b/package.json"}}},
		},
	}
}
