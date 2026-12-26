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
	for _, test := range []struct{ name, declaration, element string }{
		{"pointer", "", "*Box"},
		{"pointer-alias", "type Ref = *Box", "Ref"},
		{"defined-pointer", "type Ref *Box", "Ref"},
		{"defined-pointer-alias", "type Ref *Box; type Alias = Ref", "Alias"},
	} {
		t.Run(test.name, func(t *testing.T) {
			pkg := collectionSummary(t, path, receiverFieldsFixture+test.declaration+`
func BuildElided(pool *Native) []`+test.element+` { return []`+test.element+`{{Pool: pool}} }
`)
			for _, name := range []string{"Box.Pool", "Box.Other"} {
				field := receiverField(t, pkg, name)
				var stores []program.CollectionReceiverStore
				for _, store := range field.Stores {
					if store.Function.Name == "BuildElided" {
						stores = append(stores, store)
					}
				}
				if !field.Complete || len(stores) != 1 {
					t.Fatalf("%s loses its complete elided constructor inventory: %#v", name, field)
				}
				store := stores[0]
				wantFrom := program.StoragePath{Root: program.StorageRoot{Kind: program.RootParameter, Slot: 0}}
				if name == "Box.Other" {
					wantFrom = program.StoragePath{Root: program.StorageRoot{Kind: program.RootFresh, Name: "nil"}}
				}
				wantStep := program.StorageStep{Kind: "field", Name: strings.TrimPrefix(name, "Box."), Field: path + "." + name}
				if store.Function.Path != path || store.Code == "" || !store.Constructed || store.Kind != program.StorageRetain ||
					!reflect.DeepEqual(store.From, wantFrom) || store.To.Root != (program.StorageRoot{Kind: program.RootFresh, Site: store.Site}) ||
					!slices.Equal(store.To.Steps, []program.StorageStep{wantStep}) {
					t.Errorf("%s loses its exact actual constructor store: %#v", name, store)
				}
			}
			if field := receiverField(t, pkg, "Separate.Value"); !field.Complete || len(field.Stores) != 0 {
				t.Errorf("elided pointer construction changes an unrelated field: %#v", field)
			}
		})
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
	before := program.CollectionReceiverField{Field: "m.Box.Pool", Complete: true, Stores: []program.CollectionReceiverStore{
		{Function: program.Ref{Path: "m", Name: "Build"}, Code: "build", Site: 7, Kind: program.StorageRetain, From: path, To: path},
	}}
	wire, err := before.GobEncode()
	if err != nil {
		t.Fatal(err)
	}
	var control program.CollectionReceiverField
	if err := control.GobDecode(wire); err != nil || !reflect.DeepEqual(control, before) {
		t.Fatalf("valid receiver evidence changes ordered stores: %v; %#v", err, control)
	}
	frame, value := gobValueFrame(t, wire)
	if wire[value] != 1 {
		t.Fatal("valid receiver encoding does not begin with Version")
	}
	_, next := gobUnsigned(t, wire, value+1)
	if wire[next] != 1 {
		t.Fatal("valid receiver encoding does not retain Field after Version")
	}
	size, name := gobUnsigned(t, wire, next+1)
	next = name + int(size)
	if wire[next] != 1 || wire[next+1] != 1 {
		t.Fatal("valid receiver encoding does not retain Complete after Field")
	}
	next += 2
	early := bytes.Clone(wire)
	early[next] = 0
	_, message := gobUnsigned(t, wire, frame)
	missing := append(bytes.Clone(wire[:frame]), gobCount(uint64(next-message))...)
	missing = append(missing, wire[message:next]...)
	for name, body := range map[string][]byte{"early-terminator-retained-suffix": early, "matching-count-missing-terminator": missing} {
		var partial struct {
			Version  int
			Field    string
			Complete bool
			Stores   []struct{ Metadata, From, To int }
		}
		if err := gob.NewDecoder(bytes.NewReader(body)).Decode(&partial); err != nil {
			t.Fatalf("%s does not reach the gob struct-consumption boundary: %v", name, err)
		}
		if partial.Field != before.Field || !partial.Complete || len(partial.Stores) != 0 {
			t.Fatalf("%s does not retain completeness while dropping stores", name)
		}
	}
	missingDescriptor := gobWithoutDescriptorTerminator(t, wire)
	var opaque bytes.Buffer
	if err := gob.NewEncoder(&opaque).Encode(struct {
		Version  int
		Field    string
		Complete bool
		Opaque   uncheckedGobPayload
	}{Version: 1, Field: before.Field, Complete: true, Opaque: "unvalidated"}); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{
		"missing-descriptor-terminator": missingDescriptor,
		"unchecked-custom-payload":      opaque.Bytes(),
	} {
		var partial struct {
			Version  int
			Field    string
			Complete bool
		}
		if err := gob.NewDecoder(bytes.NewReader(body)).Decode(&partial); err != nil || partial.Version != 1 || partial.Field != before.Field || !partial.Complete {
			t.Fatalf("%s does not reach the strict recognition boundary: %v", name, err)
		}
	}
	for name, damaged := range map[string][]byte{
		"empty":                             nil,
		"truncated":                         wire[:len(wire)-1],
		"trailing":                          append(bytes.Clone(wire), wire...),
		"early-terminator-retained-suffix":  early,
		"matching-count-missing-terminator": missing,
		"zero-count-trailing-bytes":         append(bytes.Clone(wire), 0, 0xff, 0x42),
		"missing-descriptor-terminator":     missingDescriptor,
		"unchecked-custom-payload":          opaque.Bytes(),
	} {
		t.Run(name, func(t *testing.T) {
			for range 2 {
				held := control
				if err := held.GobDecode(damaged); err == nil {
					t.Error("damaged receiver evidence decodes")
				}
				if !reflect.DeepEqual(held, control) {
					t.Fatalf("damaged receiver evidence replaces the held field: %#v", held)
				}
				if err := held.GobDecode(wire); err != nil || !reflect.DeepEqual(held, before) {
					t.Fatalf("failed decode changes subsequent valid receiver evidence: %v; %#v", err, held)
				}
			}
		})
	}
}
