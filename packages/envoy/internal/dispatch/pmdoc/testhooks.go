//go:build testhooks

package pmdoc

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
)

// createStaged is whether this process creates the elements its manifest stages for the next
// version (CreateStagedForTest). It is apart from the manifest, so the store's installer, which
// installs the manifest again at each wake, leaves it as it is.
var createStaged atomic.Bool

func createsStaged() bool { return createStaged.Load() }

// CreateStagedForTest makes this process create each element its manifest reads but stages for
// the next version, until restore is called: refuseUncreatable refuses none. It changes what a
// write may create and nothing a reader is told (SchemaCreatable, the editor's offer). dispatchd-test's
// setting DISPATCH_TEST_CREATE_STAGED calls it (cmd/dispatch/main_testhooks.go), so a test
// process can write what the next release creates. restore may be called more than once.
func CreateStagedForTest() (restore func()) {
	previous := createStaged.Swap(true)
	return func() { createStaged.Store(previous) }
}

// SetCreateStagedForTest turns on or off what CreateStagedForTest turns on, in a running test
// process: its test-hook route calls it around the write that seeds a document with an element
// this build stages, which no number of the store can make creatable (Install).
func SetCreateStagedForTest(on bool) { createStaged.Store(on) }

var createImageLinks atomic.Bool

func createsImageLinks() bool { return createImageLinks.Load() }

// CreateImageLinksForTest sets whether this process stores the link around a new picture, which its
// manifest stages for the next version, until restore is called. It is apart from
// CreateStagedForTest, so a process whose tests are about pictures still refuses each other element
// that the manifest stages. It changes what a write may create and nothing a reader is told.
func CreateImageLinksForTest(on bool) (restore func()) {
	previous := createImageLinks.Swap(on)
	return func() { createImageLinks.Store(previous) }
}

// ForgetDisplayTreesForTest empties this process's cache of display trees (displayCache), so the
// next read of each text looks for its tree as a process that holds no tree does. The cache is the
// whole process's, so a test calls it only where no other test of its process runs beside it.
func ForgetDisplayTreesForTest() {
	displayCache().DeleteFunc(func(displayCacheKey) bool { return true })
}

// UseManifestForTest makes manifest, a schema manifest in blocks.json's format, the one this
// package reads and writes by, in place of the installed one, until restore is called. A test
// uses it to act as a build whose manifest declares an element the embedded one does not, or
// numbers it differently. GET /api/v1/schema/blocks keeps serving what it served before
// (SchemaJSON), the embedded file unless something installed another. The manifest is one
// atomic value, so a swap races no reader, but an operation that reads it twice may read both
// manifests: a test installs it before it starts what reads it. restore puts the manifest before
// back: only a test restores an older manifest, and production installs only through Install, so
// a manifest a process served before never becomes the served one again there (ServedSchema).
func UseManifestForTest(manifest []byte) (restore func(), err error) {
	compiled, err := compileManifest(manifest)
	if err != nil {
		return nil, err
	}
	previous := active.Load()
	compiled.json = previous.json
	compiled.install()
	return previous.install, nil
}

// ManifestAsOfForTest is the manifest SchemaJSON serves, as the build of another release reads it,
// in blocks.json's format: its version set to version, and every element it reads only from a
// later one dropped, a node's attribute among them. SchemaJSON serves the embedded file, or what
// the store's installer (Install) or SetBlockSchemaForTest installed; UseManifestForTest leaves it
// as it was, so a manifest a test swapped in that way is not what this reads. An element whose
// since is at most version stays as it is, creatable_since above version included: that is an
// element that build already read and did not create. A version above this build's keeps every
// element, as the next release's build declares them. A test installs it with
// UseManifestForTest to act as that build. It lives here, beside the other test hooks, and not in
// pmdoctest, because this package's own tests call it too, and they cannot import pmdoctest,
// which imports this package: Go refuses that import cycle in a test.
func ManifestAsOfForTest(version int) ([]byte, error) {
	var value BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &value); err != nil {
		return nil, fmt.Errorf("decode the manifest SchemaJSON serves: %w", err)
	}
	later := func(since int) bool { return since > version }
	value.Version = version
	value.Nodes = slices.DeleteFunc(value.Nodes, func(node BlockSchemaNode) bool { return later(node.Since) })
	for index := range value.Nodes {
		node := &value.Nodes[index]
		maps.DeleteFunc(node.AttributeVersions, func(_ string, versions BlockElementVersions) bool { return later(versions.Since) })
	}
	value.Marks = slices.DeleteFunc(value.Marks, func(mark BlockSchemaElement) bool { return later(mark.Since) })
	value.Types = slices.DeleteFunc(value.Types, func(typ BlockTypeSchema) bool { return later(typ.Since) })
	for index := range value.Types {
		typ := &value.Types[index]
		typ.Attributes = slices.DeleteFunc(typ.Attributes, func(attr BlockAttribute) bool { return later(attr.Since) })
		for attrIndex := range typ.Attributes {
			attr := &typ.Attributes[attrIndex]
			attr.Choices = slices.DeleteFunc(slices.Clone(attr.Choices), func(choice string) bool {
				return later(attr.ChoiceVersions[choice].Since)
			})
			attr.ChoiceVersions = maps.Clone(attr.ChoiceVersions)
			maps.DeleteFunc(attr.ChoiceVersions, func(choice string, _ BlockElementVersions) bool {
				return !slices.Contains(attr.Choices, choice)
			})
		}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode the manifest as of version %d: %w", version, err)
	}
	return encoded, nil
}

