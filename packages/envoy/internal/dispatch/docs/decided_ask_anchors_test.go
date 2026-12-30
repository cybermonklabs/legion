package docs

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestWhatStandsOnADecidedAsksWordsStandsThereAgainOnceTheyAreBack(t *testing.T) {
	t.Parallel()
	const rowID = "00000000-0000-4000-8000-0000000000c1"
	typed := func(run, old, word string) func(*testing.T, *Service, string) {
		return func(t *testing.T, service *Service, document string) {
			typeWord(newRoomPeer(t, service, document, 1, typist, nil), run, old, word)
		}
	}
	changed := func(change func(ask *pmdoc.Node)) func(*testing.T, *Service, string) {
		return func(t *testing.T, service *Service, document string) {
			onAsk(change)(newRoomPeer(t, service, document, 1, typist, nil))
		}
	}
	firstOptionDeleted := changed(func(ask *pmdoc.Node) {
		list := ask.Children[len(ask.Children)-1]
		list.Children = slices.Delete(list.Children, 0, 1)
	})
	paragraphDeleted := changed(func(ask *pmdoc.Node) { ask.Children = slices.Delete(ask.Children, 3, 4) })
	for name, test := range map[string]struct {
		markdown string
		kind     MarkKind
		quote    string
		change   func(t *testing.T, service *Service, document string)
		orphaned bool
	}{
		"a comment on a deleted option":                    {quote: "Leaves at eight", change: firstOptionDeleted},
		"a suggestion on a deleted option":                 {kind: MarkSuggestion, quote: "Leaves at eight", change: firstOptionDeleted},
		"a comment on an untouched option":                 {quote: "Leaves at six", change: firstOptionDeleted},
		"a comment beside the changed word of an option":   {quote: "Leaves at eight", change: typed("Morning:", "Morning", "Noon")},
		"a comment on the changed word itself":             {quote: "Morning", change: typed("Morning:", "Morning", "Noon")},
		"a comment beside the changed word of a paragraph": {quote: "before you", change: typed("See the", "See", "Read")},
		"an ask beside the changed word of a paragraph":    {kind: MarkAsk, quote: "before you", change: typed("See the", "See", "Read")},
		"a comment on an untouched paragraph":              {quote: "first.", change: typed("See the", "See", "Read")},
		"a comment in the half of a paragraph that Enter cut": {quote: "the parcels", change: changed(func(ask *pmdoc.Node) {
			rest := ask.Children[0].Children[1]
			head, tail, _ := strings.Cut(rest.Text, " carries")
			rest.Text = head
			ask.Children = slices.Insert(ask.Children, 1, plainParagraph("carries"+tail))
		})},
		"a comment beside a word that an upload changed": {quote: "before you", change: func(t *testing.T, service *Service, document string) {
			uploadVersion(t, service, document, replacing("See the", "Read the"))
		}},
		"a comment whose words stand in another paragraph too": {quote: "trains stop", change: paragraphDeleted},
		"a comment whose paragraph comes back in doubt": {
			markdown: strings.Replace(parcelsDocument, "**Both trains stop at the mill.**", "Both trains stop at the mill.", 1),
			quote:    "trains stop", change: paragraphDeleted, orphaned: true,
		},
		"a comment whose words stand twice in its paragraph": {
			markdown: strings.Replace(parcelsDocument, "before you answer.", "before you answer, before you go.", 1),
			quote:    "before you", change: typed("See the", "See", "Read"), orphaned: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			markdown, kind := test.markdown, test.kind
			if markdown == "" {
				markdown = parcelsDocument
			}
			if kind == "" {
				kind = MarkComment
			}
			table, row := "comments", "comment"
			switch kind {
			case MarkAsk:
				table, row = "asks", "ask"
			case MarkSuggestion:
				row = "suggestion"
			}
			service, document, _ := answeredParcelsIn(t, markdown)
			occurrence := 0
			anchored, err := joinedMarkQuote(service, document, MarkSpec{Kind: kind, ID: rowID, By: model.Actor{Kind: "user", ID: "alice"}}, test.quote, &occurrence)
			if err != nil {
				t.Fatal(err)
			}
			insertAnchorRow(t, service, document, row, rowID, rowID, test.quote)
			if _, err := service.store.Pool.Exec(context.Background(),
				"update "+table+" set anchor = jsonb_set(anchor, '{block_id}', to_jsonb($2::text)) where id = $1", rowID, anchored.BlockID); err != nil {
				t.Fatalf("name the block of the anchor: %v", err)
			}
			settleCurrentGeneration(t, service, document)
			before := pmdoc.FindMarks(liveTree(t, service, document), []pmdoc.MarkRef{{Type: string(kind), ID: rowID}})

			test.change(t, service, document)
			settleCurrentGeneration(t, service, document)
			for where, tree := range map[string]*pmdoc.Node{
				"stored document": persistedProofTree(t, service.store, document), "room": liveTree(t, service, document),
			} {
				after := pmdoc.FindMarks(tree, []pmdoc.MarkRef{{Type: string(kind), ID: rowID}})
				if test.orphaned {
					if len(after) != 0 {
						t.Errorf("the %s holds the mark over %+v, want it gone", where, after)
					}
					continue
				}
				for ref, want := range before {
					if got, found := after[ref]; !found || !reflect.DeepEqual(got, want) {
						t.Errorf("the %s holds the mark %+v (found %t), want %+v", where, got, found, want)
					}
				}
			}
			if stored := loadAnchor(t, service, table, rowID); stored.Orphaned != test.orphaned || stored.Quote != test.quote {
				t.Errorf("the anchor's row says quote %q, orphaned %t, want %q, %t", stored.Quote, stored.Orphaned, test.quote, test.orphaned)
			}
			events := eventCount(t, service)
			settleCurrentGeneration(t, service, document)
			if after := eventCount(t, service); after != events {
				t.Errorf("the second settlement wrote %d events, want none", after-events)
			}
		})
	}
}
