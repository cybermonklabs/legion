package notes

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestParseValidTree(t *testing.T) {
	t.Parallel()
	model, err := Parse(map[string][]byte{
		"API.md":    []byte("---\ntitle: HTTP API\nparent: server\ndepends_on: {store: build}\npaths:\n  - internal/api\n---\nThe API surface.\n"),
		"server.md": []byte("---\ntitle: Server\n---\nThe server.\n"),
		"store.md":  []byte("Body without front matter.\n"),
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := []Component{
		{ID: "api", Title: "HTTP API", Prose: "The API surface.\n", Parent: "server", DependsOn: []Dependency{{ID: "store", Kind: Build}}, Paths: []string{"internal/api"}},
		{ID: "server", Title: "Server", Prose: "The server.\n"},
		{ID: "store", Title: "store", Prose: "Body without front matter.\n"},
	}
	if !reflect.DeepEqual(model.Components, want) {
		t.Fatalf("components = %#v\nwant %#v", model.Components, want)
	}
}

func TestParseFrontMatterDelimiters(t *testing.T) {
	t.Parallel()
	model, err := Parse(map[string][]byte{
		"empty.md": []byte("---\n---\nJust prose.\n"),
		"crlf.md":  []byte("---\r\ntitle: Windows\r\n---\r\nbody\r\n"),
		"rule.md":  []byte("---\ntitle: Rule\n---\nintro\n\n---\n\nmore\n"),
		"block.md": []byte("---\ntitle: |\n  line\n  ---not a close\n---\nbody\n"),
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := []Component{
		{ID: "block", Title: "line\n---not a close", Prose: "body\n"},
		{ID: "crlf", Title: "Windows", Prose: "body\r\n"},
		{ID: "empty", Title: "empty", Prose: "Just prose.\n"},
		{ID: "rule", Title: "Rule", Prose: "intro\n\n---\n\nmore\n"},
	}
	if !reflect.DeepEqual(model.Components, want) {
		t.Fatalf("components = %#v\nwant %#v", model.Components, want)
	}
}

func TestParseFrontMatterBehindAByteOrderMark(t *testing.T) {
	t.Parallel()
	model, err := Parse(map[string][]byte{
		"api.md":    []byte("\ufeff---\ntitle: HTTP API\nparent: server\ndepends_on: {server: runtime, crlf: build}\n---\nThe API surface.\n"),
		"crlf.md":   []byte("\ufeff---\r\ntitle: Windows\r\ndepends_on: {server: build}\r\n---\r\nbody\r\n"),
		"server.md": []byte("\ufeffThe server.\n"),
		"twice.md":  []byte("\ufeff\ufeff---\ntitle: Twice\n---\nbody\n"),
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := []Component{
		{ID: "api", Title: "HTTP API", Prose: "The API surface.\n", Parent: "server", DependsOn: []Dependency{{ID: "crlf", Kind: Build}, {ID: "server", Kind: Runtime}}},
		{ID: "crlf", Title: "Windows", Prose: "body\r\n", DependsOn: []Dependency{{ID: "server", Kind: Build}}},
		{ID: "server", Title: "server", Prose: "\ufeffThe server.\n"},
		{ID: "twice", Title: "twice", Prose: "\ufeff\ufeff---\ntitle: Twice\n---\nbody\n"},
	}
	if !reflect.DeepEqual(model.Components, want) {
		t.Fatalf("components = %#v\nwant %#v", model.Components, want)
	}
}

func TestParseEmptySetIsValid(t *testing.T) {
	t.Parallel()
	model, err := Parse(map[string][]byte{})
	if err != nil {
		t.Fatalf("parse empty: %v", err)
	}
	if len(model.Components) != 0 {
		t.Fatalf("empty set produced components: %#v", model.Components)
	}
}

func TestParseRejectsTheSetWholeNamingEveryProblem(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		files map[string][]byte
		wants []string
	}{
		"duplicate id (case-insensitive)": {
			files: map[string][]byte{
				"Api.md": []byte("upper\n"),
				"api.md": []byte("lower\n"),
			},
			wants: []string{`duplicate component id "api"`},
		},
		"unknown parent": {
			files: map[string][]byte{
				"api.md": []byte("---\nparent: ghost\n---\n"),
			},
			wants: []string{`unknown parent "ghost"`},
		},
		"unknown dependency": {
			files: map[string][]byte{
				"api.md": []byte("---\ndepends_on: {ghost: build}\n---\n"),
			},
			wants: []string{`unknown depends_on "ghost"`},
		},
		"self dependency": {
			files: map[string][]byte{
				"api.md": []byte("---\ndepends_on: {api: runtime}\n---\n"),
			},
			wants: []string{"depends on itself"},
		},
		"containment cycle": {
			files: map[string][]byte{
				"a.md": []byte("---\nparent: b\n---\n"),
				"b.md": []byte("---\nparent: a\n---\n"),
			},
			wants: []string{"containment cycle a -> b -> a"},
		},
		"self parent": {
			files: map[string][]byte{
				"a.md": []byte("---\nparent: a\n---\n"),
			},
			wants: []string{"containment cycle a -> a"},
		},
		"bad slug file name": {
			files: map[string][]byte{
				"has space.md": []byte("x\n"),
				"notes.txt":    []byte("x\n"),
				"-edge.md":     []byte("x\n"),
			},
			wants: []string{
				"has space.md: file name must be <slug>.md",
				"notes.txt: file name must be <slug>.md",
				"-edge.md: file name must be <slug>.md",
			},
		},
		"bad front matter yaml": {
			files: map[string][]byte{
				"api.md": []byte("---\ntitle: [unclosed\n---\n"),
			},
			wants: []string{"api.md: front matter:"},
		},
		"unclosed front matter": {
			files: map[string][]byte{
				"api.md":   []byte("---\ntitle: x\n"),
				"dash.md":  []byte("---"),
				"dashy.md": []byte("---\ntitle: x\n---foo\n"),
			},
			wants: []string{"api.md: unclosed front matter", "dash.md: unclosed front matter", "dashy.md: unclosed front matter"},
		},
		"unknown front matter key": {
			files: map[string][]byte{
				"api.md": []byte("---\ndepends-on: [store]\nparents: store\n---\n"),
			},
			wants: []string{"api.md: front matter:", "depends-on", "parents"},
		},
		"invalid utf-8": {
			files: map[string][]byte{
				"api.md": []byte("---\ntitle: caf\xe9\n---\nbody\n"),
			},
			wants: []string{"api.md: file must be valid UTF-8 text without NUL bytes"},
		},
		"nul byte": {
			files: map[string][]byte{
				"api.md": []byte("---\ntitle: ok\n---\nbody\x00here\n"),
			},
			wants: []string{"api.md: file must be valid UTF-8 text without NUL bytes"},
		},
		"dot-dot path": {
			files: map[string][]byte{
				"api.md": []byte("---\npaths: ['../secrets', '/abs', 'ok/path']\n---\n"),
			},
			wants: []string{`path "../secrets"`, `path "/abs"`},
		},
		"several problems reported together": {
			files: map[string][]byte{
				"a.md":  []byte("---\nparent: b!\n---\n"),
				"b!.md": []byte("x\n"),
			},
			wants: []string{`unknown parent "b!"`, "b!.md: file name must be <slug>.md"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(tc.files)
			if err == nil {
				t.Fatalf("parse accepted an invalid set")
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %q", err, want)
				}
			}
		})
	}
}

// A note refused for its own content still names its component, so a note whose parent or edge
// names it gets no unknown parent or unknown depends_on beside that note's own problem.
func TestParseNamesNoUnknownTargetForARefusedNote(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string][]byte{
		"invalid utf-8":         []byte("---\ntitle: caf\xe9\n---\n"),
		"bad front matter yaml": []byte("---\ntitle: [unclosed\n---\n"),
		"unstorable field":      note(`title: "bad\0"`),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse(map[string][]byte{"x.md": refused, "y.md": note("parent: x\ndepends_on: {x: build}")})
			problems := parseProblems(err)
			if len(problems) != 1 || !strings.HasPrefix(problems[0].Error(), "x.md: ") {
				t.Fatalf("problems %q, want only x.md's own", problems)
			}
		})
	}
}

func note(matter string) []byte { return []byte("---\n" + matter + "\n---\nA note.\n") }

// depends_on maps each target's id to the kind of the edge, build or runtime. Parse answers the
// edges in id order with their kinds, and refuses every other form and kind, each problem naming
// the note and, for a bad edge, the edge.
func TestParseDependsOnKinds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		files    map[string][]byte
		edges    map[string][]Dependency
		problems []string
	}{
		{
			name:  "(a) a build and a runtime edge are two dependencies in id order",
			files: map[string][]byte{"x.md": note("depends_on: {b: runtime, a: build}"), "a.md": note("title: A"), "b.md": note("title: B")},
			edges: map[string][]Dependency{"x": {{ID: "a", Kind: Build}, {ID: "b", Kind: Runtime}}, "a": nil, "b": nil},
		},
		{
			name:  "(b) an absent depends_on, a null one and an empty mapping are no edge",
			files: map[string][]byte{"absent.md": note("title: Absent"), "empty.md": note("depends_on: {}"), "null.md": note("depends_on:"), "tilde.md": note("depends_on: ~")},
			edges: map[string][]Dependency{"absent": nil, "empty": nil, "null": nil, "tilde": nil},
		},
		{
			name:  "(c) the list form names each edge as one with no kind",
			files: map[string][]byte{"x.md": note("depends_on: [a, b]"), "a.md": note("title: A"), "b.md": note("title: B")},
			problems: []string{
				`x.md: depends_on edge "a" has no kind (write build or runtime)`,
				`x.md: depends_on edge "b" has no kind (write build or runtime)`,
			},
		},
		{
			name:  "(d) a null and an empty kind are no kind",
			files: map[string][]byte{"x.md": note("depends_on: {a: }"), "y.md": note(`depends_on: {a: ""}`), "a.md": note("title: A")},
			problems: []string{
				`x.md: depends_on edge "a" has no kind (write build or runtime)`,
				`y.md: depends_on edge "a" has no kind (write build or runtime)`,
			},
		},
		{
			name:     "(e) another kind is named",
			files:    map[string][]byte{"x.md": note("depends_on: {a: compile}"), "a.md": note("title: A")},
			problems: []string{`x.md: depends_on edge "a" has the unknown kind "compile" (write build or runtime)`},
		},
		{
			name:     "(f) a kind is case-sensitive",
			files:    map[string][]byte{"x.md": note("depends_on: {a: Build}"), "a.md": note("title: A")},
			problems: []string{`x.md: depends_on edge "a" has the unknown kind "Build" (write build or runtime)`},
		},
		{
			name:     "(g) a kind that is a list is refused",
			files:    map[string][]byte{"x.md": note("depends_on: {a: [build]}"), "a.md": note("title: A")},
			problems: []string{`x.md: depends_on edge "a" has a list for its kind (write build or runtime)`},
		},
		{
			name:     "(h) an edge written twice is refused",
			files:    map[string][]byte{"x.md": note("depends_on: {a: build, a: runtime}"), "a.md": note("title: A")},
			problems: []string{`x.md: depends_on edge "a" is written more than once`},
		},
		{
			name:     "(i) an edge to no note keeps its problem",
			files:    map[string][]byte{"x.md": note("depends_on: {nobody: build}")},
			problems: []string{`x.md: unknown depends_on "nobody"`},
		},
		{
			name:     "(j) an edge to the note itself keeps its problem",
			files:    map[string][]byte{"self.md": note("depends_on: {self: runtime}")},
			problems: []string{"self.md: component depends on itself"},
		},
		{
			name:  "(k) two notes each with one bad edge are two problems",
			files: map[string][]byte{"a.md": note("depends_on: {b: }"), "b.md": note("depends_on: {a: compile}")},
			problems: []string{
				`a.md: depends_on edge "b" has no kind (write build or runtime)`,
				`b.md: depends_on edge "a" has the unknown kind "compile" (write build or runtime)`,
			},
		},
		{
			name:  "an empty list and one id are no mapping, and name the form",
			files: map[string][]byte{"x.md": note("depends_on: []"), "y.md": note("depends_on: a"), "a.md": note("title: A")},
			problems: []string{
				"x.md: " + dependsOnForm,
				"y.md: " + dependsOnForm,
			},
		},
		{
			name: "the block form gives each edge a line",
			files: map[string][]byte{
				"x.md": note("depends_on:\n  g: runtime\n  a: build"),
				"a.md": note("title: A"),
				"g.md": note("title: G"),
			},
			edges: map[string][]Dependency{"x": {{ID: "a", Kind: Build}, {ID: "g", Kind: Runtime}}, "a": nil, "g": nil},
		},
		{
			name:  "a block form holds one edge",
			files: map[string][]byte{"x.md": note("depends_on:\n  a: build"), "a.md": note("title: A")},
			edges: map[string][]Dependency{"x": {{ID: "a", Kind: Build}}, "a": nil},
		},
		{
			name:     "an edge written twice in the block form is refused",
			files:    map[string][]byte{"x.md": note("depends_on:\n  a: build\n  g: build\n  a: build"), "a.md": note("title: A"), "g.md": note("title: G")},
			problems: []string{`x.md: depends_on edge "a" is written more than once`},
		},
		{
			name:  "each bad edge of a block form keeps its problem",
			files: map[string][]byte{"x.md": note("depends_on:\n  a:\n  g: compile\n  nobody: build\n  x: runtime"), "a.md": note("title: A"), "g.md": note("title: G")},
			problems: []string{
				`x.md: depends_on edge "a" has no kind (write build or runtime)`,
				`x.md: depends_on edge "g" has the unknown kind "compile" (write build or runtime)`,
				`x.md: unknown depends_on "nobody"`,
				"x.md: component depends on itself",
			},
		},
		{
			name: "a CRLF note writes depends_on on one line or on several",
			files: map[string][]byte{
				"x.md": []byte("---\r\ntitle: X\r\ndepends_on: {a: build}\r\n---\r\nA note.\r\n"),
				"y.md": []byte("---\r\ntitle: Y\r\ndepends_on: {a: build,\r\n  g: runtime}\r\n---\r\nA note.\r\n"),
				"z.md": []byte("---\r\ntitle: Z\r\ndepends_on:\r\n  a: build\r\n  g: runtime\r\n---\r\nA note.\r\n"),
				"a.md": note("title: A"),
				"g.md": note("title: G"),
			},
			edges: map[string][]Dependency{
				"x": {{ID: "a", Kind: Build}},
				"y": {{ID: "a", Kind: Build}, {ID: "g", Kind: Runtime}},
				"z": {{ID: "a", Kind: Build}, {ID: "g", Kind: Runtime}},
				"a": nil,
				"g": nil,
			},
		},
		{
			name:  "a kind whose tag holds a bracket is read",
			files: map[string][]byte{"x.md": note("depends_on: {a: !x[ build}"), "a.md": note("title: A")},
			edges: map[string][]Dependency{"x": {{ID: "a", Kind: Build}}, "a": nil},
		},
		{
			name:  "a kind whose tag a tab ends is read",
			files: map[string][]byte{"x.md": note("depends_on: {a: !x\tbuild}"), "a.md": note("title: A")},
			edges: map[string][]Dependency{"x": {{ID: "a", Kind: Build}}, "a": nil},
		},
		{
			name: "a mapping is read below a title holding U+2028",
			files: map[string][]byte{
				"x.md": note("title: \"A\u2028B\"\ndepends_on: {a: build,\n  g: runtime}"),
				"y.md": note("title: \"A\u2028B\"\ndepends_on: {a: build}"),
				"a.md": note("title: A"),
				"g.md": note("title: G"),
			},
			edges: map[string][]Dependency{
				"x": {{ID: "a", Kind: Build}, {ID: "g", Kind: Runtime}},
				"y": {{ID: "a", Kind: Build}},
				"a": nil,
				"g": nil,
			},
		},
		{
			name:     "a quoted kind holding a comment mark keeps the problem that names its edge",
			files:    map[string][]byte{"x.md": note("depends_on: {a: 'build#'}"), "a.md": note("title: A")},
			problems: []string{`x.md: depends_on edge "a" has the unknown kind "build#" (write build or runtime)`},
		},
		{
			name:     "a plain kind holding a tag mark keeps the problem that names its edge",
			files:    map[string][]byte{"x.md": note("depends_on: {a: build!}"), "a.md": note("title: A")},
			problems: []string{`x.md: depends_on edge "a" has the unknown kind "build!" (write build or runtime)`},
		},
		{
			name:  "an edge with no kind beside a kind holding a comment mark keeps both edges' problems",
			files: map[string][]byte{"x.md": note("depends_on: {a: , g: '#'}"), "a.md": note("title: A"), "g.md": note("title: G")},
			problems: []string{
				`x.md: depends_on edge "a" has no kind (write build or runtime)`,
				`x.md: depends_on edge "g" has the unknown kind "#" (write build or runtime)`,
			},
		},
		{
			name:     "an edge written twice, the second time with a tag mark, keeps the problem that names it",
			files:    map[string][]byte{"x.md": note("depends_on: {a: build, a: 'bad!'}"), "a.md": note("title: A")},
			problems: []string{`x.md: depends_on edge "a" is written more than once`},
		},
		{
			name:     "a quoted kind holding an opening bracket keeps the problem that names its edge",
			files:    map[string][]byte{"x.md": note("depends_on: {a: '[x'}"), "a.md": note("title: A")},
			problems: []string{`x.md: depends_on edge "a" has the unknown kind "[x" (write build or runtime)`},
		},
		{
			name:     "a quoted kind holding a comment mark and a closer keeps the problem that names its edge",
			files:    map[string][]byte{"x.md": note("depends_on: {a: '#}'}"), "a.md": note("title: A")},
			problems: []string{`x.md: depends_on edge "a" has the unknown kind "#}" (write build or runtime)`},
		},
		{
			name:     "a target id holding a comment mark keeps the problem that names it",
			files:    map[string][]byte{"x.md": note("depends_on: {'nobody#': build}"), "a.md": note("title: A")},
			problems: []string{`x.md: unknown depends_on "nobody#"`},
		},
		{
			name:  "a kind holding a comment mark keeps the problems of the other edges",
			files: map[string][]byte{"x.md": note("depends_on: {nobody: build, x: runtime, a: 'build#'}"), "a.md": note("title: A")},
			problems: []string{
				`x.md: depends_on edge "a" has the unknown kind "build#" (write build or runtime)`,
				`x.md: unknown depends_on "nobody"`,
				"x.md: component depends on itself",
			},
		},
		{
			name:     "a mapping over two lines keeps the problem of an edge to no note",
			files:    map[string][]byte{"x.md": note("depends_on: {nobody: build,\n  g: runtime}"), "a.md": note("title: A"), "g.md": note("title: G")},
			problems: []string{`x.md: unknown depends_on "nobody"`},
		},
		{
			name:     "keys and entries that are lists name the form once",
			files:    map[string][]byte{"x.md": note("depends_on: {[a]: build, [g]: runtime}"), "y.md": note("depends_on: [[a], [g]]"), "z.md": note("depends_on: {[a]: build,\n  [g]: runtime}"), "a.md": note("title: A"), "g.md": note("title: G")},
			problems: []string{"x.md: " + dependsOnForm, "y.md: " + dependsOnForm, "z.md: " + dependsOnForm},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			model, err := Parse(row.files)
			if row.problems != nil {
				if err == nil {
					t.Fatalf("Parse accepted the set, want the problems %q", row.problems)
				}
				got := make([]string, 0, len(row.problems))
				for _, problem := range parseProblems(err) {
					got = append(got, problem.Error())
				}
				if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(row.problems))) {
					t.Errorf("problems %q, want %q", got, row.problems)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v, want a valid set", err)
			}
			got := map[string][]Dependency{}
			for _, component := range model.Components {
				got[component.ID] = component.DependsOn
			}
			if !reflect.DeepEqual(got, row.edges) {
				t.Errorf("edges %+v, want %+v", got, row.edges)
			}
		})
	}
}

