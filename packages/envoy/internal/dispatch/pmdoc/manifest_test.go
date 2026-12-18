package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// A typed block that an earlier build wrote before one of its attributes existed does not hold
// that attribute. It reads with the attribute's default, as the browser editor reads it, and the
// rendering writes that default. A tree built without the attribute validates and renders the same.
func TestATypedBlockMissingADefaultedAttributeReadsAsItsDefault(t *testing.T) {
	t.Parallel()
	const want = ":::callout{#callout-1 kind=\"note\" title=\"\"}\nBody.\n:::\n"
	tree, err := Parse(":::callout{#callout-1 kind=\"warning\" title=\"Read this\"}\nBody.\n:::\n")
	if err != nil {
		t.Fatalf("parse callout: %v", err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return Update(txn, fragment, tree)
	}); err != nil {
		t.Fatalf("write callout to Yjs: %v", err)
	}
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		callout := fragment.Children()[0].(*crdt.YXmlElement)
		callout.DeleteAttribute(txn, "kind")
		callout.DeleteAttribute(txn, "title")
		return nil
	}); err != nil {
		t.Fatalf("remove the callout's attributes: %v", err)
	}

	read, err := Read(fragment)
	if err != nil {
		t.Fatalf("read a callout without kind and title: %v", err)
	}
	if got := read.Children[0].Attrs.Block; got["kind"] != "note" || got["title"] != "" {
		t.Fatalf("callout attributes = %#v, want kind note and an empty title", got)
	}
	if rendered, err := Render(read); err != nil || rendered != want {
		t.Fatalf("render the read callout = %q, %v; want %q", rendered, err, want)
	}

	built := &Node{Type: "doc", Children: []*Node{{
		Type:     "callout",
		Attrs:    Attrs{BlockID: Some("callout-1")},
		Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Body."}}}},
	}}}
	if err := built.Validate(); err != nil {
		t.Fatalf("validate a callout without kind and title: %v", err)
	}
	if rendered, err := Render(built); err != nil || rendered != want {
		t.Fatalf("render a callout without kind and title = %q, %v; want %q", rendered, err, want)
	}
}

// The manifest names every node and mark of the Proof schema, and this package's node and mark
// sets are the manifest's.
func TestTheManifestNamesEveryNodeAndMarkThisPackageKnows(t *testing.T) {
	t.Parallel()
	wantNodes := []string{
		"blockquote", "bullet_list", "code_block", "doc", "footnote_definition", "footnote_reference",
		"frontmatter", "hardbreak", "heading", "hr", "html", "image", "list_item", "ordered_list",
		"paragraph", "table", "table_cell", "table_header", "table_header_row", "table_row", "text",
	}
	wantMarks := []string{
		"dispatchAsk", "emphasis", "inlineCode", "link", "proofApproved", "proofAuthored",
		"proofComment", "proofFlagged", "proofSuggestion", "strike_through", "strong",
	}
	var manifest struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
		Marks []struct {
			Name string `json:"name"`
		} `json:"marks"`
	}
	if err := json.Unmarshal(SchemaJSON(), &manifest); err != nil {
		t.Fatalf("decode the manifest: %v", err)
	}
	var nodes, marks []string
	for _, node := range manifest.Nodes {
		nodes = append(nodes, node.Name)
	}
	for _, mark := range manifest.Marks {
		marks = append(marks, mark.Name)
	}
	slices.Sort(nodes)
	slices.Sort(marks)
	if !slices.Equal(nodes, wantNodes) {
		t.Errorf("manifest nodes = %v, want %v", nodes, wantNodes)
	}
	if !slices.Equal(marks, wantMarks) {
		t.Errorf("manifest marks = %v, want %v", marks, wantMarks)
	}
	if got := slices.Sorted(maps.Keys(active.Load().nodes)); !slices.Equal(got, wantNodes) {
		t.Errorf("node types = %v, want %v", got, wantNodes)
	}
	if got := slices.Sorted(maps.Keys(active.Load().marks)); !slices.Equal(got, wantMarks) {
		t.Errorf("mark types = %v, want %v", got, wantMarks)
	}
}

func TestTheShippedSchemaCanCreateTaskOwner(t *testing.T) {
	if _, err := ParseForWrite(":::plan_task{#f owner=\"architect\"}\nBody.\n:::\n", nil); err != nil {
		t.Fatalf("the shipped schema cannot create plan_task.owner: %v", err)
	}
}

