//go:build testhooks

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

// A newer build creates an element this build reads but may not create yet. This build reads a
// document holding it, from the live tree or from stored markdown, and edits around it. No write
// of this build creates one: markdown written in whole or in part, a retype, or a tree written
// over a document that does not hold the element. Each refusal tells the writer what to do. A tree
// written over an empty document as content a stored version already holds (a rebuild's seed)
// creates nothing, so it is written.
func TestAnElementThisBuildReadsButCannotCreateIsReadAndNeverCreated(t *testing.T) {
	const markdown = ":::future{#future-1}\nBody.\n:::\n"
	shipped := SchemaVersion()
	// The build that stages future without creating it reads it from the version above the shipped
	// manifest and creates it from the one after that (UseStagedBlockForTest), which the refusal names.
	instruction := fmt.Sprintf("Remove it from your markdown, or write it again once Dispatch serves block schema version %d, the version that creates it", shipped+2)
	refusesFuture := func(t *testing.T, what string, err error) {
		t.Helper()
		if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), `typed block "future"`) || !strings.Contains(err.Error(), instruction) {
			t.Fatalf("%s: error = %v, want ErrSchema naming typed block \"future\" and saying %q", what, err, instruction)
		}
	}

	// The build that stages future reads one version above the shipped manifest, so it also creates
	// each element the shipped manifest reads and creates only from that version. Its R where future
	// is not creatable is so the R of the shipped manifest with its version raised by one, which
	// future, read only, leaves as it is.
	restoreRaised, err := UseManifestForTest(manifestAheadForTest(t, func(*BlockSchema, int) {}))
	if err != nil {
		t.Fatalf("install the shipped manifest raised to version %d: %v", shipped+1, err)
	}
	raisedCreatable := SchemaCreatable()
	restoreRaised()
	restoreCreatable, err := UseStagedBlockForTest("future", true)
	if err != nil {
		t.Fatalf("stage the future block as creatable: %v", err)
	}
	t.Cleanup(restoreCreatable)
	if got, want := SchemaCreatable(), shipped+1; got != want {
		t.Fatalf("SchemaCreatable() where future is creatable = %d, want %d", got, want)
	}
	written, err := ParseForWrite(markdown, nil)
	if err != nil {
		t.Fatalf("a build that creates future writes it: %v", err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return Update(txn, fragment, written)
	}); err != nil {
		t.Fatalf("a build that creates future stores it: %v", err)
	}

	restoreUncreatable, err := UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatalf("stage the future block as not creatable: %v", err)
	}
	t.Cleanup(restoreUncreatable)
	if got, want := SchemaVersion(), shipped+1; got != want {
		t.Fatalf("SchemaVersion() = %d, want %d", got, want)
	}
	if got := SchemaCreatable(); got != raisedCreatable {
		t.Fatalf("SchemaCreatable() where future is not creatable = %d, want the shipped manifest's raised to version %d, %d", got, shipped+1, raisedCreatable)
	}
	versions, declared := Element{Kind: TypedBlockElement, Name: "future"}.Versions()
	if !declared || versions != (BlockElementVersions{Since: shipped + 1, CreatableSince: shipped + 2}) {
		t.Fatalf("future versions = %+v, %t; want since %d, creatable_since %d", versions, declared, shipped+1, shipped+2)
	}
	read, err := Read(fragment)
	if err != nil {
		t.Fatalf("read a stored tree holding future: %v", err)
	}
	if rendered, err := Render(read); err != nil || rendered != markdown {
		t.Fatalf("render a stored tree holding future = %q, %v; want %q", rendered, err, markdown)
	}
	if _, err := Parse(markdown); err != nil {
		t.Fatalf("read stored markdown holding future: %v", err)
	}
	if _, err := ParseForWrite(markdown+"\nMore.\n", read); err != nil {
		t.Fatalf("rewrite a document that holds future already: %v", err)
	}

	_, err = ParseForWrite(markdown, nil)
	refusesFuture(t, "write markdown holding future", err)
	_, err = ParseFragment(markdown, NewWriteBudget())
	refusesFuture(t, "write a fragment holding future", err)
	plain, err := Parse("Question?\n")
	if err != nil {
		t.Fatalf("parse a paragraph: %v", err)
	}
	_, err = RetypeBlock(plain, plain.Children[0].ID(), "future", nil)
	refusesFuture(t, "retype a paragraph as future", err)
	empty := crdt.New()
	emptyFragment := empty.GetXmlFragment("prosemirror")
	err = empty.TransactE(func(txn *crdt.Transaction) error {
		return Update(txn, emptyFragment, read)
	})
	refusesFuture(t, "write a tree holding future over a document without it", err)
	reseeded := crdt.New()
	reseededFragment := reseeded.GetXmlFragment("prosemirror")
	if err := reseeded.TransactE(func(txn *crdt.Transaction) error {
		return UpdateHolding(txn, reseededFragment, read, read)
	}); err != nil {
		t.Fatalf("seed an empty document with a stored tree holding future: %v", err)
	}
	if seeded, err := Read(reseededFragment); err != nil {
		t.Fatalf("read the seeded document: %v", err)
	} else if rendered, err := Render(seeded); err != nil || rendered != markdown {
		t.Fatalf("the seeded document renders %q (%v), want the stored %q", rendered, err, markdown)
	}
}

// DocumentSince is the highest since among the declared elements the stored text needs.
// LiveDocumentSince also counts node attributes a client needs to represent the live document.
// A document of version 1 elements is 1, one that also holds an element the staged manifest reads
// from its own version is that version, and no document is 0. An undeclared element counts for nothing.
func TestDocumentSinceIsTheHighestSinceTheDocumentHolds(t *testing.T) {
	restore, err := UseStagedBlockForTest("future", true)
	if err != nil {
		t.Fatalf("stage the future block as creatable: %v", err)
	}
	t.Cleanup(restore)
	plain := synthDoc(paragraph("Question?"))
	future := synthDoc(paragraph("Question?"), &Node{Type: "future", Attrs: Attrs{BlockID: Some("future-1")}, Children: []*Node{paragraph("Body.")}})
	unknown := &Node{Type: "doc", Children: []*Node{{Type: "paragraph"}, {Type: "unknown_node"}}}
	for _, c := range []struct {
		name string
		doc  *Node
		want int
	}{
		{name: "no document", doc: nil, want: 0},
		{name: "a paragraph", doc: plain, want: 1},
		{name: "a paragraph and a future block", doc: future, want: SchemaVersion()},
		{name: "a paragraph and an undeclared node", doc: unknown, want: 1},
	} {
		if got := DocumentSince(c.doc); got != c.want {
			t.Errorf("DocumentSince(%s) = %d, want %d", c.name, got, c.want)
		}
	}
}

const (
	linkedImageMarkdown = "[![x](i.png \"t\")](https://u.com \"lt\")\n"
	plainImageMarkdown  = "![x](i.png \"t\")\n"
)

func manifestWithImageAttributes(t *testing.T, change func(held map[string]BlockElementVersions) map[string]BlockElementVersions) []byte {
	t.Helper()
	var value BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &value); err != nil {
		t.Fatalf("decode the manifest SchemaJSON serves: %v", err)
	}
	index := slices.IndexFunc(value.Nodes, func(node BlockSchemaNode) bool { return node.Name == "image" })
	if index < 0 {
		t.Fatal("the manifest declares no image node")
	}
	value.Nodes[index].AttributeVersions = change(maps.Clone(value.Nodes[index].AttributeVersions))
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the manifest with the image's attributes changed: %v", err)
	}
	return encoded
}

