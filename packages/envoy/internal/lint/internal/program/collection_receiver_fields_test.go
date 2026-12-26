package program_test

import (
	"bytes"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

const receiverFieldsFixture = `package receiverfields
type Native struct{}
type Box struct { Pool *Native; Other *Native; Label string }
type Separate struct { Value *Native }
func Build(pool *Native) *Box { return &Box{Pool: pool} }
func Read(box *Box) *Native { return box.Pool }
func scalar(string) {}
func ReadScalar(box *Box) { scalar(box.Label) }
`

func receiverField(t *testing.T, pkg *program.Package, name string) program.CollectionReceiverField {
	t.Helper()
	for _, field := range pkg.CollectionReceiverFields {
		if field.Field == pkg.Path+"."+name {
			return field
		}
	}
	t.Fatalf("no receiver field inventory for %s", name)
	return program.CollectionReceiverField{}
}

func TestCollectionReceiverFieldsKeepConstructionAndReadOnlyUses(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/receiverfields"
	pkg := collectionSummary(t, path, receiverFieldsFixture+`
func inspect(box *Box) { _ = box.Pool }
func PassToReader(box *Box) { inspect(box); _ = Read(box) }
func CopyValue(box *Box) { copied := *box; copied.Label = "independent"; scalar(copied.Label) }
`)
	field := receiverField(t, pkg, "Box.Pool")
	if !field.Complete {
		t.Fatalf("construction and read-only consumers open the pool field: %#v", field)
	}
	if !slices.ContainsFunc(field.Stores, func(store program.CollectionReceiverStore) bool {
		return store.Function.Name == "Build" && store.Code != "" && store.Constructed && store.Kind == program.StorageRetain && store.From.Root.Kind == program.RootParameter && store.From.Root.Slot == 0
	}) {
		t.Fatalf("constructor loses its actual input store: %#v", field.Stores)
	}
	if !receiverField(t, pkg, "Separate.Value").Complete {
		t.Fatal("unrelated receiver field is poisoned")
	}
}

func TestCollectionReceiverFieldsRecordAggregateAndAliasStores(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/receiverfields"
	for _, row := range []struct {
		name, source string
		slot         int
	}{
		{"whole-copy", `func Change(box, replacement *Box) { *box = *replacement }`, 1},
		{"pointer-copy", `func Change(box, replacement *Box) { alias := box; *alias = *replacement }`, 1},
		{"field-address-alias", `func Change(box *Box, pool *Native) { slot := &box.Pool; alias := slot; *alias = pool }`, 1},
		{"pointer-field-write", `func Change(box *Box, pool *Native) { alias := box; alias.Pool = pool }`, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			pkg := collectionSummary(t, path, receiverFieldsFixture+row.source)
			field := receiverField(t, pkg, "Box.Pool")
			if !field.Complete {
				t.Fatalf("represented store is unnecessarily unknown: %#v", field)
			}
			if !slices.ContainsFunc(field.Stores, func(store program.CollectionReceiverStore) bool {
				return store.Function.Name == "Change" && store.Code != "" && !store.Constructed && store.Kind == program.StorageRetain && store.From.Root.Kind == program.RootParameter && store.From.Root.Slot == row.slot &&
					slices.ContainsFunc(store.To.Steps, func(step program.StorageStep) bool { return step.Field == path+".Box.Pool" })
			}) {
				t.Fatalf("indirect receiver replacement is absent from the proof inventory: %#v", field.Stores)
			}
		})
	}
}