// planTaskWithoutMerges is a plan task that holds no merges, and planTaskWithMerges is the same
// plan task carrying merges=value.
const planTaskWithoutMerges = ":::plan_task{#a steps=\"implementer\"}\nDo it.\n:::\n"

func planTaskWithMerges(value string) string {
	return ":::plan_task{#a merges=\"" + value + "\" steps=\"implementer\"}\nDo it.\n:::\n"
}

// This build creates plan_task.merges, read from version 11 and created from version 12: a write
// that puts merges into a document that holds none is taken, and so is one that writes a plan task
// carrying it into no document. The build at 11 refuses the first, as
// TestTheAttributeMergesIsUnknownToABuildOneVersionBack shows. This case reads the shipped manifest
// as it is, so it fails when blocks.json creates merges only from a version above its own.
func TestThisBuildCreatesTheTaskMerges(t *testing.T) {
	t.Parallel()
	version := SchemaVersion()
	versions, declared := Element{Kind: AttributeElement, Block: "plan_task", Name: "merges"}.Versions()
	if !declared || versions.CreatableSince > version {
		t.Errorf("attribute merges of plan_task = %+v, %t; want it declared and created from version %d or earlier, this build's", versions, declared, version)
	}
	plain, err := Parse(planTaskWithoutMerges)
	if err != nil {
		t.Fatalf("read a plan task without merges: %v", err)
	}
	for _, value := range []string{"true", "false"} {
		written := planTaskWithMerges(value)
		if _, err := ParseForWrite(written, plain); err != nil {
			t.Errorf("this build, at version %d, adding merges=%q to a document that holds none = %v, want it taken", version, value, err)
		}
		if _, err := ParseForWrite(written, nil); err != nil {
			t.Errorf("this build, at version %d, writing a plan task carrying merges=%q into no document = %v, want it taken", version, value, err)
		}
	}
}