func TestParseReadsAFlowMappingOverMoreThanOneLine(t *testing.T) {
	t.Parallel()
	both := []Dependency{{ID: "a", Kind: Build}, {ID: "g", Kind: Runtime}}
	for _, row := range []struct {
		name, matter string
		edges        []Dependency
	}{
		{"the mapping breaks after an edge", "depends_on: {a: build,\n  g: runtime}", both},
		{"the mapping starts on the next line", "depends_on:\n  {a: build, g: runtime}", both},
		{"each edge on a line of its own", "depends_on: {\n  a: build,\n  g: runtime\n}", both},
		{"the mapping closes on the next line", "depends_on: {a: build, g: runtime\n  }", both},
		{"an empty mapping over two lines", "depends_on: {\n  }", nil},
		{"a comment after a blank holds a closer", "depends_on: {a: build, # }\n  g: runtime}", both},
		{"a comment after the comma holds a closer", "depends_on: {a: build,# }\n  g: runtime}", both},
		{"a comment after the opener holds a closer", "depends_on: {# }\n  a: build}", both[:1]},
		{"a tag of an edge holds a closer", "depends_on: {a: !x] build,\n  g: runtime}", both},
		{"a tag of the mapping holds a closer", "depends_on: !x] {a: build,\n  g: runtime}", both},
		{"a front matter that is one flow mapping breaks the depends_on mapping", "{\n  title: X,\n  depends_on: {a: build,\n    g: runtime}\n}", both},
		{"a title of many-byte letters and a bracket before a mapping that breaks", "{title: \"" + strings.Repeat("é", 30) + "[x]\", depends_on: {a: build,\n  g: runtime}}", both},
		{"the mapping starts on the next line below brackets on its key's line", "{title: X, paths: [internal/x], depends_on:\n  {a: build}}", both[:1]},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			model, err := Parse(map[string][]byte{"x.md": note(row.matter), "a.md": note("title: A"), "g.md": note("title: G")})
			if err != nil {
				t.Fatalf("Parse: %v, want a valid set", err)
			}
			for _, component := range model.Components {
				if component.ID == "x" && !slices.Equal(component.DependsOn, row.edges) {
					t.Errorf("edges %+v, want %+v", component.DependsOn, row.edges)
				}
			}
		})
	}
}

