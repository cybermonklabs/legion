package storesites

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	register "github.com/sjawhar/envoy/internal/storesites"
)

func TestIndexExportsOriginalHelperRelations(t *testing.T) {
	results := analysistest.Run(t, filepath.Join(analysistest.TestData(), "rules"), IndexAnalyzer(listed(), testRoots), testListener, testDispatch)
	var parts []*register.Index
	seen := map[string]bool{}
	for _, result := range results {
		if index, ok := result.Result.(*register.Index); ok && index != nil && !seen[index.Roots[0].Root] {
			seen[index.Roots[0].Root] = true
			parts = append(parts, index)
		}
	}
	index, err := ComposeIndexes(register.Selection{}, parts)
	if err != nil {
		t.Fatal(err)
	}
	var ensureEntries []register.HelperEntry
	for _, entry := range index.Entries {
		if entry.Call == ensure {
			ensureEntries = append(ensureEntries, entry)
		}
		if entry.Call == testBus+".StreamExists" {
			t.Fatal("a constant terminal site became a caller's helper relation")
		}
	}
	if len(ensureEntries) != 2 {
		t.Fatalf("imported helper request relations = %+v", ensureEntries)
	}
	for i, entry := range ensureEntries {
		if entry.Source.Package != testBus || entry.Source.Function != "EnsureKeyValue" || entry.Source.Origin != (register.Origin{Path: "internal/bus/bus.go", Line: 18, Column: 6}) {
			t.Fatalf("helper definition = %+v", entry.Source)
		}
		if len(entry.Template) != 2 || entry.Template[0].Kind != register.TemplateLiteral || entry.Template[0].Text != "KV_" || entry.Template[1].Kind != register.TemplateParameter || entry.Template[1].Parameter != 2 || entry.Template[1].Path != "Bucket" {
			t.Fatalf("helper argument relation = %+v", entry.Template)
		}
		line := 19
		call := "(github.com/nats-io/nats.go.KeyValueManager).KeyValue"
		verbs := []register.Verb{register.VerbInfo}
		if i == 1 {
			line, call = 23, "(github.com/nats-io/nats.go.KeyValueManager).CreateKeyValue"
			verbs = []register.Verb{register.VerbCreate, register.VerbInfo, register.VerbUpdate}
		}
		if !slices.Equal(entry.Verbs, verbs) || !slices.Equal(entry.NativeCalls, []string{call}) || entry.NativeAPI != "github.com/nats-io/nats.go" {
			t.Fatalf("helper request %d = %+v", i, entry)
		}
		if len(entry.Origins) != 1 || entry.Origins[0].Package != testBus || entry.Origins[0].Function != "EnsureKeyValue" || entry.Origins[0].Origin.Line != line {
			t.Fatalf("helper expression %d = %+v", i, entry.Origins)
		}
	}
	if len(index.Roots) != 2 || index.Roots[0].Root != testDispatch || index.Roots[1].Root != testListener {
		t.Fatalf("independent roots = %+v", index.Roots)
	}
	for _, root := range index.Roots {
		if !slices.Contains(root.Packages, testBus) {
			t.Errorf("root %s lost its imported helper package", root.Root)
		}
		var implementations []register.Source
		for _, binding := range root.Interfaces {
			if binding.Method.Package == testListener && binding.Method.Function == "opener.Open" {
				implementations = binding.Implementations
			}
		}
		if root.Root == testListener {
			want := register.Source{Package: testBus, Function: "Opener.Open", Origin: register.Origin{Path: "internal/bus/bus.go", Line: 31, Column: 17}}
			if !slices.Equal(implementations, []register.Source{want}) {
				t.Errorf("listener's typed helper implementations = %+v, want %+v", implementations, want)
			}
		} else if len(implementations) != 0 {
			t.Errorf("dispatch borrowed listener interface wiring: %+v", implementations)
		}
	}
}