func TestCollectionReceiverFieldsPoisonUnknownContainingObjectEscapes(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/receiverfields"
	for _, row := range []struct{ name, source string }{
		{"unknown-call", `var unknown func(*Box); func Change(box *Box) { unknown(box) }`},
		{"boxed-unknown-call", `var unknown func(any); func Change(box *Box) { var value any = box; unknown(value) }`},
		{"channel-escape", `func Change(box *Box, into chan *Box) { into <- box }`},
		{"field-address-escape", `var held **Native; func Change(box *Box) { slot := &box.Pool; held = slot }`},
		{"unknown-slot-writer", `var unknown func(**Native); func Change(box *Box) { slot := &box.Pool; unknown(slot) }`},
		{"opaque-aggregate-retention", `var held any; func Change(box *Box) { held = box }`},
		{"shared-left-path", `type Pair struct { Left Box; Right Box }; var unknown func(**Native); func Change(pair *Pair) { unknown(&pair.Left.Pool) }`},
		{"shared-right-path", `type Pair struct { Left Box; Right Box }; var unknown func(**Native); func Change(pair *Pair) { unknown(&pair.Right.Pool) }`},
	} {
		t.Run(row.name, func(t *testing.T) {
			pkg := collectionSummary(t, path, receiverFieldsFixture+row.source)
			field := receiverField(t, pkg, "Box.Pool")
			if field.Complete {
				t.Fatalf("unknown mutable receiver exposure remains complete: %#v", field)
			}
			if !receiverField(t, pkg, "Separate.Value").Complete {
				t.Fatal("escape poisons an unrelated exact module field")
			}
		})
	}
}

func TestCollectionReceiverFieldsKeepExactPrivateAddressConsumer(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/receiverfields"
	pkg := collectionSummary(t, path, receiverFieldsFixture+`
func (box *Box) separate(slot **Native, pool *Native) { *slot = pool }
func (box *Box) Attach(pool *Native) { box.separate(&box.Pool, pool) }
`)
	field := receiverField(t, pkg, "Box.Pool")
	if !field.Complete {
		t.Fatalf("checked address transfer loses its inventory: %#v", field)
	}
	if !slices.ContainsFunc(field.Stores, func(store program.CollectionReceiverStore) bool {
		return store.Function.Name == "Box.Attach" && store.Kind == program.StorageInvoke && !store.Constructed && store.Callee == (program.Ref{Path: path, Name: "Box.separate"}) && store.Slot == 0 && store.Code != ""
	}) {
		t.Fatalf("private writer loses exact callee/operand/source binding: %#v", field.Stores)
	}
}

func TestCollectionReceiverFieldsConstructorMarkersAndAtomicStores(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/receiveratomic"
	pkg := collectionSummary(t, path, `package receiveratomic
import "sync/atomic"
type Native struct{}
type Box struct { Pool *Native; Other *Native; Relay atomic.Pointer[Native] }
func Keyed(pool *Native) *Box { return &Box{Pool: pool} }
func Positional(pool *Native) *Box { return &Box{pool, nil, atomic.Pointer[Native]{}} }
func Replace(box *Box, pool *Native) { box.Pool = pool }
func Relay(box *Box, pool *Native) { box.Relay.Store(pool) }
`)
	pool := receiverField(t, pkg, "Box.Pool")
	for _, name := range []string{"Keyed", "Positional"} {
		if !slices.ContainsFunc(pool.Stores, func(store program.CollectionReceiverStore) bool {
			return store.Function.Name == name && store.Constructed
		}) {
			t.Errorf("%s loses its constructor-only initialization", name)
		}
	}
	other := receiverField(t, pkg, "Box.Other")
	if !slices.ContainsFunc(other.Stores, func(store program.CollectionReceiverStore) bool {
		return store.Function.Name == "Keyed" && store.Constructed && store.From.Root.Name == "nil"
	}) {
		t.Error("omitted nil field loses its constructor marker")
	}
	for _, row := range []struct{ field, function string }{{"Box.Pool", "Replace"}, {"Box.Relay", "Relay"}} {
		field := receiverField(t, pkg, row.field)
		if !slices.ContainsFunc(field.Stores, func(store program.CollectionReceiverStore) bool {
			return store.Function.Name == row.function && !store.Constructed && store.Kind == program.StorageRetain &&
				store.From.Root.Kind == program.RootParameter && store.From.Root.Slot == 1
		}) {
			t.Errorf("%s loses its ordinary mutation identity: %#v", row.function, field.Stores)
		}
	}
}

