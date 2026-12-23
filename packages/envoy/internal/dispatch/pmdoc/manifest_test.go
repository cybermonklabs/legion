package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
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
	_, err = ParseFragment(markdown, false, NewWriteBudget())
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

// DocumentSince is the highest since among the declared elements a document holds: the schema
// version a client needs to represent all of it. A document of version 1 elements is 1, one that
// also holds an element the staged manifest reads from its own version is that version, and no
// document is 0. An element the manifest does not declare has no since, and counts for nothing.
func TestDocumentSinceIsTheHighestSinceTheDocumentHolds(t *testing.T) {
	restore, err := UseStagedBlockForTest("future", true)
	if err != nil {
		t.Fatalf("stage the future block as creatable: %v", err)
	}
	t.Cleanup(restore)
	plain, err := Parse("Question?\n")
	if err != nil {
		t.Fatalf("parse a paragraph: %v", err)
	}
	future, err := Parse("Question?\n\n:::future{#future-1}\nBody.\n:::\n")
	if err != nil {
		t.Fatalf("parse a document holding future: %v", err)
	}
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

// linkedImageMarkdown is a paragraph of one image inside a link, each with a title, and
// plainImageMarkdown the same image with no link.
const (
	linkedImageMarkdown = "[![x](i.png \"t\")](https://u.com \"lt\")\n"
	plainImageMarkdown  = "![x](i.png \"t\")\n"
)

// manifestWithImageAttributes is the manifest SchemaJSON serves with the image node's attribute
// versions replaced by what change answers for them, in blocks.json's format.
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

// The image's link and link title are node attributes of the manifest: each an element of its own,
// read and created from version 23, the version that raised the manifest for them, while the
// image node keeps the versions it had, since every build reads a plain picture. This build
// creates both, so its creatable version is 23: an editor built before them presents version 22,
// below it, and a process of this build admits that editor read-only (docs' schemaFleet). A
// document needs version 23 only where an image holds a link: DocumentSince of a linked image is
// 23, and of a plain picture, or of an image whose link and link title hold the editor's "" for
// none, it is 1. The build at 22 declares neither attribute, so a linked image asks it for no
// later version, and it creates up to the since of check's branches: plan_task's attests and
// pull_request, read from 20, and its workspace, read from 22, are created from 24.
//
//nolint:paralleltest // it installs the process-wide manifest as of the version before.
func TestTheImagesLinkAndLinkTitleAreNodeAttributesReadAndCreatedAtN(t *testing.T) {
	const raises = 23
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
	if got := SchemaCreatable(); got != raises {
		t.Errorf("SchemaCreatable() = %d, want %d, the since of the image's link this build creates", got, raises)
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
		if got := DocumentSince(c.doc); got != c.want {
			t.Errorf("DocumentSince(%s) = %d, want %d", c.name, got, c.want)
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
	branches, declared := Element{Kind: AttributeElement, Block: "check", Name: "branches"}.Versions()
	if !declared {
		t.Fatalf("a build at version %d declares no check branches", raises-1)
	}
	if got := SchemaCreatable(); got != branches.Since {
		t.Errorf("a build at version %d creates up to %d, want %d, the since of check's branches", raises-1, got, branches.Since)
	}
	if got := DocumentSince(linked); got != 1 {
		t.Errorf("a build at version %d: DocumentSince(a linked image) = %d, want 1: it declares no image attribute", raises-1, got)
	}
	restore()
}

// A node attribute counts toward the creatable version as every other element does: only where
// the manifest creates it. The shipped manifest creates the image's link and link title, so its R
// is its version; with neither given versions, or with both read at its version and created only
// from the next, R is the since of check's branches, the newest element it then creates, and a
// write that puts a linked image into a document holding none is refused, naming the link, while a
// document that holds one already takes more. A manifest that reads a node attribute after its own
// version is refused. packages/dispatch/web/src/features/doc/schema.test.ts holds the browser's
// schemaCreatable to the same three manifests, so a page presents the R Go computes.
//
//nolint:paralleltest // it installs the process-wide manifest.
func TestANodeAttributeCountsTowardTheCreatableVersionOnlyWhereCreated(t *testing.T) {
	version := SchemaVersion()
	branches, declared := Element{Kind: AttributeElement, Block: "check", Name: "branches"}.Versions()
	if !declared || branches.Since >= version || branches.CreatableSince > version {
		t.Fatalf("check branches = %+v, %t; want it declared, read before version %d and created by it", branches, declared, version)
	}
	if got := SchemaCreatable(); got != version {
		t.Fatalf("SchemaCreatable() of the shipped manifest = %d, want its version %d", got, version)
	}
	held, err := ParseForWrite(linkedImageMarkdown, nil)
	if err != nil {
		t.Fatalf("this build writes a linked image: %v", err)
	}
	for _, c := range []struct {
		name   string
		change func(map[string]BlockElementVersions) map[string]BlockElementVersions
		staged bool
	}{
		{name: "the image gives no attribute versions", change: func(map[string]BlockElementVersions) map[string]BlockElementVersions { return nil }},
		{name: "the image's link and link title are created from the next version", staged: true, change: func(held map[string]BlockElementVersions) map[string]BlockElementVersions {
			for name := range held {
				held[name] = BlockElementVersions{Since: version, CreatableSince: version + 1}
			}
			return held
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			restore, err := UseManifestForTest(manifestWithImageAttributes(t, c.change))
			if err != nil {
				t.Fatalf("install the manifest: %v", err)
			}
			t.Cleanup(restore)
			if got := SchemaCreatable(); got != branches.Since {
				t.Errorf("SchemaCreatable() = %d, want %d, the since of check's branches", got, branches.Since)
			}
			if _, err := ParseForWrite(plainImageMarkdown, nil); err != nil {
				t.Errorf("a write of a plain image = %v, want it taken", err)
			}
			_, err = ParseForWrite(linkedImageMarkdown, nil)
			refusal := "this Dispatch build reads " + (Element{Kind: NodeAttributeElement, Block: "image", Name: "link"}).String() + " but cannot write it yet"
			if c.staged && (!errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal)) {
				t.Errorf("a write of a linked image into no document = %v, want ErrSchema saying %q", err, refusal)
			}
			if !c.staged && err != nil {
				t.Errorf("a write of a linked image where the image declares no attribute = %v, want it taken", err)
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

// A store whose type migration has not raised it to this build's version yet installs at its own
// version, as its typed blocks do (Install): the nodes keep only the attributes a build of that
// version reads, so a store one version below this build's declares no image link, and a manifest
// that held the link would be refused, since an element read after the manifest's version is.
//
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
// this build's own version and every version below it are admitted, and a declaration above it is
// refused as an element this build does not know, naming both versions. The refusal is the
// installed manifest's, so a build installed at an earlier version refuses what this one reads.
//
//nolint:paralleltest // it installs an earlier manifest (pmdoc.UseManifestForTest), a package variable.
func TestAdmitDeclared(t *testing.T) {
	reads := SchemaVersion()
	for _, declared := range []int{0, 1, reads - 1, reads} {
		if err := AdmitDeclared(declared); err != nil {
			t.Errorf("AdmitDeclared(%d) under schema version %d = %v, want nil", declared, reads, err)
		}
	}
	refused := AdmitDeclared(reads + 1)
	if !errors.Is(refused, ErrUnknownElement) || !errors.Is(refused, ErrSchema) {
		t.Fatalf("AdmitDeclared(%d) under schema version %d = %v, want ErrUnknownElement and ErrSchema", reads+1, reads, refused)
	}
	for _, named := range []string{"schema version " + strconv.Itoa(reads+1), "schema version " + strconv.Itoa(reads) + " and below"} {
		if !strings.Contains(refused.Error(), named) {
			t.Errorf("AdmitDeclared(%d) = %q, want it to name %q", reads+1, refused, named)
		}
	}
	restore, err := UseManifestForTest(manifestAsOf(t, reads-1))
	if err != nil {
		t.Fatalf("install the manifest at version %d: %v", reads-1, err)
	}
	defer restore()
	if err := AdmitDeclared(reads); !errors.Is(err, ErrUnknownElement) {
		t.Errorf("AdmitDeclared(%d) under the manifest at version %d = %v, want ErrUnknownElement", reads, reads-1, err)
	}
	if err := AdmitDeclared(reads - 1); err != nil {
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

func TestTheShippedSchemaCanCreateTaskOwner(t *testing.T) {
	if _, err := ParseForWrite(":::plan_task{#f owner=\"architect\"}\nBody.\n:::\n", nil); err != nil {
		t.Fatalf("the shipped schema cannot create plan_task.owner: %v", err)
	}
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

// planTaskWithoutMerges is a plan task that holds no merges, and planTaskWithMerges is the same
// plan task carrying merges=value.
const planTaskWithoutMerges = ":::plan_task{#a steps=\"implementer\"}\nDo it.\n:::\n"

func planTaskWithMerges(value string) string {
	return ":::plan_task{#a merges=\"" + value + "\" steps=\"implementer\"}\nDo it.\n:::\n"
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

// Skills and docs are created by this release, not a later writer. A build of the preceding
// manifest cannot read or write either.
//
//nolint:paralleltest // it installs the process-wide manifest at version 15.
func TestPlanTaskSkillsAndDocsAreLists(t *testing.T) {
	for _, row := range []struct {
		name, value string
	}{
		{"skills", "[&#x22;developing-ci&#x22;]"},
		{"docs", "[&#x22;README.md&#x22;,&#x22;docs/testing.md&#x22;]"},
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

// planTaskSizeCreatableSince is the version from which a build creates plan_task's size: 19, the
// version that writes it, with check's branches.
const planTaskSizeCreatableSince = 19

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
			written, read, err := ParseWritten(plan(` size="`+spelling+`"`, ""), live)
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
	const held = `attribute "size" must be a non-negative safe whole number of minutes`
	for _, value := range []any{float64(-1), 1.5, "90m", float64(1 << 53)} {
		if _, err := SetBlockAttributes(live, "other", map[string]any{"size": value}); !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), held) {
			t.Errorf("an attribute edit giving the other task size %#v = %v, want ErrSchema ending %q", value, err, held)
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
	quote, err := FindQuote(live, "Copy.", nil, nil)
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