func TestCompositionKeepsRootWiringSeparate(t *testing.T) {
	method := register.Source{Package: "example/shared", Function: "Reader.Read"}
	first := register.Source{Package: "example/shared", Function: "First.Read", Origin: register.Origin{Path: "shared/read.go", Line: 2, Column: 1}}
	second := register.Source{Package: "example/shared", Function: "Second.Read", Origin: register.Origin{Path: "shared/read.go", Line: 5, Column: 1}}
	parts := []*register.Index{
		{Version: register.IndexVersion, Packages: []string{"example/shared"}, Roots: []register.RootDescriptor{{Root: "example/first", Packages: []string{"example/shared"}, Interfaces: []register.InterfaceBinding{{Method: method, Implementations: []register.Source{first}}}}}},
		{Version: register.IndexVersion, Packages: []string{"example/shared"}, Roots: []register.RootDescriptor{{Root: "example/second", Packages: []string{"example/shared"}, Interfaces: []register.InterfaceBinding{{Method: method, Implementations: []register.Source{second}}}}}},
	}
	for range 2 {
		index, err := ComposeIndexes(register.Selection{}, parts)
		if err != nil {
			t.Fatal(err)
		}
		if len(index.Roots) != 2 || !slices.Equal(index.Roots[0].Interfaces[0].Implementations, []register.Source{first}) || !slices.Equal(index.Roots[1].Interfaces[0].Implementations, []register.Source{second}) {
			t.Fatalf("composed root wiring = %+v", index.Roots)
		}
		slices.Reverse(parts)
	}
	parts[1] = parts[0]
	if _, err := ComposeIndexes(register.Selection{}, parts); err == nil {
		t.Fatal("composition accepted the same root twice")
	}
	entry := register.HelperEntry{Source: first, Call: "example/shared.First.Read", Template: []register.TemplatePart{{Kind: register.TemplateParameter, Parameter: 0}}, Verbs: []register.Verb{register.VerbInfo}}
	parts[0].Entries = []register.HelperEntry{entry}
	other := *parts[0]
	other.Roots = []register.RootDescriptor{{Root: "example/third", Packages: []string{"example/shared"}}}
	other.Entries = []register.HelperEntry{entry}
	other.Entries[0].Verbs = []register.Verb{register.VerbDelete}
	if _, err := ComposeIndexes(register.Selection{}, []*register.Index{parts[0], &other}); err == nil {
		t.Fatal("composition accepted conflicting original helper operations")
	}
}