//nolint:paralleltest // it installs the process-wide manifest as of the version before.
func TestTheImagesLinkAndLinkTitleAreNodeAttributesReadAndCreatedAtN(t *testing.T) {
	const raises = 26
	for _, name := range []string{"link", "linkTitle"} {
		attribute := Element{Kind: NodeAttributeElement, Block: "image", Name: name}
		if versions, declared := attribute.Versions(); !declared || versions != (BlockElementVersions{Since: raises, CreatableSince: raises}) {
			t.Errorf("%s = %+v, %t; want it declared, read and created from version %d", attribute, versions, declared, raises)
		}
		if got, want := attribute.String(), `node attribute "image.`+name+`"`; got != want {
			t.Errorf("the image's %s is named %q, want %q", name, got, want)
		}
	}
	if versions, declared := (Element{Kind: NodeElement, Name: "image"}).Versions(); !declared || versions != (BlockElementVersions{Since: 1, CreatableSince: 1}) {
		t.Errorf("node image = %+v, %t; want it read and created from version 1, as before its link", versions, declared)
	}
	if got := SchemaVersion(); got != raises {
		t.Errorf("SchemaVersion() = %d, want %d", got, raises)
	}
	branches, declared := Element{Kind: AttributeElement, Block: "check", Name: "branches"}.Versions()
	if !declared {
		t.Fatal("this build declares no check branches")
	}
	if got := SchemaCreatable(); got != branches.Since {
		t.Errorf("SchemaCreatable() = %d, want %d, the since of check's branches: it leaves out the image's link, which this build creates from %d", got, branches.Since, raises)
	}
	linked, err := ParseForWrite(linkedImageMarkdown, nil)
	if err != nil {
		t.Fatalf("this build writes a linked image into no document: %v", err)
	}
	plain, err := ParseForWrite(plainImageMarkdown, nil)
	if err != nil {
		t.Fatalf("this build writes a plain image: %v", err)
	}
	none := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{
		Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("i.png"), Alt: Some("x"), Title: Null[string](), Link: Some(""), LinkTitle: Some("")}},
	}}}}}
	for _, c := range []struct {
		name string
		doc  *Node
		want int
	}{
		{name: "a linked image", doc: linked, want: raises},
		{name: "a plain image", doc: plain, want: 1},
		{name: "an image whose link and link title are the editor's empty strings", doc: none, want: 1},
	} {
		if got := LiveDocumentSince(c.doc); got != c.want {
			t.Errorf("LiveDocumentSince(%s) = %d, want %d", c.name, got, c.want)
		}
		if got := DocumentSince(c.doc); got != 1 {
			t.Errorf("DocumentSince(%s) = %d, want 1: a build that knows no image link reads the text", c.name, got)
		}
	}

	restore, err := UseManifestForTest(manifestAsOf(t, raises-1))
	if err != nil {
		t.Fatalf("install the manifest as of version %d: %v", raises-1, err)
	}
	t.Cleanup(restore)
	if versions, declared := (Element{Kind: NodeAttributeElement, Block: "image", Name: "link"}).Versions(); declared {
		t.Errorf("a build at version %d declares the image's link at %+v, which version %d adds", raises-1, versions, raises)
	}
	if got := SchemaCreatable(); got != branches.Since {
		t.Errorf("a build at version %d creates up to %d, want %d as this build does, which adds the image's link alone", raises-1, got, branches.Since)
	}
	if got := LiveDocumentSince(linked); got != 1 {
		t.Errorf("a build at version %d: LiveDocumentSince(a linked image) = %d, want 1: it declares no image attribute", raises-1, got)
	}
	restore()
}

// A node's attribute counts toward the creatable version where this build creates it. A picture's
// link and link title are left out whether it creates them or not, and no other attribute of an
// image is.
//
//nolint:paralleltest // it installs the process-wide manifest.
func TestANodeAttributeCountsTowardTheCreatableVersionWhereCreatedButForAPicturesLink(t *testing.T) {
	version := SchemaVersion()
	branches, declared := Element{Kind: AttributeElement, Block: "check", Name: "branches"}.Versions()
	if !declared || branches.Since >= version || branches.CreatableSince > version {
		t.Fatalf("check branches = %+v, %t; want it declared, read before version %d and created by it", branches, declared, version)
	}
	held, err := ParseForWrite(linkedImageMarkdown, nil)
	if err != nil {
		t.Fatalf("this build writes a linked image: %v", err)
	}
	for _, c := range []struct {
		name      string
		change    func(map[string]BlockElementVersions) map[string]BlockElementVersions
		creatable int
		refused   bool
	}{
		{name: "the image gives no attribute versions", creatable: branches.Since, change: func(map[string]BlockElementVersions) map[string]BlockElementVersions { return nil }},
		{name: "the image's link and link title are created from this version", creatable: branches.Since, change: func(held map[string]BlockElementVersions) map[string]BlockElementVersions { return held }},
		{name: "the image's link and link title are created from the next version", creatable: branches.Since, refused: true, change: func(held map[string]BlockElementVersions) map[string]BlockElementVersions {
			for name := range held {
				held[name] = BlockElementVersions{Since: version, CreatableSince: version + 1}
			}
			return held
		}},
		{name: "another attribute of the image is created from this version", creatable: version, change: func(held map[string]BlockElementVersions) map[string]BlockElementVersions {
			held["width"] = BlockElementVersions{Since: version, CreatableSince: version}
			return held
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			restore, err := UseManifestForTest(manifestWithImageAttributes(t, c.change))
			if err != nil {
				t.Fatalf("install the manifest: %v", err)
			}
			t.Cleanup(restore)
			if got := SchemaCreatable(); got != c.creatable {
				t.Errorf("SchemaCreatable() = %d, want %d", got, c.creatable)
			}
			if _, err := ParseForWrite(plainImageMarkdown, nil); err != nil {
				t.Errorf("a write of a plain image = %v, want it taken", err)
			}
			_, err = ParseForWrite(linkedImageMarkdown, nil)
			refusal := "this Dispatch build reads " + (Element{Kind: NodeAttributeElement, Block: "image", Name: "link"}).String() + " but cannot write it yet"
			if c.refused && (!errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal)) {
				t.Errorf("a write of a linked image into no document = %v, want ErrSchema saying %q", err, refusal)
			}
			if !c.refused && err != nil {
				t.Errorf("a write of a linked image into no document = %v, want it taken", err)
			}
			if _, err := ParseForWrite(linkedImageMarkdown+"\nMore.\n", held); err != nil {
				t.Errorf("a write into a document that holds the linked image already = %v, want it taken", err)
			}
			restore()
		})
	}
	readLater := manifestWithImageAttributes(t, func(held map[string]BlockElementVersions) map[string]BlockElementVersions {
		held["link"] = BlockElementVersions{Since: version + 1, CreatableSince: version + 1}
		return held
	})
	if _, err := compileManifest(readLater); err == nil || !strings.Contains(err.Error(), `node attribute "image.link" has since`) {
		t.Errorf("a manifest reading the image's link after its own version compiles with %v, want it refused naming the attribute", err)
	}
}

//nolint:paralleltest // it installs a store's manifest one version below this build's as the process-wide manifest (installStoreManifest).
func TestAStoreBelowThisBuildInstallsTheNodeAttributesOfItsVersion(t *testing.T) {
	built := BuiltSchemaVersion()
	var value BlockSchema
	if err := json.Unmarshal(manifestAsOf(t, built-1), &value); err != nil {
		t.Fatalf("decode the manifest as of version %d: %v", built-1, err)
	}
	if err := installStoreManifest(t, value); err != nil {
		t.Fatalf("install a store at version %d: %v", built-1, err)
	}
	if got := SchemaVersion(); got != built-1 {
		t.Errorf("SchemaVersion() over a store at version %d = %d, want %d", built-1, got, built-1)
	}
	if versions, declared := (Element{Kind: NodeAttributeElement, Block: "image", Name: "link"}).Versions(); declared {
		t.Errorf("a store at version %d installs the image's link at %+v, which this build reads from %d", built-1, versions, built)
	}
	if _, declared := (Element{Kind: NodeElement, Name: "image"}).Versions(); !declared {
		t.Error("a store below this build installs no image node")
	}
}

// AdmitDeclared admits a stored version by the schema version it declares: no declaration (0),
// this build's own version and every version below it are admitted, whatever the text holds, and a
// declaration above it is refused as an element this build does not know, naming both versions.
// Where the version's text holds such an element, the refusal names it first, in the words and
// with the elements its parse refuses it with (UnknownElements); where the text holds none, the
// refusal names the versions alone. The refusal is the installed manifest's, so a build installed
// at an earlier version refuses what this one reads.
//
//nolint:paralleltest // it installs an earlier manifest (pmdoc.UseManifestForTest), a package variable.
func TestAdmitDeclared(t *testing.T) {
	reads := SchemaVersion()
	const known = "# Known\n\nWords this build reads.\n"
	const unknown = ":::plan_task{#a nosuch=\"x\"}\nWords.\n:::\n"
	_, parsed := ParseRendering(unknown)
	if !errors.Is(parsed, ErrUnknownElement) {
		t.Fatalf("ParseRendering of a plan task with an undeclared attribute = %v, want ErrUnknownElement", parsed)
	}
	for _, declared := range []int{0, 1, reads - 1, reads} {
		for _, text := range []string{known, unknown} {
			if err := AdmitDeclared(declared, text); err != nil {
				t.Errorf("AdmitDeclared(%d, %q) under schema version %d = %v, want nil", declared, text, reads, err)
			}
		}
	}
	versionsOnly := fmt.Sprintf("the version declares schema version %d, and this build reads schema version %d and below", reads+1, reads)
	refused := AdmitDeclared(reads+1, known)
	if !errors.Is(refused, ErrUnknownElement) || !errors.Is(refused, ErrSchema) {
		t.Fatalf("AdmitDeclared(%d, known text) under schema version %d = %v, want ErrUnknownElement and ErrSchema", reads+1, reads, refused)
	}
	if !strings.HasSuffix(refused.Error(), versionsOnly) || len(UnknownElements(refused)) != 0 {
		t.Errorf("AdmitDeclared(%d, known text) = %q naming elements %v, want the versions alone: %q", reads+1, refused, UnknownElements(refused), versionsOnly)
	}
	named := AdmitDeclared(reads+1, unknown)
	if !errors.Is(named, ErrUnknownElement) || !errors.Is(named, ErrSchema) {
		t.Fatalf("AdmitDeclared(%d, a text holding an undeclared attribute) = %v, want ErrUnknownElement and ErrSchema", reads+1, named)
	}
	if want := parsed.Error() + "; " + versionsOnly; named.Error() != want {
		t.Errorf("AdmitDeclared(%d, a text holding an undeclared attribute) = %q, want the parse's refusal, then the versions: %q", reads+1, named, want)
	}
	if got, want := UnknownElements(named), UnknownElements(parsed); !slices.Equal(got, want) || len(want) == 0 {
		t.Errorf("AdmitDeclared names the elements %v, want the parse's %v", got, want)
	}
	restore, err := UseManifestForTest(manifestAsOf(t, reads-1))
	if err != nil {
		t.Fatalf("install the manifest at version %d: %v", reads-1, err)
	}
	defer restore()
	if err := AdmitDeclared(reads, known); !errors.Is(err, ErrUnknownElement) {
		t.Errorf("AdmitDeclared(%d) under the manifest at version %d = %v, want ErrUnknownElement", reads, reads-1, err)
	}
	if err := AdmitDeclared(reads-1, known); err != nil {
		t.Errorf("AdmitDeclared(%d) under the manifest at version %d = %v, want nil", reads-1, reads-1, err)
	}
}

