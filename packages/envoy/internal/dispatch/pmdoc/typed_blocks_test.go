package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTypedBlockDirectiveRoundTrips(t *testing.T) {
	SetBlockIDGenerator(func() string { return "generated-paragraph" })
	t.Cleanup(func() { SetBlockIDGenerator(nil) })

	const markdown = ":::callout{#callout-1 kind=\"warning\" title=\"Read this\"}\nBody text.\n:::\n"
	doc, err := Parse(markdown)
	if err != nil {
		t.Fatalf("parse typed block: %v", err)
	}
	want := &Node{Type: "doc", Children: []*Node{{
		Type:  "callout",
		Attrs: Attrs{BlockID: Some("callout-1"), Block: BlockValues{"kind": "warning", "title": "Read this"}},
		Children: []*Node{{
			Type:     "paragraph",
			Attrs:    Attrs{BlockID: Some("generated-paragraph")},
			Children: []*Node{{Type: "text", Text: "Body text."}},
		}},
	}}}
	if !doc.EqualWithBlockIDs(want) {
		gotJSON, _ := doc.JSON()
		wantJSON, _ := want.JSON()
		t.Fatalf("parsed typed block = %s, want %s", gotJSON, wantJSON)
	}

	rendered, err := Render(doc)
	if err != nil {
		t.Fatalf("render typed block: %v", err)
	}
	if rendered != markdown {
		t.Fatalf("typed block round-trip = %q, want %q", rendered, markdown)
	}
}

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

// minutesAttributeTestRow is a written `minutes` value and the minutes it reads as.
type minutesAttributeTestRow struct {
	Written string  `json:"written"`
	Minutes float64 `json:"minutes"`
}

type minutesAttributeTestCases struct {
	Valid   []minutesAttributeTestRow `json:"valid"`
	Held    []minutesAttributeTestRow `json:"held"`
	Stored  []minutesAttributeTestRow `json:"stored"`
	Invalid []string                  `json:"invalid"`
}

// minutesTestCorpus is the written `minutes` values the kind reads and a write may set (Valid),
// the plain counts outside 1..contracts.MinutesAttributeMax a document may hold, which a read takes
// and a write keeps but never sets (Held), the counts written with one `m` that only the read of a
// stored document takes (Stored), and those refused everywhere (Invalid), from the corpus the
// editor's block-schema.test.ts and manifest-schema.test.ts read too.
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

