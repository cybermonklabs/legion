//go:build testhooks

package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/contracts"
)

func TestMinutesAttributeValueRoundTrips(t *testing.T) {
	useTestBlockSchema(t, minutesTestSchema(nil))
	attr := BlockAttributeSchema{Kind: BlockAttributeMinutes}
	for _, row := range minutesTestCorpus(t).Valid {
		t.Run(row.Written, func(t *testing.T) {
			value, err := parseTypedAttributeValue("timed", "duration", attr, row.Written)
			if err != nil || value != row.Minutes {
				t.Fatalf("parse minutes %q = %v, %v; want %v", row.Written, value, err, row.Minutes)
			}
			tree, err := Parse(":::timed{#timed-1 duration=\"" + row.Written + "\"}\nBody.\n:::\n")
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
				if want := fmt.Sprintf("%.0f", row.Minutes); text != want {
					t.Fatalf("encode %v (%T) = %q, want the plain integer %q", value, value, text, want)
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
			want := fmt.Sprintf(":::timed{#timed-1 duration=\"%.0f\"}\nBody.\n:::\n", row.Minutes)
			if rendered != want {
				t.Fatalf("canonical minutes = %q, want %q", rendered, want)
			}
			back, err := Parse(rendered)
			if err != nil || !tree.Equal(back) {
				t.Fatalf("parse canonical minutes: %v", err)
			}
			// Edit a reloaded Yjs block through the production typed-attribute command, then
			// send its update to a second reader.
			reloadedFragment := reloaded.GetXmlFragment("prosemirror")
			for _, next := range []float64{90, 1, contracts.MinutesAttributeMax} {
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
	t.Run("omitted", func(t *testing.T) {
		tree, err := Parse(":::timed{#timed-1}\nBody.\n:::\n")
		if err != nil {
			t.Fatal(err)
		}
		if got, held := tree.Children[0].Attrs.Block["duration"]; held {
			t.Fatalf("omitted duration with no default = %v (%T), want absent", got, got)
		}
		if rendered, err := Render(tree); err != nil || strings.Contains(rendered, "duration=") {
			t.Fatalf("omitted duration rendered as %q: %v", rendered, err)
		}
	})
	for _, value := range []float64{1, 45, contracts.MinutesAttributeMax} {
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
	t.Run("explicit_least_value_replaces_default", func(t *testing.T) {
		useTestBlockSchema(t, minutesTestSchema(float64(45)))
		tree, err := Parse(":::timed{#timed-1}\nBody.\n:::\n")
		if err != nil {
			t.Fatal(err)
		}
		if got := tree.Children[0].Attrs.Block["duration"]; got != float64(45) {
			t.Fatalf("initial duration = %v, want numeric default 45", got)
		}
		edited, err := SetBlockAttributes(tree, "timed-1", map[string]any{"duration": float64(1)})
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
		if got := fromJSON.Children[0].Attrs.Block["duration"]; got != float64(1) {
			t.Fatalf("JSON changed explicit 1 to %v with default 45", got)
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
		if got, ok := coreNumber(read.Children[0].Attrs.Block["duration"]); !ok || got != 1 {
			t.Fatalf("Yjs changed explicit 1 to %v with default 45", got)
		}
		rendered, err := Render(read)
		if err != nil {
			t.Fatal(err)
		}
		const want = ":::timed{#timed-1 duration=\"1\"}\nBody.\n:::\n"
		if rendered != want {
			t.Fatalf("explicit 1 rendered as %q, want %q", rendered, want)
		}
		back, err := Parse(rendered)
		if err != nil {
			t.Fatal(err)
		}
		if got := back.Children[0].Attrs.Block["duration"]; got != float64(1) {
			t.Fatalf("Markdown changed explicit 1 to %v with default 45", got)
		}
	})
}

func TestMinutesAttributeRefusesInvalidForms(t *testing.T) {
	// A default, so a null the tree holds is a value refused rather than one read as absent.
	useTestBlockSchema(t, minutesTestSchema(float64(45)))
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
		-1.0, 1.5, math.NaN(), math.Inf(1), math.Inf(-1), float64(maxHeldMinutes + 1), int64(maxHeldMinutes + 1),
		"90", "45m", true, []string{"45"}, nil,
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
	// A whole count outside 1..contracts.MinutesAttributeMax is one a document may hold: a tree
	// holding it is valid and renders it as the plain count, but no default and no write sets it.
	for _, value := range []any{
		0.0, math.Copysign(0, -1), float64(contracts.MinutesAttributeMax + 1), int64(contracts.MinutesAttributeMax + 1),
		int64(0), float64(maxHeldMinutes),
	} {
		count, _ := coreNumber(value)
		if err := validateAttributeValue("timed", "duration", attr, value); err != nil {
			t.Errorf("validate the held count %v (%T): %v", value, value, err)
		}
		if text, err := encodeTypedAttribute("timed", "duration", attr, value); err != nil || text != fmt.Sprintf("%.0f", math.Abs(count)) {
			t.Errorf("encode the held count %v (%T) = %q, %v; want the plain count", value, value, text, err)
		}
		if err := validateBlockSchema(minutesTestSchema(value)); err == nil || !strings.Contains(err.Error(), minutesAttributeRule) {
			t.Errorf("default %v (%T) = %v; want the refusal saying %s", value, value, err, minutesAttributeRule)
		}
		tree, err := Parse(":::timed{#timed-1}\nBody.\n:::\n")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := SetBlockAttributes(tree, "timed-1", map[string]any{"duration": value}); !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), `attribute "duration" `+minutesAttributeRule) {
			t.Errorf("setting duration %v (%T) = %v; want the refusal saying %s", value, value, err, minutesAttributeRule)
		}
		tree.Children[0].Attrs.Block["duration"] = value
		if err := tree.Validate(); err != nil {
			t.Errorf("a tree holding the count %v (%T): %v", value, value, err)
		}
	}
}

// A document a build stored with a `minutes` value written as ASCII digits followed by one `m`
// (duration="90m") reads as that many minutes in every read of a stored document
// (parseStoredTypedAttributeValue), a count outside 1..contracts.MinutesAttributeMax among them
// (`0m`, `12000m`), and so does a plain count outside it (duration="12000"), which a document holds
// once a write left such a count unchanged: the parse (Parse, ParseRendering,
// ParseRenderingWithBlockIDs, ParseWithSourceStarts, RenderingOutline), a version's source
// (VersionSource), whose listed value travels as the JSON number, the display read, Yjs, seeded
// with the document that holds it (UpdateHolding), and the read-back that renders it again and
// compares (RenderingOf, readsAsRendering, FragmentReadsAs), which renders the plain count. An edit
// of another part of the document keeps the count, renders it as the plain count and reads back,
// and so does a write of the plain count over the document that holds it, or of the same count
// under its attribute. Every write's parse refuses the `m` form, in the words it refuses any other
// value with: a whole document's (ParseForWrite, ParseWritten, ParseWrittenAsReplacement), one
// written over a document that holds the count, and a fragment's (ParseFragment,
// ParseFragmentHolding, ParseFragmentInto). A write that sets a count outside the bound, or changes
// one to another such count, is refused in the same words. Every value the corpus refuses is
// refused by the stored read and by a write too.
func TestMinutesAttributeReadsStoredCountsAndKeepsThoseAWriteLeavesUnchanged(t *testing.T) {
	useTestBlockSchema(t, minutesTestSchema(nil))
	attr := BlockAttributeSchema{Kind: BlockAttributeMinutes}
	corpus := minutesTestCorpus(t)
	if len(corpus.Stored) == 0 || len(corpus.Held) == 0 {
		t.Fatal("the corpus lists no stored form or no held count")
	}
	refusal := `attribute "duration" ` + minutesAttributeRule
	refused := func(t *testing.T, what string, err error) {
		t.Helper()
		if !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), refusal) {
			t.Errorf("%s = %v; want ErrSchema ending %q", what, err, refusal)
		}
	}
	block := func(written, body string) string {
		return ":::timed{#timed-1 duration=\"" + written + "\"}\n" + body + "\n:::\n"
	}
	for _, row := range append(slices.Clone(corpus.Stored), corpus.Held...) {
		t.Run(row.Written, func(t *testing.T) {
			markdown := block(row.Written, "Body.")
			count := fmt.Sprintf("%.0f", row.Minutes)
			rendering := block(count, "Body.")
			holds := func(what string, tree *Node, err error) {
				t.Helper()
				if err != nil {
					t.Errorf("%s: %v", what, err)
					return
				}
				if got := tree.Children[0].Attrs.Block["duration"]; tree.Children[0].Type != "timed" || got != row.Minutes {
					t.Errorf("%s holds a %s with duration %v (%T), want a timed block holding %v", what, tree.Children[0].Type, got, got, row.Minutes)
				}
			}
			if value, err := parseStoredTypedAttributeValue("timed", "duration", attr, row.Written); err != nil || value != row.Minutes {
				t.Errorf("the stored read of %q = %v, %v; want %v", row.Written, value, err, row.Minutes)
			}
			minted := 0
			for name, read := range map[string]func() (*Node, error){
				"Parse":          func() (*Node, error) { return Parse(markdown) },
				"ParseRendering": func() (*Node, error) { return ParseRendering(markdown) },
				"ParseRenderingWithBlockIDs": func() (*Node, error) {
					return ParseRenderingWithBlockIDs(markdown, func() string {
						minted++
						return fmt.Sprintf("minted-%d", minted)
					})
				},
				"ParseWithSourceStarts": func() (*Node, error) {
					tree, _, err := ParseWithSourceStarts(markdown)
					return tree, err
				},
				"ReadForDisplay": func() (*Node, error) { return ReadForDisplay(markdown, DisplayLatest), nil },
			} {
				tree, err := read()
				holds(name+" of "+markdown, tree, err)
			}
			if outline, err := RenderingOutline(markdown); err != nil || len(outline.TypedBlocks) != 1 {
				t.Errorf("RenderingOutline of %q = %+v, %v; want its one typed block", markdown, outline, err)
			}
			listed, err := VersionSource(markdown)
			if err != nil || len(listed) == 0 || listed[0].Typed == nil || len(listed[0].Typed.Attributes) != 1 {
				t.Fatalf("VersionSource of %q = %+v, %v; want the typed block and its one attribute", markdown, listed, err)
			}
			listedValue := listed[0].Typed.Attributes[0]
			wire, err := json.Marshal(listedValue)
			if want := `{"name":"duration","value":` + count + `,"kind":"minutes"}`; listedValue.Value != row.Written || err != nil || string(wire) != want {
				t.Errorf("VersionSource lists %+v, travelling as %s (%v); want the value %q travelling as %s", listedValue, wire, err, row.Written, want)
			}
			again, read, err := RenderingOf(markdown)
			if !read || err != nil || again != rendering {
				t.Errorf("RenderingOf(%q) = %q, %t, %v; want %q", markdown, again, read, err, rendering)
			}
			if !readsAsRendering(markdown, rendering) || !FragmentReadsAs(markdown, rendering) {
				t.Errorf("%q does not read as %q", markdown, rendering)
			}

			live, err := Parse(markdown)
			if err != nil {
				t.Fatal(err)
			}
			doc := crdt.New()
			fragment := doc.GetXmlFragment("prosemirror")
			if err := doc.TransactE(func(txn *crdt.Transaction) error { return UpdateHolding(txn, fragment, live, live) }); err != nil {
				t.Errorf("write duration %q to Yjs: %v", row.Written, err)
			}
			fromYjs, err := Read(fragment)
			holds("Yjs", fromYjs, err)
			// The write gate (refuseUncreatable) judges Update as it judges a parse: no write gives a
			// document that holds no count one outside the bound.
			blank := crdt.New()
			blankFragment := blank.GetXmlFragment("prosemirror")
			err = blank.TransactE(func(txn *crdt.Transaction) error { return Update(txn, blankFragment, live) })
			if row.Minutes < 1 || row.Minutes > contracts.MinutesAttributeMax {
				refused(t, "the Update of duration "+row.Written+" into a document holding none", err)
			} else if err != nil {
				t.Errorf("the Update of duration %q into a document holding none: %v", row.Written, err)
			}

			// An edit of another part of the document keeps the count.
			paragraph := cloneNode(live.Children[0].Children[0])
			paragraph.Children[0].Text = "Body changed."
			after, err := SetBlockBody(live, "timed-1", []*Node{paragraph}, nil)
			holds("the edit beside duration "+row.Written, after, err)
			if err == nil {
				if err := RefuseMisreadWrite(live, after); err != nil {
					t.Errorf("the edit beside duration %q reads back otherwise: %v", row.Written, err)
				}
				if err := RefuseMisreadDocument(after); err != nil {
					t.Errorf("the document the edit beside duration %q leaves reads back otherwise: %v", row.Written, err)
				}
				if rendered, err := Render(after); err != nil || rendered != block(count, "Body changed.") {
					t.Errorf("the edit beside duration %q renders %q, %v; want the plain count", row.Written, rendered, err)
				}
			}
			kept, err := ParseForWrite(rendering, live)
			holds("the write of "+rendering+" over the document holding it", kept, err)
			same, err := SetBlockAttributes(live, "timed-1", map[string]any{"duration": row.Minutes})
			holds("setting duration to the count it holds", same, err)

			if strings.HasSuffix(row.Written, "m") {
				if _, err := parseTypedAttributeValue("timed", "duration", attr, row.Written); err == nil || err.Error() != refusal {
					t.Errorf("the write's read of %q = %v; want the refusal %q", row.Written, err, refusal)
				}
				for name, write := range map[string]func() error{
					"ParseForWrite": func() error { _, err := ParseForWrite(markdown, nil); return err },
					"ParseForWrite over the document holding the count": func() error {
						_, err := ParseForWrite(markdown, live)
						return err
					},
					"ParseWritten": func() error { _, _, err := ParseWritten(markdown, nil); return err },
					"ParseWrittenAsReplacement": func() error {
						_, _, err := ParseWrittenAsReplacement(markdown)
						return err
					},
					"ParseFragment": func() error { _, err := ParseFragment(markdown, true, NewWriteBudget()); return err },
					"ParseFragmentHolding": func() error {
						_, err := ParseFragmentHolding(markdown, false, NewWriteBudget(), live)
						return err
					},
					"ParseFragmentInto": func() error {
						_, err := ParseFragmentInto(markdown, "callout", NewWriteBudget(), live)
						return err
					},
				} {
					refused(t, name+" of "+markdown, write())
				}
			}
			if _, inBound := minutesAttributeValue(row.Minutes); inBound {
				return
			}
			_, err = ParseForWrite(rendering, nil)
			refused(t, "the write of "+rendering+" over no document", err)
			_, err = ParseFragment(rendering, true, NewWriteBudget())
			refused(t, "the fragment "+rendering, err)
			other, err := Parse(block("45", "Body."))
			if err != nil {
				t.Fatal(err)
			}
			_, err = SetBlockAttributes(other, "timed-1", map[string]any{"duration": row.Minutes})
			refused(t, "setting duration "+count+" on a block holding 45", err)
			_, err = ParseForWrite(rendering, other)
			refused(t, "the write of "+rendering+" over a document holding 45", err)
			changed := 0.0
			if row.Minutes == 0 {
				changed = float64(contracts.MinutesAttributeMax + 1)
			}
			_, err = SetBlockAttributes(live, "timed-1", map[string]any{"duration": changed})
			refused(t, fmt.Sprintf("changing duration %s to %.0f", count, changed), err)
		})
	}
	for _, raw := range corpus.Invalid {
		if _, err := parseStoredTypedAttributeValue("timed", "duration", attr, raw); err == nil || err.Error() != refusal {
			t.Errorf("the stored read of %q = %v; want the refusal %q", raw, err, refusal)
		}
		_, err := ParseForWrite(block(escapeDirectiveAttribute(raw), "Body."), nil)
		refused(t, fmt.Sprintf("the write of duration %q", raw), err)
	}
}