// manifestAsOf is the embedded manifest as the build of an earlier release read it
// (ManifestAsOfForTest), failing t where it cannot be built.
func manifestAsOf(t *testing.T, version int) []byte {
	t.Helper()
	encoded, err := ManifestAsOfForTest(version)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// The manifest as of an earlier version drops a choice that version does not read together with
// its versions, as asOfVersion does: compileManifest refuses versions given to a name that is not
// one of the attribute's choices, so a manifest that kept them would be no build's.
//
//nolint:paralleltest // it installs the process-wide schema that ManifestAsOfForTest reads.
func TestTheManifestAsOfAnEarlierVersionDropsALaterChoiceAndItsVersions(t *testing.T) {
	built := BuiltSchemaVersion()
	var value BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &value); err != nil {
		t.Fatal(err)
	}
	value.Version = built + 1
	for index := range value.Types {
		if value.Types[index].Name != "ask" {
			continue
		}
		for attrIndex := range value.Types[index].Attributes {
			attr := &value.Types[index].Attributes[attrIndex]
			if attr.Name != "urgency" {
				continue
			}
			attr.Choices = append(slices.Clone(attr.Choices), "critical")
			attr.ChoiceVersions = maps.Clone(attr.ChoiceVersions)
			if attr.ChoiceVersions == nil {
				attr.ChoiceVersions = map[string]BlockElementVersions{}
			}
			attr.ChoiceVersions["critical"] = BlockElementVersions{Since: built + 1, CreatableSince: built + 2}
		}
	}
	restore, err := SetBlockSchemaForTest(value)
	if err != nil {
		t.Fatalf("install a schema whose ask urgency reads critical from version %d: %v", built+1, err)
	}
	t.Cleanup(restore)
	encoded := manifestAsOf(t, built)
	restoreManifest, err := UseManifestForTest(encoded)
	if err != nil {
		t.Fatalf("the manifest as of version %d is no build's: %v", built, err)
	}
	restoreManifest()
	var asOf BlockSchema
	if err := json.Unmarshal(encoded, &asOf); err != nil {
		t.Fatal(err)
	}
	for _, typ := range asOf.Types {
		if urgency, declared := typ.Attributes.Lookup("urgency"); typ.Name == "ask" && declared {
			if _, held := urgency.ChoiceVersions["critical"]; slices.Contains(urgency.Choices, "critical") || held {
				t.Errorf("ask urgency as of version %d = choices %v, versions %v; want neither to hold critical", built, urgency.Choices, urgency.ChoiceVersions)
			}
		}
	}
}

// The typed blocks manifest version 3 added are staged by their numbers: a build at version 2,
// whose manifest is this one as of that version, does not declare them. That is a build of a
// release before the first one that shipped them: the three blocks ship from legion-envoy-v29.1.0
// at manifest version 3, so the releases from it on declare all three, and legion-envoy-v29.0.0,
// at manifest version 2, is the shape this models. Such a build creates none of them - a write
// naming one is refused - and a stored document holding one reads as an element it does not know
// (ErrUnknownElement), which the document service answers 409 DOC_NEWER_CONTENT for rather than
// repairing or rebuilding the document. The name says "this version" from when version 3 was the
// manifest's; the Verification document's check names the row, so it keeps its name, and the
// later additions each have a row of their own
// (TestTheAttributeVersionFourAddsIsUnknownToABuildAtVersionThree,
// TestTheAttributeVersionFiveAddsIsUnknownToABuildAtVersionFour,
// TestTheCheckMarksAreReadAtNAndWrittenFromNPlusOne,
// TestTheTaskParentIsReadAtNAndWrittenFromNPlusOne,
// TestTheTaskOwnerIsReadAtNAndWrittenFromNPlusOne,
// TestTheAttributeMergesIsUnknownToABuildOneVersionBack,
// TestThePlanRoleIsReadAtNAndCreatedFromALaterVersion,
// TestTheAttributeCIRepoIsUnknownToABuildOneVersionBack,
// TestCheckBranchesAreReadAtNAndCreatedFromALaterVersion,
// TestTheImagesLinkAndLinkTitleAreNodeAttributesReadAndCreatedAtN).
func TestTheTypedBlocksThisVersionAddsAreUnknownToABuildAtTheVersionBefore(t *testing.T) {
	const adds = 3
	added := []string{"requirement", "plan_task", "check"}
	for _, name := range added {
		versions, declared := Element{Kind: TypedBlockElement, Name: name}.Versions()
		if !declared || versions.Since != adds {
			t.Fatalf("typed block %q = %+v, %t; want since %d, the version that adds it", name, versions, declared, adds)
		}
	}
	markdown := func(name string) string {
		return ":::" + name + "{#b-" + name + "}\nBody.\n:::\n"
	}
	stored, err := Parse(markdown("requirement") + "\n" + markdown("plan_task") + "\n" + markdown("check"))
	if err != nil {
		t.Fatalf("this build reads a document holding the blocks it adds: %v", err)
	}
	for _, name := range added {
		if _, err := ParseForWrite(markdown(name), nil); err != nil {
			t.Fatalf("this build writes a %s block: %v", name, err)
		}
	}

	before := adds - 1
	restore, err := UseManifestForTest(manifestAsOf(t, before))
	if err != nil {
		t.Fatalf("install the manifest as of version %d: %v", before, err)
	}
	t.Cleanup(restore)
	if got := SchemaVersion(); got != before {
		t.Fatalf("SchemaVersion() of a build at the version before = %d, want %d", got, before)
	}
	for _, name := range added {
		if IsTypedBlock(name) {
			t.Errorf("a build at version %d declares typed block %q, which version %d adds", before, name, adds)
		}
		_, err := ParseForWrite(markdown(name), nil)
		if !errors.Is(err, ErrUnknownElement) || !strings.Contains(err.Error(), name) {
			t.Errorf("a build at version %d writing a %s block = %v, want ErrUnknownElement naming it", before, name, err)
		}
	}
	if err := stored.Validate(); !errors.Is(err, ErrUnknownElement) {
		t.Errorf("a build at version %d reading a stored document holding them = %v, want ErrUnknownElement", before, err)
	}
}

// The check block's ci_check attribute, which main added with manifest version 4 (the name of the
// GitHub check run that proves the check), is staged by its own numbers in the same way: this
// build reads and writes it, and a build at version 3 - legion-envoy-v30.11.0 is one - declares
// the check block but not the attribute, so it creates none and reads a stored check carrying one
// as an element it does not know (ErrUnknownElement, answered 409 DOC_NEWER_CONTENT).
func TestTheAttributeVersionFourAddsIsUnknownToABuildAtVersionThree(t *testing.T) {
	const adds = 4
	attribute := Element{Kind: AttributeElement, Block: "check", Name: "ci_check"}
	versions, declared := attribute.Versions()
	if !declared || versions.Since != adds || versions.CreatableSince != adds {
		t.Fatalf("attribute ci_check of check = %+v, %t; want since and creatable_since %d", versions, declared, adds)
	}
	if SchemaVersion() < adds {
		t.Fatalf("SchemaVersion() = %d, below the version %d that adds ci_check", SchemaVersion(), adds)
	}
	const markdown = ":::check{#b-c1 when=\"before_merge\" negative_control=\"n\" ci_check=\"build\"}\nBody.\n:::\n"
	stored, err := Parse(markdown)
	if err != nil {
		t.Fatalf("this build reads a check carrying ci_check: %v", err)
	}
	if _, err := ParseForWrite(markdown, nil); err != nil {
		t.Fatalf("this build writes a check carrying ci_check: %v", err)
	}

	before := adds - 1
	restore, err := UseManifestForTest(manifestAsOf(t, before))
	if err != nil {
		t.Fatalf("install the manifest as of version %d: %v", before, err)
	}
	t.Cleanup(restore)
	if !IsTypedBlock("check") {
		t.Fatalf("a build at version %d does not declare the check block, which version 3 adds", before)
	}
	if _, err := ParseForWrite(markdown, nil); !errors.Is(err, ErrUnknownElement) || !strings.Contains(err.Error(), "ci_check") {
		t.Errorf("a build at version %d writing a check carrying ci_check = %v, want ErrUnknownElement naming it", before, err)
	}
	if err := stored.Validate(); !errors.Is(err, ErrUnknownElement) {
		t.Errorf("a build at version %d reading a stored check carrying ci_check = %v, want ErrUnknownElement", before, err)
	}
}