// This build creates the decision and reading blocks, every attribute of decision and an ask's
// shaped, each read from version 12 and created from version 15, the release of the typed-node
// pass that writes their nodes. It reads the plan_role block, read from version 13, check's
// ci_repo, read from version 14, and check's branches, read from version 18, and creates none of
// them: each is created only from the version after this build's. A raise of the version by a
// change that is not an element's writer sets that element's creatable_since to the new version
// plus one, so each raise that writes none of the three keeps them created from the version after
// it. This build reads a document that holds one of them and edits beside it; it writes an element
// of the decision group into a document that holds none, and refuses a write that puts plan_role,
// ci_repo or branches into one, saying it cannot write it yet (api's
// TestTheNewTypesAreReadButNotWrittenBeforeTheirNodePass runs the write routes under the manifest
// of the build at 12, which reads the decision group and creates none of it). This case reads the
// shipped manifest as it is, so it fails when blocks.json moves a since or the decision group's
// numbers, or makes one of the three creatable at or before this build's version.
func TestThisBuildCreatesTheDecisionBlocksAndNotThePlanRoleOrCIRepo(t *testing.T) {
	t.Parallel()
	version := SchemaVersion()
	decisionGroup := BlockElementVersions{Since: 12, CreatableSince: 15}
	// want is the version from which this build reads each element and the one from which it
	// creates it.
	want := map[Element]BlockElementVersions{
		{Kind: TypedBlockElement, Name: "decision"}:                decisionGroup,
		{Kind: TypedBlockElement, Name: "reading"}:                 decisionGroup,
		{Kind: AttributeElement, Block: "ask", Name: "shaped"}:     decisionGroup,
		{Kind: TypedBlockElement, Name: "plan_role"}:               {Since: 13, CreatableSince: version + 1},
		{Kind: AttributeElement, Block: "check", Name: "ci_repo"}:  {Since: 14, CreatableSince: version + 1},
		{Kind: AttributeElement, Block: "check", Name: "branches"}: {Since: 18, CreatableSince: version + 1},
	}
	for _, name := range []string{"uncertainty", "uncertainty_reason", "shaped", "from_ask", "replaced", "decided_by", "kept_by", "kept_text_sum"} {
		want[Element{Kind: AttributeElement, Block: "decision", Name: name}] = decisionGroup
	}
	for element, wanted := range want {
		if versions, declared := element.Versions(); !declared || versions != wanted {
			t.Errorf("%s = %+v, %t; want it read from version %d and created from %d", element, versions, declared, wanted.Since, wanted.CreatableSince)
		}
	}
	const ask = "dispatch://CORE-1/ask/0b6f4c0e-3d1a-4f5e-9a7b-2c8d1e0f3a4b"
	const question = ":::ask{#a1}\nWhich day?\n\n- Friday\n- Monday\n:::\n"
	plain, err := Parse(question)
	if err != nil {
		t.Fatalf("read an ask: %v", err)
	}
	for _, write := range []struct {
		what     string
		element  Element
		markdown string
	}{
		{"a decision carrying its attributes", Element{Kind: TypedBlockElement, Name: "decision"}, question + "\n:::decision{#d1 uncertainty=\"low\" uncertainty_reason=\"Friday is the only free day.\" shaped=\"dispatch://CORE-1/spec#b-r1\" from_ask=\"" + ask + "\" replaced=\"false\"}\nWe chose Friday.\n:::\n"},
		{"a reading at the end of an ask", Element{Kind: TypedBlockElement, Name: "reading"}, "::::ask{#a1}\nWhich day?\n\n- Friday\n- Monday\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::\n"},
		{"an ask's shaped", Element{Kind: AttributeElement, Block: "ask", Name: "shaped"}, ":::ask{#a1 shaped=\"dispatch://CORE-1/spec#b-r1\"}\nWhich day?\n\n- Friday\n- Monday\n:::\n"},
		{"a plan_role", Element{Kind: TypedBlockElement, Name: "plan_role"}, question + "\n:::plan_role{#prober type=\"testing\" model=\"listed-model\"}\n# Prober\n\nProbe the change.\n:::\n"},
		{"a check's ci_repo", Element{Kind: AttributeElement, Block: "check", Name: "ci_repo"}, question + "\n" + checkWithCIRepo},
		{"a check's branches", Element{Kind: AttributeElement, Block: "check", Name: "branches"}, question + "\n:::check{#c1 branches=\"legion/ACME-1-p1\"}\nCheck the part.\n:::\n"},
	} {
		stored, err := Parse(write.markdown)
		if err != nil {
			t.Errorf("this build, at version %d, reading a stored document that holds %s: %v", version, write.what, err)
			continue
		}
		_, err = ParseForWrite(write.markdown, plain)
		if want[write.element].CreatableSince <= version {
			if err != nil {
				t.Errorf("this build, at version %d, adding %s to a document that holds none = %v, want it taken", version, write.what, err)
			}
		} else if refusal := "this Dispatch build reads " + write.element.String() + " but cannot write it yet"; !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
			t.Errorf("this build, at version %d, adding %s to a document that holds none = %v, want ErrSchema saying %q", version, write.what, err, refusal)
		}
		if _, err := ParseForWrite(write.markdown+"\nMore.\n", stored); err != nil {
			t.Errorf("this build, at version %d, writing beside %s in a document that holds it = %v, want it taken", version, write.what, err)
		}
	}
}

// checkWithoutCIRepo is a check CI proves that names no repository, and checkWithCIRepo is the same
// check naming the repository acme/widgets in ci_repo.
const (
	checkWithoutCIRepo = ":::check{#k ci_check=\"go-checks\" negative_control=\"Break the build and watch this fail.\"}\nThe build passes.\n:::\n"
	checkWithCIRepo    = ":::check{#k ci_check=\"go-checks\" ci_repo=\"acme/widgets\" negative_control=\"Break the build and watch this fail.\"}\nThe build passes.\n:::\n"
)

// storeManifestAhead is the manifest a store one version ahead of this build holds: the
// embedded one with its version raised by one and change applied to it. The build installs it
// through Install, which reads it as asOfVersion leaves it, so each case here is a rollback -
// the store migrated by a newer release, the pod carrying the one before it.
func storeManifestAhead(t *testing.T, change func(value *BlockSchema, ahead int)) BlockSchema {
	t.Helper()
	var value BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &value); err != nil {
		t.Fatalf("decode the embedded manifest: %v", err)
	}
	ahead := BuiltSchemaVersion() + 1
	value.Version = ahead
	change(&value, ahead)
	return value
}