func TestIndexKeepsLocalTypeImplementationsDistinct(t *testing.T) {
	const (
		root    = "github.com/sjawhar/envoy/cmd/localbindings"
		library = "github.com/sjawhar/envoy/internal/localbindings"
	)
	for _, row := range []struct{ name, value string }{
		{"named", "repeated{}"},
		{"pointer", "&repeated{}"},
		{"anonymous", "struct { repeated }{}"},
	} {
		t.Run(row.name, func(t *testing.T) {
			directory := t.TempDir()
			files := map[string]string{
				root + "/main.go": "package main\nimport _ \"" + library + "\"\nfunc main() {}\n",
				library + "/bindings.go": `package localbindings
type firstOwner struct{}
func (firstOwner) Read() {}
type secondOwner struct{}
func (secondOwner) Read() {}
type reader interface{ Read() }
func first() reader {
	type repeated struct{ firstOwner }
	return ` + row.value + `
}
func second() reader {
	type repeated struct{ secondOwner }
	return ` + row.value + `
}
func isolated() {
	type reader interface{ Read() }
	var _ reader = firstOwner{}
	{
		type reader interface{ Read() }
		var _ reader = secondOwner{}
	}
}
type value[T any] struct{}
func (value[T]) Value(T) {}
type other[T any] struct{}
func (other[T]) Value(T) {}
func firstValue() {
	type repeated int
	type reader interface{ Value(repeated) }
	var erased any = value[repeated]{}
	_ = erased.(reader)
}
func secondValue() {
	type repeated int
	type reader interface{ Value(repeated) }
	var erased any = value[repeated]{}
	_ = erased.(reader)
	erased = other[repeated]{}
	_ = erased.(reader)
}
`,
			}
			for path, code := range files {
				path = filepath.Join(directory, "src", filepath.FromSlash(path))
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(code), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			results := analysistest.Run(t, directory, IndexAnalyzer(register.List{}, []string{root}), root)
			if len(results) != 1 || results[0].Result == nil {
				t.Fatalf("local implementation index = %v", results)
			}
			index := results[0].Result.(*register.Index)
			if len(index.Roots) != 1 || index.Roots[0].Root != root {
				t.Fatalf("local implementation roots = %+v", index.Roots)
			}
			want := map[int][]string{
				6:  {"firstOwner.Read", "secondOwner.Read"},
				16: {"firstOwner.Read"},
				19: {"secondOwner.Read"},
				29: {"value.Value"},
				35: {"other.Value", "value.Value"},
			}
			for _, binding := range index.Roots[0].Interfaces {
				method := binding.Method
				if method.Package != library || method.Origin.Path != "internal/localbindings/bindings.go" {
					t.Fatalf("interface declaration = %+v", method)
				}
				var implementations []string
				for _, implementation := range binding.Implementations {
					if implementation.Package != library || implementation.Origin.Path != method.Origin.Path || implementation.Origin.Line < 1 || implementation.Origin.Column < 1 {
						t.Fatalf("implementation declaration = %+v", implementation)
					}
					implementations = append(implementations, implementation.Function)
				}
				expected, ok := want[method.Origin.Line]
				if !ok || !slices.Equal(implementations, expected) {
					t.Errorf("interface at line %d implements %v, want %v", method.Origin.Line, implementations, expected)
				}
				delete(want, method.Origin.Line)
			}
			if len(want) != 0 {
				t.Errorf("missing local interface implementations: %v", want)
			}
		})
	}
}

func TestHelperLiteralKeepsDeclaredFunctionAndOriginalPosition(t *testing.T) {
	const root = "github.com/sjawhar/envoy/cmd/descriptor"
	directory := t.TempDir()
	source := filepath.Join(directory, "src", filepath.FromSlash(root))
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	code := "package main\n" +
		"type transport interface { Request(string) }\n" +
		"func reader(conn transport, name string) func() {\n" +
		"return func() {\n" +
		"//line unrelated.go:800\n" +
		"conn.Request(\"$JS.API.STREAM.INFO.\" + name)\n" +
		"}\n" +
		"}\n" +
		"func main() { var conn transport; reader(conn, \"S\")() }\n"
	if err := os.WriteFile(filepath.Join(source, "main.go"), []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}
	list := register.List{Sites: []register.Site{site(root, "main", root+".reader", "S", 0, register.VerbInfo)}}
	results := analysistest.Run(t, directory, IndexAnalyzer(list, []string{root}), root)
	if len(results) != 1 || results[0].Result == nil {
		t.Fatalf("index results = %v", results)
	}
	index := results[0].Result.(*register.Index)
	if len(index.Entries) != 1 {
		t.Fatalf("literal helper relations = %+v", index.Entries)
	}
	entry := index.Entries[0]
	if entry.Source.Function != "reader" || entry.Source.Origin != (register.Origin{Path: "cmd/descriptor/main.go", Line: 3, Column: 6}) || len(entry.Origins) != 1 {
		t.Fatalf("literal helper definition = %+v", entry)
	}
	if entry.Origins[0] != (register.Source{Package: root, Function: "reader", Origin: register.Origin{Path: "cmd/descriptor/main.go", Line: 6, Column: 13}}) {
		t.Fatalf("literal request source = %+v", entry.Origins)
	}
	if len(index.Sites) != 1 || len(index.Sites[0].Keys) != 1 || index.Sites[0].Keys[0] != list.Sites[0].SiteKey {
		t.Fatalf("public helper allocation = %+v", index.Sites)
	}
}

func TestTupleNativeArgumentsKeepOriginalSitesAndHelperRelations(t *testing.T) {
	const root = "github.com/sjawhar/envoy/cmd/tuplepublication"
	const publish = "(*github.com/nats-io/nats.go.Conn).Publish"
	const request = "(*github.com/nats-io/nats.go.Conn).RequestWithContext"
	directory := t.TempDir()
	files := map[string]string{
		root + "/main.go": `package main
import (
	"context"
	"github.com/nats-io/nats.go"
)
func subjectAndData() (string, []byte) { return "$JS.API.STREAM.INFO.S", nil }
func requestArguments() (context.Context, string, []byte) { return context.Background(), "$JS.API.STREAM.INFO.T", nil }
func named(name string) (string, []byte) { return "$JS.API.STREAM.INFO." + name, nil }
func direct(conn *nats.Conn) { conn.Publish(subjectAndData()) }
func deferred(conn *nats.Conn) { defer conn.Publish(subjectAndData()) }
func requested(conn *nats.Conn) { conn.RequestWithContext(requestArguments()) }
func helper(conn *nats.Conn, name string) { conn.Publish(named(name)) }
func throughHelper(conn *nats.Conn) { helper(conn, "U") }
func main() {}
`,
		"github.com/nats-io/nats.go/nats.go": `package nats
import "context"
type Conn struct{}
func (*Conn) Publish(string, []byte) error { return nil }
func (*Conn) RequestWithContext(context.Context, string, []byte) (any, error) { return nil, nil }
`,
	}
	for path, code := range files {
		path = filepath.Join(directory, "src", filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(code), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	list := register.List{Sites: []register.Site{
		site(root, "direct", publish, "S", 0, register.VerbInfo),
		site(root, "deferred", publish, "S", 0, register.VerbInfo),
		site(root, "requested", request, "T", 0, register.VerbInfo),
		site(root, "throughHelper", root+".helper", "U", 0, register.VerbInfo),
	}}
	results := analysistest.Run(t, directory, IndexAnalyzer(list, []string{root}), root)
	if len(results) != 1 || results[0].Result == nil {
		t.Fatalf("tuple publication index = %v", results)
	}
	index := results[0].Result.(*register.Index)
	if len(index.Sites) != len(list.Sites) {
		t.Fatalf("tuple publication sites = %+v", index.Sites)
	}
	for _, wanted := range list.Sites {
		if !slices.ContainsFunc(index.Sites, func(site register.IndexedSite) bool {
			return len(site.Keys) == 1 && site.Keys[0] == wanted.SiteKey && slices.Equal(site.Verbs, []register.Verb{register.VerbInfo})
		}) {
			t.Errorf("tuple publication lost key %s", wanted.SiteKey)
		}
	}
	if len(index.Entries) != 2 {
		t.Fatalf("tuple helper relations = %+v", index.Entries)
	}
	seen := map[bool]bool{}
	for _, entry := range index.Entries {
		if seen[entry.Subject] {
			t.Fatalf("tuple helper repeated subject classification: %+v", index.Entries)
		}
		seen[entry.Subject] = true
		if entry.Call != root+".helper" || entry.Source.Function != "helper" || len(entry.Origins) != 1 ||
			entry.Origins[0].Package != root || entry.Origins[0].Function != "helper" {
			t.Fatalf("tuple helper owner = %+v", entry)
		}
		origin := register.Origin{Path: "cmd/tuplepublication/main.go", Line: 12, Column: 57}
		if entry.Subject {
			origin.Column = 63
			if len(entry.Template) != 1 || entry.Template[0].Kind != register.TemplateParameter ||
				entry.Template[0].Parameter != 1 || len(entry.Verbs) != 0 {
				t.Fatalf("string builder's subject argument relation = %+v", entry)
			}
		} else if len(entry.Template) != 2 || entry.Template[1].Kind != register.TemplateParameter ||
			entry.Template[1].Parameter != 1 || !slices.Equal(entry.Verbs, []register.Verb{register.VerbInfo}) {
			t.Fatalf("tuple publication's store relation = %+v", entry)
		}
		if entry.Origins[0].Origin != origin {
			t.Fatalf("tuple helper expression = %+v, want %+v", entry.Origins[0].Origin, origin)
		}
	}
}

func TestOneCallThroughBothAPIsKeepsOneKeyAndEachOperation(t *testing.T) {
	const root = "github.com/sjawhar/envoy/cmd/pairedopen"
	directory := t.TempDir()
	files := map[string]string{
		root + "/main.go": `package main
import (
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)
func paired(legacy nats.KeyValueManager, modern jetstream.KeyValueManager, bucket string) {
	legacy.KeyValue(bucket)
	modern.DeleteKeyValue(nil, bucket)
}
func main() {
	var legacy nats.KeyValueManager
	var modern jetstream.KeyValueManager
	paired(legacy, modern, "b")
	paired(legacy, modern, "b")
}
`,
		natsGo + "/nats.go": `package nats
type KeyValueManager interface { KeyValue(string) }
`,
		jetStream + "/jetstream.go": `package jetstream
type KeyValueManager interface { DeleteKeyValue(any, string) }
`,
	}
	for path, code := range files {
		path = filepath.Join(directory, "src", filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(code), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	list := register.List{Sites: []register.Site{
		site(root, "main", root+".paired", "KV_b", 0, register.VerbDelete, register.VerbInfo),
		site(root, "main", root+".paired", "KV_b", 1, register.VerbDelete, register.VerbInfo),
	}}
	results := analysistest.Run(t, directory, IndexAnalyzer(list, []string{root}), root)
	if len(results) != 1 || results[0].Result == nil {
		t.Fatalf("paired index = %v", results)
	}
	index := results[0].Result.(*register.Index)
	if len(index.Sites) != 4 {
		t.Fatalf("two calls through two APIs have %d descriptors, want 4: %+v", len(index.Sites), index.Sites)
	}
	for _, wanted := range list.Sites {
		for _, native := range []struct {
			api, call string
			verb      register.Verb
		}{
			{natsGo, "(" + natsGo + ".KeyValueManager).KeyValue", register.VerbInfo},
			{jetStream, "(" + jetStream + ".KeyValueManager).DeleteKeyValue", register.VerbDelete},
		} {
			if !slices.ContainsFunc(index.Sites, func(site register.IndexedSite) bool {
				return slices.Equal(site.Keys, []register.SiteKey{wanted.SiteKey}) && site.NativeAPI == native.api &&
					slices.Equal(site.NativeCalls, []string{native.call}) && slices.Equal(site.Verbs, []register.Verb{native.verb})
			}) {
				t.Errorf("%s has no descriptor of %s alone sending %s: %+v", wanted.SiteKey, native.call, native.verb, index.Sites)
			}
		}
	}
}

func TestHelperSuggestionKeepsAllNativeVerbs(t *testing.T) {
	entries := []Entry{
		{Template: template{{Kind: literal, Text: "KV_"}, {Kind: param, Param: 0}}, Verbs: []register.Verb{register.VerbInfo}, NativeAPI: natsGo},
		{Template: template{{Kind: literal, Text: "KV_"}, {Kind: param, Param: 0}}, Verbs: []register.Verb{register.VerbDelete}, NativeAPI: jetStream},
	}
	helper := helperOfEntries("example.Open", entries)
	if helper == nil || helper.Param != 0 || helper.Names != register.FormBucket || !slices.Equal(helper.Verbs, []register.Verb{register.VerbDelete, register.VerbInfo}) {
		t.Fatalf("suggested helper = %+v, want both native operations on its bucket parameter", helper)
	}
}

func TestMethodExpressionsKeepOriginalSites(t *testing.T) {
	const (
		root    = "github.com/sjawhar/envoy/cmd/directsyntax"
		library = "github.com/sjawhar/envoy/internal/directsyntax"
	)
	directory := t.TempDir()
	files := map[string]string{
		root + "/main.go": "package main\nimport _ \"" + library + "\"\nfunc main() {}\n",
		library + "/calls.go": `package directsyntax
import (
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)
type Reader struct{}
func (Reader) Read(js nats.JetStreamManager, name string) { js.StreamInfo(name) }
func (*Reader) Pointer(js nats.JetStreamManager, cfg *nats.StreamConfig) { js.AddStream(cfg) }
type Paths struct{}
func (Paths) Subject(parts ...string) string {
subject := "$JS.API"
for _, part := range parts { subject += "." + part }
return subject
}
type Registered interface { Open(string) }
func Direct(js nats.JetStreamManager) {
nats.JetStreamManager.StreamInfo(js, "UNLISTED")
(nats.JetStreamManager.StreamInfo)(js, "UNLISTED")
nats.JetStreamManager.AddStream(js, &nats.StreamConfig{Name: "CONFIG"})
}
func Modern(js jetstream.KeyValueManager) {
jetstream.KeyValueManager.KeyValue(js, nil, "modern")
}
func Named(js nats.KeyValueManager, streams nats.JetStreamManager) {
kv, _ := nats.KeyValueManager.KeyValue(js, "named")
nats.KeyValue.Status(kv)
streams.StreamInfo("KV_" + nats.KeyValue.Bucket(kv))
}
func Helpers(js nats.JetStreamManager) {
Reader.Read(Reader{}, js, "METHOD")
(*Reader).Pointer(&Reader{}, js, &nats.StreamConfig{Name: "POINTER"})
}
func Listed(opener Registered) { Registered.Open(opener, "listed") }
func Subject(conn *nats.Conn) {
conn.Publish(Paths.Subject(Paths{}, "STREAM", "INFO", "SPREAD"), nil)
}
func Relation(js nats.JetStreamManager, name string) {
nats.JetStreamManager.StreamInfo(js, name)
}
func Related(js nats.JetStreamManager) { Relation(js, "RELATED") }
func Handle(kv nats.KeyValue) { nats.KeyValue.Status(kv) }
func Handled(js nats.KeyValueManager) {
kv, _ := js.KeyValue("handled")
Handle(kv)
}
func Objects(js nats.ObjectStoreManager) {
object, _ := nats.ObjectStoreManager.ObjectStore(js, "objects")
nats.ObjectStore.GetBytes(object, "key")
}
func split() (Paths, string) { return Paths{}, "SPLIT" }
func Split(js nats.JetStreamManager) { js.StreamInfo(Paths.Subject(split())) }
`,
		natsGo + "/nats.go": `package nats
type StreamConfig struct { Name string }
type JetStreamManager interface { StreamInfo(string); AddStream(*StreamConfig) }
type KeyValueManager interface { KeyValue(string) (KeyValue, error) }
type KeyValue interface { Status(); Bucket() string }
type ObjectStoreManager interface { ObjectStore(string) (ObjectStore, error) }
type ObjectStore interface { GetBytes(string) ([]byte, error) }
type Conn struct{}
func (*Conn) Publish(string, []byte) error { return nil }
`,
		jetStream + "/jetstream.go": `package jetstream
type KeyValueManager interface { KeyValue(any, string) }
`,
	}
	for path, code := range files {
		path = filepath.Join(directory, "src", filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(code), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want := []struct {
		site register.Site
		line int
	}{
		{site(library, "Direct", streamInfo, "UNLISTED", 0, register.VerbInfo), 17},
		{site(library, "Direct", streamInfo, "UNLISTED", 1, register.VerbInfo), 18},
		{site(library, "Direct", "("+natsGo+".JetStreamManager).AddStream", "CONFIG", 0, register.VerbCreate), 19},
		{site(library, "Modern", "("+jetStream+".KeyValueManager).KeyValue", "KV_modern", 0, register.VerbInfo), 22},
		{site(library, "Named", "("+natsGo+".KeyValueManager).KeyValue", "KV_named", 0, register.VerbInfo), 25},
		{site(library, "Named", status, "KV_named", 0, register.VerbInfo), 26},
		{site(library, "Named", streamInfo, "KV_named", 0, register.VerbInfo), 27},
		{site(library, "Helpers", "("+library+".Reader).Read", "METHOD", 0, register.VerbInfo), 30},
		{site(library, "Helpers", "(*"+library+".Reader).Pointer", "POINTER", 0, register.VerbCreate), 31},
		{site(library, "Listed", "("+library+".Registered).Open", "KV_listed", 0, register.VerbInfo), 33},
		{site(library, "Subject", "(*"+natsGo+".Conn).Publish", "SPREAD", 0, register.VerbInfo), 35},
		{site(library, "Related", library+".Relation", "RELATED", 0, register.VerbInfo), 40},
		{site(library, "Handled", "("+natsGo+".KeyValueManager).KeyValue", "KV_handled", 0, register.VerbInfo), 43},
		{site(library, "Handled", library+".Handle", "KV_handled", 0, register.VerbInfo), 44},
		{site(library, "Objects", "("+natsGo+".ObjectStoreManager).ObjectStore", "OBJ_objects", 0, register.VerbInfo), 47},
		{site(library, "Objects", "("+natsGo+".ObjectStore).GetBytes", "OBJ_objects", 0, register.VerbMsgGet), 48},
		{site(library, "Objects", "("+natsGo+".ObjectStore).GetBytes", "OBJ_target", 0, register.VerbInfo, register.VerbMsgGet), 48},
		{site(library, "Split", streamInfo, "SPLIT", 0, register.VerbInfo), 51},
	}
	list := register.List{Helpers: []register.Helper{{
		Call: "(" + library + ".Registered).Open", Param: 0, Names: register.FormBucket, Verbs: []register.Verb{register.VerbInfo},
	}}}
	for _, row := range want {
		list.Sites = append(list.Sites, row.site)
	}
	for _, selected := range []bool{false, true} {
		name := "ordinary"
		if selected {
			name = "selected-original"
		}
		t.Run(name, func(t *testing.T) {
			t.Run("unlisted", func(t *testing.T) {
				unlisted := without(list, func(site register.Site) bool { return site.Function == "Direct" && site.Store == "UNLISTED" })
				every := func(*analysis.Pass, analysis.Diagnostic, bool) bool { return true }
				got := linttest.Reported(t, directory, newAnalyzerForSources(unlisted, []string{root}, selected), every, root)
				linttest.Expect(t, got,
					`cmd/directsyntax: internal/directsyntax/calls.go:17: storesites: `+library+` Direct calls `+streamInfo+` on UNLISTED [INFO], which internal/storesites/sites.json does not list: add {"package":"`+library+`","function":"Direct","call":"`+streamInfo+`","store":"UNLISTED","ordinal":0,`,
					`cmd/directsyntax: internal/directsyntax/calls.go:18: storesites: `+library+` Direct calls `+streamInfo+` on UNLISTED [INFO], which internal/storesites/sites.json does not list: add {"package":"`+library+`","function":"Direct","call":"`+streamInfo+`","store":"UNLISTED","ordinal":1,`)
			})
			t.Run("listed", func(t *testing.T) {
				results := analysistest.Run(t, directory, indexAnalyzer(list, []string{root}, selected), root)
				if len(results) != 1 || results[0].Result == nil {
					t.Fatalf("method-expression index = %v", results)
				}
				index := results[0].Result.(*register.Index)
				if len(index.Sites) != len(want) {
					t.Fatalf("method-expression sites = %+v, want %d", index.Sites, len(want))
				}
				for _, row := range want {
					at := slices.IndexFunc(index.Sites, func(site register.IndexedSite) bool {
						return slices.Equal(site.Keys, []register.SiteKey{row.site.SiteKey})
					})
					if at < 0 {
						t.Errorf("method expression lost original key %s", row.site.SiteKey)
						continue
					}
					indexed := index.Sites[at]
					if indexed.Origin.Path != "internal/directsyntax/calls.go" || indexed.Origin.Line != row.line || indexed.Origin.Column < 1 ||
						!slices.Equal(indexed.Verbs, row.site.Verbs) {
						t.Errorf("method-expression descriptor = %+v, want %s at line %d", indexed, row.site.SiteKey, row.line)
					}
					if indexed.Function == "Direct" && indexed.Call == streamInfo {
						column := 33
						if row.site.Ordinal == 1 {
							column = 35
						}
						if indexed.Origin.Column != column {
							t.Errorf("method-expression origin = %+v, want column %d", indexed.Origin, column)
						}
					}
				}
				for _, entry := range index.Entries {
					if entry.Source.Function == "Direct" {
						t.Errorf("constant method-expression stores became helper relations: %+v", entry)
					}
				}
				for _, relation := range []struct {
					function, path string
					parameter      int
				}{{"Relation", "", 1}, {"Handle", "handle", 0}} {
					at := slices.IndexFunc(index.Entries, func(entry register.HelperEntry) bool {
						return entry.Source.Package == library && entry.Source.Function == relation.function
					})
					if at < 0 {
						t.Errorf("method-expression helper relation %s is missing", relation.function)
						continue
					}
					entry := index.Entries[at]
					if len(entry.Template) == 0 {
						t.Errorf("method-expression helper relation has no template: %+v", entry)
						continue
					}
					part := entry.Template[len(entry.Template)-1]
					if part.Kind != register.TemplateParameter || part.Parameter != relation.parameter || part.Path != relation.path ||
						entry.NativeAPI != natsGo || len(entry.Origins) != 1 {
						t.Errorf("method-expression helper relation = %+v", entry)
					}
				}
			})
		})
	}
}

func TestExplicitGenericCallsKeepOnlyRealValueOrigins(t *testing.T) {
	const (
		root    = "github.com/sjawhar/envoy/cmd/genericsyntax"
		library = "github.com/sjawhar/envoy/internal/genericsyntax"
	)
	directory := t.TempDir()
	files := map[string]string{
		root + "/main.go": `package main
import (
	"github.com/nats-io/nats.go"
	helper "github.com/sjawhar/envoy/internal/genericsyntax"
)
func local[N ~string](js nats.JetStreamManager, name N) { js.StreamInfo(string(name)) }
func locals[T any, N ~string](js nats.JetStreamManager, name N) { local(js, name) }
func single(js nats.JetStreamManager) { helper.Lookup[string](js, "S") }
func multiple(js nats.JetStreamManager) { helper.LookupAs[any, string](js, "M") }
func localCalls(js nats.JetStreamManager) {
local[string](js, "L")
locals[any, string](js, "LS")
}
func methods(js nats.JetStreamManager) {
var reader helper.Reader
reader.Lookup[string](js, "V")
helper.Reader.Lookup[string](reader, js, "E")
reader.LookupAs[any, string](js, "VS")
(helper.Reader.LookupAs[any, string])(reader, js, "ES")
}
func values(js nats.JetStreamManager) {
helper.Lookup[string](js, "DIRECT")
first := helper.Lookup[string]
first(js, "VALUE")
second := helper.LookupAs[any, string]
second(js, "VALUE2")
var reader helper.Reader
method := reader.Lookup[string]
method(js, "METHOD")
expression := helper.Reader.Lookup[string]
expression(reader, js, "EXPRESSION")
}
func main() {}
`,
		library + "/calls.go": `package genericsyntax
import "github.com/nats-io/nats.go"
func Lookup[N ~string](js nats.JetStreamManager, name N) { js.StreamInfo(string(name)) }
func LookupAs[T any, N ~string](js nats.JetStreamManager, name N) { js.StreamInfo(string(name)) }
type Reader struct{}
func (Reader) Lookup[N ~string](js nats.JetStreamManager, name N) { js.StreamInfo(string(name)) }
func (Reader) LookupAs[T any, N ~string](js nats.JetStreamManager, name N) { js.StreamInfo(string(name)) }
`,
		natsGo + "/nats.go": "package nats\ntype JetStreamManager interface { StreamInfo(string) }\n",
	}
	for path, code := range files {
		path = filepath.Join(directory, "src", filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(code), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want := []struct {
		site         register.Site
		line, column int
	}{
		{site(root, "single", library+".Lookup", "S", 0, register.VerbInfo), 8, 0},
		{site(root, "multiple", library+".LookupAs", "M", 0, register.VerbInfo), 9, 0},
		{site(root, "localCalls", root+".local", "L", 0, register.VerbInfo), 11, 0},
		{site(root, "localCalls", root+".locals", "LS", 0, register.VerbInfo), 12, 0},
		{site(root, "methods", "("+library+".Reader).Lookup", "V", 0, register.VerbInfo), 16, 0},
		{site(root, "methods", "("+library+".Reader).Lookup", "E", 0, register.VerbInfo), 17, 0},
		{site(root, "methods", "("+library+".Reader).LookupAs", "VS", 0, register.VerbInfo), 18, 0},
		{site(root, "methods", "("+library+".Reader).LookupAs", "ES", 0, register.VerbInfo), 19, 0},
		{site(root, "values", library+".Lookup", "DIRECT", 0, register.VerbInfo), 22, 22},
		{site(root, "values", library+".Lookup", "VALUE", 0, register.VerbInfo), 23, 17},
		{site(root, "values", library+".LookupAs", "VALUE2", 0, register.VerbInfo), 25, 18},
		{site(root, "values", "("+library+".Reader).Lookup", "METHOD", 0, register.VerbInfo), 28, 18},
		{site(root, "values", "("+library+".Reader).Lookup", "EXPRESSION", 1, register.VerbInfo), 30, 29},
	}
	var list register.List
	for _, row := range want {
		list.Sites = append(list.Sites, row.site)
	}
	for _, selected := range []bool{false, true} {
		name := "ordinary"
		if selected {
			name = "selected-original"
		}
		t.Run(name, func(t *testing.T) {
			t.Run("unlisted", func(t *testing.T) {
				unlisted := without(list, func(site register.Site) bool { return site.Function == "single" })
				every := func(*analysis.Pass, analysis.Diagnostic, bool) bool { return true }
				got := linttest.Reported(t, directory, newAnalyzerForSources(unlisted, []string{root}, selected), every, root)
				linttest.Expect(t, got,
					`cmd/genericsyntax: cmd/genericsyntax/main.go:8: storesites: `+root+` single calls `+library+`.Lookup on S [INFO], which internal/storesites/sites.json does not list`)
			})
			t.Run("listed", func(t *testing.T) {
				results := analysistest.Run(t, directory, indexAnalyzer(list, []string{root}, selected), root)
				if len(results) != 1 || results[0].Result == nil {
					t.Fatalf("explicit generic index = %v", results)
				}
				index := results[0].Result.(*register.Index)
				if len(index.Sites) != len(want) {
					t.Fatalf("direct generic calls created phantom value origins: %+v, want %d sites", index.Sites, len(want))
				}
				for _, row := range want {
					at := slices.IndexFunc(index.Sites, func(site register.IndexedSite) bool {
						return slices.Equal(site.Keys, []register.SiteKey{row.site.SiteKey})
					})
					if at < 0 {
						t.Errorf("explicit generic syntax lost original key %s", row.site.SiteKey)
						continue
					}
					indexed := index.Sites[at]
					if indexed.Origin.Path != "cmd/genericsyntax/main.go" || indexed.Origin.Line != row.line || indexed.Origin.Column < 1 ||
						(row.column != 0 && indexed.Origin.Column != row.column) || !slices.Equal(indexed.Verbs, row.site.Verbs) ||
						indexed.NativeAPI != natsGo || !slices.Equal(indexed.NativeCalls, []string{streamInfo}) {
						t.Errorf("explicit generic descriptor = %+v, want %s at %d:%d", indexed, row.site.SiteKey, row.line, row.column)
					}
				}
			})
		})
	}
}