// WaitingCopySchemaForTest is the manifest SchemaJSON serves with a type named name, a copy of the
// one type the installed manifest makes wait on a person (WaitingTypes: ask, in the shipped one),
// waiting on a person in its place and a parent of reading where the manifest declares reading,
// and the copied type waiting on nobody. A code path that finds the blocks that wait on a person by
// a type name it holds, rather than through the installed manifest (WaitingTypes,
// TypeWaitsOnPerson), finds the wrong block under it. After UseManifestForTest the two manifests
// differ, since SchemaJSON still serves the one before it, and a waiting type the served manifest
// does not declare is an error. It takes the waiting type from WaitingTypes and writes
// WaitsOnPerson without reading it, so compileManifest stays the one place that reads the
// property. It lives here, and not in pmdoctest, for the reason ManifestAsOfForTest does.
func WaitingCopySchemaForTest(name string) (BlockSchema, error) {
	var value BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &value); err != nil {
		return BlockSchema{}, fmt.Errorf("decode the manifest SchemaJSON serves: %w", err)
	}
	waiting := WaitingTypes()
	if len(waiting) != 1 {
		return BlockSchema{}, fmt.Errorf("the installed manifest makes %d types wait on a person, want exactly one", len(waiting))
	}
	at := slices.IndexFunc(value.Types, func(typ BlockTypeSchema) bool { return typ.Name == waiting[0] })
	if at < 0 {
		return BlockSchema{}, fmt.Errorf("the manifest SchemaJSON serves declares no type %q, which the installed manifest makes wait on a person", waiting[0])
	}
	copied := value.Types[at]
	copied.Name, copied.WaitsOnPerson = name, true
	value.Types[at].WaitsOnPerson = false
	for index := range value.Types {
		if value.Types[index].Name == readingType {
			value.Types[index].Parents = append(value.Types[index].Parents, name)
		}
	}
	value.Types = append(value.Types, copied)
	return value, nil
}

// BothWaitingSchemaForTest is WaitingCopySchemaForTest(name) with the copied type waiting on a
// person too, so the installed manifest's waiting type and its copy name both wait, in that order:
// a reader of the waiting types that reads only the first or only the last of them misses one.
func BothWaitingSchemaForTest(name string) (BlockSchema, error) {
	waiting := WaitingTypes()
	value, err := WaitingCopySchemaForTest(name)
	if err != nil {
		return BlockSchema{}, err
	}
	at := slices.IndexFunc(value.Types, func(typ BlockTypeSchema) bool { return typ.Name == waiting[0] })
	value.Types[at].WaitsOnPerson = true
	return value, nil
}

// SetBlockSchemaForTest installs value, as Install would without its store reading, until restore
// is called, which puts the manifest before back: only a test restores an older manifest
// (UseManifestForTest).
func SetBlockSchemaForTest(value BlockSchema) (restore func(), err error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode test block schema: %w", err)
	}
	compiled, err := compileManifest(encoded)
	if err != nil {
		return nil, fmt.Errorf("test block schema: %w", err)
	}
	previous := active.Load()
	compiled.install()
	return previous.install, nil
}

// UseStagedBlockForTest makes the embedded manifest, its version raised by one and one more typed
// block declared, the manifest this package reads and writes by, until restore is called
// (UseManifestForTest): a block named name, of block content, rendered by the host, read from
// the raised version and created from it when creatable, or from the version after it when not,
// as the build that introduces an element declares it. A test uses it to act as that build,
// before the element became creatable or as the build it became creatable in. The version is
// raised because an element is read from the version that introduces it, and this build's own
// version introduces the elements it ships.
func UseStagedBlockForTest(name string, creatable bool) (restore func(), err error) {
	var manifest BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &manifest); err != nil {
		return nil, fmt.Errorf("decode the embedded manifest: %w", err)
	}
	staged := manifest.Version + 1
	creatableSince := staged + 1
	if creatable {
		creatableSince = staged
	}
	manifest.Version = staged
	for index := range manifest.Types {
		slices.SortFunc(manifest.Types[index].Attributes, func(a, b BlockAttribute) int {
			return strings.Compare(a.Name, b.Name)
		})
	}
	manifest.Types = append(manifest.Types, BlockTypeSchema{
		Name: name, Content: BlockContentBlocks, Render: "host", Attributes: BlockAttributes{},
		Since: staged, CreatableSince: creatableSince,
	})
	encoded, err := json.Marshal(manifest)
	if err != nil {
		return nil, fmt.Errorf("encode the manifest staging the typed block %q: %w", name, err)
	}
	return UseManifestForTest(encoded)
}

var onSchemaRun atomic.Pointer[func()]

func afterSchemaRun() {
	if ran := onSchemaRun.Load(); ran != nil {
		(*ran)()
	}
}

// OnSchemaRunForTest calls ran after each run of UnderOneSchema's work, before the schema that run
// began under is compared with the served one; nil calls nothing. A schema that ran installs
// overtakes that run.
func OnSchemaRunForTest(ran func()) {
	if ran == nil {
		onSchemaRun.Store(nil)
		return
	}
	onSchemaRun.Store(&ran)
}
