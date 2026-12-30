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
// pass that writes their nodes. It also creates the five elements that version 19 first writes,
// after the releases before it read them and staged them: the plan_role block, read from
// version 13, check's ci_repo, read from version 14, plan_task's size, read from version 16,
// plan_task's issue, read from version 17, and check's branches, read from version 18, each
// created from version 19. This build reads a document that holds any of them and edits beside
// it, and it writes each into a document that holds none and into no document (api's
// TestTheNewTypesAreReadButNotWrittenBeforeTheirNodePass runs the write routes under the manifest
// of the build at 12, which reads the decision group and creates none of it). This case reads the
// shipped manifest as it is, so it fails when blocks.json moves a since or a creatable_since of
// these elements, or stays at a version below 19, where each write of plan_role, ci_repo, issue
// and branches is refused as an element the build reads but cannot write yet (a build of 18 takes
// a size and writes it as F0 does; TestAVersionReadListsTaskSizeSkillsAndDocs fails there).
func TestThisBuildCreatesTheDecisionGroupAndTheFiveElementsOf19(t *testing.T) {
	t.Parallel()
	version := SchemaVersion()
	decisionGroup := BlockElementVersions{Since: 12, CreatableSince: 15}
	// want is the version from which this build reads each element and the one from which it
	// creates it.
	want := map[Element]BlockElementVersions{
		{Kind: TypedBlockElement, Name: "decision"}:                 decisionGroup,
		{Kind: TypedBlockElement, Name: "reading"}:                  decisionGroup,
		{Kind: AttributeElement, Block: "ask", Name: "shaped"}:      decisionGroup,
		{Kind: TypedBlockElement, Name: "plan_role"}:                {Since: 13, CreatableSince: 19},
		{Kind: AttributeElement, Block: "check", Name: "ci_repo"}:   {Since: 14, CreatableSince: 19},
		{Kind: AttributeElement, Block: "plan_task", Name: "size"}:  {Since: 16, CreatableSince: planTaskSizeCreatableSince},
		{Kind: AttributeElement, Block: "plan_task", Name: "issue"}: {Since: 17, CreatableSince: 19},
		{Kind: AttributeElement, Block: "check", Name: "branches"}:  {Since: 18, CreatableSince: 19},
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
		{"a plan task's size", Element{Kind: AttributeElement, Block: "plan_task", Name: "size"}, question + "\n:::plan_task{#t1 size=\"90\"}\nBuild the parser.\n:::\n"},
		{"a plan task's issue", Element{Kind: AttributeElement, Block: "plan_task", Name: "issue"}, question + "\n" + issueTask},
		{"a check's branches", Element{Kind: AttributeElement, Block: "check", Name: "branches"}, question + "\n:::check{#c1 branches=\"legion/ACME-1-p1\"}\nCheck the part.\n:::\n"},
	} {
		stored, err := Parse(write.markdown)
		if err != nil {
			t.Errorf("this build, at version %d, reading a stored document that holds %s: %v", version, write.what, err)
			continue
		}
		if _, err := ParseForWrite(write.markdown, plain); err != nil {
			t.Errorf("this build, at version %d, adding %s to a document that holds none = %v, want it taken", version, write.what, err)
		}
		if _, err := ParseForWrite(write.markdown, nil); err != nil {
			t.Errorf("this build, at version %d, writing %s into no document = %v, want it taken", version, write.what, err)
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

// The store keeps the version from which the release before creates an element that this build
// holds back, so what this build may create is its own manifest's word.
func TestNoElementIsCreatedSoonerThanThisBuildsManifestSays(t *testing.T) {
	const block, staged, open = "plan_task", "role", "size"
	own := embedded.types[block].Attributes.Get(staged).CreatableSince
	if own <= BuiltSchemaVersion() {
		t.Fatalf("this build of %d creates %s's %s, from %d, so this proves nothing", BuiltSchemaVersion(), block, staged, own)
	}
	var value BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &value); err != nil {
		t.Fatal(err)
	}
	const unknown = "weather"
	changeManifestAttribute(t, &value, block, staged, func(attr *BlockAttributeSchema) { attr.CreatableSince = attr.Since })
	changeManifestAttribute(t, &value, block, open, func(attr *BlockAttributeSchema) { attr.CreatableSince = BuiltSchemaVersion() + 1 })
	for index := range value.Types {
		if value.Types[index].Name == block {
			value.Types[index].Attributes = append(value.Types[index].Attributes, BlockAttribute{
				Name: unknown, BlockAttributeSchema: BlockAttributeSchema{Kind: BlockAttributeString, Since: 2, CreatableSince: 3},
			})
		}
	}

	if err := installStoreManifest(t, value); err != nil {
		t.Fatalf("install the store: %v", err)
	}
	for name, want := range map[string]int{staged: own, open: BuiltSchemaVersion() + 1, unknown: 3} {
		versions, declared := Element{Kind: AttributeElement, Block: block, Name: name}.Versions()
		if !declared || versions.CreatableSince != want {
			t.Errorf("%s's %s is created from %d (declared %t), want %d", block, name, versions.CreatableSince, declared, want)
		}
	}
	var served BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &served); err != nil {
		t.Fatal(err)
	}
	changeManifestAttribute(t, &served, block, staged, func(attr *BlockAttributeSchema) {
		if attr.CreatableSince != own {
			t.Errorf("the served manifest creates %s's %s from %d, want %d", block, staged, attr.CreatableSince, own)
		}
	})
	const plan = ":::plan_task{#build role=\"tester\"}\nBuild it.\n:::\n"
	if _, err := ParseForWrite(plan, nil); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("version %d", own)) {
		t.Errorf("a new plan with a role answers %v, want the refusal that names version %d", err, own)
	}
	stored, err := Parse(plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseForWrite(plan, stored); err != nil {
		t.Errorf("a plan that holds its role already is refused: %v", err)
	}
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

// planTaskSizeCreatableSince is the version from which a build creates plan_task's size: 19, the
// version that writes it, with check's branches.
const planTaskSizeCreatableSince = 19

// A plan task's size is a whole number of minutes from 1 to 10,000, written as a base-10 integer
// (size="90") and held as the number. This build reads it, and reads the form a version-16 build
// of the release before, legion-envoy-v37.0.0 and the build that bridges to it store, the total
// minutes followed by one `m` (size="90m"), as that many minutes; those builds stored any whole
// count, so a count outside 1..10,000 (`0m`, `12000m`, and the plain `12000`) reads as that count.
// Every other spelling is refused in a read, the hours and minutes of legion-envoy-v37.0.0's write
// grammar (`1h30m`, `2h`) among them, since no build stores one. This build, at
// planTaskSizeCreatableSince, creates size: a write takes the plain count alone, refuses the `m`
// form, hours and every other spelling, refuses a count outside 1..10,000 that it sets, and writes
// the plain integer back. The round trips through JSON, Yjs and Markdown write the size. A build
// before the raise writes a size as that release does (TestAStoredPlanTaskSizeIsKeptBeforeTheRaise
// and TestAWriteBeforeTheRaiseSetsASizeAsTheReleaseBeforeWritesIt hold its writes).
func TestPlanTaskSizeIsWholeMinutes(t *testing.T) {
	t.Parallel()
	const lists = " skills=\"[&#x22;developing-ci&#x22;]\" docs=\"[&#x22;README.md&#x22;,&#x22;docs/testing.md&#x22;]\""
	corpus := minutesTestCorpus(t)
	for name, values := range map[string][]string{
		"size":   corpus.Invalid,
		"skills": {"not-json", "[1]", "{}", "[&#x22;skill&#x22;,false]"},
		"docs":   {"not-json", "[1]", "{}"},
	} {
		for _, value := range values {
			if name == "size" {
				// Character references carry a line ending through the directive reader.
				value = escapeDirectiveAttribute(value)
			}
			markdown := ":::plan_task{#task " + name + "=\"" + value + "\"}\nBody.\n:::\n"
			if _, err := Parse(markdown); !errors.Is(err, ErrSchema) {
				t.Errorf("reading %s=%q = %v, want ErrSchema", name, value, err)
			}
		}
	}
	for _, row := range corpus.Valid {
		tree, err := Parse(":::plan_task{#task size=\"" + row.Written + "\"" + lists + "}\nBody.\n:::\n")
		if err != nil {
			t.Fatalf("this build reading size=%q: %v", row.Written, err)
		}
		if got := tree.Children[0].Attrs.Block["size"]; got != row.Minutes {
			t.Errorf("this build reads size=%q as %v (%T), want the number %v", row.Written, got, got, row.Minutes)
		}
	}
	for _, row := range append(slices.Clone(corpus.Stored), corpus.Held...) {
		tree, err := Parse(":::plan_task{#task size=\"" + row.Written + "\"" + lists + "}\nBody.\n:::\n")
		if err != nil {
			t.Fatalf("this build reading the stored size=%q: %v", row.Written, err)
		}
		if got := tree.Children[0].Attrs.Block["size"]; got != row.Minutes {
			t.Errorf("this build reads the stored size=%q as %v (%T), want the number %v", row.Written, got, got, row.Minutes)
		}
	}
	sizeRefusal := `attribute "size" ` + minutesAttributeRule
	plain, err := Parse(":::plan_task{#task}\nBody.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	if size := plain.Children[0].Attrs.Block["size"]; size != nil {
		t.Errorf("omitted size = %#v, want absent", size)
	}
	rendered, err := Render(plain)
	if err != nil || strings.Contains(rendered, "size=") {
		t.Errorf("omitted size rendered as %q: %v", rendered, err)
	}
	empty, err := Parse(":::plan_task{#task skills=\"[]\" docs=\"[]\"}\nBody.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"skills", "docs"} {
		if values, ok := empty.Children[0].Attrs.Block[name].([]string); !ok || len(values) != 0 {
			t.Errorf("empty %s = %#v, want an empty string list", name, empty.Children[0].Attrs.Block[name])
		}
	}

	if version := SchemaVersion(); version < planTaskSizeCreatableSince {
		t.Errorf("this build's manifest is at version %d, below %d, which creates size", version, planTaskSizeCreatableSince)
	}
	for _, row := range corpus.Valid {
		written, minutes := row.Written, row.Minutes
		t.Run(written, func(t *testing.T) {
			tree, err := ParseForWrite(":::plan_task{#task size=\""+written+"\""+lists+"}\nBody.\n:::\n", nil)
			if err != nil {
				t.Fatal(err)
			}
			attrs := tree.Children[0].Attrs.Block
			if attrs["size"] != minutes {
				t.Errorf("size = %v (%T), want numeric minutes %v", attrs["size"], attrs["size"], minutes)
			}
			for name, want := range map[string][]string{
				"skills": {"developing-ci"}, "docs": {"README.md", "docs/testing.md"},
			} {
				got, ok := attrs[name].([]string)
				if !ok || !slices.Equal(got, want) {
					t.Errorf("%s = %#v, want %v", name, attrs[name], want)
				}
			}
			raw, err := tree.JSON()
			if err != nil {
				t.Fatal(err)
			}
			back, err := FromJSON(raw)
			if err != nil || !tree.EqualWithBlockIDs(back) {
				t.Fatalf("metadata JSON round trip: %v", err)
			}
			doc := crdt.New()
			fragment := doc.GetXmlFragment("prosemirror")
			if err := doc.TransactE(func(txn *crdt.Transaction) error {
				return Update(txn, fragment, tree)
			}); err != nil {
				t.Fatal(err)
			}
			read, err := Read(fragment)
			if err != nil || !tree.EqualWithBlockIDs(read) {
				t.Fatalf("metadata Yjs round trip: %v", err)
			}
			rendered, err := Render(read)
			if err != nil {
				t.Fatal(err)
			}
			if spelled := fmt.Sprintf(" size=\"%.0f\" ", minutes); !strings.Contains(rendered, spelled) {
				t.Errorf("rendered %q, want it to spell the size as%s", rendered, spelled)
			}
			back, err = Parse(rendered)
			if err != nil || !tree.Equal(back) || back.Children[0].ID() != "task" {
				t.Fatalf("metadata markdown round trip lost content, attributes or the task id: %v", err)
			}
		})
	}
	for _, row := range append(slices.Clone(corpus.Stored), corpus.Held...) {
		markdown := ":::plan_task{#task size=\"" + row.Written + "\"" + lists + "}\nBody.\n:::\n"
		if _, err := ParseForWrite(markdown, nil); !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), sizeRefusal) {
			t.Errorf("this build writing size=%q into no document = %v, want the refusal saying the size %s", row.Written, err, minutesAttributeRule)
		}
	}
	for _, written := range corpus.Invalid {
		markdown := ":::plan_task{#task size=\"" + escapeDirectiveAttribute(written) + "\"" + lists + "}\nBody.\n:::\n"
		if _, err := ParseForWrite(markdown, nil); !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), sizeRefusal) {
			t.Errorf("this build writing size=%q into no document = %v, want the refusal saying the size %s", written, err, minutesAttributeRule)
		}
	}
}