func TestCollectionReceiverFieldsStreamEveryAggregatePath(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/receiverfields"
	pkg := collectionSummary(t, path, receiverFieldsFixture+`
type Pair struct { Left Box; Right Box }
func Change(pair, replacement *Pair) { *pair = *replacement }
`)
	field := receiverField(t, pkg, "Box.Pool")
	var paths [][]string
	for _, store := range field.Stores {
		if store.Function.Name != "Change" || store.Kind != program.StorageRetain {
			continue
		}
		var from, to []string
		for _, step := range store.From.Steps {
			if step.Kind == "field" {
				from = append(from, step.Name)
			}
		}
		for _, step := range store.To.Steps {
			if step.Kind == "field" {
				to = append(to, step.Name)
			}
		}
		if store.From.Root.Kind != program.RootParameter || store.From.Root.Slot != 1 || store.To.Root.Kind != program.RootParameter || store.To.Root.Slot != 0 || !reflect.DeepEqual(from, to) {
			t.Fatalf("aggregate transfer loses its distinct source and destination: %#v", store)
		}
		paths = append(paths, to)
	}
	if !field.Complete || !reflect.DeepEqual(paths, [][]string{{"Left", "Pool"}, {"Right", "Pool"}}) {
		t.Fatalf("shared subtype loses or aliases an aggregate path: %v; complete=%t", paths, field.Complete)
	}
}

func TestCollectionReceiverFieldsKeepProjectionExhaustion(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/receiverfields"
	for _, test := range []struct{ name, source string }{
		{"fieldless-depth", `var Deep ` + strings.Repeat("[1]", 17) + `int`},
		{"repeated-field-occurrences", func() string {
			var source strings.Builder
			source.WriteString("type Layer0 = Box\n")
			for level := 1; level <= 13; level++ {
				fmt.Fprintf(&source, "type Layer%d struct { Left Layer%d; Right Layer%d }\n", level, level-1, level-1)
			}
			source.WriteString("var Deep Layer13\n")
			return source.String()
		}()},
	} {
		t.Run(test.name, func(t *testing.T) {
			pkg := collectionSummary(t, path, receiverFieldsFixture+test.source+`
func inspect(value any) {}
func Probe() { inspect(Deep); inspect(Deep) }
`)
			for _, name := range []string{"Box.Pool", "Separate.Value"} {
				if receiverField(t, pkg, name).Complete {
					t.Errorf("%s remains complete after an exhausted receiver traversal", name)
				}
			}
		})
	}
}

func TestCollectionReceiverFieldsRefuseUnrepresentedStores(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/receiverfields"
	for _, test := range []struct{ name, source string }{
		{"tuple-field", `func pair(pool *Native) (*Native, error) { return pool, nil }; func Change(box *Box, pool *Native) { box.Pool, _ = pair(pool) }`},
		{"tuple-address-alias", `func pair(pool *Native) (*Native, error) { return pool, nil }; func Change(box *Box, pool *Native) { slot := &box.Pool; *slot, _ = pair(pool) }`},
		{"range-field", `func Change(box *Box, pools []*Native) { for _, box.Pool = range pools {} }`},
	} {
		t.Run(test.name, func(t *testing.T) {
			pkg := collectionSummary(t, path, receiverFieldsFixture+test.source)
			if receiverField(t, pkg, "Box.Pool").Complete {
				t.Fatal("unrepresented receiver replacement supplies a complete field")
			}
			if !receiverField(t, pkg, "Separate.Value").Complete {
				t.Fatal("unrepresented field replacement poisons unrelated storage")
			}
		})
	}
}

func TestCollectionReceiverFieldsRecordElidedPointerConstruction(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/receiverfields"
	pkg := collectionSummary(t, path, receiverFieldsFixture+`
func BuildElided(pool *Native) []*Box { return []*Box{{Pool: pool}} }
`)
	field := receiverField(t, pkg, "Box.Pool")
	if !field.Complete || !slices.ContainsFunc(field.Stores, func(store program.CollectionReceiverStore) bool {
		return store.Function.Name == "BuildElided" && store.Constructed && store.From.Root.Kind == program.RootParameter && store.From.Root.Slot == 0
	}) {
		t.Fatalf("elided pointer construction loses its field store: %#v", field)
	}
}