// The plan_task block's steps attribute, which manifest version 5 adds (the steps an owner's plan
// task runs, in order), is staged by its own numbers in the same way: this build reads and writes
// it, and a build at version 4 - the release before it - declares the plan_task block but not the
// attribute, so it reads and writes a plan task without one, creates none carrying it and reads a
// stored plan task carrying one as an element it does not know (ErrUnknownElement, answered 409
// DOC_NEWER_CONTENT).
func TestTheAttributeVersionFiveAddsIsUnknownToABuildAtVersionFour(t *testing.T) {
	const adds = 5
	attribute := Element{Kind: AttributeElement, Block: "plan_task", Name: "steps"}
	versions, declared := attribute.Versions()
	if !declared || versions.Since != adds || versions.CreatableSince != adds {
		t.Fatalf("attribute steps of plan_task = %+v, %t; want since and creatable_since %d", versions, declared, adds)
	}
	if SchemaVersion() < adds {
		t.Fatalf("SchemaVersion() = %d, below the version %d that adds steps", SchemaVersion(), adds)
	}
	const markdown = ":::plan_task{#b-t1 steps=\"implementer reviewer\"}\nBody.\n:::\n"
	const withoutSteps = ":::plan_task{#b-t1}\nBody.\n:::\n"
	stored, err := Parse(markdown)
	if err != nil {
		t.Fatalf("this build reads a plan task carrying steps: %v", err)
	}
	if _, err := ParseForWrite(markdown, nil); err != nil {
		t.Fatalf("this build writes a plan task carrying steps: %v", err)
	}

	before := adds - 1
	restore, err := UseManifestForTest(manifestAsOf(t, before))
	if err != nil {
		t.Fatalf("install the manifest as of version %d: %v", before, err)
	}
	t.Cleanup(restore)
	if !IsTypedBlock("plan_task") {
		t.Fatalf("a build at version %d does not declare the plan_task block, which version 3 adds", before)
	}
	if _, err := Parse(withoutSteps); err != nil {
		t.Errorf("a build at version %d reading a plan task without steps = %v, want no error", before, err)
	}
	if _, err := ParseForWrite(withoutSteps, nil); err != nil {
		t.Errorf("a build at version %d writing a plan task without steps = %v, want no error", before, err)
	}
	if _, err := ParseForWrite(markdown, nil); !errors.Is(err, ErrUnknownElement) || !strings.Contains(err.Error(), "steps") {
		t.Errorf("a build at version %d writing a plan task carrying steps = %v, want ErrUnknownElement naming it", before, err)
	}
	if err := stored.Validate(); !errors.Is(err, ErrUnknownElement) {
		t.Errorf("a build at version %d reading a stored plan task carrying steps = %v, want ErrUnknownElement", before, err)
	}
}

// The check block's marks, subject and program (what a check reads - code, production or the
// graph - and which deployed program it reads), are read from manifest version 6, N, and created
// from version 7, N+1, so a build at N reads a check carrying either, and writes one only into a
// document that already holds that mark, so no write of it puts one into a document that holds
// none; a build at N+1 writes one into a document that holds none; a build at N-1, the release
// before, declares the check block but neither mark, so it creates none and reads a stored check
// carrying one as an element it does not know (ErrUnknownElement, answered 409 DOC_NEWER_CONTENT;
// requireReadFromAndWrittenFrom). Each build is the embedded manifest as of its version
// (manifestAsOf), so each assertion holds whether this build is N or N+1.
func TestTheCheckMarksAreReadAtNAndWrittenFromNPlusOne(t *testing.T) {
	const n = 6
	const withoutIt = ":::check{#b-c1}\nBody.\n:::\n"
	for _, mark := range []struct{ name, markdown string }{
		{name: "subject", markdown: ":::check{#b-c1 subject=\"production\"}\nBody.\n:::\n"},
		{name: "program", markdown: ":::check{#b-c1 program=\"dispatch\"}\nBody.\n:::\n"},
	} {
		t.Run(mark.name, func(t *testing.T) {
			requireReadFromAndWrittenFrom(t, Element{Kind: AttributeElement, Block: "check", Name: mark.name}, n, n+1, mark.markdown, "More.\n")

			before := n - 1
			restore, err := UseManifestForTest(manifestAsOf(t, before))
			if err != nil {
				t.Fatalf("install the manifest as of version %d: %v", before, err)
			}
			t.Cleanup(restore)
			if !IsTypedBlock("check") {
				t.Fatalf("a build at version %d does not declare the check block, which version 3 adds", before)
			}
			if _, err := Parse(withoutIt); err != nil {
				t.Errorf("a build at version %d reading a check without %s = %v, want no error", before, mark.name, err)
			}
			if _, err := ParseForWrite(withoutIt, nil); err != nil {
				t.Errorf("a build at version %d writing a check without %s = %v, want no error", before, mark.name, err)
			}
		})
	}
}

// The plan_role block, which manifest version 13 adds (a role a plan defines: the block's id is the
// role's name, its type and model attributes are the role's type and model, and its body, in
// Markdown, is the role's prompt), is read from version 13, N, and created from version 19, the
// version that writes it. A build at each version from N to 18 reads a stored plan_role, with the
// headings, lists and code a prompt holds, and writes one only into a document that already holds
// it, so no write of one of them puts one into a document that holds none; a build at 19 writes
// one into a document that holds none (TestThisBuildCreatesTheDecisionGroupAndTheFiveElementsOf19
// holds this build to that); and a build at N-1, the release before, declares no plan_role, so it
// creates none and reads a stored document holding one as an element it does not know
// (ErrUnknownElement, answered 409 DOC_NEWER_CONTENT; requireReadFromAndWrittenFrom), while it
// still reads a plan task carrying parent. Each build is the embedded manifest as of its version
// (manifestAsOf), so each assertion holds whatever this build's version is.
//
//nolint:paralleltest // it installs the process-wide manifest at each version from N-1 to 19.
func TestThePlanRoleIsReadAtNAndCreatedFromALaterVersion(t *testing.T) {
	// n is the first version that reads plan_role, and creates the version that writes it.
	const n, creates = 13, 19
	const markdown = ":::plan_role{#prober type=\"testing\" model=\"listed-model\"}\n# Prober\n\nProbe the change.\n\n- one\n- two\n:::\n"
	element := Element{Kind: TypedBlockElement, Name: "plan_role"}
	stored := requireReadFromAndWrittenFrom(t, element, n, creates, markdown, "More.\n")
	if len(stored.Children) != 1 || stored.Children[0].Type != "plan_role" {
		t.Fatalf("Parse(%q) = %+v, want one plan_role block", markdown, stored.Children)
	}
	role := stored.Children[0]
	if role.ID() != "prober" || role.Attrs.Block["type"] != "testing" || role.Attrs.Block["model"] != "listed-model" {
		t.Fatalf("the plan_role block reads attributes %+v, want id prober, type testing and model listed-model", role.Attrs)
	}
	body := make([]string, len(role.Children))
	for index, child := range role.Children {
		body[index] = child.Type
	}
	if !slices.Equal(body, []string{"heading", "paragraph", "bullet_list"}) {
		t.Fatalf("the plan_role block's body = %v, want a heading, a paragraph and a list", body)
	}

	before := n - 1
	restore, err := UseManifestForTest(manifestAsOf(t, before))
	if err != nil {
		t.Fatalf("install the manifest as of version %d: %v", before, err)
	}
	t.Cleanup(restore)
	if _, err := Parse(":::plan_task{#t2 parent=\"dispatch://ACME-1/artifact/plan-md#b-t1\"}\nBody.\n:::\n"); err != nil {
		t.Errorf("a build at version %d reading a plan task carrying parent = %v, want no error", before, err)
	}
}

// The plan_task block's parent attribute (the block a task block stands under) is read from
// manifest version 7, N, and created from version 8, N+1, as the check marks are one version
// earlier. A build at N reads a stored plan task carrying one and edits a document that already
// holds one, and it refuses a write that puts one into a document that holds none, saying it
// cannot write it yet. A build at N+1 writes one into a document that holds none. A build at N-1,
// the release before, does not declare the attribute, and reads a stored plan task carrying one
// as an element it does not know (ErrUnknownElement, answered 409 DOC_NEWER_CONTENT). Each build
// is the embedded manifest as of its version (manifestAsOf), so each assertion holds whether this
// build is N or N+1.
func TestTheTaskParentIsReadAtNAndWrittenFromNPlusOne(t *testing.T) {
	requireReadFromAndWrittenFrom(t, Element{Kind: AttributeElement, Block: "plan_task", Name: "parent"}, 7, 8,
		":::plan_task{#t2 parent=\"dispatch://ACME-1/artifact/plan-md#b-t1\"}\nBody.\n:::\n",
		":::plan_task{#t3 parent=\"dispatch://ACME-1/artifact/plan-md#b-t1\"}\nMore.\n:::\n")
}

