package tsbridge_test

import (
	"fmt"
	"maps"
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
// in the mode the parse of the file at importer in tree gives it.
func resolveIn(t *testing.T, b *Bridge, tree *Tree, importer, source, specifier string, form Form) Resolution {
	t.Helper()
	at := Place{Root: tree.Root(), Importer: importer}
	parsed, err := b.Parse(t.Context(), []File{{Path: importer, Source: []byte(source), At: []Place{at}}})
	if err != nil {
		t.Fatal(err)
	}
	specs := parsed[0].Specifiers
	if len(specs) != 1 || specs[0].Form != form {
		t.Fatalf("%s holds the specifiers %+v, want one of the form %s", importer, specs, form)
	}
	got, err := b.Resolve(t.Context(), []Query{{Place: at, Specifier: specifier, Form: form, Mode: specs[0].Modes[0]}})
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

// One parse gives every specifier its mode at each place of its file, a new-url specifier and a
// specifier of a file with diagnostics too: under node16 options, the import of a file read at a
// .cts path is CommonJS, and at a .mts path ESNext. A query resolves in its own mode, whichever
// importer it names: in CommonJS, TypeScript adds the ending ./foo lacks, and in ESNext, where a
// relative specifier needs its ending, it resolves ./foo to nothing.
func TestParseGivesAModeAtEachPlace(t *testing.T) {
	ctx := testrepo.Bridge(t)
	b := acquire(t, ctx)
	tree := writeTree(t, b, with(files("a.cts", "a.mts", "foo.ts"), map[string]string{
		"tsconfig.json": `{"compilerOptions": {"module": "node16", "moduleResolution": "node16"}}`,
	}))
	at := []Place{{Root: tree.Root(), Importer: "a.cts"}, {Root: tree.Root(), Importer: "a.mts"}}
	parsed, err := b.Parse(t.Context(), []File{
		{Path: "a.cts", Source: []byte("import x from \"./foo\";\n"), At: at},
		{Path: "b.ts", Source: []byte("const u = new URL(\"./foo.ts\", import.meta.url);\n"), At: at},
		{Path: "c.ts", Source: []byte("import y from \"./foo\";\nconst s = \"oops;\n"), At: at},
	})
	if err != nil {
		t.Fatal(err)
	}
	if specs := parsed[0].Specifiers; len(specs) != 1 || !slices.Equal(specs[0].Modes, []Mode{ModeCommonJS, ModeESNext}) {
		t.Fatalf("the import read at a.cts and at a.mts gives the specifiers %+v, want one with the modes %d and %d", specs, ModeCommonJS, ModeESNext)
	}
	if len(parsed[2].Diagnostics) == 0 {
		t.Fatalf("c.ts has no diagnostic, and the test needs a file TypeScript cannot parse")
	}
	for i, name := range []string{"the new-url specifier of b.ts", "the import of c.ts, which has diagnostics"} {
		if specs := parsed[i+1].Specifiers; len(specs) != 1 || len(specs[0].Modes) != len(at) {
			t.Errorf("%s: the specifiers %+v, want one with a mode at each of the %d places", name, specs, len(at))
		}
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
