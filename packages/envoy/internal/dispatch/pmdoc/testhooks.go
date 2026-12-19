package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
)

// childEditRecorders is every recorder the tests of this process have set and not restored
// (RecordChildEditsForTest), nil while none stands, and a write then reports nothing. A set and a
// restore each store a new slice under childEditRecordersMu, so a write reads, without a lock, the
// recorders that stood when it began.
var (
	childEditRecorders   atomic.Pointer[[]*childEditRecorder]
	childEditRecordersMu sync.Mutex
)

// childEditRecorder is one recorder a test set: which writes it reads, and where it reports their
// calls.
type childEditRecorder struct {
	selects func(written *Node) bool
	record  func(ChildEdit)
}

// ChildEditKind is what one ChildEdit did to a fragment's children.
type ChildEditKind int

const (
	// ChildRead read them all: Count is how many there were.
	ChildRead ChildEditKind = iota
	// ChildDelete deleted Count of them at Index.
	ChildDelete
	// ChildInsert inserted Count new ones at Index.
	ChildInsert
)

// ChildEdit is one call a write made to a fragment's children (fragmentEdits).
type ChildEdit struct {
	Kind         ChildEditKind
	Index, Count int
}

func (e ChildEdit) String() string {
	switch e.Kind {
	case ChildRead:
		return fmt.Sprintf("read %d", e.Count)
	case ChildInsert:
		return fmt.Sprintf("insert %d at %d", e.Count, e.Index)
	default:
		return fmt.Sprintf("delete %d at %d", e.Count, e.Index)
	}
}

// RecordChildEditsForTest reports to record, until restore is called, every read of a fragment's
// children and every positional delete and insert that a write selects chooses makes through
// fragmentEdits, in the order ygo receives them. That includes the inserts into an element the
// write builds before it inserts the element itself, which ygo receives first; it leaves out what
// fragmentEdits' doc names as reaching the fragment around it. selects is asked once for each write
// (Update, UpdateHolding, UpdateDocument) that passes validation, before changing the fragment, with
// the document the write writes, and a write it answers false for reports nothing to record. So a
// test whose selects chooses only the documents it writes itself, by a text only they hold, reads
// its own writes alone, beside tests that write other documents and beside other recorders. Each
// write reports to every recorder that selects it. While the recorder stands, selects is asked of
// each such write in the process, on the goroutine that writes, and must neither change the document
// nor write one; it and record must be safe to call from any goroutine. It is for tests alone, as
// bus.HoldFirstConnectForTest is, and is exported for the tests of the packages that write
// documents through this one. restore may be called more than once.
func RecordChildEditsForTest(selects func(written *Node) bool, record func(ChildEdit)) (restore func()) {
	recorder := &childEditRecorder{selects: selects, record: record}
	childEditRecordersMu.Lock()
	defer childEditRecordersMu.Unlock()
	standing := []*childEditRecorder{recorder}
	if current := childEditRecorders.Load(); current != nil {
		standing = append(slices.Clone(*current), recorder)
	}
	childEditRecorders.Store(&standing)
	return func() {
		childEditRecordersMu.Lock()
		defer childEditRecordersMu.Unlock()
		current := childEditRecorders.Load()
		if current == nil || !slices.Contains(*current, recorder) {
			return
		}
		left := slices.DeleteFunc(slices.Clone(*current), func(standing *childEditRecorder) bool { return standing == recorder })
		if len(left) == 0 {
			childEditRecorders.Store(nil)
			return
		}
		childEditRecorders.Store(&left)
	}
}

// childEditsOf is where a write of written reports its calls on a fragment's children
// (fragmentEdits): to each recorder that selects written, or nowhere, nil, when none does. With no
// recorder standing it reads one atomic pointer and asks nothing.
func childEditsOf(written *Node) func(ChildEdit) {
	current := childEditRecorders.Load()
	if current == nil {
		return nil
	}
	var records []func(ChildEdit)
	for _, recorder := range *current {
		if recorder.selects(written) {
			records = append(records, recorder.record)
		}
	}
	switch len(records) {
	case 0:
		return nil
	case 1:
		return records[0]
	}
	return func(edit ChildEdit) {
		for _, record := range records {
			record(edit)
		}
	}
}

// createStaged is whether this process creates the elements its manifest stages for the next
// version (CreateStagedForTest). It is apart from the manifest, so the store's installer, which
// installs the manifest again at each wake, leaves it as it is.
var createStaged atomic.Bool

// CreateStagedForTest makes this process create each element its manifest reads but stages for
// the next version, until restore is called: refuseUncreatable refuses none. It changes what a
// write may create and nothing a reader is told (SchemaCreatable, the editor's offer). Dispatch's
// test setting DISPATCH_TEST_CREATE_STAGED calls it, and only beside DISPATCH_TEST_HOOKS=1, so a
// test process can write what the next release creates. restore may be called more than once.
func CreateStagedForTest() (restore func()) {
	previous := createStaged.Swap(true)
	return func() { createStaged.Store(previous) }
}

// UseManifestForTest makes manifest, a schema manifest in blocks.json's format, the one this
// package reads and writes by, in place of the installed one, until restore is called. A test
// uses it to act as a build whose manifest declares an element the embedded one does not, or
// numbers it differently. GET /api/v1/schema/blocks keeps serving what it served before
// (SchemaJSON), the embedded file unless something installed another. The manifest is one
// atomic value, so a swap races no reader, but an operation that reads it twice may read both
// manifests: a test installs it before it starts what reads it.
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
// later one dropped. SchemaJSON serves the embedded file, or what the store's installer
// (Install) or SetBlockSchemaForTest installed; UseManifestForTest leaves it as it was, so a
// manifest a test swapped in that way is not what this reads. An element whose since is at most
// version stays as it is, creatable_since above version included: that is an element that build
// already read and did not create. A version above this build's keeps every element, as the next
// release's build declares them. A test installs it with UseManifestForTest to act as that build.
// It lives here, beside the other test hooks, and not in pmdoctest, because this package's own
// tests call it too, and they cannot import pmdoctest, which imports this package: Go refuses that
// import cycle in a test.
func ManifestAsOfForTest(version int) ([]byte, error) {
	var value BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &value); err != nil {
		return nil, fmt.Errorf("decode the manifest SchemaJSON serves: %w", err)
	}
	later := func(since int) bool { return since > version }
	value.Version = version
	value.Nodes = slices.DeleteFunc(value.Nodes, func(node BlockSchemaElement) bool { return later(node.Since) })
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
		}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode the manifest as of version %d: %w", version, err)
	}
	return encoded, nil
}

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
	var manifest map[string]any
	if err := json.Unmarshal(SchemaJSON(), &manifest); err != nil {
		return nil, fmt.Errorf("decode the embedded manifest: %w", err)
	}
	version, ok := manifest["version"].(float64)
	if !ok {
		return nil, errors.New("the embedded manifest declares no version")
	}
	types, ok := manifest["types"].([]any)
	if !ok {
		return nil, errors.New("the embedded manifest declares no types array")
	}
	staged := int(version) + 1
	creatableSince := staged + 1
	if creatable {
		creatableSince = staged
	}
	manifest["version"] = staged
	manifest["types"] = append(types, map[string]any{
		"name": name, "content": "block+", "render": "host", "attributes": map[string]any{},
		"since": staged, "creatable_since": creatableSince,
	})
	encoded, err := json.Marshal(manifest)
	if err != nil {
		return nil, fmt.Errorf("encode the manifest staging the typed block %q: %w", name, err)
	}
	return UseManifestForTest(encoded)
}
