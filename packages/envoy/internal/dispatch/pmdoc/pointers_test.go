package pmdoc

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// blockPointerTestSchema is the shipped schema (its callout and its requirement included) with
// one test type: a claim whose serves attribute is a block[] attribute pointing only at
// requirements, or attributes when given. No shipped type is named claim, so it shadows none.
// Call it before useTestBlockSchema swaps the schema.
func blockPointerTestSchema(attributes BlockAttributes) BlockSchema {
	if attributes == nil {
		attributes = oneAttribute("serves", BlockAttributeSchema{Kind: BlockAttributeBlockList, Targets: []string{"requirement"}})
	}
	return BlockSchema{
		Version: active.Load().schema.Version,
		Nodes:   active.Load().schema.Nodes,
		Marks:   active.Load().schema.Marks,
		Types: append(slices.Clone(active.Load().schema.Types),
			BlockTypeSchema{Name: "claim", Content: BlockContentParagraphs, Render: "host", Attributes: attributes},
		),
	}
}

// oneAttribute is a type's attributes when it declares exactly one, which most of these cases do.
func oneAttribute(name string, attr BlockAttributeSchema) BlockAttributes {
	return BlockAttributes{{Name: name, BlockAttributeSchema: attr}}
}

// A block[] value is decided by the one table @legion/contracts holds, the same way whether it is
// read from markdown or checked in a tree, and a refused one with the reason its row's problem
// names, where it names one: `testdata/block-pointer-values.json` is generated from
// DISPATCH_BLOCK_POINTER_VALUES, which `packages/contracts/src/dispatch-block-ref.test.ts` holds
// this file to. A row that names an attribute holds a well-formed value and tests that
// attribute's own rule (parentCount), on the attribute it names.
func TestABlockPointerAttributeDecidesTheSharedCorpus(t *testing.T) {
	t.Parallel()
	attr := BlockAttributeSchema{Kind: "block[]", Targets: []string{"requirement"}}
	for _, row := range sharedPointerRows(t) {
		parsed, err := parseBlockPointerValue(row.Value, false, false)
		name := row.Attribute
		if name == "" {
			name = "serves"
			if (err == nil) != row.OK {
				t.Errorf("parseBlockPointerValue(%q) (%s) = %v, want accepted %t", row.Value, row.Why, err, row.OK)
			}
			if err != nil {
				// The refusal names what is wrong: the whole value, or the reference in it that is.
				named := strings.Contains(err.Error(), strconv.Quote(row.Value))
				for _, part := range strings.Split(row.Value, " ") {
					named = named || part != "" && strings.Contains(err.Error(), strconv.Quote(part))
				}
				if !named {
					t.Errorf("parseBlockPointerValue(%q) (%s) = %v, want the refusal to name the value", row.Value, row.Why, err)
				}
				if !strings.Contains(err.Error(), row.Problem) {
					t.Errorf("parseBlockPointerValue(%q) (%s) = %v, want the refusal to say %q", row.Value, row.Why, err, row.Problem)
				}
			}
			if row.OK && strings.Join(parsed, " ") != row.Value {
				t.Errorf("parseBlockPointerValue(%q) = %q, want the references as written", row.Value, parsed)
			}
		} else if err != nil {
			t.Errorf("parseBlockPointerValue(%q) (%s) = %v; a row of %s's own rule holds a well-formed value", row.Value, row.Why, err, name)
		}
		// Each row of an attribute's own rule is refused with its problem by every path; the other
		// rows' problems are parseBlockPointerValue's words, held above.
		problem := ""
		if row.Attribute != "" {
			problem = row.Problem
		}
		_, err = parseTypedAttributeValue("plan_task", name, attr, row.Value)
		if (err == nil) != row.OK || err != nil && !strings.Contains(err.Error(), problem) {
			t.Errorf("parseTypedAttributeValue(%s, %q) (%s) = %v, want accepted %t, a refusal saying %q", name, row.Value, row.Why, err, row.OK, problem)
		}
		// A tree holds the value as the array Yjs gives back.
		items := []any{}
		if row.Value != "" {
			for _, item := range strings.Split(row.Value, " ") {
				items = append(items, item)
			}
		}
		err = validateAttributeValue("plan_task", name, attr, items)
		if (err == nil) != row.OK || err != nil && !strings.Contains(err.Error(), problem) {
			t.Errorf("validateAttributeValue(%s, %q) (%s) = %v, want accepted %t, a refusal saying %q", name, items, row.Why, err, row.OK, problem)
		}
	}
}