// The plan_task block's owner attribute (the role of the task's sub-owner, a string) is read from
// manifest version 8, N, and created from version 9, N+1, as parent is one version earlier. A
// build at N reads a stored plan task carrying one and edits a document that already holds one,
// and it refuses a write that puts one into a document that holds none, saying it cannot write it
// yet. A build at N+1 writes one into a document that holds none. A build at N-1, the release
// before, does not declare the attribute, and reads a stored plan task carrying one as an element
// it does not know (ErrUnknownElement, answered 409 DOC_NEWER_CONTENT). Each build is the embedded
// manifest as of its version (manifestAsOf), so each assertion holds whether this build is N or
// N+1.
func TestTheTaskOwnerIsReadAtNAndWrittenFromNPlusOne(t *testing.T) {
	const n = 8
	const markdown = ":::plan_task{#f owner=\"architect\"}\nBody.\n:::\n"
	requireReadFromAndWrittenFrom(t, Element{Kind: AttributeElement, Block: "plan_task", Name: "owner"}, n, n+1, markdown, ":::plan_task{#g owner=\"implementer\"}\nMore.\n:::\n")
	if owner, _ := embedded.types["plan_task"].Attributes.Lookup("owner"); owner.Kind != BlockAttributeString {
		t.Fatalf("attribute owner of plan_task is of kind %q, want %q: it names a role", owner.Kind, BlockAttributeString)
	}
}

// The check block's branches attribute (the branches whose pull requests a before_merge check
// compares with, a string) is read from manifest version 18, N, and created from version 19, the
// version that writes it. A build at 18 reads a stored check carrying branches and edits a document
// that already holds one, and it refuses a write that puts one into a document that holds none,
// saying it cannot write it yet. A build at 19 writes one into a document that holds none
// (TestThisBuildCreatesTheDecisionGroupAndTheFiveElementsOf19 holds this build to that). A build
// at N-1, the release before, does not declare the attribute, and reads a stored check carrying
// one as an element it does not know (ErrUnknownElement, answered 409 DOC_NEWER_CONTENT). Each
// build is the embedded manifest as of its version (manifestAsOf), so each assertion holds
// whatever this build's version is.
//
//nolint:paralleltest // it installs the process-wide manifest at each version from N-1 to 19.
func TestCheckBranchesAreReadAtNAndCreatedFromALaterVersion(t *testing.T) {
	// n is the first version that reads branches, and creates the version that writes it.
	const n, creates = 18, 19
	const markdown = ":::check{#c1 branches=\"legion/ACME-1-p1\"}\nCheck the part.\n:::\n"
	element := Element{Kind: AttributeElement, Block: "check", Name: "branches"}
	requireReadFromAndWrittenFrom(t, element, n, creates, markdown,
		":::check{#c2 branches=\"legion/ACME-1-p2\"}\nCheck another part.\n:::\n")
}

// requireReadFromAndWrittenFrom holds element to being read from manifest version since and
// created from creatable, and answers the document a build at creatable-1 reads markdown as.
// markdown is a document that holds element, and more is what a write adds beside it. A build at
// each version from since to creatable-1 reads markdown, refuses to write it into no document,
// saying it reads element but cannot write it yet, and writes more beside it into the document
// markdown is. A build at creatable writes markdown into no document. A build at since-1 does not
// declare element, refuses markdown as an element it does not know, naming it, and reads the
// stored document markdown is as one (ErrUnknownElement, answered 409 DOC_NEWER_CONTENT). Each
// build is the embedded manifest as of its version (manifestAsOf). It puts back the manifest it
// found.
func requireReadFromAndWrittenFrom(t *testing.T, element Element, since, creatable int, markdown, more string) *Node {
	t.Helper()
	if versions, declared := element.Versions(); !declared || versions.Since != since || versions.CreatableSince != creatable {
		t.Fatalf("%s = %+v, %t; want since %d and creatable_since %d", element, versions, declared, since, creatable)
	}

	refusal := "this Dispatch build reads " + element.String() + " but cannot write it yet"
	var stored *Node
	for version := since; version < creatable; version++ {
		restoreVersion, err := UseManifestForTest(manifestAsOf(t, version))
		if err != nil {
			t.Fatalf("install the manifest as of version %d: %v", version, err)
		}
		t.Cleanup(restoreVersion)
		read, err := Parse(markdown)
		if err != nil {
			t.Fatalf("a build at version %d reading a stored document that holds %s: %v", version, element, err)
		}
		if _, err := ParseForWrite(markdown, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
			t.Errorf("a build at version %d writing %s into a document that holds none = %v, want ErrSchema saying %q", version, element, err, refusal)
		}
		if _, err := ParseForWrite(markdown+"\n"+more, read); err != nil {
			t.Errorf("a build at version %d writing more into a document that already holds %s = %v, want it taken", version, element, err)
		}
		restoreVersion()
		stored = read
	}

	restoreCreatable, err := UseManifestForTest(manifestAsOf(t, creatable))
	if err != nil {
		t.Fatalf("install the manifest as of version %d: %v", creatable, err)
	}
	t.Cleanup(restoreCreatable)
	if _, err := ParseForWrite(markdown, nil); err != nil {
		t.Errorf("a build at version %d writing %s into a document that holds none = %v, want it taken", creatable, element, err)
	}
	restoreCreatable()

	before := since - 1
	restore, err := UseManifestForTest(manifestAsOf(t, before))
	if err != nil {
		t.Fatalf("install the manifest as of version %d: %v", before, err)
	}
	t.Cleanup(restore)
	if _, declared := element.Versions(); declared {
		t.Fatalf("a build at version %d declares %s, which version %d adds", before, element, since)
	}
	if _, err := ParseForWrite(markdown, nil); !errors.Is(err, ErrUnknownElement) || !strings.Contains(err.Error(), element.Name) {
		t.Errorf("a build at version %d writing %s = %v, want ErrUnknownElement naming it", before, element, err)
	}
	if err := stored.Validate(); !errors.Is(err, ErrUnknownElement) {
		t.Errorf("a build at version %d reading a stored document that holds %s = %v, want ErrUnknownElement", before, element, err)
	}
	restore()
	return stored
}

//nolint:paralleltest // it installs the process-wide manifest at two versions.
func TestAnEditUnderAnotherSchemaValidatesTheBlocksItLeaves(t *testing.T) {
	const before = 10
	doc, err := Parse(planTaskWithMerges("true") + "\nBeside it.\n")
	if err != nil {
		t.Fatal(err)
	}
	valid, err := ValidateDocument(doc, "test")
	if err != nil {
		t.Fatal(err)
	}
	beside := quoteRange(t, doc, "Beside")
	if _, err := valid.Splice(beside, inlineReplacement("Under")); err != nil {
		t.Fatalf("the edit under the schema that the document was validated by: %v", err)
	}
	restore, err := UseManifestForTest(manifestAsOf(t, before))
	if err != nil {
		t.Fatalf("install the manifest as of version %d: %v", before, err)
	}
	t.Cleanup(restore)
	refusal := doc.Validate()
	if refusal == nil {
		t.Fatalf("version %d admits a plan task carrying merges", before)
	}

	_, err = valid.Splice(beside, inlineReplacement("Under"))

	if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "merges") {
		t.Errorf("the edit beside a block of a later version = %v, want the refusal of the whole document: %v", err, refusal)
	}
}

// Version 11 reads plan_task.merges without creating it. Version 10 can read and write plan
// tasks, but it cannot read or write one that holds merges.
//
//nolint:paralleltest // it installs the process-wide manifest at two versions.
func TestTheAttributeMergesIsUnknownToABuildOneVersionBack(t *testing.T) {
	const reads, creates = 11, 12
	attribute := Element{Kind: AttributeElement, Block: "plan_task", Name: "merges"}
	if versions, declared := attribute.Versions(); !declared || versions != (BlockElementVersions{Since: reads, CreatableSince: creates}) {
		t.Fatalf("attribute merges of plan_task = %+v, %t; want since %d and creatable_since %d", versions, declared, reads, creates)
	}
	restore, err := UseManifestForTest(manifestAsOf(t, reads))
	if err != nil {
		t.Fatalf("install the manifest as of version %d: %v", reads, err)
	}
	t.Cleanup(restore)

	plain, err := Parse(planTaskWithoutMerges)
	if err != nil {
		t.Fatalf("read a plan task without merges: %v", err)
	}
	for _, value := range []string{"true", "false"} {
		written := planTaskWithMerges(value)
		stored, err := Parse(written)
		if err != nil {
			t.Fatalf("version %d reading a stored plan task carrying merges=%q: %v", reads, value, err)
		}
		refusal := `this Dispatch build reads attribute "merges" of typed block "plan_task" but cannot write it yet`
		if _, err := ParseForWrite(written, plain); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
			t.Errorf("adding merges=%q to a document without it = %v, want ErrSchema saying %q", value, err, refusal)
		}
		if _, err := ParseForWrite(strings.Replace(written, "Do it.", "Do it again.", 1), stored); err != nil {
			t.Errorf("editing a document that already holds merges=%q: %v", value, err)
		}
	}
	if _, err := ParseForWrite(planTaskWithMerges("maybe"), nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "must be one of true, false") {
		t.Errorf("writing merges=\"maybe\" = %v, want ErrSchema naming the choices true and false", err)
	}
	restore()

	const before = reads - 1
	restoreOlder, err := UseManifestForTest(manifestAsOf(t, before))
	if err != nil {
		t.Fatalf("install the manifest as of version %d: %v", before, err)
	}
	t.Cleanup(restoreOlder)
	if _, err := Parse(planTaskWithoutMerges); err != nil {
		t.Errorf("version %d reading a plan task without merges: %v", before, err)
	}
	if _, err := ParseForWrite(planTaskWithoutMerges, nil); err != nil {
		t.Errorf("version %d writing a plan task without merges: %v", before, err)
	}
	if _, err := Parse(planTaskWithMerges("true")); !errors.Is(err, ErrUnknownElement) || !strings.Contains(err.Error(), "merges") {
		t.Errorf("version %d reading a stored plan task carrying merges = %v, want ErrUnknownElement naming merges", before, err)
	}
	if _, err := ParseForWrite(planTaskWithMerges("true"), nil); !errors.Is(err, ErrUnknownElement) || !strings.Contains(err.Error(), "merges") {
		t.Errorf("version %d writing a plan task carrying merges = %v, want ErrUnknownElement naming merges", before, err)
	}
}