// A typed block's id is written so that Go and the browser editor's engine both read it back as
// the tree holds it, whatever a browser's update set it to (TypedBlockIDAttribute): `#id` when the
// editor's parser reads all of it as that shortcut and it holds no `&`, else `id="…"` with `&`,
// `"`, line feeds and carriage returns as character references. The cases are the one table
// @legion/contracts holds, so a client finding a block's opener in a version's markdown
// (typedBlockIdAttribute) looks for the spelling the renderer wrote:
// `testdata/typed-block-id-spellings.json` is generated from DISPATCH_TYPED_BLOCK_ID_SPELLINGS,
// which `packages/contracts/src/dispatch-block-ref.test.ts` holds this file to. A typed block always
// has an id, so the table's empty one, which the renderer refuses, is checked against the writer
// alone. One case is this test's own: U+0000 is written U+FFFD, as markdown reads it
// (withNulsWritten), so the id reads back with each U+0000 as U+FFFD.
func TestATypedBlockIDReadsBackAsWritten(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/typed-block-id-spellings.json")
	if err != nil {
		t.Fatalf("read table: %v", err)
	}
	var rows []struct {
		ID      string `json:"id"`
		Written string `json:"written"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("parse table: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("the shared typed block id table is empty")
	}
	type readBack struct{ id, opening, read string }
	cases := []readBack{{id: "c\x00d", opening: "#c\uFFFDd", read: "c\uFFFDd"}}
	for _, row := range rows {
		if row.ID == "" {
			if written := TypedBlockIDAttribute(row.ID); written != row.Written {
				t.Errorf("TypedBlockIDAttribute(%q) = %q, want %q", row.ID, written, row.Written)
			}
			continue
		}
		cases = append(cases, readBack{id: row.ID, opening: row.Written, read: row.ID})
	}
	markdowns := make([]string, len(cases))
	for index, test := range cases {
		markdowns[index] = mustRender(t, &Node{Type: "doc", Children: []*Node{{
			Type:     "callout",
			Attrs:    Attrs{BlockID: Some(test.id), Block: BlockValues{"kind": "note", "title": ""}},
			Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Body."}}}},
		}}})
	}
	for index, test := range cases {
		markdown := markdowns[index]
		if want := ":::callout{" + test.opening + " "; !strings.HasPrefix(markdown, want) {
			t.Errorf("id %q renders %q, want it opening %q", test.id, markdown, want)
			continue
		}
		doc, err := Parse(markdown)
		if err != nil {
			t.Errorf("id %q: Parse(%q) = %v", test.id, markdown, err)
			continue
		}
		if id := doc.Children[0].ID(); id != test.read {
			t.Errorf("id %q: Parse(%q) reads the id %q, want %q", test.id, markdown, id, test.read)
		}
	}
	for index, engine := range engineReadings(t, markdowns) {
		test := cases[index]
		if engine == nil || len(engine.Children) == 0 || engine.Children[0].Type != "callout" {
			t.Errorf("id %q: the engine does not read %q as a callout", test.id, markdowns[index])
			continue
		}
		if id := engine.Children[0].ID(); id != test.read {
			t.Errorf("id %q: the engine reads %q with the id %q, want %q", test.id, markdowns[index], id, test.read)
		}
	}
}

// The reader takes a typed block's id as the browser editor's parser does - a `#` shortcut, or an
// `id="…"` attribute with each character reference decoded and a backslash kept - and refuses what
// that parser would read otherwise or not at all: a shortcut a quote, `<`, `=`, `>` or a backtick
// voids, one holding `&`, which it decodes, one ending at `#`, `.` or `}`, an id written twice
// (the editor keeps the last), an `id` with no value or an empty one (the editor mints one), and the
// tree's own name for the id, `blockId`, which the editor refuses as undeclared.
func TestTheTypedBlockIDSpellingsTheReaderTakesAndRefuses(t *testing.T) {
	t.Parallel()
	read := []struct{ attributes, id string }{
		{`#a`, "a"},
		{`id="a"`, "a"},
		{`id="a b"`, "a b"},
		{`id="a\b"`, `a\b`},
		{`id="R&D"`, "R&D"},
		{`id="R&amp;D"`, "R&D"},
		{`id="a&#x22;b"`, `a"b`},
		{`kind="note" id="a"`, "a"},
	}
	markdowns := make([]string, len(read))
	for index, test := range read {
		markdowns[index] = ":::callout{" + test.attributes + "}\nBody.\n:::\n"
		doc, err := Parse(markdowns[index])
		if err != nil {
			t.Errorf("Parse(%q) = %v, want the id %q", markdowns[index], err, test.id)
			continue
		}
		if id := doc.Children[0].ID(); id != test.id {
			t.Errorf("Parse(%q) reads the id %q, want %q", markdowns[index], id, test.id)
		}
	}
	for index, engine := range engineReadings(t, markdowns) {
		if engine == nil || len(engine.Children) == 0 || engine.Children[0].ID() != read[index].id {
			t.Errorf("the engine does not read %q with the id %q", markdowns[index], read[index].id)
		}
	}

	for _, attributes := range []string{
		`#`,
		`#a b`,
		`#a"b`,
		`#a'b`,
		`#a<b`,
		`#a=b`,
		"#a`b",
		`#R&amp;D`,
		`#R&D`,
		`#a.b`,
		`#a#b`,
		`#a id="b"`,
		`id="a" #b`,
		`id="a" id="b"`,
		`id`,
		`id kind="note"`,
		`id=""`,
		`id='a'`,
		`id=a`,
		`id="a`,
		`id="a"b`,
		`blockId="a"`,
	} {
		markdown := ":::callout{" + attributes + "}\nBody.\n:::\n"
		if _, err := Parse(markdown); !errors.Is(err, ErrSchema) {
			t.Errorf("Parse(%q) = %v, want a schema refusal", markdown, err)
		}
	}
}

// A typed block's markdown reads `id="…"` as its block id and its tree holds that id as blockId,
// so the schema refuses an attribute of either name.
func TestABlockSchemaRefusesAnAttributeNamingTheBlockID(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"id", BlockIDAttr} {
		err := validateBlockSchema(BlockSchema{Version: 1, Types: []BlockTypeSchema{{
			Name: "test", Content: BlockContentParagraphs, Render: "host",
			Attributes: oneAttribute(name, BlockAttributeSchema{Kind: BlockAttributeString}),
		}}})
		if err == nil || !strings.Contains(err.Error(), "names the block id") {
			t.Errorf("an attribute named %q: validateBlockSchema = %v, want it refused", name, err)
		}
	}
}

// A typed block is closed by a line of exactly its fence's colons here and, in the browser editor,
// by a line of at least as many indented at most three columns, even inside fenced code, so its
// fence outgrows every such line: a nested typed block's fence, or a line of code, measured with the
// width of the list markers around it; a line in a blockquote closes nothing.
func TestTypedBlockFenceOutgrowsTheColonLinesItHolds(t *testing.T) {
	t.Parallel()
	callout := func(id string, children ...*Node) *Node {
		return &Node{Type: "callout", Attrs: Attrs{BlockID: Some(id), Block: BlockValues{"kind": "note", "title": ""}}, Children: children}
	}
	paragraph := func(text string) *Node {
		return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: text}}}
	}
	code := func(text string) *Node {
		return &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}, Children: []*Node{{Type: "text", Text: text}}}
	}
	listItem := func(children ...*Node) *Node {
		return &Node{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{
			{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(false)}}, Children: children},
		}}
	}
	for _, test := range []struct {
		name  string
		tree  *Node
		fence string
	}{
		{"a callout in a callout", callout("c1", callout("c2", paragraph("x"))), "::::callout"},
		{"a callout in a callout, then a paragraph", callout("c1", callout("c2", paragraph("x")), paragraph("y")), "::::callout"},
		{"a paragraph, then a callout in a callout", callout("c1", paragraph("y"), callout("c2", paragraph("x"))), "::::callout"},
		{"a rule first", callout("c1", &Node{Type: "hr"}, paragraph("y")), ":::callout"},
		{"a rule alone", callout("c1", &Node{Type: "hr"}), ":::callout"},
		{"three deep", callout("c1", callout("c2", callout("c3", paragraph("x")))), ":::::callout"},
		{"code holding a closing line", callout("c1", code("a\n:::\nb")), "::::callout"},
		{"code holding a longer line", callout("c1", paragraph("Intro."), code(":::::  ")), "::::::callout"},
		{"code holding a line indented three spaces", callout("c1", code("   :::")), "::::callout"},
		{"code holding a line indented four spaces", callout("c1", code("    :::")), ":::callout"},
		{"a list item's code, two columns in", callout("c1", listItem(paragraph("item"), code(":::"))), "::::callout"},
		{"a list item's code, four columns in", callout("c1", listItem(paragraph("item"), code("  :::"))), ":::callout"},
		{"a blockquote's code", callout("c1", &Node{Type: "blockquote", Children: []*Node{code(":::")}}), ":::callout"},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := &Node{Type: "doc", Children: []*Node{test.tree, paragraph("After.")}}
			markdown, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(markdown, test.fence+"{") {
				t.Fatalf("Render() = %q, want it to open with %s", markdown, test.fence)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if !back.Equal(doc) {
				got, _ := back.JSON()
				t.Fatalf("Parse(%q) = %s", markdown, got)
			}
		})
	}
}