func TestParseReadsAFrontMatterWrittenAsOneFlowMapping(t *testing.T) {
	t.Parallel()
	model, err := Parse(map[string][]byte{
		"x.md": note("{\n  title: X,\n  depends_on: {a: build, g: runtime}, # both edges\n  paths: [internal/x]\n}"),
		"y.md": note("{\n  title: Y,\n  depends_on: {a: runtime}}"),
		"z.md": note("{title: \"Zé [z]\", depends_on: {g: build},\n  paths: [internal/z]}"),
		"a.md": note("title: A"),
		"g.md": note("title: G"),
	})
	if err != nil {
		t.Fatalf("Parse: %v, want a valid set", err)
	}
	want := []Component{
		{ID: "a", Title: "A", Prose: "A note.\n"},
		{ID: "g", Title: "G", Prose: "A note.\n"},
		{ID: "x", Title: "X", Prose: "A note.\n", DependsOn: []Dependency{{ID: "a", Kind: Build}, {ID: "g", Kind: Runtime}}, Paths: []string{"internal/x"}},
		{ID: "y", Title: "Y", Prose: "A note.\n", DependsOn: []Dependency{{ID: "a", Kind: Runtime}}},
		{ID: "z", Title: "Zé [z]", Prose: "A note.\n", DependsOn: []Dependency{{ID: "g", Kind: Build}}, Paths: []string{"internal/z"}},
	}
	if !reflect.DeepEqual(model.Components, want) {
		t.Fatalf("components = %#v\nwant %#v", model.Components, want)
	}
}
