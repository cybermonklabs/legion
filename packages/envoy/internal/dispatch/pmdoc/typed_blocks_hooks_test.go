//go:build testhooks

package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func minutesTestSchema(defaultValue any) BlockSchema {
	// Nested default cases start from the embedded inventory, never the already-installed fixture.
	base := embedded.schema
	return BlockSchema{
		Version: base.Version,
		Nodes:   base.Nodes,
		Marks:   base.Marks,
		Types: append(slices.Clone(base.Types), BlockTypeSchema{
			Name: "timed", Content: BlockContentParagraphs, Render: "host",
			Attributes: oneAttribute("duration", BlockAttributeSchema{
				Kind: BlockAttributeMinutes, Default: defaultValue,
			}),
		}),
	}
}

type minutesAttributeTestRow struct {
	Written string  `json:"written"`
	Minutes float64 `json:"minutes"`
}

type minutesAttributeTestCases struct {
	Valid   []minutesAttributeTestRow `json:"valid"`
	Invalid []string                  `json:"invalid"`
}

func minutesTestCorpus(t testing.TB) minutesAttributeTestCases {
	t.Helper()
	raw, err := os.ReadFile("../../../../contracts/fixtures/minutes-attribute-values.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases minutesAttributeTestCases
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

func TestMinutesAttributeValueRoundTrips(t *testing.T) {
	useTestBlockSchema(t, minutesTestSchema(0))
	attr := BlockAttributeSchema{Kind: BlockAttributeMinutes}
	// An omitted attribute reads the numeric zero default, not an empty value.
	rows := append(minutesTestCorpus(t).Valid, minutesAttributeTestRow{})
	for _, row := range rows {
		t.Run(row.Written, func(t *testing.T) {
			if row.Written != "" {
				value, err := parseTypedAttributeValue("timed", "duration", attr, row.Written)
				if err != nil || value != row.Minutes {
					t.Fatalf("parse minutes %q = %v, %v; want %v", row.Written, value, err, row.Minutes)
				}
			}
			attribute := ""
			if row.Written != "" {
				attribute = ` duration="` + row.Written + `"`
			}
			tree, err := Parse(":::timed{#timed-1" + attribute + "}\nBody.\n:::\n")
			if err != nil {
				t.Fatalf("parse fixture markdown: %v", err)
			}
			if got := tree.Children[0].Attrs.Block["duration"]; got != row.Minutes {
				t.Fatalf("parsed duration = %v (%T), want %v", got, got, row.Minutes)
			}
			for _, value := range []any{row.Minutes, int64(row.Minutes)} {
				if err := validateAttributeValue("timed", "duration", attr, value); err != nil {
					t.Fatalf("validate %v (%T): %v", value, value, err)
				}
				text, err := encodeTypedAttribute("timed", "duration", attr, value)
				if err != nil {
					t.Fatalf("encode %v (%T): %v", value, value, err)
				}
				back, err := parseTypedAttributeValue("timed", "duration", attr, text)
				if err != nil || back != row.Minutes {
					t.Fatalf("encoded %q reads as %v, %v; want %v", text, back, err, row.Minutes)
				}
			}
			raw, err := tree.JSON()
			if err != nil {
				t.Fatalf("encode JSON: %v", err)
			}
			fromJSON, err := FromJSON(raw)
			if err != nil || !tree.EqualWithBlockIDs(fromJSON) {
				t.Fatalf("JSON minutes round trip: %v", err)
			}
			doc := crdt.New()
			fragment := doc.GetXmlFragment("prosemirror")
			if err := doc.TransactE(func(txn *crdt.Transaction) error {
				return Update(txn, fragment, fromJSON)
			}); err != nil {
				t.Fatalf("write numeric attribute to Yjs: %v", err)
			}
			reloaded := crdt.New()
			if err := crdt.ApplyUpdateV1(reloaded, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
				t.Fatalf("reload numeric attribute from Yjs: %v", err)
			}
			read, err := Read(reloaded.GetXmlFragment("prosemirror"))
			if err != nil || !tree.EqualWithBlockIDs(read) {
				t.Fatalf("read numeric attribute from Yjs: %v", err)
			}
			rendered, err := Render(read)
			if err != nil {
				t.Fatalf("render numeric attribute: %v", err)
			}
			want := fmt.Sprintf(":::timed{#timed-1 duration=\"%.0fm\"}\nBody.\n:::\n", row.Minutes)
			if rendered != want {
				t.Fatalf("canonical minutes = %q, want %q", rendered, want)
			}
			back, err := Parse(rendered)
			if err != nil || !tree.Equal(back) {
				t.Fatalf("parse canonical minutes: %v", err)
			}
			// Edit a reloaded Yjs block through the production typed-attribute command, then
			// send its update to a second reader. Zero must be written, not treated as absent.
			reloadedFragment := reloaded.GetXmlFragment("prosemirror")
			for _, next := range []float64{90, 0} {
				edited, err := SetBlockAttributes(read, "timed-1", map[string]any{"duration": next})
				if err != nil {
					t.Fatalf("edit minutes: %v", err)
				}
				if err := reloaded.TransactE(func(txn *crdt.Transaction) error {
					return Update(txn, reloadedFragment, edited)
				}); err != nil {
					t.Fatalf("update reloaded minutes: %v", err)
				}
				if err := crdt.ApplyUpdateV1(doc, crdt.EncodeStateAsUpdateV1(reloaded, nil), nil); err != nil {
					t.Fatalf("send edited minutes: %v", err)
				}
				read, err = Read(fragment)
				if err != nil {
					t.Fatalf("read edited minutes: %v", err)
				}
				if got, ok := coreNumber(read.Children[0].Attrs.Block["duration"]); !ok || got != next {
					t.Fatalf("edited minutes = %v; want %v", got, next)
				}
			}
		})
	}
	for _, value := range []float64{0, 45, maxWholeMinutes} {
		t.Run(fmt.Sprintf("default_%.0f", value), func(t *testing.T) {
			useTestBlockSchema(t, minutesTestSchema(value))
			tree, err := Parse(":::timed{#timed-1}\nBody.\n:::\n")
			if err != nil {
				t.Fatal(err)
			}
			if got := tree.Children[0].Attrs.Block["duration"]; got != value {
				t.Fatalf("numeric default = %v (%T), want %v", got, got, value)
			}
			rendered, err := Render(tree)
			if err != nil {
				t.Fatal(err)
			}
			back, err := Parse(rendered)
			if err != nil || !tree.Equal(back) {
				t.Fatalf("numeric default round trip: %v", err)
			}
		})
	}
	t.Run("explicit_zero_replaces_nonzero_default", func(t *testing.T) {
		useTestBlockSchema(t, minutesTestSchema(45))
		tree, err := Parse(":::timed{#timed-1}\nBody.\n:::\n")
		if err != nil {
			t.Fatal(err)
		}
		if got := tree.Children[0].Attrs.Block["duration"]; got != float64(45) {
			t.Fatalf("initial duration = %v, want numeric default 45", got)
		}
		edited, err := SetBlockAttributes(tree, "timed-1", map[string]any{"duration": float64(0)})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := edited.JSON()
		if err != nil {
			t.Fatal(err)
		}
		fromJSON, err := FromJSON(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := fromJSON.Children[0].Attrs.Block["duration"]; got != float64(0) {
			t.Fatalf("JSON changed explicit zero to %v with default 45", got)
		}
		doc := crdt.New()
		fragment := doc.GetXmlFragment("prosemirror")
		if err := doc.TransactE(func(txn *crdt.Transaction) error {
			return Update(txn, fragment, fromJSON)
		}); err != nil {
			t.Fatal(err)
		}
		reloaded := crdt.New()
		if err := crdt.ApplyUpdateV1(reloaded, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
			t.Fatal(err)
		}
		read, err := Read(reloaded.GetXmlFragment("prosemirror"))
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := coreNumber(read.Children[0].Attrs.Block["duration"]); !ok || got != 0 {
			t.Fatalf("Yjs changed explicit zero to %v with default 45", got)
		}
		rendered, err := Render(read)
		if err != nil {
			t.Fatal(err)
		}
		const want = ":::timed{#timed-1 duration=\"0m\"}\nBody.\n:::\n"
		if rendered != want {
			t.Fatalf("explicit zero rendered as %q, want %q", rendered, want)
		}
		back, err := Parse(rendered)
		if err != nil {
			t.Fatal(err)
		}
		if got := back.Children[0].Attrs.Block["duration"]; got != float64(0) {
			t.Fatalf("Markdown changed explicit zero to %v with default 45", got)
		}
	})
}

func TestMinutesAttributeRefusesInvalidForms(t *testing.T) {
	useTestBlockSchema(t, minutesTestSchema(0))
	attr := BlockAttributeSchema{Kind: BlockAttributeMinutes}
	for _, raw := range minutesTestCorpus(t).Invalid {
		if _, err := parseTypedAttributeValue("timed", "duration", attr, raw); err == nil || !strings.Contains(err.Error(), "duration") {
			t.Errorf("parse %q = %v; want a refusal naming duration", raw, err)
		}
		// Attribute character references carry the trailing newline through the directive reader.
		encoded := escapeDirectiveAttribute(raw)
		if _, err := Parse(":::timed{#timed-1 duration=\"" + encoded + "\"}\nBody.\n:::\n"); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "duration") {
			t.Errorf("markdown duration %q = %v; want ErrSchema naming duration", raw, err)
		}
	}
	for _, value := range []any{
		-1.0, 1.5, math.NaN(), math.Inf(1), math.Inf(-1), float64(maxWholeMinutes + 1),
		int64(maxWholeMinutes + 1), "45m", true, []string{"45m"}, nil,
	} {
		if err := validateAttributeValue("timed", "duration", attr, value); err == nil || !strings.Contains(err.Error(), "duration") {
			t.Errorf("validate %v (%T) = %v; want a refusal naming duration", value, value, err)
		}
		if _, err := encodeTypedAttribute("timed", "duration", attr, value); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "duration") {
			t.Errorf("encode %v (%T) = %v; want ErrSchema naming duration", value, value, err)
		}
		if value != nil {
			if err := validateBlockSchema(minutesTestSchema(value)); err == nil || !strings.Contains(err.Error(), "duration") {
				t.Errorf("default %v (%T) = %v; want a refusal naming duration", value, value, err)
			}
		}
		tree, err := Parse(":::timed{#timed-1}\nBody.\n:::\n")
		if err != nil {
			t.Fatal(err)
		}
		tree.Children[0].Attrs.Block["duration"] = value
		if err := tree.Validate(); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "duration") {
			t.Errorf("tree duration %v (%T) = %v; want ErrSchema naming duration", value, value, err)
		}
	}
}
