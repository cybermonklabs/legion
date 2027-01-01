//go:build testhooks

package pmdoc

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// useTestBlockSchema makes value the block schema for the rest of t, restoring the one before by
// a t.Cleanup (pmdoctest.UseBlockSchema, which this package's tests cannot import). The schema is
// the whole process's, so a test that calls this runs alone (runsAlone).
func useTestBlockSchema(t testing.TB, value BlockSchema) {
	t.Helper()
	runsAlone(t)
	restore, err := SetBlockSchemaForTest(value)
	if err != nil {
		t.Fatalf("use test block schema: %v", err)
	}
	t.Cleanup(restore)
}

// A block[] attribute's name is the kind of the links it makes, so it is one `?kind=` can name, and
// a structural edge kind only where that kind declares the other pairs of ends it joins; its
// targets are types whose blocks the link graph holds; only it carries targets. The shipped
// schema declares five: a plan task's serves, needs, attests and parent, the first of which a check
// shares, and the shaped a decision and an ask share.
func TestABlockPointerSchemaDeclaresANameAndTargets(t *testing.T) {
	wantKinds := []string{"attests", "needs", "parent", "serves", "shaped"}
	if kinds := LinkKinds(); !slices.Equal(kinds, wantKinds) {
		t.Fatalf("the shipped schema's link kinds = %v, want %v", kinds, wantKinds)
	}
	if err := validateBlockSchema(blockPointerTestSchema(nil)); err != nil {
		t.Fatalf("validate the test schema: %v", err)
	}
	pointer := func(targets ...string) BlockAttributeSchema {
		return BlockAttributeSchema{Kind: BlockAttributeBlockList, Targets: targets}
	}
	for _, targets := range [][]string{nil, {}, {"requirement", "claim", "callout", "paragraph", "heading", "table", "blockquote", "bullet_list", "code_block"}} {
		if err := validateBlockSchema(blockPointerTestSchema(oneAttribute("serves", pointer(targets...)))); err != nil {
			t.Errorf("targets %v: %v, want valid", targets, err)
		}
	}
	refused := map[string]BlockAttributes{
		"a name that is not lower case":            oneAttribute("Serves", pointer("requirement")),
		"a name that is a structural kind":         oneAttribute("mentions", pointer("requirement")),
		"a name that is the blocks' own kind":      oneAttribute("part_of", pointer("requirement")),
		"a name with one pair of ends":             oneAttribute("blocked_by", pointer("requirement")),
		"a target the schema does not declare":     oneAttribute("serves", pointer("nope")),
		"a list item target":                       oneAttribute("serves", pointer("list_item")),
		"a table cell target":                      oneAttribute("serves", pointer("table_cell")),
		"targets on a string array":                oneAttribute("serves", BlockAttributeSchema{Kind: BlockAttributeStringList, Targets: []string{"requirement"}}),
		"a default pointing at a block":            oneAttribute("serves", BlockAttributeSchema{Kind: BlockAttributeBlockList, Default: []string{"dispatch://CORE-1/spec#b-x"}}),
		"a default that is not a block reference":  oneAttribute("serves", BlockAttributeSchema{Kind: BlockAttributeBlockList, Default: []string{"x"}}),
		"a default that is not an array of string": oneAttribute("serves", BlockAttributeSchema{Kind: BlockAttributeBlockList, Default: "dispatch://CORE-1/spec#b-x"}),
	}
	for name, attributes := range refused {
		if err := validateBlockSchema(blockPointerTestSchema(attributes)); err == nil {
			t.Errorf("%s: the schema validates, want it refused", name)
		}
	}
	if err := validateBlockSchema(blockPointerTestSchema(oneAttribute("serves", BlockAttributeSchema{Kind: BlockAttributeBlockList, Default: []string{}}))); err != nil {
		t.Errorf("an empty default: %v, want valid", err)
	}

	needs := blockPointerTestSchema(oneAttribute("needs", pointer("requirement")))
	if err := validateBlockSchema(needs); err != nil {
		t.Errorf("a name whose structural edges join other ends: %v, want valid", err)
	}
	for kind, ends := range blockwire.GraphEdgeEnds {
		pairs := map[blockwire.EdgeEnds]bool{}
		for _, pair := range ends {
			if pairs[pair] {
				t.Errorf("kind %s declares the ends %+v twice", kind, pair)
			}
			pairs[pair] = true
		}
	}
	declared := blockwire.GraphEdgeEnds["needs"]
	blockwire.GraphEdgeEnds["needs"] = append(slices.Clone(declared), blockwire.EdgeEnds{From: "block", To: "block"})
	err := validateBlockSchema(needs)
	blockwire.GraphEdgeEnds["needs"] = declared
	if err == nil {
		t.Error("a name whose structural edges join a block to a block: the schema validates, want it refused")
	}

	twice := blockPointerTestSchema(nil)
	twice.Types = append(twice.Types, BlockTypeSchema{Name: "proof", Content: BlockContentParagraphs, Render: "host", Attributes: BlockAttributes{
		{Name: "serves", BlockAttributeSchema: pointer()},
		{Name: "note", BlockAttributeSchema: BlockAttributeSchema{Kind: BlockAttributeString}},
	}})
	useTestBlockSchema(t, twice)
	if kinds := LinkKinds(); !slices.Equal(kinds, wantKinds) {
		t.Fatalf("the link kinds after adding another serves = %v, want %v with serves once", kinds, wantKinds)
	}
	var served BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &served); err != nil || len(served.Types) != len(twice.Types) {
		t.Fatalf("the served schema = %d types (%v), want the swapped schema's %d", len(served.Types), err, len(twice.Types))
	}
}