func TestAskDirectiveRoundTripsOpenAndAnsweredState(t *testing.T) {
	next := 0
	SetBlockIDGenerator(func() string {
		next++
		return fmt.Sprintf("generated-paragraph-%d", next)
	})
	t.Cleanup(func() { SetBlockIDGenerator(nil) })

	const open = ":::ask{#ask-1 urgency=\"high\" multiple=\"false\" state=\"open\"}\nWhich transport should we expose?\n\n- REST: Matches the existing platform\n- gRPC: Adds streaming\n:::\n"
	doc, err := Parse(open)
	if err != nil {
		t.Fatalf("parse open ask: %v", err)
	}
	if got := doc.Children[0].Attrs; !attrsEqual(got, Attrs{
		BlockID: Some("ask-1"),
		Block:   BlockValues{"multiple": false, "state": "open", "urgency": "high"},
	}) {
		t.Fatalf("open ask attrs = %#v", got)
	}
	rendered, err := Render(doc)
	if err != nil {
		t.Fatalf("render open ask: %v", err)
	}
	if rendered != open {
		t.Fatalf("open ask round-trip = %q, want %q", rendered, open)
	}

	const answered = ":::ask{#ask-1 urgency=\"high\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"2026-09-12T13:20:00Z\" selected=\"[&#x22;REST&#x22;]\" answer=\"Ship REST first.\"}\nWhich transport should we expose?\n\n- REST: Matches the existing platform\n- gRPC: Adds streaming\n:::\n"
	doc, err = Parse(answered)
	if err != nil {
		t.Fatalf("parse answered ask: %v", err)
	}
	rendered, err = Render(doc)
	if err != nil {
		t.Fatalf("render answered ask: %v", err)
	}
	if rendered != answered {
		t.Fatalf("answered ask round-trip = %q, want %q", rendered, answered)
	}
}

func TestRetypeBlockKeepsTheBlockIdentityAndParagraphBody(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{
		Type:     "paragraph",
		Attrs:    Attrs{BlockID: Some("question-id")},
		Children: []*Node{{Type: "text", Text: "Which transport should we expose?"}},
	}}}

	retyped, err := RetypeBlock(doc, "question-id", "ask", map[string]any{"urgency": "high", "multiple": true})
	if err != nil {
		t.Fatalf("retype paragraph as ask: %v", err)
	}
	ask := retyped.Children[0]
	if ask.Type != "ask" {
		t.Fatalf("retyped type = %q, want ask", ask.Type)
	}
	// A server attribute has no written default: the retyped ask holds no state until the server
	// writes one (writtenDefault).
	if got := ask.Attrs; !attrsEqual(got, Attrs{
		BlockID: Some("question-id"),
		Block:   BlockValues{"multiple": true, "urgency": "high"},
	}) {
		t.Fatalf("retyped attrs = %#v", got)
	}
	if len(ask.Children) != 1 || ask.Children[0].Type != "paragraph" ||
		ask.Children[0].Attrs.BlockID.Present() {
		t.Fatalf("retyped body = %#v, want paragraph without the moved block id", ask.Children)
	}
}

func TestSetBlockAttributesChangesOnlyTheRequestedTypedBlock(t *testing.T) {
	t.Parallel()
	doc, err := Parse(":::ask{#ask-1 multiple=\"false\" state=\"open\" urgency=\"med\"}\nQuestion?\n:::\n")
	if err != nil {
		t.Fatalf("parse ask: %v", err)
	}
	updated, err := SetBlockAttributes(doc, "ask-1", map[string]any{
		"answer":      "Ship it.",
		"answered_at": "2026-09-12T13:20:00Z",
		"answered_by": "alice",
		"selected":    []string{"Ship"},
		"state":       "answered",
	})
	if err != nil {
		t.Fatalf("set ask answer: %v", err)
	}
	got, err := Render(updated)
	if err != nil {
		t.Fatalf("render updated ask: %v", err)
	}
	want := ":::ask{#ask-1 urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"2026-09-12T13:20:00Z\" selected=\"[&#x22;Ship&#x22;]\" answer=\"Ship it.\"}\nQuestion?\n:::\n"
	if got != want {
		t.Fatalf("updated ask markdown = %q, want %q", got, want)
	}
}

// A plain tree's caller has validated none of it, so a typed block written beside a block the
// schema refuses is refused with that block's own refusal, as Validate gives it of the whole tree;
// the block is found before anything is validated, so an id the tree does not hold is refused as
// missing.
func TestATypedBlockWrittenBesideAnInvalidBlockIsRefused(t *testing.T) {
	t.Parallel()
	doc, err := Parse(":::ask{#ask-1 multiple=\"false\" state=\"open\" urgency=\"med\"}\nQuestion?\n:::\n")
	if err != nil {
		t.Fatalf("parse ask: %v", err)
	}
	doc.Children = append(doc.Children, &Node{
		Type:     "callout",
		Attrs:    Attrs{BlockID: Some("block-1"), Block: BlockValues{"kind": "note", "title": "T", "foo": "x", "bar": "y"}},
		Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Body."}}}},
	})
	want := doc.Validate()
	if want == nil {
		t.Fatal("the fixture's callout validates, and the test needs a block the schema refuses")
	}
	for _, row := range []struct {
		name  string
		write func(id string) (*Node, error)
	}{
		{"SetBlockAttributes", func(id string) (*Node, error) {
			return SetBlockAttributes(doc, id, map[string]any{"urgency": "high"})
		}},
		{"SetBlockBody", func(id string) (*Node, error) {
			return SetBlockBody(doc, id, doc.Children[0].Children, map[string]any{"urgency": "high"})
		}},
	} {
		out, err := row.write("ask-1")
		if err == nil || !errors.Is(err, ErrSchema) || err.Error() != want.Error() {
			t.Errorf("%s of the ask beside the invalid callout = %v, want the whole tree's refusal %q", row.name, err, want)
		}
		if out != nil {
			t.Errorf("%s answered a tree beside its refusal", row.name)
		}
		if _, err := row.write("no-such-block"); !errors.Is(err, ErrTargetNotFound) {
			t.Errorf("%s of a block the tree does not hold = %v, want ErrTargetNotFound", row.name, err)
		}
	}
}