// sharedPointerRow is one row of testdata/block-pointer-values.json (DISPATCH_BLOCK_POINTER_VALUES
// in @legion/contracts).
type sharedPointerRow struct {
	Attribute string `json:"attribute"`
	Value     string `json:"value"`
	OK        bool   `json:"ok"`
	Why       string `json:"why"`
	Problem   string `json:"problem"`
}

// sharedPointerRows is every row of the shared block[] table, failing t where it reads none.
func sharedPointerRows(t *testing.T) []sharedPointerRow {
	t.Helper()
	raw, err := os.ReadFile("testdata/block-pointer-values.json")
	if err != nil {
		t.Fatalf("read table: %v", err)
	}
	var rows []sharedPointerRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("parse table: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("the shared block pointer table is empty")
	}
	return rows
}

// A block[] attribute's targets name built-in blocks the link graph holds: each type the block list
// (RenderWithBlockOffsets, which GET /api/v1/artifacts/{id}/blocks lists) holds for the corpus is
// one, and a list item or a table's row or cell, which it never holds, is not.
func TestBuiltInBlockTargetsAreTheBlocksTheBlockListHolds(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("corpus: %v (%d documents)", err, len(paths))
	}
	listed := map[string]bool{}
	for _, path := range paths {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		tree, err := Parse(LineFeeds(string(markdown)))
		if err != nil {
			t.Fatalf("%s: Parse: %v", path, err)
		}
		_, offsets, err := RenderWithBlockOffsets(tree)
		if err != nil {
			t.Fatalf("%s: render: %v", path, err)
		}
		for _, offset := range offsets {
			if !IsTypedBlock(offset.Type) {
				listed[offset.Type] = true
			}
		}
	}
	for _, want := range []string{"paragraph", "heading", "table", "bullet_list", "code_block"} {
		if !listed[want] {
			t.Fatalf("the corpus's block lists hold no %s: %v", want, listed)
		}
	}
	for nodeType := range listed {
		if !builtInBlockNode(active.Load().schema, nodeType) {
			t.Errorf("the block list holds %s, which a block[] attribute cannot target", nodeType)
		}
	}
	for _, nodeType := range []string{"list_item", "table_header_row", "table_row", "table_cell", "table_header", "doc", "text", "nope"} {
		if builtInBlockNode(active.Load().schema, nodeType) {
			t.Errorf("a block[] attribute can target %s, which no block list holds", nodeType)
		}
	}
}

