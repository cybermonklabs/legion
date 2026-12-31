package pmdoc

import (
	"reflect"
	"testing"
)

type measuredSchemaStep struct {
	markdown string
	offsets  []BlockOffset
	layout   *Layout
	written  bool
	stored   StoredVerdict
	schema   Schema
}

//nolint:paralleltest // It installs process-wide block schemas.
func TestMeasuredReadbackDiscardsAnOvertakenSchemaStep(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	schemas := paritySchemas(t)
	for _, creatable := range []bool{false, true} {
		t.Run(map[bool]string{false: "makes minutes uncreatable", true: "makes minutes creatable"}[creatable], func(t *testing.T) {
			if err := Install(schemas[boolInt(!creatable)]); err != nil {
				t.Fatal(err)
			}
			before, err := ParseRendering(":::plan_task{#task}\nWork.\n:::\n\nAfter.\n")
			if err != nil {
				t.Fatal(err)
			}
			if before.Children[0].Attrs.Block == nil {
				before.Children[0].Attrs.Block = BlockValues{}
			}
			before.Children[0].Attrs.Block["size"] = float64(30)
			after := replaceBlocks(before, map[int]*Node{1: paragraph("Edited.")})
			runs := changedRuns(2, []int{1})
			attempts := 0
			var discarded measuredSchemaStep
			winning, schema, err := UnderOneSchema(t.Context(), func(schema Schema) (measuredSchemaStep, error) {
				attempts++
				prior, _, from := measuredReadbackLayout(t, before)
				markdown, offsets, layout := measuredReadbackLayout(t, after)
				stored, cause := layout.StoredVerdictFromBlocks(from, WholeDocument(before), WholeDocument(after))
				if cause != "" {
					t.Fatalf("ordinary edit's stored verdict is undecided: %s", cause)
				}
				if whole, err := RefuseMisreadStored(before, prior, after, markdown, nil); err != nil || !reflect.DeepEqual(stored, whole) {
					t.Fatalf("stored verdict %+v, whole %+v, %v", stored, whole, err)
				}
				step := measuredSchemaStep{
					markdown: markdown, offsets: offsets, layout: layout,
					written: from.WriteReadsBackFromBlocks(WholeDocument(before), WholeDocument(after), runs),
					stored:  stored, schema: schema,
				}
				if attempts == 1 {
					discarded = step
					if err := Install(schemas[boolInt(creatable)]); err != nil {
						t.Fatal(err)
					}
					if layout.BlocksMeasured() || from.WriteReadsBackFromBlocks(WholeDocument(before), WholeDocument(after), runs) {
						t.Fatal("the overtaken step's measurements or verdict remain current")
					}
				}
				return step, nil
			})
			if err != nil || attempts != 2 || schema != ServedSchema() || winning.schema != schema || winning.layout.Schema() != schema {
				t.Fatalf("attempts=%d checked=%d made=%d layout=%d served=%d error=%v", attempts, schema.Serial(), winning.schema.Serial(), winning.layout.Schema().Serial(), ServedSchema().Serial(), err)
			}
			if discarded.markdown == winning.markdown || discarded.schema == winning.schema {
				t.Fatal("the install did not change both the task's spelling and its schema")
			}
			markdown, offsets, layout := measuredReadbackLayout(t, after)
			if winning.markdown != markdown || !reflect.DeepEqual(winning.offsets, offsets) || !reflect.DeepEqual(winning.layout.measurements(), layout.measurements()) {
				t.Fatalf("winning step is not the installed schema's whole rendering: %+v", winning)
			}
			if !winning.written || winning.stored.Refusal != nil || !winning.layout.BlocksMeasured() {
				t.Fatalf("winning step lost its measurements or verdict: %+v", winning)
			}
			back, err := ParseRendering(winning.markdown)
			if err != nil || back.Children[0].Attrs.Block["size"] != float64(30) {
				t.Fatalf("winning spelling does not parse as the task's minutes: %v", err)
			}
		})
	}
}

//nolint:paralleltest // It installs process-wide block schemas.
func TestMeasuredReadbackRepeatsUntilNoInstallOvertakesIt(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	schemas := paritySchemas(t)
	if err := Install(schemas[0]); err != nil {
		t.Fatal(err)
	}
	tree := &Node{Type: "doc", Children: []*Node{paragraph("one"), paragraph("two")}}
	const installs = 3
	attempts := 0
	made, schema, err := UnderOneSchema(t.Context(), func(schema Schema) (measuredSchemaStep, error) {
		attempts++
		markdown, offsets, layout := measuredReadbackLayout(t, tree)
		if attempts <= installs {
			if err := Install(schemas[attempts%2]); err != nil {
				t.Fatal(err)
			}
		}
		return measuredSchemaStep{markdown: markdown, offsets: offsets, layout: layout, schema: schema}, nil
	})
	if err != nil || attempts != installs+1 || schema != ServedSchema() || made.schema != schema || made.layout.Schema() != schema || !made.layout.BlocksMeasured() {
		t.Fatalf("attempts=%d made=%d layout=%d served=%d error=%v, want the attempt after the last install", attempts, made.schema.Serial(), made.layout.Schema().Serial(), ServedSchema().Serial(), err)
	}
}