// changeManifestAttribute applies change to the schema of the attribute named attribute of
// typed block block, and fails the test where value declares no such attribute.
func changeManifestAttribute(t *testing.T, value *BlockSchema, block, attribute string, change func(*BlockAttributeSchema)) {
	t.Helper()
	for typeIndex := range value.Types {
		if value.Types[typeIndex].Name != block {
			continue
		}
		for attrIndex := range value.Types[typeIndex].Attributes {
			if value.Types[typeIndex].Attributes[attrIndex].Name == attribute {
				change(&value.Types[typeIndex].Attributes[attrIndex].BlockAttributeSchema)
				return
			}
		}
	}
	t.Fatalf("the manifest declares no attribute %q of typed block %q", attribute, block)
}

// installStoreManifest installs value as the server installs what it read from the store, and
// puts this build's own manifest back when the test ends. The manifest is the whole process's
// (active), so a test that calls this runs alone (runsAlone).
func installStoreManifest(t *testing.T, value BlockSchema) error {
	t.Helper()
	runsAlone(t)
	previous := active.Load()
	t.Cleanup(previous.install)
	return Install(value)
}

// runsAlone makes the testing package refuse t as a parallel test, now and later: t.Setenv fails
// a test that has called t.Parallel, or whose parent has, and t.Parallel fails a test that has
// called t.Setenv. Every helper that swaps the process-wide manifest or block schema calls it, so
// a test that swaps either cannot run beside the tests that read it, and cannot restore it out of
// order with another swapper (pmdoctest.UseBlockSchema keeps the same rule). Nothing reads the
// variable.
func runsAlone(t testing.TB) {
	t.Helper()
	t.Setenv("PMDOC_TEST_SWAPS_THE_BLOCK_SCHEMA", "1")
}

// A store whose enum default a newer release moved to a choice it added installs on the build
// before it, at that build's own default for the attribute. The default is a value of the
// attribute like any other, so a default naming a choice this build does not read is one
// validateBlockSchema refuses; refusing it would fail Install, and a failed install at boot
// exits the process (cmd/dispatch's main), which is a crash loop on rollback.
func TestAnEnumDefaultANewerStoreMovedInstallsAsThisBuildsOwn(t *testing.T) {
	const block, attribute, added = "callout", "kind", "banner"
	own := embedded.types[block].Attributes.Get(attribute).Default
	if own == nil {
		t.Fatalf("this build declares no default for attribute %q of typed block %q, so this proves nothing", attribute, block)
	}
	value := storeManifestAhead(t, func(value *BlockSchema, ahead int) {
		changeManifestAttribute(t, value, block, attribute, func(attr *BlockAttributeSchema) {
			attr.Choices = append(slices.Clone(attr.Choices), added)
			attr.ChoiceVersions = maps.Clone(attr.ChoiceVersions)
			if attr.ChoiceVersions == nil {
				attr.ChoiceVersions = map[string]BlockElementVersions{}
			}
			attr.ChoiceVersions[added] = BlockElementVersions{Since: ahead, CreatableSince: ahead}
			attr.Default = added
		})
	})

	if err := installStoreManifest(t, value); err != nil {
		t.Fatalf("install a store that moved the %s default of %s to the choice %q it adds: %v", attribute, block, added, err)
	}
	if got := SchemaVersion(); got != BuiltSchemaVersion() {
		t.Fatalf("SchemaVersion() = %d, want this build's own %d", got, BuiltSchemaVersion())
	}
	installed := active.Load().types[block].Attributes.Get(attribute)
	if slices.Contains(installed.Choices, added) {
		t.Errorf("the installed choices of %s are %v, want the choice %q the newer release adds left out", attribute, installed.Choices, added)
	}
	if installed.Default != own {
		t.Errorf("the installed default of %s is %v, want this build's own %v", attribute, installed.Default, own)
	}
	// What the default decides: a block whose markdown writes no value reads it, so a build
	// that installed a default it cannot name would answer one its own readers refuse.
	read, err := Parse(":::" + block + "{#b-c1}\nBody.\n:::\n")
	if err != nil {
		t.Fatalf("parse a %s that writes no %s: %v", block, attribute, err)
	}
	if got := read.Children[0].Attrs.Block[attribute]; got != own {
		t.Errorf("a %s that writes no %s reads %v, want this build's own default %v", block, attribute, got, own)
	}
}