func TestCollectionReceiverFieldEncodingKeepsOrderedProofIdentity(t *testing.T) {
	root := program.StorageRoot{Kind: program.RootParameter, Slot: 2}
	first := program.StoragePath{Root: root, Steps: []program.StorageStep{{Kind: "field", Name: "Left", Field: "m.Pair.Left"}, {Kind: "field", Name: "Pool", Field: "m.Box.Pool"}}}
	second := program.StoragePath{Root: root, Steps: []program.StorageStep{{Kind: "field", Name: "Right", Field: "m.Pair.Right"}, {Kind: "field", Name: "Pool", Field: "m.Box.Pool"}}}
	for _, complete := range []bool{false, true} {
		before := program.CollectionReceiverField{Field: "m.Box.Pool", Complete: complete, Stores: []program.CollectionReceiverStore{
			{Function: program.Ref{Path: "m", Name: "Build"}, Code: "build", Site: 7, Kind: program.StorageRetain, From: first, To: second, Slot: -1, Constructed: true},
			{Function: program.Ref{Path: "m", Name: "Change"}, Code: "change", Site: 8, Kind: program.StorageInvoke, From: second, To: first, Callee: program.Ref{Path: "m", Name: "separate"}, Slot: 1},
			{Function: program.Ref{Path: "m", Name: "Build"}, Code: "build", Site: 7, Kind: program.StorageRetain, From: first, To: second, Slot: -1, Constructed: true},
		}}
		var wire bytes.Buffer
		if err := gob.NewEncoder(&wire).Encode(&before); err != nil {
			t.Fatal(err)
		}
		var after program.CollectionReceiverField
		if err := gob.NewDecoder(&wire).Decode(&after); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("receiver field roundtrip changes ordered proof evidence: before %#v; after %#v", before, after)
		}
		beforeJSON, err := json.Marshal(before)
		if err != nil {
			t.Fatal(err)
		}
		afterJSON, err := json.Marshal(after)
		if err != nil || !bytes.Equal(beforeJSON, afterJSON) {
			t.Fatalf("receiver field roundtrip changes JSON proof identity: %s; %s; %v", beforeJSON, afterJSON, err)
		}
	}
	for _, before := range []program.CollectionReceiverField{
		{Field: "nil"},
		{Field: "empty", Stores: []program.CollectionReceiverStore{}},
		{Field: "paths", Stores: []program.CollectionReceiverStore{{From: program.StoragePath{}, To: program.StoragePath{Steps: []program.StorageStep{}}}}},
	} {
		wire, err := before.GobEncode()
		if err != nil {
			t.Fatal(err)
		}
		var after program.CollectionReceiverField
		if err := after.GobDecode(wire); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Errorf("receiver encoding changes nil versus empty evidence: before %#v; after %#v", before, after)
		}
	}
}

func TestCollectionReceiverFieldEncodingRefusesDamagedEvidence(t *testing.T) {
	path := program.StoragePath{Root: program.StorageRoot{Kind: program.RootReceiver, Slot: -1}, Steps: []program.StorageStep{{Kind: "field", Name: "Pool", Field: "m.Box.Pool"}}}
	wire, err := program.CollectionReceiverField{Field: "m.Box.Pool", Complete: true, Stores: []program.CollectionReceiverStore{
		{Function: program.Ref{Path: "m", Name: "Build"}, Code: "build", Site: 7, Kind: program.StorageRetain, From: path, To: path},
	}}.GobEncode()
	if err != nil {
		t.Fatal(err)
	}
	for name, damaged := range map[string][]byte{
		"empty":     nil,
		"truncated": wire[:len(wire)-1],
		"trailing":  append(bytes.Clone(wire), wire...),
	} {
		t.Run(name, func(t *testing.T) {
			held := program.CollectionReceiverField{Field: "m.Other.Pool"}
			if err := held.GobDecode(damaged); err == nil {
				t.Error("damaged receiver evidence decodes")
			}
			if !reflect.DeepEqual(held, program.CollectionReceiverField{Field: "m.Other.Pool"}) {
				t.Errorf("damaged receiver evidence replaces the held field: %#v", held)
			}
		})
	}
}
