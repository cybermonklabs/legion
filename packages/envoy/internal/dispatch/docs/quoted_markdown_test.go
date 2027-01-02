package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type quotedDocument struct {
	*Service
	id    string
	marks int
}

func openQuotedDocument(t *testing.T, codec doctext.Codec) *quotedDocument {
	t.Helper()
	service, document := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, document, "# Ship *now*\n\nThe **train** leaves & [stops](https://u.test) here.\n\nblue sky, blue sky\n")
	settleCurrentGeneration(t, service, document)
	service.codec = codec
	return &quotedDocument{Service: service, id: document}
}

func (d *quotedDocument) tree(t *testing.T) *pmdoc.Node {
	t.Helper()
	tree, _, err := d.loadTree(t.Context(), d.id)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	return tree
}

func (d *quotedDocument) mark(t *testing.T, kind MarkKind, quote string, occurrence *int) (pmdoc.Range, error) {
	t.Helper()
	d.marks++
	spec := MarkSpec{Kind: kind, ID: fmt.Sprint("m", d.marks), By: model.Actor{Kind: "user", ID: "alice"}}
	_, err := joinedMarkQuote(d.Service, d.id, spec, quote, occurrence)
	place, _, found := pmdoc.FindMark(d.tree(t), string(kind), spec.ID)
	if found != (err == nil) {
		t.Errorf("a %s on %q answers %v and is in the document: %t", kind, quote, err, found)
	}
	return place, err
}

func (d *quotedDocument) replaced(t *testing.T, place pmdoc.Range, with string) string {
	t.Helper()
	valid, err := pmdoc.ValidateDocument(d.tree(t), "the test")
	if err != nil {
		t.Fatal(err)
	}
	next, err := acceptedSuggestionTree(valid, place, "", with)
	if err != nil {
		t.Fatal(err)
	}
	shown, err := renderTree(next)
	if err != nil {
		t.Fatal(err)
	}
	return shown
}

func TestAQuoteFindsTheSamePlaceWithEitherCopy(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name, quote string
		occurrence  *int
		place       pmdoc.Range
		refused     string
	}{
		{name: "plain words", quote: "leaves", place: pmdoc.Range{From: 21, To: 27}},
		{name: "bold", quote: "The **train**", place: pmdoc.Range{From: 11, To: 20}},
		{name: "a link", quote: "[stops](https://u.test) here", place: pmdoc.Range{From: 30, To: 40}},
		{name: "a character reference", quote: "leaves &amp; stops", place: pmdoc.Range{From: 21, To: 35}},
		{name: "a heading", quote: "# Ship *now*", place: pmdoc.Range{From: 1, To: 9}},
		{name: "the second of two", quote: "blue sky", occurrence: new(1), place: pmdoc.Range{From: 53, To: 61}},
		{
			name: "one of two", quote: "blue sky",
			refused: `"blue sky" matches 2 places; pass a zero-based occurrence, or quote more of the surrounding text`,
		},
		{
			name: "no place", quote: "blue **sea**",
			refused: `target not found; nearest blocks: "blue sky, blue sky" | "Ship now" | "The train leaves & stops here."`,
		},
	}
	for copied, codec := range map[string]doctext.Codec{"the Go copy": doctext.Go(), "another copy": doctexttest.Respelled()} {
		t.Run(copied, func(t *testing.T) {
			t.Parallel()
			document := openQuotedDocument(t, codec)
			for _, row := range rows {
				answers := func(what string, err error) bool {
					if row.refused == "" && err != nil || row.refused != "" && (err == nil || err.Error() != row.refused) {
						t.Errorf("%s: %s answers %v, want %q", row.name, what, err, row.refused)
					}
					return err == nil
				}
				for _, kind := range []MarkKind{MarkComment, MarkAsk} {
					if place, err := document.mark(t, kind, row.quote, row.occurrence); answers(string(kind), err) && place != row.place {
						t.Errorf("%s: a %s stands at %v, want %v", row.name, kind, place, row.place)
					}
				}
				_, after, _, err := document.PreviewSuggestion(t.Context(), document.id, row.quote, "HERE", row.occurrence)
				if answers("the preview", err) {
					if want := document.replaced(t, row.place, "HERE"); after != want {
						t.Errorf("%s: the preview shows\n%s\nwant\n%s", row.name, after, want)
					}
				}
			}
		})
	}
}

func TestAQuoteIsSoughtInTheDocumentAsItStandsAfterTheReading(t *testing.T) {
	t.Parallel()
	var document *quotedDocument
	var once sync.Once
	document = openQuotedDocument(t, doctexttest.Codec{ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
		once.Do(func() {
			insert := []model.EditOp{{Op: "insert", Markdown: "First.", Before: "start"}}
			if _, err := joinedApplyOps(document.Service, document.id, insert, model.Actor{Kind: "user", ID: "bob"}, nil); err != nil {
				t.Errorf("insert a paragraph: %v", err)
			}
		})
		return doctext.Go().Read(ctx, pieces)
	}})
	if place, err := document.mark(t, MarkComment, "The **train**", nil); err != nil || place != (pmdoc.Range{From: 19, To: 28}) {
		t.Errorf("the comment stands at %v (%v), want 19 to 28, behind the new paragraph", place, err)
	}
}

func TestAQuoteThatNobodyReadIsNotRefusedAsNotFound(t *testing.T) {
	t.Parallel()
	for name, failure := range map[string]error{"limit": doctext.ErrLimit, "unavailable": doctext.ErrUnavailable} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			document := openQuotedDocument(t, doctexttest.Failing(failure))
			for _, quote := range []string{"The **train**", "no such words"} {
				_, marked := document.mark(t, MarkComment, quote, nil)
				_, _, _, previewed := document.PreviewSuggestion(t.Context(), document.id, quote, "HERE", nil)
				for what, err := range map[string]error{"a comment": marked, "the preview": previewed} {
					if !errors.Is(err, ErrServiceUnavailable) || errors.Is(err, pmdoc.ErrTargetNotFound) {
						t.Errorf("%s on %q answers %v, want ErrServiceUnavailable", what, quote, err)
					}
				}
			}
			if place, err := document.mark(t, MarkComment, "leaves", nil); err != nil || place != (pmdoc.Range{From: 21, To: 27}) {
				t.Errorf("a comment on words that stand in the document is at %v (%v), want 21 to 27", place, err)
			}
			if _, _, _, err := document.PreviewSuggestion(t.Context(), document.id, "leaves", "HERE", nil); err != nil {
				t.Errorf("the preview on words that stand in the document answers %v", err)
			}
		})
	}
}
