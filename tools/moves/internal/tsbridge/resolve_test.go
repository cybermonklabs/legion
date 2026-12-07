package tsbridge_test

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	. "github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

// writeTree writes files, slash paths to their contents, as the carry writes a skeleton: only a
// file whose content ReadsContent names keeps it. The tree is removed when the test ends.
func writeTree(t *testing.T, b *Bridge, files map[string]string) *Tree {
	t.Helper()
	list := make([]TreeFile, 0, len(files))
	for p, content := range files {
		f := TreeFile{Path: p}
		if ReadsContent(p) {
			f.Content = []byte(content)
		}
		list = append(list, f)
	}
	tree, err := b.WriteTree(list)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tree.Remove(); err != nil {
			t.Error(err)
		}
	})
	return tree
}

// sources are files that hold one relative specifier of each module form: each formats with its
// value, quoted.
var sources = map[Form]string{
	FormImport:       "import x from %s;\n",
	FormExport:       "export * from %s;\n",
	FormImportCall:   "import(%s);\n",
	FormImportType:   "type T = typeof import(%s);\n",
	FormImportEquals: "import x = require(%s);\n",
	FormRequire:      "require(%s);\n",
	FormMockModule:   "mock.module(%s, () => ({}));\n",
}

// resolveOne is the bridge's resolution of the module specifier specifier, of form, in the file
// importer of tree: it parses a file at importer that holds the specifier alone, and queries that
// specifier.
func resolveOne(t *testing.T, b *Bridge, tree *Tree, importer, specifier string, form Form) Resolution {
	t.Helper()
	return resolveIn(t, b, tree, importer, fmt.Sprintf(sources[form], strconv.Quote(specifier)), specifier, form)
}