func TestSetBlockBodyReplacesOnlyTheTypedBlocksChildren(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("intro")}, Children: []*Node{{Type: "text", Text: "Before."}}},
		{Type: "ask", Attrs: Attrs{BlockID: Some("ask-1"), Block: BlockValues{"urgency": "med", "state": "open", "answer": "Old answer."}},
			Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Old question?"}}}}},
	}}
	for _, test := range []struct {
		name string
		doc  *Node
		id   string
		kind error
		want string
	}{
		{"not a doc", doc.Children[0], "intro", ErrSchema, "outside Proof schema: SetBlockBody wants a doc"},
		{"empty id", doc, "", ErrSchema, "outside Proof schema: block id is required"},
		{"untyped block", doc, "intro", ErrTargetNotFound, ""},
		{"unknown id", doc, "unknown", ErrTargetNotFound, ""},
		// An empty replacement is not a no-op: the ask's schema refuses the empty body.
		{"nil children", doc, "ask-1", ErrSchema, `outside Proof schema: typed block "ask" requires block children`},
	} {
		t.Run(test.name, func(t *testing.T) {
			out, err := SetBlockBody(test.doc, test.id, nil, nil)
			if out != nil || !errors.Is(err, test.kind) || (test.want != "" && err.Error() != test.want) {
				t.Fatalf("SetBlockBody(%q) = (%v, %v), want (nil, %v) with text %q", test.id, out, err, test.kind, test.want)
			}
		})
	}

	before := cloneNode(doc)
	children := []*Node{
		{Type: "paragraph", Children: []*Node{{Type: "text", Text: "New question?"}}},
		{Type: "paragraph", Children: []*Node{{Type: "text", Text: "New context."}}},
	}
	updated, err := SetBlockBody(doc, "ask-1", children, map[string]any{
		BlockIDAttr: "ignored", "urgency": "high", "answer": nil,
	})
	if err != nil {
		t.Fatalf("replace the ask's body: %v", err)
	}
	want := cloneNode(before)
	want.Children[1].Attrs = Attrs{BlockID: Some("ask-1"), Block: BlockValues{"urgency": "high", "state": "open"}}
	want.Children[1].Children = children
	if !updated.EqualWithBlockIDs(want) {
		t.Fatalf("updated doc = %#v, want %#v", updated, want)
	}
	for i, child := range updated.Children[1].Children {
		if child == children[i] || child.Children[0] == children[i].Children[0] {
			t.Fatalf("updated child %d aliases the supplied subtree", i)
		}
	}
	if !doc.EqualWithBlockIDs(before) {
		t.Fatal("SetBlockBody changed the input doc")
	}
}

func TestTypedStringArrayAttributesRoundTripThroughYjs(t *testing.T) {
	t.Parallel()
	const markdown = ":::ask{#ask-1 urgency=\"med\" multiple=\"false\" state=\"answered\" selected=\"[&#x22;REST&#x22;]\"}\nQuestion?\n:::\n"
	tree, err := Parse(markdown)
	if err != nil {
		t.Fatalf("parse ask: %v", err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return Update(txn, fragment, tree)
	}); err != nil {
		t.Fatalf("write ask to Yjs: %v", err)
	}
	// Encode and reload: attribute values only reach ygo's wire encoder when an update is
	// produced, which is where a Go []string would panic mid-transaction.
	reloaded := crdt.New()
	if err := crdt.ApplyUpdateV1(reloaded, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		t.Fatalf("reload ask update: %v", err)
	}
	read, err := Read(reloaded.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read ask from Yjs: %v", err)
	}
	rendered, err := Render(read)
	if err != nil {
		t.Fatalf("render ask from Yjs: %v", err)
	}
	if rendered != markdown {
		t.Fatalf("Yjs ask round-trip = %q, want %q", rendered, markdown)
	}
}

func TestTypedStringArrayAttributesUpdateAnExistingYjsBlock(t *testing.T) {
	t.Parallel()
	initial, err := Parse(":::ask{#ask-1 multiple=\"false\" state=\"open\" urgency=\"med\"}\nQuestion?\n:::\n")
	if err != nil {
		t.Fatalf("parse open ask: %v", err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return Update(txn, fragment, initial)
	}); err != nil {
		t.Fatalf("write initial ask: %v", err)
	}
	current, err := Read(fragment)
	if err != nil {
		t.Fatalf("read initial ask: %v", err)
	}
	updated, err := SetBlockAttributes(current, "ask-1", map[string]any{
		"answer":      "Ship it.",
		"answered_at": "2026-09-12T13:20:00Z",
		"answered_by": "alice",
		"selected":    []string{"Ship"},
		"state":       "answered",
	})
	if err != nil {
		t.Fatalf("set ask state: %v", err)
	}
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return Update(txn, fragment, updated)
	}); err != nil {
		t.Fatalf("update ask state: %v", err)
	}
	read, err := Read(fragment)
	if err != nil {
		t.Fatalf("read updated ask: %v", err)
	}
	rendered, err := Render(read)
	if err != nil {
		t.Fatalf("render updated ask: %v", err)
	}
	want := ":::ask{#ask-1 urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"2026-09-12T13:20:00Z\" selected=\"[&#x22;Ship&#x22;]\" answer=\"Ship it.\"}\nQuestion?\n:::\n"
	if rendered != want {
		t.Fatalf("updated Yjs ask = %q, want %q", rendered, want)
	}
}