// An index that is owed settles neither a block's type nor whether it exists, but no index moves a
// document into another issue or project. So a pointer that breaks one of those rules, or a settled
// one beside it, is refused for good, and only a write with no such pointer is asked for again.
func TestCheckBlockPointersAsksForARetryOnlyWhereNoPointerIsRefusedForGood(t *testing.T) {
	t.Parallel()
	const (
		late       = "dispatch://CORE-1/spec#b-r1"
		retyped    = "dispatch://CORE-1/spec#b-k1"
		kept       = "dispatch://CORE-1/spec#b-r2"
		lateTask   = "dispatch://CORE-1/spec#b-t1"
		lateAbove  = "dispatch://CORE-7/spec#b-a1"
		elsewhere  = "dispatch://CORE-8/spec#b-s1"
		theirTask  = "dispatch://CORE-8/spec#b-t2"
		unlisted   = "dispatch://CORE-1/artifact/notes-md#b-n1"
		wrongType  = "dispatch://CORE-1/artifact/notes-md#b-p1"
		noDocument = "dispatch://CORE-1/artifact/gone-md#b-r1"
	)
	owed, owedAbove := errors.New("the index of CORE-1/spec is owed"), errors.New("the index of CORE-7/spec is owed")
	blocks := map[string]BlockTarget{
		"CORE-1/spec#r1":     {Document: "CORE-1/spec", Issue: "CORE-1", Unsettled: owed},
		"CORE-1/spec#k1":     {Types: []string{"check"}, Document: "CORE-1/spec", Issue: "CORE-1", Unsettled: owed},
		"CORE-1/spec#r2":     {Types: []string{"requirement"}, Document: "CORE-1/spec", Issue: "CORE-1", Unsettled: owed},
		"CORE-1/spec#t1":     {Document: "CORE-1/spec", Issue: "CORE-1", Unsettled: owed},
		"CORE-7/spec#a1":     {Document: "CORE-7/spec", Issue: "CORE-7", Unsettled: owedAbove},
		"CORE-8/spec#s1":     {Document: "CORE-8/spec", Issue: "CORE-8", Unsettled: owed},
		"CORE-8/spec#t2":     {Document: "CORE-8/spec", Issue: "CORE-8", Unsettled: owed},
		"CORE-1/notes-md#n1": {Document: "CORE-1/notes-md", Issue: "CORE-1"},
		"CORE-1/notes-md#p1": {Types: []string{"paragraph"}, Document: "CORE-1/notes-md", Issue: "CORE-1"},
	}
	ours := BlockWriting{Document: "CORE-1/checks-md", Issue: "CORE-1", Ancestors: []string{"CORE-7"}}
	project := BlockWriting{Document: "CORE/handbook-md"}
	for _, test := range []struct {
		name            string
		writing         BlockWriting
		attribute, refs string
		retry           error
		refusal         []string
	}{
		{name: "a block the index does not list yet", writing: ours, attribute: "serves", refs: late, retry: owed},
		{name: "a block the index lists with another type", writing: ours, attribute: "serves", refs: retyped, retry: owed},
		{name: "a block the index lists with an allowed type", writing: ours, attribute: "serves", refs: kept},
		{name: "two blocks owed by two documents", writing: ours, attribute: "serves", refs: lateAbove + " " + late, retry: owedAbove},
		{name: "a block that a settled index does not list", writing: ours, attribute: "serves", refs: unlisted, refusal: []string{unlisted, "which no document holds"}},
		{name: "from a project document", writing: project, attribute: "serves", refs: late, refusal: []string{late, "CORE-1/spec", "a block of itself"}},
		{name: "from a project document at another type", writing: project, attribute: "serves", refs: retyped, refusal: []string{retyped, "CORE-1/spec", "a block of itself"}},
		{name: "in an issue not above the writer", writing: ours, attribute: "serves", refs: elsewhere, refusal: []string{elsewhere, "CORE-8", "of an issue above it"}},
		{name: "a need of another document", writing: ours, attribute: "needs", refs: lateTask, refusal: []string{lateTask, "its own document"}},
		{name: "an attested task of another document", writing: ours, attribute: "attests", refs: lateTask, refusal: []string{lateTask, "its own document"}},
		{name: "a need of another issue tree", writing: ours, attribute: "needs", refs: theirTask, refusal: []string{theirTask, "this issue tree"}},
		{name: "before a block of a settled wrong type", writing: ours, attribute: "serves", refs: late + " " + wrongType, refusal: []string{wrongType, `"paragraph"`, "requirement"}},
		{name: "before a block of no document", writing: ours, attribute: "serves", refs: late + " " + noDocument, refusal: []string{noDocument, "which no document holds"}},
		{name: "before a block out of scope", writing: ours, attribute: "serves", refs: late + " " + elsewhere, refusal: []string{elsewhere, "of an issue above it"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tree, err := Parse(":::plan_task{#t9 " + test.attribute + "=\"" + test.refs + "\"}\nDo it.\n:::\n")
			if err != nil {
				t.Fatalf("parse the pointers: %v", err)
			}
			err = CheckBlockPointers(tree, nil, func(pointers []BlockPointer) (BlockWriting, map[string]BlockTarget, error) {
				found := make(map[string]BlockTarget)
				for _, pointer := range pointers {
					id := text.TargetID(pointer.Target)
					if target, stands := blocks[id]; stands {
						found[id] = target
					}
				}
				return test.writing, found, nil
			})
			if len(test.refusal) == 0 {
				if !errors.Is(err, test.retry) {
					t.Fatalf("CheckBlockPointers = %v, want %v", err, test.retry)
				}
				return
			}
			if !errors.Is(err, ErrBlockPointer) {
				t.Fatalf("CheckBlockPointers = %v, want a refusal for good", err)
			}
			for _, want := range test.refusal {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("CheckBlockPointers = %v, want it to name %s", err, want)
				}
			}
		})
	}
}