// This build reads a stored plan task's size in both forms the builds before the raise store: the
// plain count (size="90"), which this build writes, and the count followed by one `m`
// (size="90m"), which the version-16 build, legion-envoy-v37.0.0 and the build that bridges to it
// write. Each reads as the number 90 in the parse of a stored document, in a version's source and
// in the attribute list a block read serves, under this build's own manifest.
func TestThisBuildReadsAStoredSizeInBothForms(t *testing.T) {
	t.Parallel()
	for _, written := range []string{"90", "90m"} {
		t.Run(written, func(t *testing.T) {
			t.Parallel()
			markdown := ":::plan_task{#task size=\"" + written + "\"}\nBody.\n:::\n"
			tree, err := Parse(markdown)
			if err != nil {
				t.Fatalf("this build reading the stored size=%q: %v", written, err)
			}
			if got := tree.Children[0].Attrs.Block["size"]; got != float64(90) {
				t.Errorf("this build reads the stored size=%q as %v (%T), want the number 90", written, got, got)
			}
			blocks, err := VersionSource(markdown)
			if err != nil {
				t.Fatalf("this build reading the version source holding size=%q: %v", written, err)
			}
			found := false
			for _, block := range blocks {
				if block.Typed == nil {
					continue
				}
				for _, attribute := range block.Typed.Attributes {
					if attribute.Name == "size" {
						found = true
						if attribute.Minutes != "90" {
							t.Errorf("the version source lists size=%q as %+v, want the count 90", written, attribute)
						}
					}
				}
			}
			if !found {
				t.Errorf("the version source holding size=%q lists no size: %+v", written, blocks)
			}
		})
	}
}