func TestTypedStringArrayAttributesUpdateAfterYjsReload(t *testing.T) {
	t.Parallel()
	initial, err := Parse(":::ask{#ask-1 multiple=\"false\" state=\"open\" urgency=\"med\"}\nQuestion?\n:::\n")
	if err != nil {
		t.Fatalf("parse open ask: %v", err)
	}
	source := crdt.New()
	sourceFragment := source.GetXmlFragment("prosemirror")
	if err := source.TransactE(func(txn *crdt.Transaction) error {
		return Update(txn, sourceFragment, initial)
	}); err != nil {
		t.Fatalf("seed ask: %v", err)
	}
	reloaded := crdt.New()
	if err := crdt.ApplyUpdateV1(reloaded, crdt.EncodeStateAsUpdateV1(source, nil), nil); err != nil {
		t.Fatalf("reload ask: %v", err)
	}
	reloadedFragment := reloaded.GetXmlFragment("prosemirror")
	current, err := Read(reloadedFragment)
	if err != nil {
		t.Fatalf("read reloaded ask: %v", err)
	}
	updated, err := SetBlockAttributes(current, "ask-1", map[string]any{
		"selected": []string{"Ship"},
		"state":    "answered",
	})
	if err != nil {
		t.Fatalf("set ask state: %v", err)
	}
	if err := reloaded.TransactE(func(txn *crdt.Transaction) error {
		return Update(txn, reloadedFragment, updated)
	}); err != nil {
		t.Fatalf("update reloaded ask: %v", err)
	}
}

// A typed block's attributes are a map, so a refusal that named the first undeclared one it met
// named a different one from run to run; it names every undeclared attribute, sorted, reading the
// markdown or checking a tree.
func TestTypedBlockNamesItsUndeclaredAttributesSorted(t *testing.T) {
	t.Parallel()
	const want = `outside Proof schema: typed block "callout" does not declare attributes "bar", "foo"`
	markdown := ":::callout{#block-1 kind=\"note\" title=\"T\" foo=\"x\" bar=\"y\"}\nBody.\n:::\n"
	tree := &Node{Type: "doc", Children: []*Node{{
		Type:     "callout",
		Attrs:    Attrs{BlockID: Some("block-1"), Block: BlockValues{"kind": "note", "title": "T", "foo": "x", "bar": "y"}},
		Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Body."}}}},
	}}}
	// Go starts each map range at a random entry, so a hundred runs meet both orders.
	for run := 0; run < 100; run++ {
		if _, err := Parse(markdown); err == nil || err.Error() != want {
			t.Fatalf("Parse(%q) = %v, want %q", markdown, err, want)
		}
		if err := tree.Validate(); err == nil || err.Error() != want {
			t.Fatalf("Validate() = %v, want %q", err, want)
		}
	}
}

// Every attribute the block list carries (GET /api/v1/artifacts/{id}/blocks) says the kind its
// type declares it, so a reader follows a block[] value as the pointers it holds and reads every
// other kind as text: a check's run is a command, which may quote a dispatch:// reference, and
// no reader may take it for a pointer because of that.
func TestTypedBlockAttributeValuesCarryTheKindTheSchemaDeclares(t *testing.T) {
	t.Parallel()
	const markdown = ":::check{#k1 serves=\"dispatch://CORE-1/spec#b-r1\" surface=\"cli\" run=\"dispatch read --ref dispatch://CORE-1/spec#b-r1\" when=\"before_merge\"}\nThe spec is read.\n:::\n"
	tree, err := Parse(markdown)
	if err != nil {
		t.Fatalf("parse check: %v", err)
	}
	_, offsets, err := RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatalf("render check: %v", err)
	}
	var attributes []model.BlockAttributeValue
	for _, offset := range offsets {
		if offset.ID == "k1" {
			attributes = offset.Attributes
		}
	}
	want := []model.BlockAttributeValue{
		{Name: "serves", Value: "dispatch://CORE-1/spec#b-r1", Kind: "block[]"},
		{Name: "surface", Value: "cli", Kind: "enum"},
		{Name: "run", Value: "dispatch read --ref dispatch://CORE-1/spec#b-r1", Kind: "string"},
		{Name: "when", Value: "before_merge", Kind: "enum"},
	}
	if !reflect.DeepEqual(attributes, want) {
		t.Fatalf("the check's attributes = %+v, want %+v", attributes, want)
	}
}