// A claim's pointers are written in its opening line as markdown reads them, refused by name when
// malformed, and kept through the browser's Yjs document.
func TestABlockPointerAttributeRoundTripsThroughMarkdownAndYjs(t *testing.T) {
	useTestBlockSchema(t, blockPointerTestSchema(nil))
	const (
		first  = "dispatch://CORE-1/spec#b-r1"
		second = "dispatch://CORE/artifact/handbook-md#b-d%C3%A9cision%3A1@v3"
	)
	for _, tc := range []struct {
		markdown string
		want     []string
	}{
		{":::claim{#c1 serves=\"" + first + " " + second + "\"}\nIt holds.\n:::\n", []string{first, second}},
		{":::claim{#c1 serves=\"\"}\nIt holds.\n:::\n", []string{}},
	} {
		tree, err := Parse(tc.markdown)
		if err != nil {
			t.Fatalf("parse %q: %v", tc.markdown, err)
		}
		if got := tree.Children[0].Attrs.Block["serves"]; !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("parsed serves = %#v, want %#v", got, tc.want)
		}
		if rendered, err := Render(tree); err != nil || rendered != tc.markdown {
			t.Fatalf("render = %q, %v; want %q", rendered, err, tc.markdown)
		}
		doc := crdt.New()
		fragment := doc.GetXmlFragment("prosemirror")
		if err := doc.TransactE(func(txn *crdt.Transaction) error {
			return Update(txn, fragment, tree)
		}); err != nil {
			t.Fatalf("write claim to Yjs: %v", err)
		}
		reloaded := crdt.New()
		if err := crdt.ApplyUpdateV1(reloaded, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
			t.Fatalf("reload claim update: %v", err)
		}
		read, err := Read(reloaded.GetXmlFragment("prosemirror"))
		if err != nil {
			t.Fatalf("read claim from Yjs: %v", err)
		}
		if err := read.Validate(); err != nil {
			t.Fatalf("the claim read from Yjs is outside the schema: %v", err)
		}
		if rendered, err := Render(read); err != nil || rendered != tc.markdown {
			t.Fatalf("Yjs claim round-trip = %q, %v; want %q", rendered, err, tc.markdown)
		}
	}
	const malformed = "dispatch://CORE-1/artifact/spec#b-r1"
	_, err := Parse(":::claim{#c1 serves=\"" + malformed + "\"}\nIt holds.\n:::\n")
	if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), `"serves"`) || !strings.Contains(err.Error(), malformed) {
		t.Fatalf("parse a malformed pointer = %v, want a schema refusal naming serves and %s", err, malformed)
	}
}

