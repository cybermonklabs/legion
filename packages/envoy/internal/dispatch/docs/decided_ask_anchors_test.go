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
	uploaded := func(uploads ...[]string) func(*testing.T, *Service, string) {
		return func(t *testing.T, service *Service, document string) {
			for _, pairs := range uploads {
				uploadVersion(t, service, document, replacing(pairs...))
			}
		}
	}
	oneUpload := uploaded([]string{"See the", "Read the", "at eight", "at nine", "**Decision:**", "Read this first.\n\n**Decision:**"})
	for name, test := range map[string]struct {
		markdown  string
		kind      MarkKind
		quote     string
		change    func(t *testing.T, service *Service, document string)
		orphaned  bool
		rowQuote  string
		announced int
	}{
		"a comment on a deleted option":                    {quote: "Leaves at eight", change: firstOptionDeleted},
		"a suggestion on a deleted option":                 {kind: MarkSuggestion, quote: "Leaves at eight", change: firstOptionDeleted},
		"a comment on an untouched option":                 {quote: "Leaves at six", change: firstOptionDeleted},
		"a comment beside the changed word of an option":   {quote: "Leaves at eight", change: typed("Morning:", "Morning", "Noon")},
		"a comment on the changed word itself":             {quote: "Morning", change: typed("Morning:", "Morning", "Noon"), orphaned: true},
		"a comment beside the changed word of a paragraph": {quote: "before you", change: typed("See the", "See", "Read")},
		"an ask beside the changed word of a paragraph":    {kind: MarkAsk, quote: "before you", change: typed("See the", "See", "Read")},
		"a suggestion beside the changed word of a paragraph": {
			kind: MarkSuggestion, quote: "before you", change: typed("See the", "See", "Read"),
		},
		"a comment on an untouched paragraph": {quote: "first.", change: typed("See the", "See", "Read")},
		"a comment in the half of a paragraph that Enter cut": {quote: "the parcels", change: changed(func(ask *pmdoc.Node) {
			first := ask.Children[0]
			head, tail, _ := strings.Cut(first.Children[1].Text, " carries")
			second := plainParagraph("carries" + tail)
			second.Children = append(second.Children, first.Children[2:]...)
			first.Children = []*pmdoc.Node{first.Children[0], {Type: "text", Text: head}}
			ask.Children = slices.Insert(ask.Children, 1, second)
		})},
		"a comment beside a word of a paragraph that an upload changed": {quote: "before you", change: oneUpload, announced: 1},
		"a comment beside a word of an option that an upload changed":   {quote: "Morning", change: oneUpload, announced: 1},
		"a comment on a paragraph that an upload left":                  {quote: "first.", change: oneUpload},
		"a comment beside a word that two uploads changed": {
			quote: "before you", change: uploaded([]string{"See the", "Read the"}, []string{"Read the", "Open the", "Closing words.", "Closing lines."}), announced: 1,
		},
		"a comment whose words stand in another paragraph too": {quote: "trains stop", change: paragraphDeleted},
		"a comment whose paragraph comes back in doubt": {
			markdown: strings.Replace(parcelsDocument, "**Both trains stop at the mill.**", "Both trains stop at the mill.", 1),
			quote:    "trains stop", change: paragraphDeleted, orphaned: true,
		},
		"a comment whose words stand twice in its paragraph": {
			markdown: strings.Replace(parcelsDocument, "before you answer.", "before you answer, before you go.", 1),
			quote:    "before you", change: typed("See the", "See", "Read"), orphaned: true,
		},
		"a comment on a word that an agent replaces by another of the paragraph": {
			markdown: strings.Replace(parcelsDocument, "Run `parcels --count` first.", "Ship on Monday, review on Tuesday.", 1),
			quote:    "Monday", orphaned: true, rowQuote: "Tuesday",
			change: func(t *testing.T, service *Service, document string) {
				editAsAgent(t, service, document, replaceWords("Monday", "Tuesday"))
			},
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
			refreshes := func() (count int) {
				t.Helper()
				if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from events where type like '%.anchor_refreshed'`).Scan(&count); err != nil {
					t.Fatalf("count the anchor refreshes: %v", err)
				}
				return count
			}
			test.change(t, service, document)
			refreshed := refreshes()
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
			rowQuote := test.rowQuote
			if rowQuote == "" {
				rowQuote = test.quote
			}
			var quote, block string
			var orphaned bool
			if err := service.store.Pool.QueryRow(context.Background(),
				"select anchor->>'quote', coalesce(anchor->>'block_id', ''), (anchor->>'orphaned')::boolean from "+table+" where id = $1", rowID).Scan(&quote, &block, &orphaned); err != nil {
				t.Fatalf("read the anchor's row: %v", err)
			}
			if quote != rowQuote || orphaned != test.orphaned || !orphaned && block != anchored.BlockID {
				t.Errorf("the anchor's row says quote %q in block %s, orphaned %t, want %q in %s, %t", quote, block, orphaned, rowQuote, anchored.BlockID, test.orphaned)
			}
			if after := refreshes(); !test.orphaned && after-refreshed != test.announced {
				t.Errorf("the settlement announced %d refreshes of the anchor, want %d", after-refreshed, test.announced)
			}
			if test.announced > 0 {
				var told string
				if err := service.store.Pool.QueryRow(context.Background(),
					`select coalesce(payload->'anchor'->>'block_id', '') from events where type like '%.anchor_refreshed' order by id desc limit 1`).Scan(&told); err != nil {
					t.Fatalf("read the settlement's refresh: %v", err)
				}
				if told != anchored.BlockID {
					t.Errorf("the settlement's refresh names block %s, want the old %s", told, anchored.BlockID)
				}
			}
			events := eventCount(t, service)
			settleCurrentGeneration(t, service, document)
			if after := eventCount(t, service); after != events {
				t.Errorf("the second settlement wrote %d events, want none", after-events)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAMarkThatCannotBeWrittenLeavesItsBlockAsItIs(t *testing.T) {
	t.Parallel()
	service, document := newTestService(t)
	paragraph := func(marks ...pmdoc.Mark) *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Ship on Monday", Marks: marks}}}
	}
	comment := MarkSpec{Kind: MarkComment, ID: "00000000-0000-4000-8000-0000000000c2", By: typist}
	unwritable, writable := paragraph(pmdoc.Mark{Type: "no such mark"}), paragraph()
	place, once, err := onlyPlaceIn(writable, "Monday")
	if err != nil || !once {
		t.Fatalf("\"Monday\" stands once in the block: %t (%v), want it", once, err)
	}
	want := unwritable.Children
	service.writeMarksBack(document, []*markPutBack{
		{block: unwritable, place: place, mark: comment.pmMark()},
		{block: writable, place: place, mark: comment.pmMark()},
	})
	if !reflect.DeepEqual(unwritable.Children, want) {
		t.Errorf("the block that takes no mark holds %v, want it as it was", unwritable.Children)
	}
	if len(writable.Children) != 2 || !pmdoc.HasMark(writable.Children[1], string(MarkComment)) {
		t.Errorf("the other block holds %v, want its comment's mark on \"Monday\"", writable.Children)
	}
}