func TestTypedBlockDirectiveErrorsNameTheProblem(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		markdown string
		want     string
	}{
		{
			name:     "unknown type",
			markdown: ":::unknown{#block-1}\nBody.\n:::\n",
			want:     `unknown typed block "unknown" (known types: ask, callout, check, decision, plan_role, plan_task, reading, requirement)`,
		},
		{
			name:     "invalid enum",
			markdown: ":::callout{#block-1 kind=\"urgent\" title=\"Read this\"}\nBody.\n:::\n",
			want:     `attribute "kind": must be one of note, warning, got "urgent"`,
		},
		{
			name:     "unknown attribute",
			markdown: ":::callout{#block-1 kind=\"note\" title=\"Read this\" priority=\"high\"}\nBody.\n:::\n",
			want:     `does not declare attribute "priority"`,
		},
		{
			// The browser editor's parser reads a name up to a space, so `title\tkind` is one name,
			// which the schema does not declare.
			name:     "a tab after a bare attribute",
			markdown: ":::callout{#block-1 title\tkind=\"warning\"}\nBody.\n:::\n",
			want:     "malformed directives are not supported",
		},
		{
			name:     "a tab after a bare attribute at the end",
			markdown: ":::callout{#block-1 kind=\"warning\" title\t}\nBody.\n:::\n",
			want:     "malformed directives are not supported",
		},
		{
			// The browser editor's parser continues no paragraph in a typed block lazily: the line
			// ends the typed block, where goldmark reads it as the paragraph's.
			name:     "a line continuing a paragraph in a typed block in a list item",
			markdown: "- :::callout{#block-1 kind=\"note\" title=\"T\"}\n  p\ntail\n",
			want:     "a line continuing a paragraph in a typed block from outside the block's container",
		},
		{
			name:     "a line continuing a paragraph in a typed block in a quote",
			markdown: "> :::callout{#block-1 kind=\"note\" title=\"T\"}\n> p\ntail\n",
			want:     "a line continuing a paragraph in a typed block from outside the block's container",
		},
		{
			// The browser editor's parser reads a label holding whitespace as no label.
			name:     "a footnote definition whose label holds whitespace",
			markdown: "[^x y]: note\n",
			want:     "a footnote definition whose label holds whitespace",
		},
		{
			// Goldmark reads a line continuing a quote, a list item or a footnote definition lazily
			// after a table as the table's row; the browser editor's parser ends the table, and
			// every container the line does not continue, there.
			name:     "a lazy line after a table in a quote",
			markdown: "> | a |\n> | - |\n> | b |\ntail\n",
			want:     "a table a line continuing its container lazily would be a row of",
		},
		{
			name:     "a lazy line after a table in a footnote definition in a list item",
			markdown: "x[^n]\n\n* [^n]: | a |\n      | - |\n      | b |\n  tail\n",
			want:     "a table a line continuing its container lazily would be a row of",
		},
		{
			// Goldmark's table is a paragraph, so a line that cannot interrupt one - a list item
			// numbered other than 1, an empty item, indented code - is its row; the browser editor's
			// parser ends its table there and reads the line as that block.
			name:     "an ordered item numbered 2 after a table",
			markdown: "| a | b |\n| - | - |\n| 1 | 2 |\n2. a\n",
			want:     "a table a line opening another block would be a row of",
		},
		{
			name:     "indented code after a table in a quote",
			markdown: "> | a |\n> | - |\n> | b |\n>     code\n",
			want:     "a table a line opening another block would be a row of",
		},
		{
			name:     "an empty item after a table in a footnote definition",
			markdown: "x[^n]\n\n[^n]: | a |\n    | - |\n    | b |\n    *\n",
			want:     "a table a line opening another block would be a row of",
		},
		{
			// A lone `-` under the rows is a setext underline to goldmark, which trims every line of
			// the paragraph before its table transformer reads it, and then an empty list item.
			name:     "indented code before a lone dash after a table",
			markdown: "| a |\n| - |\n    code\n-\n",
			want:     "a table a line opening another block would be a row of",
		},
		{
			name:     "the same in a footnote definition",
			markdown: "x[^a1]\n\n[^a1]: | a | b |\n    | --- | --- |\n    | 1 | 2 |\n        indented code\n    -\n",
			want:     "a table a line opening another block would be a row of",
		},
		{
			// Where text stands before the table in its paragraph, goldmark makes that text a
			// heading after the table, underlined by the dash; the browser editor's parser reads
			// the paragraph, the table and an empty list item.
			name:     "a lone dash under a table after text",
			markdown: "text\n| a | b |\n| - | :-: |\n| 1 | 2 |\n-\n",
			want:     "a lone - under a table that text stands before in its paragraph",
		},
		{
			name:     "the same in a footnote definition in a quote",
			markdown: "x[^a1]\n\n> [^a1]:     text\n>     | a | b |\n>     | - | :-: |\n>     | 1 | 2 |\n>     -\n",
			want:     "a lone - under a table that text stands before in its paragraph",
		},
		{
			// The browser editor's parser keeps a list whose item holds its content five or more
			// columns in open across the code's first line, and so reads the code's later lines as
			// a second code block.
			name:     "an indented code block after a list whose item's content stands past it",
			markdown: "100. a\n\n    x\n    y\n",
			want:     "an indented code block right after a list, which the browser editor's parser splits after its first line",
		},
		{
			name:     "the same, with tabs widening the item",
			markdown: ">\t* \t> a\n>\n>\t  ```\n>\t      x\n>\t  ```\n",
			want:     "an indented code block right after a list, which the browser editor's parser splits after its first line",
		},
		{
			// A quote the next line does not continue stays open across the code's first line in
			// the browser editor's parser, as a list does, so it reads each later line as a code
			// block of its own.
			name:     "an indented code block right after an empty quote",
			markdown: ">\n    a\n    b\n",
			want:     "an indented code block right after a quote, which the browser editor's parser splits after its first line",
		},
		{
			name:     "the same after a quote holding a heading, a blank line in the code",
			markdown: "> # h\n    a\n\n    b\n",
			want:     "an indented code block right after a quote, which the browser editor's parser splits after its first line",
		},
		{
			name:     "the same in a list item",
			markdown: "- >\n      a\n\n      b\n",
			want:     "an indented code block right after a quote, which the browser editor's parser splits after its first line",
		},
		{
			name:     "Pandoc fenced div",
			markdown: "::: {.callout}\nBody.\n:::\n",
			want:     "Pandoc fenced divs and malformed directives are not supported",
		},
		{
			// The browser editor's parser takes each line of a paragraph's source with the
			// whitespace it opens with trimmed, so a line continuing the paragraph four or more
			// columns in refuses it too.
			name:     "a Pandoc fence continuing a paragraph four columns in",
			markdown: "x\n    ::::\n",
			want:     "Pandoc fenced divs and malformed directives are not supported",
		},
		{
			// A paragraph's line passes that parser only as `:::` or a three-colon opening, so a
			// four-colon one continuing a paragraph is refused where a block would open with it.
			name:     "a four-colon typed block opening continuing a paragraph",
			markdown: "x\n    ::::callout{#c1 kind=\"note\" title=\"\"}\n",
			want:     "Pandoc fenced divs and malformed directives are not supported",
		},
		{
			// A three-colon opening continuing a paragraph passes the browser editor's parser as
			// the paragraph's text, so its block would be lost without a word (LEGION-416).
			name:     "a typed block opening continuing a paragraph four columns in",
			markdown: "x\n    :::callout{#c1 kind=\"note\" title=\"\"}\nBody.\n",
			want:     `line 2, ":::callout{#c1 kind=\"note\" title=\"\"}", continues a paragraph`,
		},
		{
			name:     "an ask opening continuing a paragraph in a quote",
			markdown: "> Context\n>     :::ask{urgency=\"med\"}\n> Ship it?\n",
			want:     `line 2, ":::ask{urgency=\"med\"}", continues a paragraph`,
		},
		{
			name:     "an ask opening continuing a list item's paragraph",
			markdown: "- Context\n        :::ask{urgency=\"med\"}\n  Ship it?\n",
			want:     `line 2, ":::ask{urgency=\"med\"}", continues a paragraph`,
		},
		{
			// The refusal numbers the line as the caller wrote it, front matter included, so of two
			// identical openings it names the one that continues a paragraph.
			name:     "an ask opening continuing a paragraph after front matter and an ask block",
			markdown: "---\ntitle: x\n---\n:::ask{urgency=\"med\"}\nShip it?\n:::\n\nContext\n    :::ask{urgency=\"med\"}\nShip it?\n",
			want:     `line 9, ":::ask{urgency=\"med\"}", continues a paragraph`,
		},
		{
			name:     "a leaf directive continuing a paragraph in a list item",
			markdown: "- a\n        ::leaf\n",
			want:     "leaf directives (::name) are not supported",
		},
		{
			name:     "a text directive continuing a paragraph after a tab",
			markdown: "x\n\t:t{a}\n",
			want:     "text directives (:name{...}) are not supported",
		},
		{
			// A list item numbered 10 cannot interrupt the paragraph, so the rest is the item's
			// paragraph, its fence an inline code span over the line of colons.
			name:     "the same in a paragraph an inline code span crosses",
			markdown: "Para.\n1.\t10. ```\n          ::::\n        ```\n",
			want:     "Pandoc fenced divs and malformed directives are not supported",
		},
		{
			name:     "leaf directive",
			markdown: "::callout{#block-1}\n",
			want:     "leaf directives (::name) are not supported",
		},
		{
			name:     "text directive",
			markdown: ":callout{#block-1}\n",
			want:     "text directives (:name{...}) are not supported",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.markdown)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse(%q) = %v, want error containing %q", tc.markdown, err, tc.want)
			}
		})
	}
}