// sizeWritesRefused is each size a write of the build that creates plan_task's size refuses: a
// unit (90m, 1h30m, 2d), a fraction, a sign, zero and more than 10,000. A build before the raise
// takes 90m, 1h30m and 0 (TestAWriteBeforeTheRaiseSetsASizeAsTheReleaseBeforeWritesIt).
var sizeWritesRefused = []string{"90m", "1h30m", "2d", "1.5", "+5", "-5", "0", "10001"}

// This build creates plan_task's size, so a write that sets or changes one takes it only as a
// base-10 integer from 1 to 10,000, and parses no duration. Each of sizeWritesRefused is refused,
// naming size, wherever a write sets or changes it: markdown into no document, the whole document
// over one whose task holds no size, the whole document over one whose task holds 45, and a
// fragment put into that document. An attribute edit giving the task each of those values, the
// strings as JSON strings and the counts as JSON numbers, is refused naming size too. 10,000 is
// taken by each, held as the number 10,000 and written back as the plain count.
func TestAWriteSetsOrChangesASizeOnlyAsAnIntegerFrom1To10000(t *testing.T) {
	t.Parallel()
	if version := SchemaVersion(); version < planTaskSizeCreatableSince {
		t.Fatalf("this build's manifest is at version %d, below %d, which creates size", version, planTaskSizeCreatableSince)
	}
	task := func(attributes string) string { return ":::plan_task{#task" + attributes + "}\nBody.\n:::\n" }
	sized := func(written string) string { return ` size="` + written + `"` }
	unsized, err := Parse(task(""))
	if err != nil {
		t.Fatal(err)
	}
	held45, err := Parse(task(sized("45")))
	if err != nil {
		t.Fatal(err)
	}
	writes := func(written string) map[string]func() (*Node, error) {
		return map[string]func() (*Node, error){
			"a write into no document": func() (*Node, error) { return ParseForWrite(task(sized(written)), nil) },
			"the whole document over one whose task holds no size": func() (*Node, error) {
				tree, _, err := ParseWritten(task(sized(written)), unsized)
				return tree, err
			},
			"the whole document over one whose task holds 45": func() (*Node, error) {
				tree, _, err := ParseWritten(task(sized(written)), held45)
				return tree, err
			},
			"a fragment put into a document whose task holds 45": func() (*Node, error) {
				return ParseFragmentHolding(":::plan_task{#task"+sized(written)+"}\nNew.\n:::\n", false, NewWriteBudget(), held45)
			},
		}
	}
	sizeRefusal := `typed block "plan_task" attribute "size": attribute "size" ` + minutesAttributeRule
	for _, written := range sizeWritesRefused {
		for what, write := range writes(written) {
			if _, err := write(); !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), sizeRefusal) {
				t.Errorf("%s with size=%q = %v, want ErrSchema ending %q", what, written, err, sizeRefusal)
			}
		}
		// A value that is a JSON number (0, 10001, 1.5, -5) is given as that number, and every other
		// (90m, 1h30m, 2d, +5) as a JSON string.
		var value any = written
		var count float64
		if json.Unmarshal([]byte(written), &count) == nil {
			value = count
		}
		if _, err := SetBlockAttributes(held45, "task", map[string]any{"size": value}); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), `attribute "size" must be`) {
			t.Errorf("an attribute edit giving the task size %#v = %v, want ErrSchema naming size", value, err)
		}
	}
	for what, write := range writes("10000") {
		tree, err := write()
		if err != nil || tree.Children[0].Attrs.Block["size"] != float64(10000) {
			t.Errorf("%s with size=\"10000\" = %v, want it taken, holding the number 10000", what, err)
			continue
		}
		if rendered, err := Render(tree); err != nil || !strings.Contains(rendered, `{#task size="10000"}`) {
			t.Errorf("%s with size=\"10000\" renders %q, %v; want the plain count", what, rendered, err)
		}
	}
	if edited, err := SetBlockAttributes(held45, "task", map[string]any{"size": float64(10000)}); err != nil || edited.Children[0].Attrs.Block["size"] != float64(10000) {
		t.Errorf("an attribute edit giving the task size 10000 = %v, want it taken", err)
	}
}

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
