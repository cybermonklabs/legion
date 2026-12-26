package program_test

import (
	"slices"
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