// An insert of table rows is parsed under a header the parse writes for itself, and a refusal it
// makes names the line in the fragment the caller wrote, not in the parse's own text, blank lines
// ahead of the rows counted.
func TestTableRowFragmentRefusalNamesTheCallersLine(t *testing.T) {
	t.Parallel()
	const rows = "> | x |\n>     :::callout{kind=\"note\" title=\"a | b\"}\n"
	for markdown, want := range map[string]string{
		rows:        "line 2,",
		"\n" + rows: "line 3,",
	} {
		_, _, err := parseTableRows(markdown, 1, NewWriteBudget())
		if err == nil || !strings.Contains(err.Error(), want+` ":::callout{`) {
			t.Errorf("parseTableRows(%q) = %v, want a refusal naming %s", markdown, err, want)
		}
	}
}

// A typed block opening a writer keeps as text on purpose - escaped, standing inside a line, or
// the whole of a replace's inline text - is stored as that text; only a line the writer broke to
// open a block, which the parser reads as the paragraph's text anyway, is refused.
func TestTypedBlockOpeningWrittenAsTextOnPurposeIsKept(t *testing.T) {
	t.Parallel()
	const opening = `:::ask{urgency="med"}`
	for name, markdown := range map[string]string{
		"escaped on a line of its own": "Context\n\\" + opening + "\n",
		"inside a line":                "Write a " + opening + " block for each decision.\n",
	} {
		t.Run(name, func(t *testing.T) {
			doc, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v, want the opening kept as text", markdown, err)
			}
			if len(doc.Children) != 1 || doc.Children[0].Type != "paragraph" || !strings.Contains(TextContent(doc.Children[0]), opening) {
				t.Fatalf("Parse(%q) = %#v, want one paragraph holding %q", markdown, doc.Children, opening)
			}
		})
	}
	if nodes, err := ParseInline(opening, NewWriteBudget()); err != nil || len(nodes) != 1 || nodes[0].Text != opening {
		t.Fatalf("ParseInline(%q) = %#v, %v, want the opening as its text", opening, nodes, err)
	}
	if _, err := ParseInline("Context\n"+opening, NewWriteBudget()); err == nil || !strings.Contains(err.Error(), "continues a paragraph") {
		t.Fatalf("ParseInline of an opening on a line after the text = %v, want a refusal naming the line", err)
	}
}

func TestDocumentLevelUnclosedTypedBlockIsRejected(t *testing.T) {
	t.Parallel()
	markdown, err := os.ReadFile("testdata/corpus-errors/unclosed-typed-block.md")
	if err != nil {
		t.Fatalf("read unclosed directive corpus: %v", err)
	}

	_, err = Parse(string(markdown))
	if err == nil || !strings.Contains(err.Error(), `typed block "callout" is unclosed at document level`) {
		t.Fatalf("Parse(unclosed typed block) = %v, want document-level unclosed error", err)
	}
}

func TestNestedUnclosedTypedBlockRunsToItsParentEnd(t *testing.T) {
	next := 0
	SetBlockIDGenerator(func() string {
		next++
		return fmt.Sprintf("generated-block-%d", next)
	})
	t.Cleanup(func() { SetBlockIDGenerator(nil) })

	doc, err := Parse("> :::callout{#callout-1 kind=\"note\" title=\"Read this\"}\n> Body text.\n")
	if err != nil {
		t.Fatalf("parse nested unclosed typed block: %v", err)
	}
	if len(doc.Children) != 1 || doc.Children[0].Type != "blockquote" {
		t.Fatalf("outer document = %#v, want one blockquote", doc.Children)
	}
	children := doc.Children[0].Children
	if len(children) != 1 || children[0].Type != "callout" {
		t.Fatalf("blockquote children = %#v, want one callout", children)
	}
}
func TestTypedBlockBodyFollowsTheSchemaContentRule(t *testing.T) {
	t.Parallel()
	const markdown = ":::callout{#callout-1 kind=\"note\" title=\"Body blocks\"}\nIntroduction.\n\n- Choice one\n- Choice two\n\n```text\nexample\n```\n\n> Quoted context.\n:::\n"

	doc, err := Parse(markdown)
	if err != nil {
		t.Fatalf("parse block-rich typed block: %v", err)
	}
	got := doc.Children[0].Children
	want := []string{"paragraph", "bullet_list", "code_block", "blockquote"}
	if len(got) != len(want) {
		t.Fatalf("typed block children = %d, want %d", len(got), len(want))
	}
	for index, typeName := range want {
		if got[index].Type != typeName {
			t.Fatalf("typed block child %d = %q, want %q", index, got[index].Type, typeName)
		}
	}
}