// A `block[]` attribute this build reads, every target of which names a typed block only a
// newer release declares, is left out of the installed manifest altogether. An empty target set
// means "any block" to CheckBlockPointers, which skips every pointer of such an attribute, so
// keeping it would let this build accept at any block the pointers the newer release holds to a
// type this one cannot even name.
func TestABlockAttributeWhoseTargetsANewerStoreAllAddsIsNotInstalled(t *testing.T) {
	const block, attribute, target = "check", "cites", "fact"
	built := BuiltSchemaVersion()
	value := storeManifestAhead(t, func(value *BlockSchema, ahead int) {
		value.Types = append(slices.Clone(value.Types), BlockTypeSchema{
			Name: target, Content: BlockContentParagraphs, Render: "host",
			Since: ahead, CreatableSince: ahead,
		})
		for index := range value.Types {
			if value.Types[index].Name != block {
				continue
			}
			value.Types[index].Attributes = append(slices.Clone(value.Types[index].Attributes), BlockAttribute{
				Name: attribute,
				BlockAttributeSchema: BlockAttributeSchema{
					Kind: BlockAttributeBlockList, Targets: []string{target},
					Since: built, CreatableSince: built,
				},
			})
		}
	})

	if err := installStoreManifest(t, value); err != nil {
		t.Fatalf("install a store whose %s attribute of %s points only at the %s block it adds: %v", attribute, block, target, err)
	}
	if IsTypedBlock(target) {
		t.Fatalf("this build declares typed block %q, which only the newer release does, so this proves nothing", target)
	}
	if installed, declared := active.Load().types[block].Attributes.Lookup(attribute); declared {
		t.Errorf("the installed %s block declares %s with targets %v: an attribute whose every target is gone points at any block, and must be dropped instead",
			block, attribute, installed.Targets)
	}
	if kinds := LinkKinds(); slices.Contains(kinds, attribute) {
		t.Errorf("the installed link kinds are %v, want %q left out with the attribute that makes it", kinds, attribute)
	}
	// The tree a newer release stored, built here rather than parsed: markdown holding an
	// attribute no installed manifest declares is refused before a tree exists.
	stored := &Node{Type: "doc", Children: []*Node{{
		Type:     block,
		Attrs:    Attrs{BlockID: Some("b-c1"), Block: BlockValues{attribute: "dispatch://CORE-1/spec#b-x"}},
		Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Body."}}}},
	}}}
	if pointers := BlockPointers(stored); len(pointers) != 0 {
		t.Errorf("a %s carrying %s holds the pointers %+v, want none: a pointer with no target is one CheckBlockPointers never checks",
			block, attribute, pointers)
	}
	if err := stored.Validate(); !errors.Is(err, ErrUnknownElement) || !strings.Contains(err.Error(), attribute) {
		t.Errorf("reading a stored %s carrying %s = %v, want ErrUnknownElement naming it", block, attribute, err)
	}
}

// An enum attribute this build reads, every choice of which only a newer release declares, is
// left out of the installed manifest altogether, as the block[] attribute above is. Its choices
// filtered to the ones this build reads are none, and an enum with no choice is one
// validateAttributeSchema refuses: Install would fail, and a failed install at boot exits the
// process (cmd/dispatch's main), which is a crash loop on rollback.
func TestAnEnumAttributeWhoseChoicesANewerStoreAllAddsIsNotInstalled(t *testing.T) {
	const block, attribute, choice = "check", "tone", "urgent"
	if _, declared := embedded.types[block].Attributes.Lookup(attribute); declared {
		t.Fatalf("this build declares attribute %q of typed block %q, which only the newer release does, so this proves nothing", attribute, block)
	}
	built := BuiltSchemaVersion()
	value := storeManifestAhead(t, func(value *BlockSchema, ahead int) {
		for index := range value.Types {
			if value.Types[index].Name != block {
				continue
			}
			value.Types[index].Attributes = append(slices.Clone(value.Types[index].Attributes), BlockAttribute{
				Name: attribute,
				BlockAttributeSchema: BlockAttributeSchema{
					Kind: BlockAttributeEnum, Choices: []string{choice},
					ChoiceVersions: map[string]BlockElementVersions{choice: {Since: ahead, CreatableSince: ahead}},
					Since:          built, CreatableSince: built,
				},
			})
		}
	})

	if err := installStoreManifest(t, value); err != nil {
		t.Fatalf("install a store whose %s attribute of %s holds only the choice %q it adds: %v", attribute, block, choice, err)
	}
	if installed, declared := active.Load().types[block].Attributes.Lookup(attribute); declared {
		t.Errorf("the installed %s block declares %s with the choices %v: an enum whose every choice is gone can hold no value this build reads, and must be dropped instead",
			block, attribute, installed.Choices)
	}
	stored := &Node{Type: "doc", Children: []*Node{{
		Type:     block,
		Attrs:    Attrs{BlockID: Some("b-c1"), Block: BlockValues{attribute: choice}},
		Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Body."}}}},
	}}}
	if err := stored.Validate(); !errors.Is(err, ErrUnknownElement) || !strings.Contains(err.Error(), attribute) {
		t.Errorf("reading a stored %s carrying %s = %v, want ErrUnknownElement naming it", block, attribute, err)
	}
}

