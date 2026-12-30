//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// A document's footnote parse read after a schema install that respells a nested callout answers
// the nested blocks the installed schema's rendering places, not the ones kept from before it.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAFootnoteParseAfterASchemaInstallAnswersTheInstalledSchemasNesting(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	tree, err := pmdoc.ParseRendering("- An item.\n\n  :::callout{#c1}\n  Inside the callout.\n  :::\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	before := core.FootnoteParseOfForTest(t.Context(), markdown, "document", true)
	if len(before.Nested) == 0 {
		t.Fatalf("before the install the parse of %q places no nested block, so the row proves nothing", markdown)
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatalf("install the schema that makes callout's kind creatable: %v", err)
	}
	installed, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatal(err)
	}
	want := core.NestedBlocksForTest(markdown, installed)
	if slices.Equal(want, before.Nested) {
		t.Fatalf("the install leaves the nested blocks of %q as they were, %v, so the row proves nothing", markdown, want)
	}
	if got := core.FootnoteParseOfForTest(t.Context(), markdown, "document", true).Nested; !slices.Equal(got, want) {
		t.Errorf("after the install the parse places the nested blocks %v, want the installed schema's %v", got, want)
	}
}

//nolint:paralleltest // It installs the process-wide block schema during complete read preparation.
func TestAFootnoteParsePublishesOnlyItsAcceptedResponseAttempt(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	for _, moves := range []int{1, 2} {
		name := "one install"
		if moves == 2 {
			name = "two installs"
		}
		t.Run(name, func(t *testing.T) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			markdown := "- A nested " + name + ".\n\n  :::callout{#c1}\n  A note[^staged].\n  :::\n\n[^staged]: Its definition.\n"
			sum := pmdoc.TextSum(markdown)
			core.FootnoteParsesForTest.DeleteFunc(func(key core.FootnoteParseKeyForTest) bool { return core.FootnoteParseKeySumForTest(&key) == sum })
			t.Cleanup(func() {
				core.FootnoteParsesForTest.DeleteFunc(func(key core.FootnoteParseKeyForTest) bool { return core.FootnoteParseKeySumForTest(&key) == sum })
			})
			var schemas []pmdoc.Schema
			attempts := 0
			parse, _, err := texttrees.PrepareDisplayResponse(t.Context(), func(ctx context.Context, schema pmdoc.Schema) (core.FootnoteParseForTest, error) {
				attempts++
				schemas = append(schemas, schema)
				parsed, err := core.ReadFootnoteParseForTest(ctx, markdown, true, true)
				if err != nil {
					return core.FootnoteParseForTest{}, err
				}
				if _, held := core.FootnoteParsesForTest.Get(*core.NewFootnoteParseKeyForTest(core.FootnoteParseKeyFieldsForTest{Sum: sum, Schema: schema, Ranged: true})); held {
					t.Error("a footnote parse published before its response was accepted")
				}
				if attempts <= moves {
					since := 1
					if attempts == 2 {
						since = pmdoc.BuiltSchemaVersion() + 1
					}
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
						t.Fatal(err)
					}
				}
				return parsed, nil
			})
			if attempts != 2 {
				t.Fatalf("attempts=%d error=%v, want two complete attempts", attempts, err)
			}
			for index, schema := range schemas {
				_, held := core.FootnoteParsesForTest.Get(*core.NewFootnoteParseKeyForTest(core.FootnoteParseKeyFieldsForTest{Sum: sum, Schema: schema, Ranged: true}))
				if want := moves == 1 && index == 1; held != want {
					t.Errorf("attempt %d held=%t, want %t", index+1, held, want)
				}
			}
			if moves == 2 {
				if !errors.Is(err, pmdoc.ErrSchemaChangedTwice) || parse.Read {
					t.Fatalf("two installs: parse=%+v error=%v, want no parse and the exhausted outer budget", parse, err)
				}
			} else if err != nil || !parse.Read || !slices.Equal(parse.Defined, []string{"staged"}) {
				t.Fatalf("one install: parse=%+v error=%v, want the accepted footnote definition", parse, err)
			}
		})
	}
}

//nolint:paralleltest // It installs the process-wide block schema before a nested parse.
func TestAFootnoteParseDoesNotReadANewerSchemaInsideACapturedAttempt(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	schema := pmdoc.ServedSchema()
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(t.Context(), texttrees.DisplaySchemaKey{}, &texttrees.DisplaySchemaState{Schema: schema, Pinned: true})
	parse, err := core.ReadFootnoteParseForTest(ctx, "A captured note[^captured].\n\n[^captured]: Its definition.\n", true, true)
	if !errors.Is(err, docs.ErrSchemaChangedDuringRead) || parse.Read {
		t.Fatalf("nested parse=%+v error=%v, want the captured attempt refused without a newer-schema parse", parse, err)
	}
}
