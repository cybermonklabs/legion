package program_test

import (
	"bytes"
	"compress/zlib"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestCollectionEffectsKeepReadsWritesAndSelectedAliases(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/effectproducer"
	pkg := collectionSummary(t, path, `package effectproducer
import "strings"
var Kinds = []string{"title"}
func quote(value string) string { return "'" + value + "'" }
func Quote(values []string) string {
 quoted := make([]string, len(values))
 for i, value := range values { quoted[i] = quote(value) }
 return strings.Join(quoted, ",")
}
func Mutate(values []string) { values[0] = "changed" }
func Box(values []string) (string, []any) { var boxed any = values; return "select 1", []any{boxed} }
func Retain(values []string) { Kinds = values }
func ReadPackage() string { return Quote(Kinds) }
`)
	find := func(name string) program.CollectionEffect {
		t.Helper()
		for _, effect := range pkg.CollectionEffects {
			if effect.Function.Name == name {
				return effect
			}
		}
		t.Fatalf("no collection effect for %s", name)
		return program.CollectionEffect{}
	}
	quote := find("Quote")
	if !quote.Complete || quote.Code == "" || len(quote.Calls) == 0 {
		t.Fatalf("Quote loses its checked body and nested supplier: %#v", quote)
	}
	if !slices.ContainsFunc(quote.Actions, func(action program.StorageAction) bool {
		return action.Kind == program.StorageRead && action.From.Root.Kind == program.RootParameter && action.From.Root.Slot == 0
	}) {
		t.Errorf("Quote loses its parameter element read: %#v", quote.Actions)
	}
	if !slices.ContainsFunc(find("Mutate").Actions, func(action program.StorageAction) bool {
		return action.Kind == program.StorageWrite && action.From.Root.Kind == program.RootParameter
	}) {
		t.Errorf("Mutate loses its parameter backing write")
	}
	box := find("Box")
	if !slices.ContainsFunc(box.Actions, func(action program.StorageAction) bool {
		return action.Kind == program.StorageReturn && action.To.Root.Kind == program.RootResult && action.To.Root.Slot == 1
	}) {
		t.Errorf("Box loses the second declaration result: %#v", box.Actions)
	}
	if !slices.ContainsFunc(find("Retain").Actions, func(action program.StorageAction) bool {
		return action.Kind == program.StorageRetain && action.To.Root.Kind == program.RootPackageVar && strings.HasSuffix(action.To.Root.Name, ".Kinds")
	}) {
		t.Errorf("Retain loses its package destination")
	}
	if !slices.ContainsFunc(find("ReadPackage").Calls, func(call program.StorageCall) bool {
		return slices.ContainsFunc(call.Bindings, func(binding program.StorageBinding) bool {
			return binding.From.Root.Kind == program.RootPackageVar && strings.HasSuffix(binding.From.Root.Name, ".Kinds")
		})
	}) {
		t.Errorf("ReadPackage loses its package-storage call obligation")
	}
}

func TestCollectionArgumentTypesBoundBoxedAlternatives(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/boxedalternatives"
	for _, test := range []struct {
		name     string
		layers   int
		extra    string
		types    []string
		complete bool
	}{
		{name: "small-diamond", layers: 3, types: []string{"string"}, complete: true},
		{name: "builtin-alternatives", layers: 3, extra: `boxed = true
boxed = int64(7)
boxed = float64(1.5)
boxed = []byte("bytes")
boxed = []string{"title"}
boxed = nil
`, types: []string{"[]byte", "[]string", "bool", "float64", "int64", "nil", "string"}, complete: true},
		{name: "named-alternative", layers: 3, extra: `boxed = Named("title")
`, types: []string{path + ".Named", "string"}},
		{name: "unknown-alternative", layers: 3, extra: `boxed = input
`, types: []string{"string"}},
		{name: "unsupported-alternative", layers: 3, extra: `boxed = make(chan string)
`, types: []string{"string"}},
		{name: "cyclic-alternative", layers: 3, extra: `boxed = boxed
`, types: []string{"string"}},
		{name: "mutual-cycle-with-named-alternative", layers: 3, extra: `var cycle any = boxed
boxed = cycle
boxed = Named("title")
`, types: []string{path + ".Named", "string"}},
		{name: "cycle-entered-at-each-variable", layers: 3, extra: `var left any
var right Box = left
left = right
boxed = left
boxed = right
`, types: []string{path + ".Box", "string"}},
		{name: "large-diamond-above-a-cycle", layers: 40, extra: `value0 = value0
boxed = Named("title")
`, types: []string{path + ".Named", "string"}},
		{name: "unread-assignment", layers: 3, extra: `Touch(&boxed)
`, types: []string{"string"}},
		{name: "tuple-assignment", layers: 3, extra: `boxed, _ = Unknown()
`, types: []string{"string"}},
		{name: "uninitialized-alternative", layers: 3, extra: `var unset any
boxed = unset
`, types: []string{"string"}},
		{name: "large-diamond", layers: 40, types: []string{"string"}, complete: true},
		{name: "traversal-bound", layers: 256},
	} {
		if !t.Run(test.name, func(t *testing.T) {
			var source strings.Builder
			source.WriteString(`package boxedalternatives
type Named string
type Box any
func Consume(value any) {}
func Touch(value *any) {}
func Unknown() (any, bool) { return "unknown", true }
func Inspect(input any) []any {
var value0 any = string("title")
`)
			for layer := 1; layer <= test.layers; layer++ {
				fmt.Fprintf(&source, "var value%d any = value%d\nvalue%d = value%d\n", layer, layer-1, layer, layer-1)
			}
			fmt.Fprintf(&source, "var boxed any = value%d\n", test.layers)
			source.WriteString(test.extra)
			source.WriteString(`var stored any = boxed
Consume(stored)
values := []any{boxed}
values = append(values, boxed)
return values
}
`)
			pkg := collectionSummary(t, path, source.String())
			var effect *program.CollectionEffect
			for index := range pkg.CollectionEffects {
				if pkg.CollectionEffects[index].Function.Name == "Inspect" {
					effect = &pkg.CollectionEffects[index]
					break
				}
			}
			if effect == nil {
				t.Fatal("no collection effect for Inspect")
			}
			check := func(where string, actual []string, complete bool) {
				t.Helper()
				actual = slices.Clone(actual)
				slices.Sort(actual)
				if !slices.Equal(actual, test.types) || complete != test.complete {
					t.Fatalf("%s alternatives = %v, complete = %v; want %v, complete = %v", where, actual, complete, test.types, test.complete)
				}
			}
			foundCall := false
			for _, call := range effect.Calls {
				if call.Callee.Name == "Consume" {
					foundCall = true
					if len(call.Arguments) != 1 {
						t.Fatalf("Consume arguments = %#v, want one", call.Arguments)
					}
					check("call argument", call.Arguments[0].Types, call.Arguments[0].Complete)
				}
			}
			if !foundCall {
				t.Fatal("no collection call for Consume")
			}
			if test.name == "traversal-bound" {
				if effect.Complete {
					t.Fatal("exhausted collection traversal remains complete")
				}
				if !slices.ContainsFunc(effect.Values, func(value program.StorageValue) bool {
					return value.Path.Root.Kind == program.RootUnknown && !value.Complete
				}) {
					t.Fatal("exhausted collection traversal loses its unknown storage value")
				}
				return
			}
			var compositeRoot program.StorageRoot
			foundComposite := false
			for _, action := range effect.Actions {
				if action.Kind == program.StorageRetain && action.To.Root.Name == "values" && len(action.To.Steps) == 0 && action.From.Root.Kind == program.RootFresh && action.From.Root.Name == "" && len(action.From.Steps) == 0 {
					compositeRoot, foundComposite = action.From.Root, true
				}
			}
			if !foundComposite {
				t.Fatal("no composite source for values")
			}
			found := map[string]bool{}
			for _, value := range effect.Values {
				switch {
				case value.Path.Root.Name == "stored" && len(value.Path.Steps) == 0:
					found["local transfer"] = true
					check("local transfer", value.Types, value.Complete)
				case value.Path.Root == compositeRoot && len(value.Path.Steps) == 1 && value.Path.Steps[0].Kind == "element" && value.Path.Steps[0].Name == "0":
					found["composite element"] = true
					check("composite element", value.Types, value.Complete)
				case value.Path.Root.Name == "values" && len(value.Path.Steps) == 1 && value.Path.Steps[0].Kind == "element" && value.Path.Steps[0].Name == "*":
					found["appended element"] = true
					check("appended element", value.Types, value.Complete)
				}
			}
			for _, where := range []string{"local transfer", "composite element", "appended element"} {
				if !found[where] {
					t.Fatalf("no collection value for %s", where)
				}
			}
		}) {
			return
		}
	}
}

func TestImportedCollectionEffectsTravelWithoutForeignBodies(t *testing.T) {
	t.Parallel()
	summary, imported := importedCollectionEffectSummary(t, `"changed"`)
	const root = "github.com/sjawhar/envoy/internal/effectimport"
	wantPaths := []string{root, root + "/helper", root + "/leaf", root + "/other"}
	paths := func(summary *program.Summary) []string {
		var paths []string
		for _, pkg := range summary.Packages {
			paths = append(paths, pkg.Path)
		}
		return paths
	}
	if got := paths(summary); !slices.Equal(got, wantPaths) {
		t.Fatalf("diamond summary packages = %v, want %v", got, wantPaths)
	}
	var leaf *program.Package
	for _, pkg := range summary.Packages {
		if len(pkg.CollectionEffects) == 0 {
			t.Errorf("summary loses %s's own-package effects", pkg.Path)
		}
		if pkg.Path == root+"/leaf" {
			leaf = pkg
		}
	}
	mutate := collectionEffectNamed(t, leaf, "Mutate")
	if !mutate.Complete || mutate.Code == "" || !slices.ContainsFunc(mutate.Actions, func(action program.StorageAction) bool {
		return action.Kind == program.StorageWrite && action.From.Root.Kind == program.RootParameter && action.From.Root.Slot == 0
	}) {
		t.Fatalf("transitive import loses the leaf's source-derived write: %#v", mutate)
	}
	field := receiverField(t, leaf, "Box.Pool")
	if !field.Complete || len(field.Stores) != 2 || field.Stores[0].Function.Name != "Build" || !field.Stores[0].Constructed ||
		field.Stores[1].Function.Name != "Replace" || field.Stores[1].Constructed || field.Stores[1].Code == "" {
		t.Fatalf("transitive import changes ordered receiver evidence: %#v", field)
	}
	if len(imported) != 2 {
		t.Fatalf("read %d imported branch facts, want 2", len(imported))
	}
	for _, branch := range imported {
		index := slices.IndexFunc(branch.Packages, func(pkg *program.Package) bool { return pkg.Path == leaf.Path })
		if index < 0 || !bytes.Equal(packageEncodingEvidence(t, branch.Packages[index]), packageEncodingEvidence(t, leaf)) {
			t.Fatal("the diamond's imported branches disagree on complete leaf evidence")
		}
	}
	sourceEvidence, err := json.Marshal(summary)
	if err != nil {
		t.Fatal(err)
	}
	var wire bytes.Buffer
	if err := gob.NewEncoder(&wire).Encode(summary); err != nil {
		t.Fatal(err)
	}
	unchangedEvidence, err := json.Marshal(summary)
	if err != nil || !bytes.Equal(sourceEvidence, unchangedEvidence) {
		t.Fatalf("encoding changes source Package JSON: %v", err)
	}
	var decoded program.Summary
	if err := gob.NewDecoder(&wire).Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(paths(&decoded), wantPaths) {
		t.Fatalf("containing Summary changes ordered transitive inventory: %v", paths(&decoded))
	}
	for index, pkg := range summary.Packages {
		if !bytes.Equal(packageEncodingBaseline(t, pkg), packageEncodingEvidence(t, decoded.Packages[index])) {
			t.Errorf("containing Summary changes %s's complete proof evidence", pkg.Path)
		}
	}
}

func importedCollectionEffectSummary(t *testing.T, replacement string) (*program.Summary, []*program.Summary) {
	t.Helper()
	const root = "github.com/sjawhar/envoy/internal/effectimport"
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{
		root + "/leaf/leaf.go": `package leaf
type Native struct{}
type Box struct { Pool *Native }
func Build(pool *Native) *Box { return &Box{Pool: pool} }
func Replace(box *Box, pool *Native) { box.Pool = pool }
func Mutate(values []string) { values[0] = ` + replacement + ` }
`,
		root + "/helper/helper.go": `package helper
import (
 "strings"
 "` + root + `/leaf"
)
func Quote(values []string) string { out := make([]string, len(values)); for i, v := range values { out[i] = "'"+v+"'" }; return strings.Join(out, ",") }
func Mutate(values []string) { leaf.Mutate(values) }
`,
		root + "/other/other.go": `package other
import "` + root + `/leaf"
func Mutate(values []string) { leaf.Mutate(values) }
`,
		root + "/root.go": `package effectimport
import (
 "` + root + `/helper"
 "` + root + `/other"
)
func Read() string { values := []string{"title"}; return helper.Quote(values) }
func Write() string { values := []string{"title"}; helper.Mutate(values); other.Mutate(values); return helper.Quote(values) }
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	var summary *program.Summary
	var imported []*program.Summary
	producer := *program.Analyzer
	producer.Run = func(pass *analysis.Pass) (any, error) {
		result, err := program.Analyzer.Run(pass)
		if err != nil || pass.Pkg.Path() != root {
			return result, err
		}
		summary = result.(*program.Result).Summary
		for _, dependency := range pass.Pkg.Imports() {
			var fact program.Summary
			if !pass.ImportPackageFact(dependency, &fact) {
				t.Errorf("no program fact for %s", dependency.Path())
				continue
			}
			imported = append(imported, &fact)
		}
		return result, nil
	}
	analyzer := &analysis.Analyzer{Name: "effectimport", Doc: "reads imported collection effects", Requires: []*analysis.Analyzer{&producer}, Run: func(*analysis.Pass) (any, error) {
		return nil, nil
	}}
	analysistest.Run(t, dir, analyzer, root)
	if summary == nil {
		t.Fatal("no imported collection summary")
	}
	return summary, imported
}

func packageEncodingEvidence(t *testing.T, pkg *program.Package) []byte {
	t.Helper()
	evidence, err := json.Marshal(pkg)
	if err != nil {
		t.Fatal(err)
	}
	return evidence
}

func packageEncodingBaseline(t *testing.T, pkg *program.Package) []byte {
	t.Helper()
	type plainPackage program.Package
	var wire bytes.Buffer
	if err := gob.NewEncoder(&wire).Encode((*plainPackage)(pkg)); err != nil {
		t.Fatal(err)
	}
	var decoded plainPackage
	if err := gob.NewDecoder(&wire).Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	return packageEncodingEvidence(t, (*program.Package)(&decoded))
}

func TestPackageEncodingConcurrentImportsKeepSourceVariants(t *testing.T) {
	t.Parallel()
	var payloads [][]byte
	var evidence [][]byte
	var codes []string
	for _, replacement := range []string{`"first"`, `"second"`} {
		_, imported := importedCollectionEffectSummary(t, replacement)
		for _, branch := range imported {
			index := slices.IndexFunc(branch.Packages, func(pkg *program.Package) bool {
				return strings.HasSuffix(pkg.Path, "/leaf")
			})
			if index < 0 {
				t.Fatal("imported branch loses its transitive leaf")
			}
			leaf := branch.Packages[index]
			payload, err := leaf.GobEncode()
			if err != nil {
				t.Fatal(err)
			}
			var independent bytes.Buffer
			independent.WriteByte(payload[0])
			compressed, err := zlib.NewWriterLevel(&independent, zlib.NoCompression)
			if err != nil {
				t.Fatal(err)
			}
			stream, err := zlib.NewReader(bytes.NewReader(payload[1:]))
			if err != nil {
				t.Fatal(err)
			}
			_, copyErr := io.Copy(compressed, stream)
			readErr := stream.Close()
			closeErr := compressed.Close()
			if copyErr != nil || readErr != nil || closeErr != nil {
				t.Fatalf("reframe imported evidence before concurrent decode: %v; %v; %v", copyErr, readErr, closeErr)
			}
			payload = independent.Bytes()
			payloads = append(payloads, payload)
			evidence = append(evidence, packageEncodingBaseline(t, leaf))
			codes = append(codes, collectionEffectNamed(t, leaf, "Mutate").Code)
		}
	}
	if len(payloads) != 4 || codes[0] == "" || codes[0] != codes[1] || codes[2] == "" || codes[2] != codes[3] || codes[0] == codes[2] ||
		!bytes.Equal(evidence[0], evidence[1]) || !bytes.Equal(evidence[2], evidence[3]) || bytes.Equal(evidence[0], evidence[2]) {
		t.Fatal("source-produced imported variants lack distinct stable evidence")
	}
	start := make(chan struct{})
	results := make(chan error, 16)
	for worker := range cap(results) {
		go func(worker int) {
			<-start
			for range 3 {
				var decoded program.Package
				for offset := range len(payloads) {
					index := (worker + offset) % len(payloads)
					payload := payloads[index]
					if err := decoded.GobDecode(payload); err != nil {
						results <- err
						return
					}
					encoded, err := decoded.GobEncode()
					if err != nil {
						results <- err
						return
					}
					var redecoded program.Package
					if err := redecoded.GobDecode(encoded); err != nil {
						results <- err
						return
					}
					for _, pkg := range []*program.Package{&decoded, &redecoded} {
						got, err := json.Marshal(pkg)
						if err != nil || !bytes.Equal(got, evidence[index]) {
							results <- fmt.Errorf("variant %d changes complete evidence during concurrent import: %v", index, err)
							return
						}
					}
				}
			}
			results <- nil
		}(worker)
	}
	close(start)
	for range cap(results) {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
}

func TestPackageEncodingKeepsOwnFieldsAndIndependentPayloads(t *testing.T) {
	t.Parallel()
	own := &program.Package{Path: "m/owned", Name: "first", Files: []string{"first.go"}}
	firstEvidence := packageEncodingBaseline(t, own)
	first, err := own.GobEncode()
	if err != nil {
		t.Fatal(err)
	}
	own.Name = "second"
	own.Files[0] = "second.go"
	secondEvidence := packageEncodingBaseline(t, own)
	second, err := own.GobEncode()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(firstEvidence, secondEvidence) {
		t.Fatal("own-field mutation lacks distinct evidence")
	}
	enclosing := append([]byte("enclosing-fact"), first...)
	var imported program.Package
	if err := imported.GobDecode(enclosing[len("enclosing-fact"):]); err != nil {
		t.Fatal(err)
	}
	clear(enclosing)
	if !bytes.Equal(packageEncodingEvidence(t, &imported), firstEvidence) {
		t.Fatal("input buffer reuse changes imported evidence")
	}
	reencoded, err := imported.GobEncode()
	if err != nil {
		t.Fatal(err)
	}
	var repeated program.Package
	if err := repeated.GobDecode(reencoded); err != nil || !bytes.Equal(packageEncodingEvidence(t, &repeated), firstEvidence) {
		t.Fatalf("input buffer reuse changes re-encoded imported evidence: %v", err)
	}
	clear(reencoded)
	reencoded, err = imported.GobEncode()
	if err != nil {
		t.Fatal(err)
	}
	if err := repeated.GobDecode(reencoded); err != nil || !bytes.Equal(packageEncodingEvidence(t, &repeated), firstEvidence) {
		t.Fatalf("encoded buffer reuse changes immutable imported evidence: %v", err)
	}
	if err := repeated.GobDecode(second); err != nil || !bytes.Equal(packageEncodingEvidence(t, &repeated), secondEvidence) {
		t.Fatalf("fresh own records encode stale fields or fail to replace the held package: %v", err)
	}
}

func TestPackageEncodingRefusesDamagedEvidenceAtomically(t *testing.T) {
	t.Parallel()
	before := &program.Package{Path: "m/valid", Name: "valid", CollectionReceiverFields: []program.CollectionReceiverField{
		{Field: "m/valid.Box.Pool", Complete: true, Stores: []program.CollectionReceiverStore{}},
		{Field: "m/valid.Box.Other", Stores: []program.CollectionReceiverStore{{Code: "source", From: program.StoragePath{}, To: program.StoragePath{Steps: []program.StorageStep{}}}}},
	}}
	valid, err := before.GobEncode()
	if err != nil {
		t.Fatal(err)
	}
	var control program.Package
	if err := control.GobDecode(valid); err != nil {
		t.Fatal(err)
	}
	want := packageEncodingBaseline(t, before)
	if !bytes.Equal(packageEncodingEvidence(t, &control), want) {
		t.Fatal("valid control changes receiver nil/empty JSON proof identity")
	}
	unknownVersion := bytes.Clone(valid)
	unknownVersion[0]++
	corruptChecksum := bytes.Clone(valid)
	corruptChecksum[len(corruptChecksum)-1] ^= 0xff
	corruptHeader := bytes.Clone(valid)
	corruptHeader[1] = 0
	zipped, err := zlib.NewReader(bytes.NewReader(valid[1:]))
	if err != nil {
		t.Fatal(err)
	}
	plain, readErr := io.ReadAll(zipped)
	closeErr := zipped.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("read valid control framing: %v; %v", readErr, closeErr)
	}
	compress := func(body []byte) []byte {
		t.Helper()
		var wire bytes.Buffer
		wire.WriteByte(valid[0])
		stream := zlib.NewWriter(&wire)
		if _, err := stream.Write(body); err != nil {
			t.Fatal(err)
		}
		if err := stream.Close(); err != nil {
			t.Fatal(err)
		}
		return wire.Bytes()
	}
	for name, damaged := range map[string][]byte{
		"empty":               nil,
		"version-only":        valid[:1],
		"unknown-version":     unknownVersion,
		"truncated-header":    valid[:2],
		"truncated-body":      valid[:len(valid)/2],
		"truncated-checksum":  valid[:len(valid)-1],
		"corrupt-header":      corruptHeader,
		"corrupt-checksum":    corruptChecksum,
		"compressed-trailing": append(bytes.Clone(valid), 0),
		"second-zlib-stream":  append(bytes.Clone(valid), valid[1:]...),
		"empty-gob":           compress(nil),
		"malformed-gob":       compress([]byte{0xff}),
		"truncated-gob":       compress(plain[:len(plain)-1]),
		"gob-trailing":        compress(append(bytes.Clone(plain), 0)),
		"second-gob-value":    compress(append(bytes.Clone(plain), plain...)),
	} {
		t.Run(name, func(t *testing.T) {
			for range 2 {
				held := control
				if err := held.GobDecode(damaged); err == nil {
					t.Error("damaged package evidence decodes")
				}
				if !reflect.DeepEqual(held, control) || !bytes.Equal(packageEncodingEvidence(t, &held), want) {
					t.Fatal("damaged package evidence replaces the held complete package")
				}
				encoded, err := held.GobEncode()
				if err != nil {
					t.Fatal(err)
				}
				var decoded program.Package
				if err := decoded.GobDecode(encoded); err != nil || !bytes.Equal(packageEncodingEvidence(t, &decoded), want) {
					t.Fatalf("failed decode changes subsequent valid package evidence: %v", err)
				}
			}
		})
	}
}

func TestCollectionEffectsKeepCommaOKStorage(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/commastorage"
	pkg := collectionSummary(t, path, `package commastorage
func Assert(box any) { values, ok := box.([]string); if ok { values[0] = "changed" } }
func Lookup(groups map[string][]string) { values, ok := groups["a"]; if ok { values[0] = "changed" } }
func Receive(input <-chan []string) { values, ok := <-input; if ok { values[0] = "changed" } }
`)
	for _, name := range []string{"Assert", "Lookup"} {
		effect := collectionEffectNamed(t, pkg, name)
		if !effect.Complete || !slices.ContainsFunc(effect.Actions, func(action program.StorageAction) bool {
			return action.Kind == program.StorageRetain && action.From.Root.Kind == program.RootParameter && action.From.Root.Slot == 0 && action.To.Root.Name == "values"
		}) {
			t.Errorf("%s loses the incoming collection alias: %#v", name, effect)
		}
	}
	receive := collectionEffectNamed(t, pkg, "Receive")
	if receive.Complete || !slices.ContainsFunc(receive.Unknown, func(unknown program.EffectUnknown) bool {
		return unknown.Path.Root.Name == "values"
	}) {
		t.Fatalf("unsupported channel storage has no hard incomplete evidence: %#v", receive)
	}
}

func TestCollectionEffectsKeepAppendNilRetention(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/appendstorage"
	pkg := collectionSummary(t, path, `package appendstorage
func Box(ids []string) []any { return append([]any(nil), ids) }
func Spread(groups [][]string) [][]string { return append([][]string(nil), groups...) }
`)
	for _, name := range []string{"Box", "Spread"} {
		effect := collectionEffectNamed(t, pkg, name)
		var returned program.StorageRoot
		for _, action := range effect.Actions {
			if action.Kind == program.StorageReturn && action.To.Root.Kind == program.RootResult {
				returned = action.From.Root
			}
		}
		if !effect.Complete || returned.Kind != program.RootFresh || !slices.ContainsFunc(effect.Actions, func(action program.StorageAction) bool {
			return action.Kind == program.StorageRetain && action.From.Root.Kind == program.RootParameter && action.From.Root.Slot == 0 && action.To.Root == returned && len(action.To.Steps) == 1 && action.To.Steps[0].Kind == "element"
		}) {
			t.Errorf("%s loses nested storage retained by its fresh append result: %#v", name, effect)
		}
	}
}

func TestCollectionEffectsKeepShallowNestedCopies(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/shallowstorage"
	pkg := collectionSummary(t, path, `package shallowstorage
import "slices"
func Clone(groups [][]string) [][]string { return slices.Clone(groups) }
func Copy(groups [][]string) [][]string { out := make([][]string, len(groups)); copy(out, groups); return out }
func Independent(values []string) []string { return slices.Clone(values) }
`)
	for _, name := range []string{"Clone", "Copy"} {
		effect := collectionEffectNamed(t, pkg, name)
		if effect.Complete || !slices.ContainsFunc(effect.Unknown, func(unknown program.EffectUnknown) bool {
			return unknown.Path.Root.Kind == program.RootParameter && unknown.Path.Root.Slot == 0
		}) {
			t.Errorf("%s treats unsupported shallow nested storage as independent: %#v", name, effect)
		}
	}
	independent := collectionEffectNamed(t, pkg, "Independent")
	if !independent.Complete || slices.ContainsFunc(independent.Actions, func(action program.StorageAction) bool {
		return action.Kind == program.StorageRetain && action.From.Root.Kind == program.RootParameter
	}) {
		t.Fatalf("a flat clone lost backing independence: %#v", independent)
	}
}

func TestCollectionEffectsKeepElidedPointerFieldIdentity(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/pointerstorage"
	pkg := collectionSummary(t, path, `package pointerstorage
type holder struct { Values []string }
func Keyed(values []string) []*holder { return []*holder{{Values: values}} }
func Positional(values []string) []*holder { return []*holder{{values}} }
`)
	for _, name := range []string{"Keyed", "Positional"} {
		effect := collectionEffectNamed(t, pkg, name)
		if !effect.Complete || !slices.ContainsFunc(effect.Actions, func(action program.StorageAction) bool {
			return action.Kind == program.StorageRetain && action.From.Root.Kind == program.RootParameter && slices.ContainsFunc(action.To.Steps, func(step program.StorageStep) bool {
				return step.Kind == "field" && step.Name == "Values" && step.Field == path+".holder.Values"
			})
		}) {
			t.Errorf("%s loses its elided pointer field's storage identity: %#v", name, effect)
		}
	}
}

func TestCollectionEffectsKeepIncomingBoxedParameters(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/incomingboxed"
	pkg := collectionSummary(t, path, `package incomingboxed
func Consume(value any, ids []string) {}
func Forward(value any, ids []string) { if value == nil { value = "" }; Consume(value, ids) }
func Local(ids []string) { var value any = ""; Consume(value, ids) }
`)
	for _, test := range []struct {
		name     string
		complete bool
	}{{"Forward", false}, {"Local", true}} {
		effect := collectionEffectNamed(t, pkg, test.name)
		found := false
		for _, call := range effect.Calls {
			if call.Callee.Name != "Consume" {
				continue
			}
			for _, argument := range call.Arguments {
				if argument.Slot == 0 {
					found = true
					if argument.Complete != test.complete || !slices.Equal(argument.Types, []string{"string"}) {
						t.Errorf("%s argument alternatives = %#v", test.name, argument)
					}
					if !test.complete && !slices.ContainsFunc(argument.Paths, func(storage program.StoragePath) bool {
						return storage.Root.Kind == program.RootParameter && storage.Root.Slot == 0
					}) {
						t.Errorf("%s loses its unresolved incoming parameter identity", test.name)
					}
				}
			}
		}
		if !found || !effect.Complete {
			t.Errorf("%s loses its call or confuses formal opacity with unsupported storage: %#v", test.name, effect)
		}
	}
}

func TestCollectionEffectsKeepRangeAssignedAlternatives(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/rangealternatives"
	pkg := collectionSummary(t, path, `package rangealternatives
type Named string
func Consume(value any) {}
func Key(value any, input map[Named]bool) { if value == nil { value = "" }; for value = range input {}; Consume(value) }
func Value(value any, input []Named) { if value == nil { value = "" }; for _, value = range input {}; Consume(value) }
func BuiltinKey(value any, input []Named) { if value == nil { value = "" }; for value = range input {}; Consume(value) }
`)
	for _, test := range []struct {
		name, concrete string
		complete       bool
		sourced        bool
	}{
		{"Key", path + ".Named", false, false},
		{"Value", path + ".Named", false, true},
		{"BuiltinKey", "int", true, false},
	} {
		effect := collectionEffectNamed(t, pkg, test.name)
		if !effect.Complete || !slices.ContainsFunc(effect.Values, func(value program.StorageValue) bool {
			return value.Path.Root.Kind == program.RootParameter && value.Path.Root.Slot == 0 &&
				value.Type == test.concrete && slices.Equal(value.Types, []string{test.concrete}) &&
				value.Complete == test.complete && (len(value.Sources) > 0) == test.sourced
		}) {
			t.Errorf("%s loses the assigned iteration alternative: %#v", test.name, effect)
		}
	}
}

func TestCollectionEffectsKeepEncoderHookBackingWrites(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/hookstorage"
	pkg := collectionSummary(t, path, `package hookstorage
type plans struct { TryWrapEncodePlanFuncs []func() }
func Indexed(left, right *plans) { left.TryWrapEncodePlanFuncs[0] = right.TryWrapEncodePlanFuncs[0] }
func Aliased(left, right *plans) { hooks := left.TryWrapEncodePlanFuncs; hooks[0] = right.TryWrapEncodePlanFuncs[0] }
func Copied(left, right *plans) { copy(left.TryWrapEncodePlanFuncs, right.TryWrapEncodePlanFuncs) }
func Appended(left, right *plans) { hooks := left.TryWrapEncodePlanFuncs; hooks = append(hooks, right.TryWrapEncodePlanFuncs[0]); _ = hooks }
func Cleared(left *plans) { clear(left.TryWrapEncodePlanFuncs) }
func Addressed(left *plans) *[]func() { return &left.TryWrapEncodePlanFuncs }
func Captured(left *plans) func() { hooks := left.TryWrapEncodePlanFuncs; return func() { hooks[0] = nil } }
func Escape(left *plans) []func() { return left.TryWrapEncodePlanFuncs }
func Observe(left *plans) int { return len(left.TryWrapEncodePlanFuncs) }
`)
	for _, name := range []string{"Indexed", "Aliased", "Copied", "Appended", "Cleared", "Addressed", "Captured", "Escape"} {
		if !slices.ContainsFunc(pkg.CollectionHooks, func(hook program.CollectionHook) bool {
			return hook.Kind == "TryWrapEncodePlanFuncs" && hook.Function.Name == name && hook.Code != ""
		}) {
			t.Errorf("%s loses its controlled hook write or escape", name)
		}
	}
	if slices.ContainsFunc(pkg.CollectionHooks, func(hook program.CollectionHook) bool {
		return hook.Function.Name == "Observe"
	}) {
		t.Error("observing a hook length is recorded as changing hook configuration")
	}
}

func TestCollectionEffectsKeepContextFallbackAlternative(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/contextstorage"
	pkg := collectionSummary(t, path, `package contextstorage
import "context"
type key struct{}
func mutate(values []string) { values[0] = "changed" }
func Pure(ctx context.Context, values []string) { callback, _ := ctx.Value(key{}).(func([]string)); if callback != nil { callback(values) } }
func Fallback(ctx context.Context, values []string) { callback, _ := ctx.Value(key{}).(func([]string)); if callback == nil { callback = mutate }; callback(values) }
`)
	pure, fallback := collectionEffectNamed(t, pkg, "Pure"), collectionEffectNamed(t, pkg, "Fallback")
	if !slices.ContainsFunc(pure.Calls, func(call program.StorageCall) bool { return call.Dynamic && len(call.Conditions) > 0 }) {
		t.Fatal("a pure context callback loses its verified exclusion condition")
	}
	if !slices.ContainsFunc(fallback.Calls, func(call program.StorageCall) bool {
		return call.Dynamic && len(call.Conditions) == 0 && len(call.FuncStorage) > 0
	}) || len(fallback.Conditions) != 0 {
		t.Fatalf("excluding a context callback also excludes its fallback: %#v", fallback)
	}
	if !slices.ContainsFunc(fallback.CallbackValues, func(value program.CollectionCallbackValue) bool {
		return value.Function.Name == "mutate" && value.Complete
	}) {
		t.Fatal("a mixed context callback loses its mutating fallback supplier")
	}
}

func TestCollectionEffectsDistinguishExplicitInitializers(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/initeffects"
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{
		path + "/first.go": `package initeffects
var Values []string
func fill(values []string) { values[0] = "changed" }
func init() { Values = []string{"title"}; fill(Values); func() { fill(Values) }() }
func init() { func() {}() }
`,
		path + "/second.go": `package initeffects
func init() { func() {}() }
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	var pkg *program.Package
	analyzer := &analysis.Analyzer{Name: "initeffects", Doc: "reads initializer collection effects", Requires: []*analysis.Analyzer{program.Analyzer}, Run: func(pass *analysis.Pass) (any, error) {
		for _, each := range pass.ResultOf[program.Analyzer].(*program.Result).Summary.Packages {
			if each.Path == path {
				pkg = each
			}
		}
		return nil, nil
	}}
	analysistest.Run(t, dir, analyzer, path)
	if pkg == nil {
		t.Fatal("no initializer package summary")
	}
	seen := map[program.Ref]bool{}
	initializers, literals, uses := 0, 0, 0
	for _, effect := range pkg.CollectionEffects {
		if seen[effect.Function] {
			t.Errorf("distinct effect declarations share %v", effect.Function)
		}
		seen[effect.Function] = true
		if strings.Contains(effect.Function.Name, "$literal") {
			literals++
		} else if effect.Function.Name != "fill" {
			initializers++
			if slices.ContainsFunc(effect.Calls, func(call program.StorageCall) bool {
				return call.Callee.Name == "fill" && slices.ContainsFunc(call.Bindings, func(binding program.StorageBinding) bool {
					return binding.From.Root.Kind == program.RootPackageVar && strings.HasSuffix(binding.From.Root.Name, ".Values")
				})
			}) {
				uses++
			}
		}
	}
	if initializers != 3 || literals != 3 || uses != 1 {
		t.Fatalf("initializer effects = %d, literals = %d, package uses = %d; want 3, 3, 1", initializers, literals, uses)
	}
}

func collectionEffectNamed(t *testing.T, pkg *program.Package, name string) program.CollectionEffect {
	t.Helper()
	for _, effect := range pkg.CollectionEffects {
		if effect.Function.Name == name {
			return effect
		}
	}
	t.Fatalf("no collection effect for %s", name)
	return program.CollectionEffect{}
}