// Version 14 reads check.ci_repo without creating it, and versions 15 to 18 do the same; version
// 19 and later create it (TestThisBuildCreatesTheDecisionGroupAndTheFiveElementsOf19):
// version 14 reads a stored check that names a repository and edits a document that holds one, and
// refuses a write that puts ci_repo into a document that holds none, saying it cannot write it yet.
// Version 13 reads and writes a check, but it cannot read or write one that holds ci_repo.
//
//nolint:paralleltest // it installs the process-wide manifest at two versions.
func TestTheAttributeCIRepoIsUnknownToABuildOneVersionBack(t *testing.T) {
	// reads is the first version that reads ci_repo, and creates the version that writes it.
	const reads, creates = 14, 19
	attribute := Element{Kind: AttributeElement, Block: "check", Name: "ci_repo"}
	if versions, declared := attribute.Versions(); !declared || versions != (BlockElementVersions{Since: reads, CreatableSince: creates}) {
		t.Fatalf("attribute ci_repo of check = %+v, %t; want since %d and creatable_since %d", versions, declared, reads, creates)
	}
	restore, err := UseManifestForTest(manifestAsOf(t, reads))
	if err != nil {
		t.Fatalf("install the manifest as of version %d: %v", reads, err)
	}
	t.Cleanup(restore)

	plain, err := Parse(checkWithoutCIRepo)
	if err != nil {
		t.Fatalf("read a check without ci_repo: %v", err)
	}
	stored, err := Parse(checkWithCIRepo)
	if err != nil {
		t.Fatalf("version %d reading a stored check carrying ci_repo: %v", reads, err)
	}
	if got := stored.Children[0].Attrs.Block["ci_repo"]; got != "acme/widgets" {
		t.Fatalf("version %d reads the stored check's ci_repo as %#v, want \"acme/widgets\"", reads, got)
	}
	refusal := `this Dispatch build reads attribute "ci_repo" of typed block "check" but cannot write it yet`
	if _, err := ParseForWrite(checkWithCIRepo, plain); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
		t.Errorf("adding ci_repo to a document without it = %v, want ErrSchema saying %q", err, refusal)
	}
	if _, err := ParseForWrite(checkWithCIRepo, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
		t.Errorf("writing a check carrying ci_repo into no document = %v, want ErrSchema saying %q", err, refusal)
	}
	if _, err := ParseForWrite(strings.Replace(checkWithCIRepo, "The build passes.", "The build and its tests pass.", 1), stored); err != nil {
		t.Errorf("editing a document that already holds ci_repo: %v", err)
	}
	restore()

	const before = reads - 1
	restoreOlder, err := UseManifestForTest(manifestAsOf(t, before))
	if err != nil {
		t.Fatalf("install the manifest as of version %d: %v", before, err)
	}
	t.Cleanup(restoreOlder)
	if _, declared := attribute.Versions(); declared {
		t.Fatalf("a build at version %d declares ci_repo, which version %d adds", before, reads)
	}
	if _, err := Parse(checkWithoutCIRepo); err != nil {
		t.Errorf("version %d reading a check without ci_repo: %v", before, err)
	}
	if _, err := ParseForWrite(checkWithoutCIRepo, nil); err != nil {
		t.Errorf("version %d writing a check without ci_repo: %v", before, err)
	}
	if _, err := Parse(checkWithCIRepo); !errors.Is(err, ErrUnknownElement) || !strings.Contains(err.Error(), "ci_repo") {
		t.Errorf("version %d reading a stored check carrying ci_repo = %v, want ErrUnknownElement naming ci_repo", before, err)
	}
	if _, err := ParseForWrite(checkWithCIRepo, nil); !errors.Is(err, ErrUnknownElement) || !strings.Contains(err.Error(), "ci_repo") {
		t.Errorf("version %d writing a check carrying ci_repo = %v, want ErrUnknownElement naming ci_repo", before, err)
	}
	if err := stored.Validate(); !errors.Is(err, ErrUnknownElement) {
		t.Errorf("version %d validating the stored check carrying ci_repo = %v, want ErrUnknownElement", before, err)
	}
}

// A test process creates each element its manifest stages for the next version once it is told
// to (CreateStagedForTest), as Dispatch's test setting DISPATCH_TEST_CREATE_STAGED tells it. The
// store here holds a made-up typed block, staged, read from this build's version and created
// from the next, so the test holds whatever the shipped manifest stages. Until the process is
// told, a write that puts the block into a document that holds none is refused, and once told the
// same write is taken. The setting changes what a write may create and nothing a reader is told:
// SchemaCreatable stays as it was. The store's installer installs the manifest again at each
// wake, and the setting outlives that reinstall. Its restore makes the process refuse the write
// again.
func TestATestProcessCreatesAStagedElementOnlyWhenTold(t *testing.T) {
	const markdown = ":::staged{#s1}\nBody.\n:::\n"
	built := BuiltSchemaVersion()
	var staged BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &staged); err != nil {
		t.Fatalf("decode the embedded manifest: %v", err)
	}
	staged.Types = append(slices.Clone(staged.Types), BlockTypeSchema{
		Name: "staged", Content: BlockContentParagraphs, Render: "host", Since: built, CreatableSince: built + 1,
	})
	if err := installStoreManifest(t, staged); err != nil {
		t.Fatalf("install a store manifest that stages the typed block staged: %v", err)
	}
	refusal := "this Dispatch build reads " + (Element{Kind: TypedBlockElement, Name: "staged"}).String() + " but cannot write it yet"
	if _, err := ParseForWrite(markdown, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("a write of the staged block before the process is told = %v, want ErrSchema saying %q", err, refusal)
	}
	creatable := SchemaCreatable()

	restore := CreateStagedForTest()
	t.Cleanup(restore)
	if _, err := ParseForWrite(markdown, nil); err != nil {
		t.Fatalf("a write of the staged block once the process is told = %v, want it taken", err)
	}
	if got := SchemaCreatable(); got != creatable {
		t.Errorf("SchemaCreatable() once the process is told = %d, want the %d it was", got, creatable)
	}
	if err := installStoreManifest(t, staged); err != nil {
		t.Fatalf("install the store manifest again, as the store's installer does at a wake: %v", err)
	}
	if _, err := ParseForWrite(markdown, nil); err != nil {
		t.Fatalf("a write of the staged block after the manifest's reinstall = %v, want it taken", err)
	}

	restore()
	if _, err := ParseForWrite(markdown, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
		t.Errorf("a write of the staged block after the restore = %v, want it refused again", err)
	}
}

// Skills and docs are created by this release, not a later writer. A build of the preceding
// manifest cannot read or write either.
//
//nolint:paralleltest // it installs the process-wide manifest at version 15.
func TestPlanTaskSkillsAndDocsAreLists(t *testing.T) {
	for _, row := range []struct {
		name, value string
	}{
		{"skills", "[&#x22;developing-ci&#x22;]"},
		{"docs", "[&#x22;README.md&#x22;,&#x22;CONTRIBUTING.md&#x22;]"},
	} {
		t.Run(row.name, func(t *testing.T) {
			element := Element{Kind: AttributeElement, Block: "plan_task", Name: row.name}
			if versions, declared := element.Versions(); !declared || versions != (BlockElementVersions{Since: 16, CreatableSince: 16}) {
				t.Fatalf("%s = %+v (%t), want read and created at 16", element, versions, declared)
			}
			markdown := ":::plan_task{#task " + row.name + "=\"" + row.value + "\"}\nBody.\n:::\n"
			if _, err := ParseForWrite(markdown, nil); err != nil {
				t.Fatalf("version 16 creating %s: %v", row.name, err)
			}
			restore, err := UseManifestForTest(manifestAsOf(t, 15))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(restore)
			if _, err := Parse(markdown); !errors.Is(err, ErrUnknownElement) {
				t.Errorf("version 15 reading %s = %v, want ErrUnknownElement", row.name, err)
			}
			if _, err := ParseForWrite(markdown, nil); !errors.Is(err, ErrUnknownElement) {
				t.Errorf("version 15 creating %s = %v, want ErrUnknownElement", row.name, err)
			}
		})
	}
}

