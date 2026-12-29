package pmdoc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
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
		parsed, err := ParseBlockPointerValue(row.Value)
		name := row.Attribute
		if name == "" {
			name = "serves"
			if (err == nil) != row.OK {
				t.Errorf("ParseBlockPointerValue(%q) (%s) = %v, want accepted %t", row.Value, row.Why, err, row.OK)
			}
			if err != nil {
				// The refusal names what is wrong: the whole value, or the reference in it that is.
				named := strings.Contains(err.Error(), strconv.Quote(row.Value))
				for _, part := range strings.Split(row.Value, " ") {
					named = named || part != "" && strings.Contains(err.Error(), strconv.Quote(part))
				}
				if !named {
					t.Errorf("ParseBlockPointerValue(%q) (%s) = %v, want the refusal to name the value", row.Value, row.Why, err)
				}
				if !strings.Contains(err.Error(), row.Problem) {
					t.Errorf("ParseBlockPointerValue(%q) (%s) = %v, want the refusal to say %q", row.Value, row.Why, err, row.Problem)
				}
			}
			if row.OK && strings.Join(parsed, " ") != row.Value {
				t.Errorf("ParseBlockPointerValue(%q) = %q, want the references as written", row.Value, parsed)
			}
		} else if err != nil {
			t.Errorf("ParseBlockPointerValue(%q) (%s) = %v; a row of %s's own rule holds a well-formed value", row.Value, row.Why, err, name)
		}
		// Each row of an attribute's own rule is refused with its problem by every path; the other
		// rows' problems are ParseBlockPointerValue's words, held above.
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