// A plan task's serves names a requirement of an issue's conversation tree by its address,
// dispatch://requirement/<uuid> with the uuid as the store writes it, beside requirement blocks. No
// other attribute takes the address, and neither does a reading that names no attribute.
func TestAPlanTasksServesNamesARequirementOfAConversationTree(t *testing.T) {
	t.Parallel()
	attr := BlockAttributeSchema{Kind: BlockAttributeBlockList, Targets: []string{"requirement"}}
	node := "dispatch://requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10"
	for _, row := range []struct {
		why, blockType, name, value string
		ok                          bool
	}{
		{"a requirement of a conversation tree", "plan_task", "serves", node, true},
		{"a requirement block and a requirement node", "plan_task", "serves", "dispatch://CORE-1/spec#b-r1 " + node, true},
		{"a uuid in upper case", "plan_task", "serves", "dispatch://requirement/0B7E2A52-4C4F-4F3E-9D55-2F1A8F6F0C10", false},
		{"a uuid without its hyphens", "plan_task", "serves", "dispatch://requirement/0b7e2a524c4f4f3e9d552f1a8f6f0c10", false},
		{"a uuid in braces", "plan_task", "serves", "dispatch://requirement/{0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10}", false},
		{"no uuid", "plan_task", "serves", "dispatch://requirement/r1", false},
		{"a check node", "plan_task", "serves", "dispatch://check/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10", false},
		{"one node twice", "plan_task", "serves", node + " " + node, false},
		{"a check block's serves", "check", "serves", node, false},
		{"a plan task's needs", "plan_task", "needs", node, false},
	} {
		if _, err := parseTypedAttributeValue(row.blockType, row.name, attr, row.value); (err == nil) != row.ok {
			t.Errorf("parseTypedAttributeValue(%s, %s, %q) (%s) = %v, want accepted %t", row.blockType, row.name, row.value, row.why, err, row.ok)
		}
		items := []any{}
		for _, item := range strings.Split(row.value, " ") {
			items = append(items, item)
		}
		if err := validateAttributeValue(row.blockType, row.name, attr, items); (err == nil) != row.ok {
			t.Errorf("validateAttributeValue(%s, %s, %q) (%s) = %v, want accepted %t", row.blockType, row.name, items, row.why, err, row.ok)
		}
	}
	if _, err := parseBlockPointerValue(node, false, false); err == nil {
		t.Errorf("parseBlockPointerValue(%q) took the address of a node; a reading that names no attribute takes block references alone", node)
	}
	if parsed, err := ParseTypedBlockPointerValue("plan_task", "serves", "dispatch://CORE-1/spec#b-r1 "+node); err != nil || len(parsed) != 2 {
		t.Errorf("ParseTypedBlockPointerValue(plan_task, serves) = %q, %v; want the block and the node", parsed, err)
	}
	_, err := parseTypedAttributeValue("plan_task", "serves", attr, "dispatch://requirement/r1")
	if err == nil || !strings.Contains(err.Error(), "dispatch://requirement/<uuid>") || !strings.Contains(err.Error(), "dispatch://<ISSUE>/spec#b-<id>") {
		t.Errorf("a plan task's serves naming no requirement is refused with %v, want both forms it takes named", err)
	}
}

const (
	firstRequirementNode  = "dispatch://requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10"
	secondRequirementNode = "dispatch://requirement/5d1c9f0e-8a2b-4c3d-9e4f-a0b1c2d3e4f5"
)

func parsedPlan(t *testing.T, markdown string) *Node {
	t.Helper()
	tree, err := Parse(LineFeeds(markdown))
	if err != nil {
		t.Fatalf("Parse(%q): %v", markdown, err)
	}
	return tree
}

func servingTask(id, serves string) string {
	return ":::plan_task{#" + id + " serves=\"" + serves + "\"}\nDo the work.\n:::\n"
}