func TestFencedCodeMayQuoteUnsupportedDirectiveSyntax(t *testing.T) {
	t.Parallel()
	markdown, err := os.ReadFile("testdata/corpus/code-directive-example.md")
	if err != nil {
		t.Fatalf("read code directive corpus: %v", err)
	}

	doc, err := Parse(string(markdown))
	if err != nil {
		t.Fatalf("parse fenced directive example: %v", err)
	}
	if doc.Children[0].Type != "code_block" {
		t.Fatalf("fenced directive example type = %q, want code_block", doc.Children[0].Type)
	}
}

func TestSchemaSupportsTypedBlockContentRules(t *testing.T) {
	t.Parallel()
	for _, content := range []string{"paragraph+", "block+", "paragraph+ bullet_list?"} {
		t.Run(content, func(t *testing.T) {
			err := validateBlockSchema(BlockSchema{
				Version: 1,
				Types: []BlockTypeSchema{{
					Name:       "test",
					Content:    BlockContentRule(content),
					Render:     "host",
					Attributes: BlockAttributes{},
				}},
			})
			if err != nil {
				t.Fatalf("validate content rule %q: %v", content, err)
			}
		})
	}
}

func TestTypedBlockContentRulesValidateTheirChildSequences(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		content  BlockContentRule
		children []*Node
		valid    bool
	}{
		{
			name:     "paragraphs",
			content:  BlockContentParagraphs,
			children: []*Node{{Type: "paragraph"}, {Type: "paragraph"}},
			valid:    true,
		},
		{
			name:     "paragraphs reject code",
			content:  BlockContentParagraphs,
			children: []*Node{{Type: "code_block"}},
		},
		{
			name:     "blocks accept list code and quote",
			content:  BlockContentBlocks,
			children: []*Node{{Type: "bullet_list"}, {Type: "code_block"}, {Type: "blockquote"}},
			valid:    true,
		},
		{
			name:     "ask paragraphs and optional list",
			content:  BlockContentParagraphsOptionalBulletList,
			children: []*Node{{Type: "paragraph"}, {Type: "paragraph"}, {Type: "bullet_list"}},
			valid:    true,
		},
		{
			name:     "ask rejects code",
			content:  BlockContentParagraphsOptionalBulletList,
			children: []*Node{{Type: "paragraph"}, {Type: "code_block"}},
		},
		{
			name:     "ask rejects a paragraph after its list",
			content:  BlockContentParagraphsOptionalBulletList,
			children: []*Node{{Type: "paragraph"}, {Type: "bullet_list"}, {Type: "paragraph"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateTypedBlock(
				&Node{Type: "test", Children: tc.children},
				BlockTypeSchema{
					Name:       "test",
					Content:    tc.content,
					Attributes: BlockAttributes{},
				},
			)
			if (err == nil) != tc.valid {
				t.Fatalf("validate content %q with children %#v = %v, valid = %t", tc.content, tc.children, err, tc.valid)
			}
		})
	}
}

func TestParseMintsAnOmittedTypedBlockID(t *testing.T) {
	next := 0
	SetBlockIDGenerator(func() string {
		next++
		if next == 1 {
			return "generated-id"
		}
		return "generated-paragraph"
	})
	t.Cleanup(func() { SetBlockIDGenerator(nil) })

	doc, err := Parse(":::callout{kind=\"note\" title=\"Read this\"}\nBody text.\n:::\n")
	if err != nil {
		t.Fatalf("parse typed block without id: %v", err)
	}
	callout := doc.Children[0]
	if got := callout.ID(); got != "generated-id" {
		t.Fatalf("generated typed block id = %#v, want generated-id", got)
	}
}

// A refused ask is named by the opening words of its question as well as its block id, which the
// parser makes up when the markdown gives none.
func TestAskContentErrorNamesTheAskByItsQuestion(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Intro.\n\n:::ask{urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich transport should we expose to the partners first?\n\n```\ncode\n```\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := AskContentError(doc); err == nil || !strings.Contains(err.Error(), `"Which transport should we expose to the…"`) {
		t.Fatalf("AskContentError = %v, want it to name the question's opening words", err)
	}
	broken, err := Parse("Intro.\n\n:::ask{urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we\\\nship this?\n\n```\ncode\n```\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := AskContentError(broken); err == nil || !strings.Contains(err.Error(), `"Should we ship this?"`) {
		t.Fatalf("AskContentError = %v, want a hard break in the question read as a space", err)
	}
}

// An ask holding a block its content rule does not allow is refused naming that block as a
// reader would, with its article.
func TestAskContentErrorNamesTheBlockThatBreaksTheRule(t *testing.T) {
	t.Parallel()
	paragraph := func(text string) *Node {
		return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: text}}}
	}
	for _, test := range []struct {
		child *Node
		want  string
	}{
		{&Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(false)}}, Children: []*Node{{Type: "list_item", Children: []*Node{paragraph("one")}}}}, "holds an ordered list"},
		{&Node{Type: "hr"}, "holds a horizontal rule"},
		{&Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}, Children: []*Node{{Type: "text", Text: "x"}}}, "holds a code block"},
	} {
		ask := &Node{Type: "ask", Attrs: Attrs{BlockID: Some("a1")}, Children: []*Node{paragraph("Which?"), test.child}}
		if err := AskContentError(&Node{Type: "doc", Children: []*Node{ask}}); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("AskContentError = %v, want it to say %q", err, test.want)
		}
	}
}