// plan_task's size is read from version 16, N, and created from planTaskSizeCreatableSince, the
// version that writes it as the number the plan document spells: this build, which
// TestThisBuildCreatesTheDecisionGroupAndTheFiveElementsOf19 holds to that. A build of 16 to 18
// reads a task that holds a size and writes one as the version-16 build of the release before
// does, its count followed by one `m`, in a new document too; a build of 15 declares no size,
// refuses a write naming one as an element it does not know and reads a stored document that holds
// one as such (ErrUnknownElement, answered 409 DOC_NEWER_CONTENT).
//
//nolint:paralleltest // it installs the process-wide manifest at several versions.
func TestPlanTaskSizeIsReadAt16AndCreatedAt19(t *testing.T) {
	const markdown = ":::plan_task{#task size=\"90\"}\nBody.\n:::\n"
	size := Element{Kind: AttributeElement, Block: "plan_task", Name: "size"}
	if version := SchemaVersion(); version < planTaskSizeCreatableSince {
		t.Fatalf("this build's manifest is at version %d, below %d, which creates size", version, planTaskSizeCreatableSince)
	}
	if versions, declared := size.Versions(); !declared || versions != (BlockElementVersions{Since: 16, CreatableSince: planTaskSizeCreatableSince}) {
		t.Fatalf("%s = %+v, %t; want since 16 and creatable_since %d", size, versions, declared, planTaskSizeCreatableSince)
	}
	var stored *Node
	for version := 16; version < planTaskSizeCreatableSince; version++ {
		restore, err := UseManifestForTest(manifestAsOf(t, version))
		if err != nil {
			t.Fatalf("install the manifest as of version %d: %v", version, err)
		}
		read, err := Parse(markdown)
		if err != nil {
			t.Fatalf("a build at version %d reading a stored document that holds size: %v", version, err)
		}
		stored = read
		for _, written := range []string{"90", "90m", "1h30m"} {
			tree, err := ParseForWrite(strings.Replace(markdown, `"90"`, `"`+written+`"`, 1), nil)
			if err != nil || tree.Children[0].Attrs.Block["size"] != float64(90) {
				t.Errorf("a build at version %d writing size=%q into no document = %v; want it taken, holding 90", version, written, err)
				continue
			}
			if rendered, err := Render(tree); err != nil || !strings.Contains(rendered, `{#task size="90m"}`) {
				t.Errorf("a build at version %d writing size=%q renders %q, %v; want size=\"90m\"", version, written, rendered, err)
			}
		}
		restore()
	}
	restore, err := UseManifestForTest(manifestAsOf(t, 15))
	if err != nil {
		t.Fatal(err)
	}
	if _, declared := size.Versions(); declared {
		t.Fatalf("a build at version 15 declares %s, which version 16 adds", size)
	}
	if _, err := ParseForWrite(markdown, nil); !errors.Is(err, ErrUnknownElement) || !strings.Contains(err.Error(), "size") {
		t.Errorf("a build at version 15 writing size = %v, want ErrUnknownElement naming it", err)
	}
	if err := stored.Validate(); !errors.Is(err, ErrUnknownElement) {
		t.Errorf("a build at version 15 reading a stored document that holds size = %v, want ErrUnknownElement", err)
	}
	restore()

	restore, err = UseManifestForTest(manifestAsOf(t, planTaskSizeCreatableSince))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	written, err := ParseForWrite(markdown, nil)
	if err != nil {
		t.Fatalf("a build at version %d creating size: %v", planTaskSizeCreatableSince, err)
	}
	if got := written.Children[0].Attrs.Block["size"]; got != float64(90) {
		t.Errorf("a build at version %d holds size %v (%T), want the number 90", planTaskSizeCreatableSince, got, got)
	}
}

// A page's update is held to the bound a write sets a plan task's size within (docs'
// insertedMembershipCheck), through SetOutsideBound: where this build creates size, it reports
// 0, 10001 and 20000, counts a document may hold that no write sets, and not 1 or 10000, which a
// write sets, nor a value no document holds (the string "90m", 1.5), a removal (nil), another
// attribute or a node that is no typed block. Its refusal names size and the bound. A build before
// the raise sets any count, so there it reports none.
//
//nolint:paralleltest // it installs the process-wide manifest of the build before the raise.
func TestSetOutsideBoundReportsTheCountsNoWriteSetsASizeTo(t *testing.T) {
	cases := []struct {
		node, key string
		value     any
		outside   bool
	}{
		{"plan_task", "size", float64(0), true}, {"plan_task", "size", float64(10001), true},
		{"plan_task", "size", float64(20000), true}, {"plan_task", "size", float64(1), false},
		{"plan_task", "size", float64(10000), false}, {"plan_task", "size", "90m", false},
		{"plan_task", "size", 1.5, false}, {"plan_task", "size", nil, false},
		{"plan_task", "steps", "implementer", false}, {"paragraph", "size", float64(0), false},
	}
	for _, row := range cases {
		if count, outside := SetOutsideBound(row.node, row.key, row.value); outside != row.outside || outside && count != row.value {
			t.Errorf("SetOutsideBound(%q, %q, %#v) = %v, %t; want %t", row.node, row.key, row.value, count, outside, row.outside)
		}
	}
	if err := SetOutsideBoundRefusal("plan_task", "size"); !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), `typed block "plan_task" attribute "size": attribute "size" `+minutesAttributeRule) {
		t.Errorf("SetOutsideBoundRefusal = %v, want ErrSchema naming size and the bound", err)
	}
	restore, err := UseManifestForTest(manifestAsOf(t, planTaskSizeCreatableSince-1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	for _, row := range cases {
		if _, outside := SetOutsideBound(row.node, row.key, row.value); outside {
			t.Errorf("the build before the raise: SetOutsideBound(%q, %q, %#v) reports a count outside the bound, want none", row.node, row.key, row.value)
		}
	}
}

// A build before the raise that creates plan_task's size (planTaskSizeCreatableSince), at 18,
// keeps a stored size a write leaves unchanged - an edit of another of the task's attributes, a
// write of the whole document giving the task the count it holds in either spelling, the most
// permissive replacement - and writes it back in the stored form, the one the version-16 build
// that stored it reads; it takes a write that removes a size
// (TestAWriteBeforeTheRaiseSetsASizeAsTheReleaseBeforeWritesIt holds the writes that set and
// change one). Every `minutes` attribute that build cannot create is plan_task's size, the one
// whose stored values that build wrote. Where the process creates what the manifest stages, as the
// build that creates size does, the size is written as the plain integer, and a write giving the
// count it holds in the `m` form is refused (TestPlanTaskSizeIsWholeMinutes holds the grammar of
// that build's writes).
//
//nolint:paralleltest // it installs the process-wide manifest of the build before the raise, and it makes the process create what the manifest stages (CreateStagedForTest).
func TestAStoredPlanTaskSizeIsKeptBeforeTheRaise(t *testing.T) {
	restoreManifest, err := UseManifestForTest(manifestAsOf(t, planTaskSizeCreatableSince-1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restoreManifest)
	size := Element{Kind: AttributeElement, Block: "plan_task", Name: "size"}
	for _, typ := range embedded.schema.Types {
		for _, attribute := range typ.Attributes {
			element := Element{Kind: AttributeElement, Block: typ.Name, Name: attribute.Name}
			if bridgesMinutes(element) && element != size {
				t.Errorf("the build before the raise cannot create %s, a minutes attribute no stored size was written for", element)
			}
		}
	}
	if !bridgesMinutes(size) {
		t.Fatalf("the build before the raise creates %s", size)
	}
	plan := func(task, other string) string {
		return ":::plan_task{#task" + task + "}\nBody.\n:::\n\n:::plan_task{#other" + other + "}\nMore.\n:::\n"
	}
	corpus := minutesTestCorpus(t)
	for _, row := range append(slices.Clone(corpus.Stored), corpus.Held...) {
		count := fmt.Sprintf("%.0f", row.Minutes)
		storedForm := ` size="` + count + `m"`
		markdown := plan(` size="`+row.Written+`"`, "")
		live, err := Parse(markdown)
		if err != nil {
			t.Fatalf("this build reading the stored size=%q: %v", row.Written, err)
		}
		holds := func(what string, tree *Node, err error) {
			t.Helper()
			if err != nil || tree.Children[0].Attrs.Block["size"] != row.Minutes {
				t.Errorf("%s of a task of size=%q = %v; want the size %v kept", what, row.Written, err, row.Minutes)
				return
			}
			if rendered, err := Render(tree); err != nil || !strings.Contains(rendered, "{#task"+storedForm+"}") && !strings.Contains(rendered, "{#task"+storedForm+" ") {
				t.Errorf("%s of a task of size=%q renders %q, %v; want the size written back as%s", what, row.Written, rendered, err, storedForm)
			}
		}
		holds("the read", live, nil)
		edited, err := SetBlockAttributes(live, "task", map[string]any{"skills": []string{"testing-tasks"}})
		holds("an edit of the skills", edited, err)
		for _, spelling := range []string{count, count + "m"} {
			written, _, read, err := ParseWritten(plan(` size="`+spelling+`"`, ""), live)
			holds("a write of the whole document giving it size="+spelling, written, err)
			if err == nil && !strings.Contains(read.Markdown, "{#task"+storedForm+"}") {
				t.Errorf("the write giving size=%s stores %q, want the size written back as%s", spelling, read.Markdown, storedForm)
			}
		}
		replaced, _, err := ParseWrittenAsReplacement(markdown)
		holds("the most permissive replacement", replaced, err)

		removed, err := ParseForWrite(plan("", ""), live)
		if err != nil || removed.Children[0].Attrs.Block["size"] != nil {
			t.Errorf("the write removing size=%q = %v, holding %v; want it taken, with no size", row.Written, err, removed)
		}
		cleared, err := SetBlockAttributes(live, "task", map[string]any{"size": nil})
		if err != nil || cleared.Children[0].Attrs.Block["size"] != nil {
			t.Errorf("clearing size=%q = %v; want it taken, with no size", row.Written, err)
		}

		restore := CreateStagedForTest()
		if rendered, err := Render(live); err != nil || !strings.Contains(rendered, `{#task size="`+count+`"}`) {
			t.Errorf("a build that creates size renders size=%q as %q, %v; want the plain integer", row.Written, rendered, err)
		}
		if _, err := ParseForWrite(plan(` size="`+count+`m"`, ""), live); !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), `attribute "size" `+minutesAttributeRule) {
			t.Errorf("a build that creates size writing size=%sm = %v, want the refusal saying the size %s", count, err, minutesAttributeRule)
		}
		restore()
	}
}