// A pointer a write introduces is refused, naming what is wrong, when it names a block of a type
// its attribute does not allow, a block no document holds, a block of an issue neither the
// writing document's own nor above it, or, under needs, a block of another document; one at an
// allowed block of its own issue or of an issue above it is accepted, and one the tree before the
// write already held is never refused, whatever its target has become.
func TestCheckBlockPointersRefusesATargetItMayNotName(t *testing.T) {
	value := blockPointerTestSchema(nil)
	// A draft holds the same attribute name as text, which a retype into a claim makes a pointer;
	// a loose block holds it as a pointer to any block, which a retype into a claim narrows.
	value.Types = append(value.Types,
		BlockTypeSchema{Name: "draft", Content: BlockContentParagraphs, Render: "host",
			Attributes: oneAttribute("serves", BlockAttributeSchema{Kind: BlockAttributeString})},
		BlockTypeSchema{Name: "loose", Content: BlockContentParagraphs, Render: "host",
			Attributes: oneAttribute("serves", BlockAttributeSchema{Kind: BlockAttributeBlockList})},
	)
	anyBlock := blockPointerTestSchema(oneAttribute("serves", BlockAttributeSchema{Kind: BlockAttributeBlockList}))
	useTestBlockSchema(t, value)
	// The write lands in checks.md of CORE-1, whose parent is CORE-7; CORE-8 is a sibling tree,
	// and the handbook is a document CORE, the project, holds and no issue does.
	const (
		requirement = "dispatch://CORE-1/spec#b-r1"
		paragraph   = "dispatch://CORE-1/spec#b-p1"
		callout     = "dispatch://CORE-1/spec#b-k1"
		absent      = "dispatch://CORE-1/spec#b-gone"
		above       = "dispatch://CORE-7/spec#b-a1"
		sibling     = "dispatch://CORE-8/spec#b-s1"
		handbook    = "dispatch://CORE/artifact/handbook-md#b-h1"
		ourTask     = "dispatch://CORE-1/artifact/checks-md#b-t1"
		theirTask   = "dispatch://CORE-1/spec#b-t9"
	)
	writing := BlockWriting{Document: "CORE-1/checks-md", Issue: "CORE-1", Ancestors: []string{"CORE-7"}}
	blocks := map[string]BlockTarget{
		"CORE-1/spec#r1":      {Types: []string{"requirement"}, Document: "CORE-1/spec", Issue: "CORE-1"},
		"CORE-1/spec#p1":      {Types: []string{"paragraph"}, Document: "CORE-1/spec", Issue: "CORE-1"},
		"CORE-1/spec#k1":      {Types: []string{"callout"}, Document: "CORE-1/spec", Issue: "CORE-1"},
		"CORE-7/spec#a1":      {Types: []string{"requirement"}, Document: "CORE-7/spec", Issue: "CORE-7"},
		"CORE-8/spec#s1":      {Types: []string{"requirement"}, Document: "CORE-8/spec", Issue: "CORE-8"},
		"CORE/handbook-md#h1": {Types: []string{"requirement"}, Document: "CORE/handbook-md"},
		"CORE-1/checks-md#t1": {Types: []string{"plan_task"}, Document: "CORE-1/checks-md", Issue: "CORE-1"},
		"CORE-1/spec#t9":      {Types: []string{"plan_task"}, Document: "CORE-1/spec", Issue: "CORE-1"},
	}
	// resolve answers where the write lands and the blocks it is asked for, by node id, and
	// counts its calls: a check looks its targets up at most once.
	var calls int
	resolve := func(pointers []BlockPointer) (BlockWriting, map[string]BlockTarget, error) {
		calls++
		found := make(map[string]BlockTarget)
		for _, pointer := range pointers {
			id := text.TargetID(pointer.Target)
			if held, ok := blocks[id]; ok {
				found[id] = held
			}
		}
		return writing, found, nil
	}
	parse := func(markdown string) *Node {
		t.Helper()
		tree, err := Parse(markdown)
		if err != nil {
			t.Fatalf("parse %q: %v", markdown, err)
		}
		return tree
	}
	claim := func(ref string) *Node {
		return parse(":::claim{#c1 serves=\"" + ref + "\"}\nIt holds.\n:::\n")
	}
	task := func(ref string) *Node {
		return parse(":::plan_task{#t2 needs=\"" + ref + "\"}\nDo it.\n:::\n")
	}
	for _, test := range []struct {
		name  string
		tree  *Node
		prior *Node
		// refusal is what the refusal must name; none: the write is accepted.
		refusal []string
	}{
		{name: "a requirement", tree: claim(requirement)},
		{name: "a paragraph", tree: claim(paragraph), refusal: []string{`"serves"`, paragraph, `"paragraph"`, "requirement"}},
		{name: "a callout", tree: claim(callout), refusal: []string{`"serves"`, callout, `"callout"`, "requirement"}},
		{name: "a block no document holds", tree: claim(absent), refusal: []string{`"serves"`, absent, "no document holds"}},
		{name: "a requirement of the issue above", tree: claim(above)},
		{name: "a requirement of a sibling tree", tree: claim(sibling), refusal: []string{`"serves"`, sibling, "CORE-8", "CORE-1"}},
		{name: "a requirement of a document a project holds", tree: claim(handbook), refusal: []string{`"serves"`, handbook, "CORE/handbook-md", "CORE-1"}},
		{name: "a plan task of the writing document", tree: task(ourTask)},
		{name: "a plan task of another document", tree: task(theirTask), refusal: []string{`"needs"`, theirTask, "CORE-1/spec", "its own document"}},
		{name: "a callout the tree before already pointed at", tree: claim(callout), prior: claim(callout)},
		{name: "a callout replacing a requirement", tree: claim(callout), prior: claim(requirement), refusal: []string{`"serves"`, callout, `"callout"`}},
		{name: "a callout after a pointer of another block", tree: parse(":::claim{#c2 serves=\"" + callout + "\"}\nIt holds.\n:::\n"), prior: claim(callout), refusal: []string{`"serves"`, callout, `"callout"`}},
		{name: "a callout pointed at by a block retyped from text", tree: claim(callout), prior: parse(":::draft{#c1 serves=\"" + callout + "\"}\nIt holds.\n:::\n"), refusal: []string{`"serves"`, callout, `"callout"`}},
		{name: "a callout pointed at by a block retyped from a pointer to any block", tree: claim(callout), prior: parse(":::loose{#c1 serves=\"" + callout + "\"}\nIt holds.\n:::\n"), refusal: []string{`"serves"`, callout, `"callout"`}},
		{name: "a callout second after a requirement", tree: claim(requirement + " " + callout), prior: claim(requirement), refusal: []string{`"serves"`, callout, `"callout"`}},
		{name: "a callout before a paragraph, both new", tree: claim(callout + " " + paragraph), refusal: []string{`"serves"`, callout, `"callout"`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls = 0
			err := CheckBlockPointers(test.tree, test.prior, resolve)
			if calls > 1 {
				t.Fatalf("CheckBlockPointers looked its targets up %d times, want at most once", calls)
			}
			if len(test.refusal) == 0 {
				if err != nil {
					t.Fatalf("CheckBlockPointers = %v, want accepted", err)
				}
				return
			}
			if !errors.Is(err, ErrBlockPointer) || errors.Is(err, ErrSchema) {
				t.Fatalf("CheckBlockPointers = %v, want ErrBlockPointer and no schema refusal", err)
			}
			for _, want := range test.refusal {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("CheckBlockPointers = %v, want it to name %s", err, want)
				}
			}
		})
	}

	// A document a project holds, and no issue does, points only inside itself.
	project := func(pointers []BlockPointer) (BlockWriting, map[string]BlockTarget, error) {
		found := make(map[string]BlockTarget)
		for _, pointer := range pointers {
			id := text.TargetID(pointer.Target)
			if held, ok := blocks[id]; ok {
				found[id] = held
			}
		}
		return BlockWriting{Document: "CORE/handbook-md"}, found, nil
	}
	if err := CheckBlockPointers(claim(handbook), nil, project); err != nil {
		t.Fatalf("a project document pointing at a requirement of its own = %v, want accepted", err)
	}
	outside := CheckBlockPointers(claim(requirement), nil, project)
	if !errors.Is(outside, ErrBlockPointer) {
		t.Fatalf("a project document pointing outside itself = %v, want refused", outside)
	}
	for _, want := range []string{`"serves"`, requirement, "CORE-1/spec", "a block of itself"} {
		if !strings.Contains(outside.Error(), want) {
			t.Fatalf("a project document pointing outside itself = %v, want it to name %s", outside, want)
		}
	}

	// Two blocks share a node id only across a store's rows; any of their types outside the
	// targets refuses.
	shared := func(pointers []BlockPointer) (BlockWriting, map[string]BlockTarget, error) {
		return writing, map[string]BlockTarget{
			text.TargetID(pointers[0].Target): {Types: []string{"requirement", "callout"}, Document: "CORE-1/spec", Issue: "CORE-1"},
		}, nil
	}
	if err := CheckBlockPointers(claim(requirement), nil, shared); !errors.Is(err, ErrBlockPointer) {
		t.Fatalf("a target holding a requirement and a callout = %v, want refused", err)
	}
	// A pointer with no targets points at any block, so nothing is looked up for it.
	useTestBlockSchema(t, anyBlock)
	if err := CheckBlockPointers(claim(callout), nil, func([]BlockPointer) (BlockWriting, map[string]BlockTarget, error) {
		return BlockWriting{}, nil, errors.New("looked up a pointer with no targets")
	}); err != nil {
		t.Fatalf("a pointer with no targets = %v, want accepted", err)
	}
}