func TestAPlanTaskThatServesARequirementNodePointsAtTheNode(t *testing.T) {
	t.Parallel()
	first := strings.TrimPrefix(firstRequirementNode, "dispatch://requirement/")
	pointers := BlockPointers(parsedPlan(t, servingTask("t1", "dispatch://CORE-1/spec#b-r1 "+firstRequirementNode)))
	node := text.Ref{Kind: "requirement", ID: first}
	if len(pointers) != 2 || pointers[0].Target.Kind != "block" || pointers[1].Target != node || pointers[1].Attribute != "serves" || pointers[1].Block != "t1" {
		t.Errorf("BlockPointers of a task serving a block and a node = %+v, want the block then the node %+v, each from serves of t1", pointers, node)
	}
	if err := CheckBlockPointers(parsedPlan(t, servingTask("t1", firstRequirementNode)), nil, func(pointers []BlockPointer) (BlockWriting, map[string]BlockTarget, error) {
		t.Errorf("CheckBlockPointers resolved %+v for a task serving a node alone, want no block pointer to resolve", pointers)
		return BlockWriting{}, nil, nil
	}); err != nil {
		t.Errorf("CheckBlockPointers of a task serving a node alone = %v, want none", err)
	}
}

// A write may add a requirement node to a plan task's serves in every build, with no test switch.
// The nodes it adds are resolved once, together: a node the resolver holds is kept, and one it does
// not hold refuses the write with the same words whatever the reason. A node the same task already
// named is not resolved again; the same node under another task id is new. A document no issue
// holds names none.
func TestOnlyTheRequirementNodesAWriteAddsAreResolved(t *testing.T) {
	t.Parallel()
	prior := parsedPlan(t, servingTask("t1", firstRequirementNode))
	tree := parsedPlan(t, servingTask("t1", firstRequirementNode+" "+secondRequirementNode))
	first := strings.TrimPrefix(firstRequirementNode, "dispatch://requirement/")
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
	if err := CheckRequirementNodes(tree, nil, resolve("CORE-1", first, second)); err != nil {
		t.Errorf("a new task serving two nodes the resolver holds: %v, want none", err)
	}
	asked = nil
	if err := CheckRequirementNodes(parsedPlan(t, servingTask("t2", firstRequirementNode)), prior, resolve("CORE-1", first)); err != nil {
		t.Errorf("the same node under another task, held: %v, want none", err)
	}
	if want := [][]string{{first}}; !slices.EqualFunc(asked, want, slices.Equal) {
		t.Errorf("the resolver was asked %q for the same node under another task, want %q", asked, want)
	}
	asked = nil
	if err := CheckRequirementNodes(prior, prior, resolve("CORE-1")); err != nil || len(asked) != 0 {
		t.Errorf("an unchanged node: %v after %d reads, want no refusal and no read", err, len(asked))
	}
	if err := CheckRequirementNodes(parsedPlan(t, servingTask("t1", "dispatch://CORE-1/spec#b-r1")), prior, resolve("CORE-1")); err != nil || len(asked) != 0 {
		t.Errorf("a task that drops its node: %v after %d reads, want no refusal and no read", err, len(asked))
	}
	if err := CheckRequirementNodes(tree, prior, resolve("")); !errors.Is(err, ErrBlockPointer) || !strings.Contains(err.Error(), "no issue") {
		t.Errorf("a document no issue holds: %v, want a refusal that says no issue holds it", err)
	}
}

func withoutIssueTreeNeeds(t *testing.T, schema BlockSchema) BlockSchema {
	t.Helper()
	types := slices.Clone(schema.Types)
	i := slices.IndexFunc(types, func(typ BlockTypeSchema) bool { return typ.Name == "plan_task" })
	if i < 0 {
		t.Fatal("the manifest has no plan_task block")
	}
	attributes := slices.Clone(types[i].Attributes)
	j := slices.IndexFunc(attributes, func(attr BlockAttribute) bool { return attr.Name == "needs" })
	if j < 0 {
		t.Fatal("the manifest has no plan_task.needs")
	}
	attributes[j].IssueTreeCreatableSince = 0
	types[i].Attributes = attributes
	schema.Types = types
	return schema
}
