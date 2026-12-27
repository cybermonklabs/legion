package pmdoc

import (
	"testing"
)

const operationSchemaAsk = ":::ask{#q1 urgency=\"low\" multiple=\"false\" state=\"open\"}\nWhich day?\n\n- Friday\n- Monday\n:::\n"

// minutesCreatableSchema is the embedded schema with plan_task's minutes attribute size creatable
// or not: one that cannot create it writes the bridged spelling `30m`, one that can writes `30`.
func minutesCreatableSchema(t *testing.T, creatable bool) BlockSchema {
	t.Helper()
	schema := schemaContextFixture(t)
	for index := range schema.Types {
		if schema.Types[index].Name != "plan_task" {
			continue
		}
		for attr := range schema.Types[index].Attributes {
			attribute := &schema.Types[index].Attributes[attr]
			if attribute.Name != "size" {
				continue
			}
			if creatable {
				attribute.CreatableSince = attribute.Since
			} else {
				attribute.CreatableSince = schema.Version + 1
			}
			return schema
		}
	}
	t.Fatal("the embedded schema declares no plan_task size attribute")
	return schema
}

// sizedTaskDocument is a task holding size 30, whose body is body, beside an open ask and a
// paragraph, parsed and spelled under schema.
func sizedTaskDocument(t *testing.T, schema SchemaContext, body string) *Node {
	t.Helper()
	tree, err := schema.ParseRendering(":::plan_task{#task}\n" + body + "\n:::\n\n" + operationSchemaAsk + "\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	tree.Children[0].Attrs.Block["size"] = float64(30)
	return tree
}

//nolint:paralleltest // It installs process-wide schemas.
func TestAnOperationRendersUnderTheSchemaItTook(t *testing.T) {
	for _, row := range []struct {
		name      string
		creatable bool
	}{
		{"an install that makes the attribute creatable", true},
		{"an install that makes the attribute uncreatable", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			previous := active.Load()
			t.Cleanup(previous.install)
			if err := Install(minutesCreatableSchema(t, !row.creatable)); err != nil {
				t.Fatal(err)
			}
			operation := CurrentSchemaContext()
			tree := sizedTaskDocument(t, operation, "Work.")
			edited := sizedTaskDocument(t, operation, "Work done.")
			text, offsets, layout, err := operation.RenderWithLayout(tree)
			if err != nil {
				t.Fatal(err)
			}
			wantEdited, err := operation.Render(edited)
			if err != nil {
				t.Fatal(err)
			}
			carried, took := operation.WithoutCarryAskAttributes(tree)
			if !took {
				t.Fatal("the approval carry took nothing off the open ask")
			}
			wantCarry, err := operation.Render(carried)
			if err != nil {
				t.Fatal(err)
			}

			if err := Install(minutesCreatableSchema(t, row.creatable)); err != nil {
				t.Fatal(err)
			}
			installed, err := CurrentSchemaContext().Render(tree)
			if err != nil {
				t.Fatal(err)
			}
			if installed == text {
				t.Fatalf("the install leaves the document spelled %q; the row needs an install that respells size", text)
			}

			document, err := operation.Render(tree)
			if err != nil || document != text {
				t.Fatalf("the document rendered after the install under the operation's schema is %q, %v; want the whole render under it %q", document, err, text)
			}
			spliced, _, _, ok := layout.Splice(text, offsets, []BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: len(edited.Children) - 1}}, func(index int) (*Node, error) {
				return edited.Children[index], nil
			})
			if !ok || spliced != wantEdited {
				t.Fatalf("the task's splice after the install is %q, ok=%t; want the whole render under the operation's schema %q", spliced, ok, wantEdited)
			}
			carry, err := operation.Render(carried)
			if err != nil || carry != wantCarry {
				t.Fatalf("the approval carry rendered after the install is %q, %v; want the whole carry under the operation's schema %q", carry, err, wantCarry)
			}
			if err := layout.MeasureBlocks(text, func(index int) (*Node, error) { return tree.Children[index], nil }); err != nil {
				t.Fatalf("measure the layout's blocks after the install: %v", err)
			}
			stream, err := layout.CarryStream(text, offsets, CarryOptions{Mask: CarryAttributes})
			if err != nil || stream.String() != wantCarry {
				t.Fatalf("the approval carry streamed after the install is %q, %v; want the whole carry under the operation's schema %q", stream.String(), err, wantCarry)
			}

			for _, rendered := range []string{document, spliced, carry} {
				back, err := operation.ParseRendering(rendered)
				if err != nil {
					t.Fatalf("parse %q back under the operation's schema: %v", rendered, err)
				}
				if size := back.Children[0].Attrs.Block["size"]; size != float64(30) {
					t.Fatalf("%q parses back holding size %#v, want 30", rendered, size)
				}
				again, err := operation.Render(back)
				if err != nil || again != rendered {
					t.Fatalf("%q parses back as %q, %v; want itself", rendered, again, err)
				}
			}
		})
	}
}