// planTaskSizeCreatableSince is the version from which a build creates plan_task's size: the
// version that creates check's branches, which no build of this manifest reaches.
const planTaskSizeCreatableSince = 19

// A manifest compiles from its own words alone: init compiles the embedded one before any manifest
// is installed, and Install compiles the store's while another is installed. A `minutes` default
// no document can hold (heldMinutesValue) is refused as the writer refuses such a value
// (heldMinutesRefusal), whichever manifest is installed and whether one is, so with none installed
// the compile answers that refusal, the message init panics with on such an embedded manifest,
// and reads no installed manifest. It fails where the check of the default asks the installed
// manifest whether this build creates the attribute: with none installed, that read panics.
func TestAManifestCompiledWithNoneInstalledRefusesAMinutesDefaultNoDocumentHolds(t *testing.T) {
	runsAlone(t)
	previous := active.Load()
	t.Cleanup(previous.install)
	var value BlockSchema
	if err := json.Unmarshal(blockSchemaJSON, &value); err != nil {
		t.Fatal(err)
	}
	changeManifestAttribute(t, &value, "plan_task", "size", func(attr *BlockAttributeSchema) { attr.Default = float64(-1) })
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`invalid: type "plan_task" attribute "size" default: %v`, heldMinutesRefusal("size"))
	active.Store(nil)
	defer func() {
		if panicked := recover(); panicked != nil {
			t.Fatalf("compiling a manifest whose plan_task size defaults to -1 with no manifest installed panicked: %v; want the refusal %q, so that init panics with %q", panicked, want, "pmdoc: embedded block schema: "+want)
		}
	}()
	if _, err := compileManifest(raw); err == nil || err.Error() != want {
		t.Fatalf("compiling a manifest whose plan_task size defaults to -1 with no manifest installed = %v; want %q", err, want)
	}
}

// releaseBeforeSizes is each size a write of the version-16 build of the release before
// (legion-envoy-v37.0.0) takes, in its grammar of whole hours and minutes, and the minutes it
// stores (its minutes-attribute-values.json, "valid"), with the plain count this build's own
// renderings and the build that creates size write.
var releaseBeforeSizes = []struct {
	written string
	minutes float64
}{
	{"45m", 45}, {"2h", 120}, {"1h30m", 90}, {"0m", 0}, {"0h", 0}, {"0001h090m", 150},
	{"9007199254740991m", 9007199254740991}, {"150119987579016h31m", 9007199254740991},
	{"90", 90}, {"0", 0},
}

// releaseBeforeRefusedSizes is each size that build's write refuses (its "invalid" rows, but
// "45", the plain count this build takes), with spellings no build takes.
var releaseBeforeRefusedSizes = []string{
	"1d", "1d2h", "", " ", "1.5h", "0.5m", "-1m", "+1h", "1H", "1m2h", "1h 30m", "45m\n", "NaNm",
	"Infinitym", "1e2m", "9007199254740992m", "150119987579017h", "150119987579016h32m",
	"999999999999999999999999m", "30s", "90mm", "90 m", "m", "h", "90M", "-5", "1.5",
}