//nolint:paralleltest // each case installs a process-wide block schema.
func TestQualifiedNeedsFollowTheWriterSchema(t *testing.T) {
	// The writer is the version that creates needs into the issue tree, and the reader the one
	// before it, which reads every element the shipped manifest declares.
	needs, declared := embedded.types["plan_task"].Attributes.Lookup("needs")
	if !declared || needs.IssueTreeCreatableSince <= BuiltSchemaVersion() {
		t.Fatalf("plan_task.needs = %+v (declared %v), want its issue-tree creation staged above this build's version %d", needs, declared, BuiltSchemaVersion())
	}
	reader, writer := needs.IssueTreeCreatableSince-1, needs.IssueTreeCreatableSince
	owed := errors.New("the index of the needed task's document is owed")
	for _, c := range []struct {
		name        string
		override    bool
		legacy      bool
		project     bool
		version     int
		target      string
		inIssueTree bool
		owed        bool
		wantRefuse  string
	}{
		{name: "without the scope extension", version: reader, legacy: true, target: "CORE-2", inIssueTree: true, wantRefuse: "its own document"},
		{name: "reader refuses creation", version: reader, target: "CORE-2", inIssueTree: true, wantRefuse: "cannot introduce needs"},
		{name: "writer permits its tree", version: writer, target: "CORE-2", inIssueTree: true},
		{name: "staging override permits its tree", version: reader, override: true, target: "CORE-2", inIssueTree: true},
		{name: "override keeps tree scope", version: reader, override: true, target: "CORE-3", wantRefuse: "this issue tree"},
		{name: "project document cannot point into an issue", version: writer, project: true, target: "CORE-2", wantRefuse: "a document a project holds"},
		{name: "same issue still uses document scope", version: writer, target: "CORE-1", wantRefuse: "its own document"},
		{name: "reader refuses creation while the index is owed", version: reader, target: "CORE-2", inIssueTree: true, owed: true, wantRefuse: "cannot introduce needs"},
		{name: "tree scope holds while the index is owed", version: writer, target: "CORE-3", owed: true, wantRefuse: "this issue tree"},
		{name: "writer asks for a retry while the index is owed", version: writer, target: "CORE-2", inIssueTree: true, owed: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			schema := active.Load().schema
			schema.Version = c.version
			if c.legacy {
				schema = withoutIssueTreeNeeds(t, schema)
			}
			useTestBlockSchema(t, schema)
			if c.override {
				t.Cleanup(CreateStagedForTest())
			}
			tree, err := Parse(":::plan_task{#run needs=\"dispatch://" + c.target + "/spec#b-build\"}\nRun it.\n:::\n")
			if err != nil {
				t.Fatal(err)
			}
			err = CheckBlockPointers(tree, nil, func(pointers []BlockPointer) (BlockWriting, map[string]BlockTarget, error) {
				target := BlockTarget{
					Types: []string{"plan_task"}, Document: c.target + "/spec",
					Issue: c.target, InIssueTree: c.inIssueTree,
				}
				if c.owed {
					target.Types, target.Unsettled = nil, owed
				}
				writing := BlockWriting{Document: "CORE-1/plan-md", Issue: "CORE-1", Ancestors: []string{"CORE-2"}}
				if c.project {
					writing = BlockWriting{Document: "CORE/plan-md"}
				}
				return writing, map[string]BlockTarget{text.TargetID(pointers[0].Target): target}, nil
			})
			if c.wantRefuse == "" {
				var want error
				if c.owed {
					want = owed
				}
				if !errors.Is(err, want) {
					t.Fatalf("qualified need = %v, want %v", err, want)
				}
			} else if !errors.Is(err, ErrBlockPointer) || !strings.Contains(err.Error(), c.wantRefuse) {
				t.Fatalf("qualified need = %v, want pointer refusal containing %q", err, c.wantRefuse)
			}
		})
	}
}