// resolveIn is the bridge's resolution of the module specifier specifier, of form, in the file
// importer of tree, whose text is source: its one relative specifier is that one, and it resolves
// in the mode the kept parse of the file gives it read at importer in tree.
func resolveIn(t *testing.T, b *Bridge, tree *Tree, importer, source, specifier string, form Form) Resolution {
	t.Helper()
	parsed, err := b.Parse(t.Context(), []File{{Path: importer, Source: []byte(source), Keep: true}})
	if err != nil {
		t.Fatal(err)
	}
	specs, handle := parsed[0].Specifiers, parsed[0].Handle
	if len(specs) != 1 || specs[0].Form != form || handle == 0 {
		t.Fatalf("%s holds the specifiers %+v and keeps the parse %d, want one of the form %s, and a kept parse", importer, specs, handle, form)
	}
	at := Place{Root: tree.Root(), Importer: importer}
	modes, err := b.Modes(t.Context(), []ModesAt{{Handle: handle, At: []Place{at}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(modes[0]) != 1 {
		t.Fatalf("the kept parse of %s gives the modes %v, want those of its one specifier", importer, modes[0])
	}
	if err := b.Release([]Handle{handle}); err != nil {
		t.Fatal(err)
	}
	got, err := b.Resolve(t.Context(), []Query{{Place: at, Specifier: specifier, Form: form, Mode: modes[0][0][0]}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("Resolve of one query gave %d answers", len(got))
	}
	return got[0]
}

// files lists paths of empty files, for a tree's map.
func files(paths ...string) map[string]string {
	m := make(map[string]string, len(paths))
	for _, p := range paths {
		m[p] = ""
	}
	return m
}

// with is files with more added.
func with(files map[string]string, more map[string]string) map[string]string {
	out := maps.Clone(files)
	maps.Copy(out, more)
	return out
}

// modules returns the targets of a module resolution: each path of paths, a file.
func modules(paths ...string) []Target {
	targets := make([]Target, len(paths))
	for i, p := range paths {
		targets[i] = Target{Path: p}
	}
	return targets
}

const suffixes = `{"compilerOptions": {"moduleSuffixes": [".native", ""]}}`

// A module specifier resolves as ts.resolveModuleName resolves it, with the options of the
// importer's own tsconfig.json, and as Bun.resolveSync does: each API's paths, and their union.
func TestResolveModule(t *testing.T) {
	ctx := testrepo.Bridge(t)
	noConfig := files("src/m.ts", "src/a.ts", "src/b.mts", "src/t.ts", "src/t.tsx", "src/z.ts", "src/z/index.ts", "shell/index.ts")
	for _, tc := range []struct {
		name                string
		files               map[string]string
		importer, specifier string
		form                Form
		tsconfig            string
		typescript, bun     []string
		targets             []Target
	}{
		{
			name:       "moduleSuffixes of the importer's tsconfig",
			files:      with(files("a.ts", "foo.ts", "foo.native.ts"), map[string]string{"tsconfig.json": suffixes}),
			importer:   "a.ts",
			specifier:  "./foo",
			form:       "import",
			tsconfig:   "tsconfig.json",
			typescript: []string{"foo.native.ts"},
			bun:        []string{"foo.ts"},
			targets:    modules("foo.native.ts", "foo.ts"),
		},
		{
			name:       "moduleSuffixes of a relative extends base",
			files:      with(files("app/a.ts", "app/foo.ts", "app/foo.native.ts"), map[string]string{"tsconfig.base.json": suffixes, "app/tsconfig.json": `{"extends": "../tsconfig.base.json"}`}),
			importer:   "app/a.ts",
			specifier:  "./foo",
			form:       "require",
			tsconfig:   "app/tsconfig.json",
			typescript: []string{"app/foo.native.ts"},
			bun:        []string{"app/foo.ts"},
			targets:    modules("app/foo.native.ts", "app/foo.ts"),
		},
		{
			name:       "a .ts file beside a .json file of its name",
			files:      with(files("a.ts", "x.ts"), map[string]string{"x.json": "{}"}),
			importer:   "a.ts",
			specifier:  "./x",
			form:       "import",
			typescript: []string{"x.ts"},
			bun:        []string{"x.ts"},
			targets:    modules("x.ts"),
		},
		{
			name:       "a .ts file beside a .tsx file of its name",
			files:      files("a.ts", "foo.ts", "foo.tsx"),
			importer:   "a.ts",
			specifier:  "./foo",
			form:       "import-call",
			typescript: []string{"foo.ts"},
			bun:        []string{"foo.tsx"},
			targets:    modules("foo.ts", "foo.tsx"),
		},
		{
			name:       "a package directory",
			files:      with(files("src/a.ts", "pkg/lib/main.js", "pkg/lib/main.d.ts"), map[string]string{"pkg/package.json": `{"main": "lib/main.js", "types": "lib/main.d.ts"}`}),
			importer:   "src/a.ts",
			specifier:  "../pkg",
			form:       "export",
			typescript: []string{"pkg/lib/main.d.ts"},
			bun:        []string{"pkg/lib/main.js"},
			targets:    modules("pkg/lib/main.d.ts", "pkg/lib/main.js"),
		},
		{
			name:       "no tsconfig: a .js specifier of a .ts file",
			files:      noConfig,
			importer:   "src/m.ts",
			specifier:  "./a.js",
			form:       "import",
			typescript: []string{"src/a.ts"},
			bun:        []string{"src/a.ts"},
			targets:    modules("src/a.ts"),
		},
		{
			name:       "no tsconfig: a .ts specifier",
			files:      noConfig,
			importer:   "src/m.ts",
			specifier:  "./a.ts",
			form:       "import-type",
			typescript: []string{"src/a.ts"},
			bun:        []string{"src/a.ts"},
			targets:    modules("src/a.ts"),
		},
		{
			name:       "no tsconfig: a .mjs specifier of a .mts file",
			files:      noConfig,
			importer:   "src/m.ts",
			specifier:  "./b.mjs",
			form:       "import",
			typescript: []string{"src/b.mts"},
			bun:        []string{"src/b.mts"},
			targets:    modules("src/b.mts"),
		},
		{
			name:       "no tsconfig: a .js specifier of a .ts file beside a .tsx file",
			files:      noConfig,
			importer:   "src/m.ts",
			specifier:  "./t.js",
			form:       "import",
			typescript: []string{"src/t.ts"},
			bun:        []string{"src/t.ts"},
			targets:    modules("src/t.ts"),
		},
		{
			name:       "no tsconfig: a file before a directory of its name",
			files:      noConfig,
			importer:   "src/m.ts",
			specifier:  "./z",
			form:       "mock-module",
			typescript: []string{"src/z.ts"},
			bun:        []string{"src/z.ts"},
			targets:    modules("src/z.ts"),
		},
		{
			name:       "no tsconfig: a directory's index",
			files:      noConfig,
			importer:   "src/m.ts",
			specifier:  "../shell",
			form:       "import-equals",
			typescript: []string{"shell/index.ts"},
			bun:        []string{"shell/index.ts"},
			targets:    modules("shell/index.ts"),
		},
		{
			name: "an importer a project reference of a solution holds",
			files: with(files("src/a.ts", "src/foo.ts", "src/foo.native.ts"), map[string]string{
				"tsconfig.json":     `{"files": [], "references": [{"path": "./tsconfig.app.json"}]}`,
				"tsconfig.app.json": `{"compilerOptions": {"moduleSuffixes": [".native", ""]}, "include": ["src"]}`,
			}),
			importer:   "src/a.ts",
			specifier:  "./foo",
			form:       "import",
			tsconfig:   "tsconfig.app.json",
			typescript: []string{"src/foo.native.ts"},
			bun:        []string{"src/foo.ts"},
			targets:    modules("src/foo.native.ts", "src/foo.ts"),
		},
		{
			name:     "a specifier neither API resolves",
			files:    files("a.ts"),
			importer: "a.ts", specifier: "./missing",
			form: "import",
		},
		{
			// Git's tree holds any bytes as a path's name: a skeleton holds a path that is not
			// UTF-8, beside the importer and under a directory, and the specifier still resolves.
			name:       "a tree that holds paths that are not UTF-8",
			files:      files("a.ts", "foo.ts", "caf\xe9.png", "img/caf\xe9.png"),
			importer:   "a.ts",
			specifier:  "./foo",
			form:       "import",
			typescript: []string{"foo.ts"},
			bun:        []string{"foo.ts"},
			targets:    modules("foo.ts"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := acquire(t, ctx)
			got := resolveOne(t, b, writeTree(t, b, tc.files), tc.importer, tc.specifier, tc.form)
			if got.Module == nil || got.URL != nil {
				t.Fatalf("module answer %+v and url answer %+v, want a module answer alone", got.Module, got.URL)
			}
			if got.Module.Tsconfig != tc.tsconfig || len(got.Module.ConfigErrors) != 0 {
				t.Errorf("tsconfig %q, config errors %q; want %q and no config error", got.Module.Tsconfig, got.Module.ConfigErrors, tc.tsconfig)
			}
			if !slices.Equal(got.Module.TypeScript, tc.typescript) || !slices.Equal(got.Module.Bun, tc.bun) {
				t.Errorf("typescript %q and bun %q, want %q and %q", got.Module.TypeScript, got.Module.Bun, tc.typescript, tc.bun)
			}
			if !slices.Equal(got.Targets, tc.targets) {
				t.Errorf("targets differ:\n%s", diff(got.Targets, tc.targets, equal))
			}
		})
	}
}

// TypeScript resolves a module specifier in the mode it gives the specifier's literal
// (ts.getModeForUsageLocation): under node16 options, a file of a "type": "module" package
// imports ESM, where a relative specifier needs its extension, and require resolves CommonJS,
// where it does not; a type-only import's resolution-mode attribute picks its mode itself.
func TestResolveModuleMode(t *testing.T) {
	ctx := testrepo.Bridge(t)
	b := acquire(t, ctx)
	tree := writeTree(t, b, with(files("a.ts", "foo.ts", "x.d.ts", "b.cts", "y.cts"), map[string]string{
		"package.json":  `{"type": "module"}`,
		"tsconfig.json": `{"compilerOptions": {"module": "node16", "moduleResolution": "node16"}}`,
	}))
	for _, tc := range []struct {
		form       Form
		typescript []string
	}{
		{form: FormImport},
		{form: FormImportCall},
		{form: FormRequire, typescript: []string{"foo.ts"}},
		{form: FormImportEquals, typescript: []string{"foo.ts"}},
	} {
		if got := resolveOne(t, b, tree, "a.ts", "./foo", tc.form); !slices.Equal(got.Module.TypeScript, tc.typescript) {
			t.Errorf("%s ./foo: typescript %q, want %q", tc.form, got.Module.TypeScript, tc.typescript)
		}
	}
	// tsc --traceResolution resolves this import in CJS mode to x.d.ts, which Bun does not resolve.
	got := resolveIn(t, b, tree, "a.ts", "import type { X } from \"./x\" with { \"resolution-mode\": \"require\" };\n", "./x", FormImport)
	if !slices.Equal(got.Module.TypeScript, []string{"x.d.ts"}) || len(got.Module.Bun) != 0 || !slices.Equal(got.Targets, modules("x.d.ts")) {
		t.Errorf("a type-only import with resolution-mode require: typescript %q, bun %q, targets %+v; want x.d.ts from TypeScript alone", got.Module.TypeScript, got.Module.Bun, got.Targets)
	}
	// A require in a .cts resolves CommonJS, which adds no .cts ending to ./y: tsc
	// --traceResolution resolves ./y from b.cts to nothing, and Bun resolves it to y.cts.
	got = resolveOne(t, b, tree, "b.cts", "./y", FormRequire)
	if len(got.Module.TypeScript) != 0 || !slices.Equal(got.Module.Bun, []string{"y.cts"}) {
		t.Errorf("require ./y in b.cts: typescript %q and bun %q, want none and y.cts", got.Module.TypeScript, got.Module.Bun)
	}
}

// A kept parse gives every specifier its mode at each place a later call names, in a tree written
// after the parse: under node16 options, the import of the file read at a .cts path is CommonJS,
// and at a .mts path ESNext; a new-url specifier beside it and the import of a file with
// diagnostics get a mode at each place too. A file that holds new-url specifiers alone keeps no
// parse, nor does a file whose parse no request asked to keep. A query resolves in its own mode,
// whichever importer it names: in CommonJS, TypeScript adds the ending ./foo lacks, and in ESNext,
// where a relative specifier needs its ending, it resolves ./foo to nothing.
func TestAKeptParseGivesAModeAtEachPlace(t *testing.T) {
	ctx := testrepo.Bridge(t)
	b := acquire(t, ctx)
	parsed, err := b.Parse(t.Context(), []File{
		{Path: "a.cts", Source: []byte("import x from \"./foo\";\nconst u = new URL(\"./foo.ts\", import.meta.url);\n"), Keep: true},
		{Path: "b.ts", Source: []byte("const u = new URL(\"./foo.ts\", import.meta.url);\n"), Keep: true},
		{Path: "c.ts", Source: []byte("import y from \"./foo\";\nconst s = \"oops;\n"), Keep: true},
		{Path: "d.ts", Source: []byte("import z from \"./foo\";\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed[2].Diagnostics) == 0 {
		t.Fatalf("c.ts has no diagnostic, and the test needs a file TypeScript cannot parse")
	}
	for i, name := range map[int]string{1: "b.ts, which holds a new-url specifier alone", 3: "d.ts, whose parse no request asked to keep"} {
		if parsed[i].Handle != 0 || len(parsed[i].Specifiers) != 1 {
			t.Errorf("%s keeps the parse %d and holds the specifiers %+v, want one specifier and no kept parse", name, parsed[i].Handle, parsed[i].Specifiers)
		}
	}
	a, c := parsed[0].Handle, parsed[2].Handle
	if a == 0 || c == 0 || a == c {
		t.Fatalf("a.cts and c.ts keep the parses %d and %d, want two", a, c)
	}
	t.Cleanup(func() {
		if err := b.Release([]Handle{a, c}); err != nil {
			t.Error(err)
		}
	})
	tree := writeTree(t, b, with(files("a.cts", "a.mts", "foo.ts"), map[string]string{
		"tsconfig.json": `{"compilerOptions": {"module": "node16", "moduleResolution": "node16"}}`,
	}))
	at := []Place{{Root: tree.Root(), Importer: "a.cts"}, {Root: tree.Root(), Importer: "a.mts"}}
	modes, err := b.Modes(t.Context(), []ModesAt{{Handle: a, At: at}, {Handle: c, At: at}})
	if err != nil {
		t.Fatal(err)
	}
	if len(modes[0]) != 2 || !slices.Equal(modes[0][0], []Mode{ModeCommonJS, ModeESNext}) || len(modes[0][1]) != len(at) {
		t.Errorf("a.cts read at a.cts and at a.mts gives its import and its new-url specifier the modes %v, want %d and %d for the import, and a mode at each place for each", modes[0], ModeCommonJS, ModeESNext)
	}
	if len(modes[1]) != 1 || !slices.Equal(modes[1][0], []Mode{ModeCommonJS, ModeESNext}) {
		t.Errorf("the import of c.ts, which has diagnostics, has the modes %v, want %d and %d", modes[1], ModeCommonJS, ModeESNext)
	}
	for _, tc := range []struct {
		importer   string
		mode       Mode
		typescript []string
	}{
		{"a.cts", ModeCommonJS, []string{"foo.ts"}},
		{"a.mts", ModeESNext, nil},
		{"a.mts", ModeCommonJS, []string{"foo.ts"}},
		{"a.cts", ModeESNext, nil},
	} {
		got, err := b.Resolve(t.Context(), []Query{{Place: Place{Root: tree.Root(), Importer: tc.importer}, Specifier: "./foo", Form: FormImport, Mode: tc.mode}})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got[0].Module.TypeScript, tc.typescript) {
			t.Errorf("./foo of %s in mode %d: typescript %q, want %q", tc.importer, tc.mode, got[0].Module.TypeScript, tc.typescript)
		}
	}
}

// A call that names a handle no kept parse has, one never given or one released, fails naming it,
// a modes call and a release alike, and the bridge goes on answering: a release drops the parse it
// names and no other.
func TestAnUnknownOrReleasedParseIsAnError(t *testing.T) {
	ctx := testrepo.Bridge(t)
	b := acquire(t, ctx)
	parsed, err := b.Parse(t.Context(), []File{
		{Path: "a.ts", Source: []byte("import \"./b\";\n"), Keep: true},
		{Path: "c.ts", Source: []byte("import \"./b\";\n"), Keep: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	released, kept := parsed[0].Handle, parsed[1].Handle
	if released == 0 || kept == 0 {
		t.Fatalf("a.ts and c.ts keep the parses %d and %d, want two", released, kept)
	}
	t.Cleanup(func() {
		if err := b.Release([]Handle{kept}); err != nil {
			t.Error(err)
		}
	})
	if err := b.Release([]Handle{released}); err != nil {
		t.Fatal(err)
	}
	at := []Place{{Root: writeTree(t, b, files("a.ts", "b.ts")).Root(), Importer: "a.ts"}}
	for _, tc := range []struct {
		name   string
		handle Handle
	}{
		{"a handle never given", max(released, kept) + 1000},
		{"a released handle", released},
	} {
		t.Run(tc.name, func(t *testing.T) {
			named := func(err error) bool { return err != nil && strings.Contains(err.Error(), fmt.Sprint(tc.handle)) }
			if got, err := b.Modes(t.Context(), []ModesAt{{Handle: tc.handle, At: at}}); !named(err) {
				t.Errorf("Modes of the parse %d answered %v, %v; want an error that names it", tc.handle, got, err)
			}
			if err := b.Release([]Handle{tc.handle}); !named(err) {
				t.Errorf("Release of the parse %d returned %v, want an error that names it", tc.handle, err)
			}
			got, err := b.Modes(t.Context(), []ModesAt{{Handle: kept, At: at}})
			if err != nil || len(got) != 1 || len(got[0]) != 1 || len(got[0][0]) != 1 {
				t.Fatalf("after the error, the kept parse of c.ts gives the modes %v, %v; want one mode of its one specifier", got, err)
			}
		})
	}
}

// A query of an unknown form, of a mode TypeScript has none of, or of a new-url specifier with a
// mode answers an error that names what the query holds, and the bridge answers the next call.
func TestResolveRefusesABadQuery(t *testing.T) {
	ctx := testrepo.Bridge(t)
	b := acquire(t, ctx)
	tree := writeTree(t, b, files("a.ts", "b.ts"))
	query := func(form Form, mode Mode) Query {
		return Query{Place: Place{Root: tree.Root(), Importer: "a.ts"}, Specifier: "./b", Form: form, Mode: mode}
	}
	for _, tc := range []struct {
		name  string
		query Query
		names []string
	}{
		{name: "an unknown form", query: query("include", ModeNone), names: []string{`"include"`}},
		{name: "an unknown mode", query: query(FormImport, 42), names: []string{"42"}},
		{name: "a new-url query with a mode", query: query(FormNewURL, ModeESNext), names: []string{string(FormNewURL), "99"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := b.Resolve(t.Context(), []Query{tc.query})
			if err == nil || slices.ContainsFunc(tc.names, func(name string) bool { return !strings.Contains(err.Error(), name) }) {
				t.Fatalf("Resolve answered %+v, %v; want an error that names %q", got, err, tc.names)
			}
			if got := resolveOne(t, b, tree, "a.ts", "./b", FormImport); !slices.Equal(got.Targets, modules("b.ts")) {
				t.Fatalf("after the error, ./b resolves to %+v, want b.ts", got.Targets)
			}
		})
	}
}

// A new-url specifier resolves as WHATWG URLs do, against the importer's file URL, to a file or a
// directory of the tree; one that names nothing in the tree, or a path above its root, resolves to
// nothing. Its URL is written relative to the tree's root. Its query has no mode.
func TestResolveURL(t *testing.T) {
	ctx := testrepo.Bridge(t)
	b := acquire(t, ctx)
	tree := writeTree(t, b, files("main.ts", "app/main.ts", "shell/roving.ts", "shell/index.ts"))
	for _, tc := range []struct {
		name, importer, specifier string
		url                       string
		targets                   []Target
	}{
		{name: "a file", importer: "app/main.ts", specifier: "../shell/roving.ts#top", url: "shell/roving.ts#top", targets: modules("shell/roving.ts")},
		{name: "a directory", importer: "app/main.ts", specifier: "../shell/", url: "shell/", targets: []Target{{Path: "shell", Directory: true}}},
		{name: "a missing file", importer: "app/main.ts", specifier: "./missing.ts", url: "app/missing.ts"},
		{name: "the importer's directory", importer: "app/main.ts", specifier: ".", url: "app/", targets: []Target{{Path: "app", Directory: true}}},
		{name: "the root", importer: "main.ts", specifier: ".", url: "./", targets: []Target{{Path: ".", Directory: true}}},
		{name: "above the root", importer: "app/main.ts", specifier: "../../x", url: "../x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answers, err := b.Resolve(t.Context(), []Query{{Place: Place{Root: tree.Root(), Importer: tc.importer}, Specifier: tc.specifier, Form: FormNewURL}})
			if err != nil {
				t.Fatal(err)
			}
			if len(answers) != 1 {
				t.Fatalf("Resolve of one query gave %d answers", len(answers))
			}
			got := answers[0]
			if got.URL == nil || got.Module != nil || got.URL.URL != tc.url {
				t.Errorf("url answer %+v and module answer %+v; want url %q alone", got.URL, got.Module, tc.url)
			}
			if !slices.Equal(got.Targets, tc.targets) {
				t.Errorf("targets differ:\n%s", diff(got.Targets, tc.targets, equal))
			}
		})
	}
}

// The errors TypeScript gives for a tsconfig.json come with every resolution whose importer it
// holds, in each call, not only with the first. A query needs no parse before it.
func TestResolveConfigErrors(t *testing.T) {
	ctx := testrepo.Bridge(t)
	b := acquire(t, ctx)
	tree := writeTree(t, b, with(files("app/a.ts", "app/b.ts", "app/c.ts"), map[string]string{
		"app/tsconfig.json": `{"extends": "./missing.json"}`,
	}))
	queries := []Query{
		{Place: Place{Root: tree.Root(), Importer: "app/a.ts"}, Specifier: "./c", Form: FormImport},
		{Place: Place{Root: tree.Root(), Importer: "app/b.ts"}, Specifier: "./c", Form: FormImport},
	}
	first, err := b.Resolve(t.Context(), queries)
	if err != nil {
		t.Fatal(err)
	}
	again, err := b.Resolve(t.Context(), queries[1:])
	if err != nil {
		t.Fatal(err)
	}
	want := first[0].Module.ConfigErrors
	if !slices.ContainsFunc(want, func(e string) bool { return strings.Contains(e, "missing.json") }) {
		t.Fatalf("config errors of the first importer %q, want TypeScript's error for the missing extends", want)
	}
	for i, r := range append(first, again...) {
		if r.Module.Tsconfig != "app/tsconfig.json" || !slices.Equal(r.Module.ConfigErrors, want) {
			t.Errorf("resolution %d: tsconfig %q, config errors %q; want app/tsconfig.json and %q", i, r.Module.Tsconfig, r.Module.ConfigErrors, want)
		}
	}
}

// requireContents fails t unless each path of want holds exactly its content in tree.
func requireContents(t *testing.T, tree *Tree, want map[string]string) {
	t.Helper()
	for p, content := range want {
		if got, err := os.ReadFile(filepath.Join(tree.Root(), filepath.FromSlash(p))); err != nil || string(got) != content {
			t.Errorf("%s holds %q (%v), want %q", p, got, err, content)
		}
	}
}

// A moved tree is at a new root, which no cache of the bridge has read: its resolutions see the
// moved paths, the directories the moves emptied are gone, and the old root no longer exists. A
// path may move where another moved path stood, and a path whose new place another file holds is
// left out, that file kept.
func TestMove(t *testing.T) {
	ctx := testrepo.Bridge(t)
	b := acquire(t, ctx)
	before := writeTree(t, b, map[string]string{
		"src/a.ts":      "",
		"lib/util.ts":   "",
		"old/deep/x.ts": "",
		"p.json":        `{"p": 1}`,
		"q.json":        `{"q": 1}`,
		"keep.json":     `{"keep": 1}`,
		"clash.json":    `{"clash": 1}`,
	})
	if got := resolveOne(t, b, before, "src/a.ts", "../lib/util", FormImport); !slices.Equal(got.Targets, modules("lib/util.ts")) {
		t.Fatalf("before the move, ../lib/util resolves to %+v, want lib/util.ts", got.Targets)
	}
	oldRoot := before.Root()
	after, err := before.Move(map[string]string{
		"lib/util.ts":   "shared/util.ts",
		"old/deep/x.ts": "new/x.ts",
		"p.json":        "q.json",
		"q.json":        "p.json",
		"clash.json":    "keep.json",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := after.Remove(); err != nil {
			t.Error(err)
		}
	})
	if before.Root() != "" || after.Root() == oldRoot {
		t.Fatalf("the moved tree's root is %q and the receiver's %q; want a new root and the receiver invalid", after.Root(), before.Root())
	}
	if _, err := os.Stat(oldRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the old root %s is still there (stat: %v)", oldRoot, err)
	}
	if got := resolveOne(t, b, after, "src/a.ts", "../shared/util", FormImport); !slices.Equal(got.Targets, modules("shared/util.ts")) {
		t.Errorf("after the move, ../shared/util resolves to %+v, want shared/util.ts", got.Targets)
	}
	if got := resolveOne(t, b, after, "src/a.ts", "../lib/util", FormImport); len(got.Targets) != 0 {
		t.Errorf("after the move, ../lib/util still resolves to %+v", got.Targets)
	}
	if got := resolveOne(t, b, after, "src/a.ts", "../new/x", FormImport); !slices.Equal(got.Targets, modules("new/x.ts")) {
		t.Errorf("after the move, ../new/x resolves to %+v, want new/x.ts", got.Targets)
	}
	for _, gone := range []string{"lib", "old", "clash.json"} {
		if _, err := os.Lstat(filepath.Join(after.Root(), gone)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still in the moved tree (stat: %v)", gone, err)
		}
	}
	requireContents(t, after, map[string]string{"p.json": `{"q": 1}`, "q.json": `{"p": 1}`, "keep.json": `{"keep": 1}`})
	if _, err := before.Move(nil, nil); err == nil {
		t.Error("a second Move of the moved tree's receiver succeeded")
	}
}

// Move writes each content it takes, by the old path of its file, at that file's path in the
// moved tree: a moved file's new path, and an unmoved file's own. A moved file that is left out,
// since a file holds its new place, leaves its content out too, and that file keeps its own. The
// moved tree's resolutions read the content written: Bun resolves the moved directory through its
// package.json's new main.
func TestMoveWritesTheContentItTakes(t *testing.T) {
	ctx := testrepo.Bridge(t)
	b := acquire(t, ctx)
	before := writeTree(t, b, map[string]string{
		"src/main.ts":        "",
		"src/a/package.json": `{"main": "x.js"}`,
		"src/a/x.js":         "",
		"src/a/y.js":         "",
		"cfg.json":           `{"cfg": 1}`,
		"keep.json":          `{"keep": 1}`,
		"clash.json":         `{"clash": 1}`,
	})
	after, err := before.Move(map[string]string{
		"src/a/package.json": "src/b/package.json",
		"src/a/x.js":         "src/b/x.js",
		"src/a/y.js":         "src/b/y.js",
		"clash.json":         "keep.json",
	}, map[string][]byte{
		"src/a/package.json": []byte(`{"main": "y.js"}`),
		"cfg.json":           []byte(`{"cfg": 2}`),
		"clash.json":         []byte(`{"clash": 2}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := after.Remove(); err != nil {
			t.Error(err)
		}
	})
	requireContents(t, after, map[string]string{
		"src/b/package.json": `{"main": "y.js"}`,
		"cfg.json":           `{"cfg": 2}`,
		"keep.json":          `{"keep": 1}`,
	})
	if got := resolveOne(t, b, after, "src/main.ts", "./b", FormImport); !slices.Equal(got.Module.Bun, []string{"src/b/y.js"}) {
		t.Errorf("in the moved tree, Bun resolves ./b to %q, want src/b/y.js, the new main", got.Module.Bun)
	}
}

// A moved path whose new place a directory holds, or lies under a file, fails the move, which
// removes the tree: the carry refuses such a tree as occupied-destination before it writes one.
// The error names the new place.
func TestMoveFailsWhereTheNewPlaceIsADirectoryOrUnderAFile(t *testing.T) {
	ctx := testrepo.Bridge(t)
	b := acquire(t, ctx)
	for _, tc := range []struct {
		name  string
		moved map[string]string
		place string
	}{
		{"a directory holds it", map[string]string{"src/a.ts": "src/x"}, "src/x"},
		{"it lies under a file", map[string]string{"src/a.ts": "src/f/a.ts"}, "src/f/a.ts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := writeTree(t, b, files("src/a.ts", "src/x/b.ts", "src/f"))
			root := tree.Root()
			if moved, err := tree.Move(tc.moved, nil); err == nil || !strings.Contains(err.Error(), tc.place) {
				t.Fatalf("Move(%v) = %v, %v; want an error that names %s", tc.moved, moved, err, tc.place)
			}
			if _, err := os.Stat(root); tree.Root() != "" || !errors.Is(err, os.ErrNotExist) {
				t.Errorf("after the failed Move, the receiver's root is %q and the old root %s is there (stat: %v); want both gone", tree.Root(), root, err)
			}
			entries, err := os.ReadDir(b.Dir())
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), "tree-") {
					t.Errorf("after the failed Move, the bridge's directory still holds %s", e.Name())
				}
			}
		})
	}
}