// Until the raise that creates plan_task's size (planTaskSizeCreatableSince), this build writes a
// size as the version-16 build of the release before writes one, which every build serving the
// store beside it reads: it takes a size in that build's grammar, whole hours, whole minutes or
// both, any whole count (45m, 2h, 1h30m, 0m), or as the plain count (90); it sets and changes one
// through every write - markdown into no document, the whole document over one that holds sizes, a
// fragment written into it, an attribute edit and Update - and writes it as its count followed by
// one `m`. It refuses every other spelling, as that build does, and an attribute edit giving a
// value no document holds (-1, 1.5, the string "90m", 2^53) in that build's words.
func TestAWriteBeforeTheRaiseSetsASizeAsTheReleaseBeforeWritesIt(t *testing.T) {
	// Not parallel: TestAStoredPlanTaskSizeIsKeptBeforeTheRaise makes the process create what the
	// manifest stages (CreateStagedForTest), which this test must not run beside.
	if !bridgesMinutes(Element{Kind: AttributeElement, Block: "plan_task", Name: "size"}) {
		t.Fatal("this build creates plan_task's size")
	}
	plan := func(task, other string) string {
		return ":::plan_task{#task" + task + "}\nBody.\n:::\n\n:::plan_task{#other" + other + "}\nMore.\n:::\n"
	}
	sized := func(written string) string { return ` size="` + escapeDirectiveAttribute(written) + `"` }
	live, err := Parse(plan(` size="7m"`, ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range releaseBeforeSizes {
		storedForm := fmt.Sprintf(`size="%.0fm"`, row.minutes)
		holds := func(what string, tree *Node, id string, err error) {
			t.Helper()
			var block *Node
			if err == nil {
				Walk(tree, func(node *Node) bool {
					if block == nil && node.ID() == id {
						block = node
					}
					return block == nil
				})
			}
			if block == nil || block.Attrs.Block["size"] != row.minutes {
				t.Errorf("%s with size=%q = %v; want block %s taken, holding %v", what, row.written, err, id, row.minutes)
				return
			}
			if rendered, err := Render(tree); err != nil || !strings.Contains(rendered, "{#"+id+" "+storedForm+"}") {
				t.Errorf("%s with size=%q renders %q, %v; want block %s written with %s", what, row.written, rendered, err, id, storedForm)
			}
		}
		written, err := ParseForWrite(plan(sized(row.written), ""), nil)
		holds("a write into no document", written, "task", err)
		changed, err := ParseForWrite(plan(sized(row.written), ""), live)
		holds("the whole document over one whose task holds 7, changing it", changed, "task", err)
		beside, err := ParseForWrite(plan(` size="7m"`, sized(row.written)), live)
		holds("the whole document over one whose task holds 7, giving the other task a size", beside, "other", err)
		inserted, err := ParseFragmentHolding(":::plan_task{#new"+sized(row.written)+"}\nNew.\n:::\n", false, NewWriteBudget(), live)
		holds("a fragment beside a task of size 7", inserted, "new", err)
		edited, err := SetBlockAttributes(live, "other", map[string]any{"size": row.minutes})
		holds("an attribute edit of the other task", edited, "other", err)
		seeded := crdt.New()
		fragment := seeded.GetXmlFragment("prosemirror")
		if err := seeded.TransactE(func(txn *crdt.Transaction) error { return UpdateHolding(txn, fragment, live, live) }); err != nil {
			t.Fatalf("seeding a document holding size 7: %v", err)
		}
		moved := cloneNode(live)
		moved.Children[0].Attrs.Block["size"] = row.minutes
		err = seeded.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, moved) })
		holds("the Update changing size 7", moved, "task", err)
	}
	const spelling = `attribute "size" must be a whole number of minutes, written in whole hours and minutes (45m, 2h or 1h30m) or as the number of minutes (90)`
	for _, written := range releaseBeforeRefusedSizes {
		if _, err := ParseForWrite(plan(sized(written), ""), live); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), spelling) {
			t.Errorf("the write of size=%q = %v, want ErrSchema saying %q", written, err, spelling)
		}
	}
	const held = `attribute "size" must be a non-negative safe whole number of minutes`
	for _, value := range []any{float64(-1), 1.5, "90m", float64(1 << 53)} {
		if _, err := SetBlockAttributes(live, "other", map[string]any{"size": value}); !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), held) {
			t.Errorf("an attribute edit giving the other task size %#v = %v, want ErrSchema ending %q", value, err, held)
		}
	}
}
