package pmdoc

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestTaskSizePreservesAuthoredStringsAndRefusesInvalidValues(t *testing.T) {
	restore, err := UseManifestForTest(manifestAheadForTest(t, func(*BlockSchema, int) {}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	body, err := os.ReadFile("testdata/task-size-values.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Value string `json:"value"`
		OK    bool   `json:"ok"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("the shared task size table is empty")
	}
	for _, row := range rows {
		t.Run(row.Value, func(t *testing.T) {
			markdown := ":::plan_task{#a size=\"" + escapeDirectiveAttribute(row.Value) + "\"}\nBody.\n:::\n"
			for _, parse := range []func(string) (*Node, error){Parse, func(text string) (*Node, error) { return ParseForWrite(text, nil) }} {
				tree, err := parse(markdown)
				if !row.OK {
					if err == nil {
						t.Fatalf("accepted invalid size %q", row.Value)
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				if value := tree.Children[0].Attrs.Block[SizeAttribute]; value != row.Value {
					t.Fatalf("size = %v, want authored %q", value, row.Value)
				}
				if err := tree.Validate(); err != nil {
					t.Fatal(err)
				}
				rendered, err := Render(tree)
				if err != nil || rendered != markdown {
					t.Fatalf("rendered size = %q, %v; want authored %q", rendered, err, markdown)
				}
				attrs := TypedBlockAttributes(tree.Children[0])
				found := false
				for _, attr := range attrs {
					if attr.Name == SizeAttribute {
						found = true
						if attr.Value != row.Value {
							t.Fatalf("typed size = %v, want %q", attr.Value, row.Value)
						}
					}
				}
				if !found {
					t.Fatal("typed read lost size")
				}
			}
			if err := validateAttributeValue("plan_task", SizeAttribute, BlockAttributeSchema{Kind: BlockAttributeString}, row.Value); (err == nil) != row.OK {
				t.Fatalf("tree size %q = %v, want valid %t", row.Value, err, row.OK)
			}
		})
	}
	if !validTaskSize(strings.Repeat("0", 1024) + "1h000m") {
		t.Fatal("leading zeroes changed the accepted total")
	}
	for _, value := range []any{nil, true, 45, []string{"45m"}} {
		if err := validateAttributeValue("plan_task", SizeAttribute, BlockAttributeSchema{Kind: BlockAttributeString}, value); err == nil {
			t.Errorf("accepted non-string size %v", value)
		}
	}
}

func TestTaskSizeRequiresAStringSchemaAndAValidDefault(t *testing.T) {
	for _, kind := range []BlockAttributeKind{BlockAttributeBool, BlockAttributeEnum, BlockAttributeStringList, BlockAttributeBlockList, BlockAttributeActor, BlockAttributeTimestamp, BlockAttributeAsk} {
		if err := validateAttributeSchema("plan_task", SizeAttribute, BlockAttributeSchema{Kind: kind}); err == nil {
			t.Errorf("accepted size kind %s", kind)
		}
	}
	for _, value := range []string{"", "0m", "2d", "10001m"} {
		if err := validateAttributeSchema("plan_task", SizeAttribute, BlockAttributeSchema{Kind: BlockAttributeString, Default: value}); err == nil {
			t.Errorf("accepted invalid size default %q", value)
		}
	}
	if err := validateAttributeValue("plan_task", "steps", BlockAttributeSchema{Kind: BlockAttributeString}, "implementer reviewer"); err != nil {
		t.Fatalf("unrelated string attribute changed: %v", err)
	}
}

func TestTaskSizeChangesAndRemovalKeepAuthoredValues(t *testing.T) {
	restore, err := UseManifestForTest(manifestAheadForTest(t, func(*BlockSchema, int) {}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	tree, err := ParseForWrite(":::plan_task{#a}\nBody.\n:::\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{"1h30m", "45m", nil, "0002h", nil} {
		tree, err = SetBlockAttributes(tree, "a", map[string]any{SizeAttribute: value})
		if err != nil {
			t.Fatal(err)
		}
		markdown, err := Render(tree)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := Parse(markdown)
		if err != nil {
			t.Fatal(err)
		}
		held, present := parsed.Children[0].Attrs.Block[SizeAttribute]
		if value == nil {
			if present || strings.Contains(markdown, "size=") {
				t.Fatalf("removed size remains in %q", markdown)
			}
		} else if held != value || !present {
			t.Fatalf("size after change = %v, present %t; want authored %v", held, present, value)
		}
	}
	before, err := Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SetBlockAttributes(tree, "a", map[string]any{SizeAttribute: "0m"}); err == nil {
		t.Fatal("invalid size change was accepted")
	}
	if after, err := Render(tree); err != nil || after != before {
		t.Fatalf("invalid size change mutated its input: %q, %v; before %q", after, err, before)
	}
}

func TestTaskSizeAndBranchesShareTheReadVersion(t *testing.T) {
	t.Parallel()
	size, sizeDeclared := (Element{Kind: AttributeElement, Block: "plan_task", Name: "size"}).Versions()
	branches, branchesDeclared := (Element{Kind: AttributeElement, Block: "check", Name: "branches"}).Versions()
	if !sizeDeclared || !branchesDeclared || size != branches {
		t.Fatalf("size versions %+v (%t), branches %+v (%t); want one staged version group", size, sizeDeclared, branches, branchesDeclared)
	}
	tree, err := Parse(":::plan_task{#a steps=\"implementer reviewer\" size=\"45m\"}\nMake it.\n:::\n\n:::check{#c branches=\"legion/ACME-1-p1\"}\nCheck it.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := DocumentSince(tree); got != size.Since {
		t.Fatalf("both staged attributes need version %d, want %d", got, size.Since)
	}
	for _, remove := range []struct{ block, attribute string }{{"a", "size"}, {"c", "branches"}} {
		one, err := SetBlockAttributes(tree, remove.block, map[string]any{remove.attribute: nil})
		if err != nil {
			t.Fatal(err)
		}
		if got := DocumentSince(one); got != size.Since {
			t.Fatalf("removing only %s needs version %d, want %d for the other attribute", remove.attribute, got, size.Since)
		}
	}
	withoutSize, err := SetBlockAttributes(tree, "a", map[string]any{"size": nil})
	if err != nil {
		t.Fatal(err)
	}
	withoutBoth, err := SetBlockAttributes(withoutSize, "c", map[string]any{"branches": nil})
	if err != nil {
		t.Fatal(err)
	}
	steps, declared := (Element{Kind: AttributeElement, Block: "plan_task", Name: "steps"}).Versions()
	if !declared || DocumentSince(withoutBoth) != steps.Since {
		t.Fatalf("after removing both version-%d attributes, DocumentSince = %d, want steps version %d", size.Since, DocumentSince(withoutBoth), steps.Since)
	}
}