// Until the raise that creates plan_task's size (planTaskSizeCreatableSince), a build, at 18, writes
// a size as the version-16 build of the release before writes one, which every build serving the
// store beside it reads: it takes a size in that build's grammar, whole hours, whole minutes or
// both, any whole count (45m, 2h, 1h30m, 0m), or as the plain count (90); it sets and changes one
// through every write - markdown into no document, the whole document over one that holds sizes, a
// fragment written into it, an attribute edit and Update - and writes it as its count followed by
// one `m`. It refuses every other spelling, as that build does, and an attribute edit giving a
// value no document holds (-1, 1.5, the string "90m", 2^53) in that build's words.
//
//nolint:paralleltest // it installs the process-wide manifest of the build before the raise, and TestAStoredPlanTaskSizeIsKeptBeforeTheRaise makes the process create what the manifest stages (CreateStagedForTest), which this test must not run beside.
func TestAWriteBeforeTheRaiseSetsASizeAsTheReleaseBeforeWritesIt(t *testing.T) {
	restore, err := UseManifestForTest(manifestAsOf(t, planTaskSizeCreatableSince-1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	if !bridgesMinutes(Element{Kind: AttributeElement, Block: "plan_task", Name: "size"}) {
		t.Fatal("the build before the raise creates plan_task's size")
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
}

const heldSizeRule = `attribute "size" must be a non-negative safe whole number of minutes`

//nolint:paralleltest // it installs the process-wide manifest of the build before the raise, as TestAWriteBeforeTheRaiseSetsASizeAsTheReleaseBeforeWritesIt does.
func TestAnEditBeforeTheRaiseHoldsASizeThatTheReleaseBeforeWrites(t *testing.T) {
	restore, err := UseManifestForTest(manifestAsOf(t, planTaskSizeCreatableSince-1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	live := recorded(t, ":::plan_task{#task size=\"7m\"}\nBody.\n:::\n\n:::plan_task{#other}\nMore.\n:::\n")
	for _, row := range releaseBeforeSizes {
		edited, err := SetBlockAttributes(live, "other", map[string]any{"size": row.minutes})
		if err != nil || edited.Children[1].Attrs.Block["size"] != row.minutes {
			t.Errorf("an attribute edit giving the other task size %v: %v", row.minutes, err)
		}
		seeded := crdt.New()
		fragment := seeded.GetXmlFragment("prosemirror")
		if err := seeded.TransactE(func(txn *crdt.Transaction) error { return UpdateHolding(txn, fragment, live, live) }); err != nil {
			t.Fatalf("seeding a document holding size 7: %v", err)
		}
		moved := cloneNode(live)
		moved.Children[0].Attrs.Block["size"] = row.minutes
		if err := seeded.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, moved) }); err != nil {
			t.Errorf("the Update changing size 7 to %v: %v", row.minutes, err)
		}
	}
	for _, value := range []any{float64(-1), 1.5, "90m", float64(1 << 53)} {
		if _, err := SetBlockAttributes(live, "other", map[string]any{"size": value}); !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), heldSizeRule) {
			t.Errorf("an attribute edit giving the other task size %#v = %v, want ErrSchema ending %q", value, err, heldSizeRule)
		}
	}
}

// A document that repeats a typed block's id, as a browser's copy of a sized task leaves it until
// a settlement stamps the copy, pairs a write's blocks with its own as heldMinutes says, in the
// build that creates size, where a write keeps a count outside 1..contracts.MinutesAttributeMax
// only on a block whose own holds it. A fragment written into it, as an accepted suggestion's text
// is parsed (ParseFragmentHolding), has no place among the blocks of that id: its block keeps a
// count either holder holds, and a count outside the bound neither holds is refused. Splicing such
// a fragment over the copy's text, as the accept then writes it (SpliceCut), keeps the copy's own
// size. The whole document written over it pairs its blocks by place: kept in their order, their
// sizes are taken, and swapped, the first is refused.
//
//nolint:paralleltest // it makes the process create what the manifest stages (CreateStagedForTest).
func TestAFragmentBesideARepeatedSizedIDKeepsASizeEitherHolderHolds(t *testing.T) {
	live, err := Parse(":::plan_task{#a size=\"0m\"}\nFirst.\n:::\n\n:::plan_task{#b size=\"12000m\"}\nCopy.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(CreateStagedForTest())
	live.Children[1].Attrs.BlockID = live.Children[0].Attrs.BlockID
	if repairs := BlockIDRepairCount(live); repairs != 1 {
		t.Fatalf("the live document needs %d block ids repaired, want 1: the copy's repeat of a", repairs)
	}
	task := func(size, text string) string { return ":::plan_task{#a size=\"" + size + "\"}\n" + text + "\n:::\n" }
	for _, size := range []string{"12000", "0"} {
		if _, err := ParseFragmentHolding(task(size, "Copy, edited."), false, NewWriteBudget(), live); err != nil {
			t.Errorf("a fragment giving the repeated id size=%q = %v, want it kept", size, err)
		}
	}
	outside := `attribute "size" ` + minutesAttributeRule
	if _, err := ParseFragmentHolding(task("12001", "Copy, edited."), false, NewWriteBudget(), live); !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), outside) {
		t.Errorf("a fragment giving the repeated id size=\"12001\" = %v, want ErrSchema saying %q", err, outside)
	}

	valid, err := ValidateDocument(live, "SpliceCut")
	if err != nil {
		t.Fatal(err)
	}
	// An accept splices its replacement over its suggestion's quote: here the copy's whole text.
	quote, err := FindQuote(live, "Copy.", nil)
	if err != nil {
		t.Fatal(err)
	}
	with, err := ParseFragmentHolding(task("12000", "Copy, accepted."), false, NewWriteBudget(), live)
	if err != nil {
		t.Fatalf("parse the copy's accepted text: %v", err)
	}
	out, _, err := valid.SpliceCut(quote, with)
	if err != nil {
		t.Errorf("the splice of a fragment keeping the copy's size 12000 over the copy = %v, want it taken", err)
	} else {
		rendered, renderErr := Render(out)
		found := fmt.Sprintf("%d blocks", len(out.Children))
		for _, block := range out.Children {
			found += fmt.Sprintf(", %s %q holding size %T(%v)", block.Type, TextContent(block), block.Attrs.Block["size"], block.Attrs.Block["size"])
		}
		found += fmt.Sprintf(", rendered %q (%v)", rendered, renderErr)
		switch {
		case len(out.Children) != 2:
			t.Errorf("the splice of a fragment keeping the copy's size 12000 over the copy left %s; want 2 blocks", found)
		case TextContent(out.Children[0]) != "First." || TextContent(out.Children[1]) != "Copy, accepted.":
			t.Errorf("the splice of a fragment keeping the copy's size 12000 over the copy left %s; want the texts \"First.\" and \"Copy, accepted.\"", found)
		case out.Children[0].Attrs.Block["size"] != float64(0) || out.Children[1].Attrs.Block["size"] != float64(12000):
			t.Errorf("the splice of a fragment keeping the copy's size 12000 over the copy left %s; want the sizes float64(0) and float64(12000)", found)
		}
	}

	if _, err := ParseForWrite(task("0", "First.")+"\n"+task("12000", "Copy."), live); err != nil {
		t.Errorf("the whole document keeping both sizes in their order = %v, want it kept", err)
	}
	if _, err := ParseForWrite(task("12000", "First.")+"\n"+task("0", "Copy."), live); !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), outside) {
		t.Errorf("the whole document swapping the two sizes = %v, want ErrSchema saying %q", err, outside)
	}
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