// With the switch for staged writes on, as the next release writes, the requirement nodes a write
// adds to a plan task's serves are resolved once, together, and a node the resolver does not hold
// refuses the write with the same words whatever the reason; a node the same task already named is
// not resolved again, and a document no issue holds names none.
//
//nolint:paralleltest // this test toggles the process-wide staged-write setting.
func TestOnlyTheRequirementNodesAWriteAddsAreResolved(t *testing.T) {
	t.Cleanup(CreateStagedForTest())
	prior := parsedPlan(t, servingTask("t1", firstRequirementNode))
	tree := parsedPlan(t, servingTask("t1", firstRequirementNode+" "+secondRequirementNode))
	second := strings.TrimPrefix(secondRequirementNode, "dispatch://requirement/")
	var asked [][]string
	resolve := func(issue string, held ...string) func([]string) (string, map[string]bool, error) {
		return func(ids []string) (string, map[string]bool, error) {
			asked = append(asked, ids)
			found := map[string]bool{}
			for _, id := range held {
				found[id] = true
			}
			return issue, found, nil
		}
	}
	err := CheckRequirementNodes(tree, prior, resolve("CORE-1"))
	if !errors.Is(err, ErrBlockPointer) || !strings.Contains(err.Error(), secondRequirementNode) || !strings.Contains(err.Error(), "CORE-1") || strings.Contains(err.Error(), firstRequirementNode) {
		t.Errorf("a new node the resolver does not hold: %v, want a block pointer refusal naming %s and CORE-1 alone", err, secondRequirementNode)
	}
	if want := [][]string{{second}}; !slices.EqualFunc(asked, want, slices.Equal) {
		t.Errorf("the resolver was asked %q, want %q: the new node alone, once", asked, want)
	}
	if err := CheckRequirementNodes(tree, prior, resolve("CORE-1", second)); err != nil {
		t.Errorf("a new node the resolver holds: %v, want none", err)
	}
	asked = nil
	if err := CheckRequirementNodes(prior, prior, resolve("CORE-1")); err != nil || len(asked) != 0 {
		t.Errorf("an unchanged node: %v after %d reads, want no refusal and no read", err, len(asked))
	}
	if err := CheckRequirementNodes(tree, prior, resolve("")); !errors.Is(err, ErrBlockPointer) || !strings.Contains(err.Error(), "no issue") {
		t.Errorf("a document no issue holds: %v, want a refusal that says no issue holds it", err)
	}
}
