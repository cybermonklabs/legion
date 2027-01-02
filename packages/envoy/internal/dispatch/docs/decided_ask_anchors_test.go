package docs

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const anchorRowID = "00000000-0000-4000-8000-0000000000c1"

func anchorTableOf(kind MarkKind) string {
	if kind == MarkAsk {
		return "asks"
	}
	return "comments"
}

func anchorOn(t *testing.T, service *Service, document string, kind MarkKind, quote string, occurrence int) (blockID string) {
	t.Helper()
	return anchorWithID(t, service, document, anchorRowID, kind, quote, occurrence)
}

func anchorWithID(t *testing.T, service *Service, document, id string, kind MarkKind, quote string, occurrence int) (blockID string) {
	t.Helper()
	ctx, alice := context.Background(), model.Actor{Kind: "user", ID: "alice"}
	anchored, err := joinedMarkQuote(service, document, MarkSpec{Kind: kind, ID: id, By: alice}, quote, &occurrence)
	if err != nil {
		t.Fatal(err)
	}
	insertAnchorRow(t, service, document, map[MarkKind]string{MarkAsk: "ask", MarkComment: "comment", MarkSuggestion: "suggestion"}[kind], id, id, quote)
	table := anchorTableOf(kind)
	var stored []byte
	if err := service.store.Pool.QueryRow(ctx,
		"update "+table+" set anchor = jsonb_set(anchor, '{block_id}', coalesce(to_jsonb(nullif($2, '')), 'null')) where id = $1 returning anchor",
		id, anchored.BlockID).Scan(&stored); err != nil {
		t.Fatalf("name the block of the anchor: %v", err)
	}
	if kind == MarkAsk {
		if _, err := service.store.Pool.Exec(ctx,
			`update events set payload = jsonb_set(payload, '{anchor}', $2) where type = 'ask.opened' and payload->>'id' = $1`, id, stored); err != nil {
			t.Fatalf("record the anchor of the opened ask: %v", err)
		}
		return anchored.BlockID
	}
	var anchor model.Anchor
	if err := model.DecodeAnchor(stored, &anchor); err != nil {
		t.Fatalf("decode the anchor: %v", err)
	}
	issueKey, owningDocument := ownerOfDocument(t, service, document)
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the comment's event: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := service.events.Append(ctx, tx, model.CommentCreated.New(model.Event{IssueKey: issueKey, ArtifactID: owningDocument}, alice,
		model.CommentEventPayload{Comment: model.Comment{ID: id, Author: alice, Anchor: &anchor}})); err != nil {
		t.Fatalf("append the comment's event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the comment's event: %v", err)
	}
	return anchored.BlockID
}

func requireAnchorRow(t *testing.T, service *Service, kind MarkKind, quote, blockID string, orphaned bool) {
	t.Helper()
	var gotQuote, gotBlock string
	var gotOrphaned bool
	if err := service.store.Pool.QueryRow(context.Background(),
		"select anchor->>'quote', coalesce(anchor->>'block_id', ''), (anchor->>'orphaned')::boolean from "+anchorTableOf(kind)+" where id = $1", anchorRowID).
		Scan(&gotQuote, &gotBlock, &gotOrphaned); err != nil {
		t.Fatalf("read the anchor's row: %v", err)
	}
	if gotQuote != quote || gotOrphaned != orphaned || !orphaned && gotBlock != blockID {
		t.Errorf("the anchor's row says quote %q in block %s, orphaned %t, want %q in %s, %t", gotQuote, gotBlock, gotOrphaned, quote, blockID, orphaned)
	}
}

func TestWhatStandsOnADecidedAsksWordsStandsThereAgainOnceTheyAreBack(t *testing.T) {
	t.Parallel()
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
	firstOptionDeletedByAnAgent := func(t *testing.T, service *Service, document string) {
		ask := firstAsk(liveTree(t, service, document))
		editAsAgent(t, service, document, model.EditOp{Op: "delete", Block: ask.Children[len(ask.Children)-1].Children[0].ID()})
	}
	uploaded := func(uploads ...[]string) func(*testing.T, *Service, string) {
		return func(t *testing.T, service *Service, document string) {
			for _, pairs := range uploads {
				uploadVersion(t, service, document, replacing(pairs...))
			}
		}
	}
	oneUpload := uploaded([]string{"See the", "Read the", "at eight", "at nine", "**Decision:**", "Read this first.\n\n**Decision:**"})
	firstOptionUploadedAway := uploaded([]string{"- Morning: Leaves at eight from [platform two](https://trains.example/platforms).\n", ""})
	agentReplaces := func(old, word string) func(*testing.T, *Service, string) {
		return func(t *testing.T, service *Service, document string) {
			editAsAgent(t, service, document, replaceWords(old, word))
		}
	}
	twoDays := strings.Replace(parcelsDocument, "Run `parcels --count` first.", "Ship on Monday, review on Tuesday.", 1)
	replacedByAnAgentAnd := func(then ...func(*testing.T, *Service, string)) func(*testing.T, *Service, string) {
		return func(t *testing.T, service *Service, document string) {
			agentReplaces("Monday", "Tuesday")(t, service, document)
			for _, change := range then {
				change(t, service, document)
			}
		}
	}
	for name, test := range map[string]struct {
		markdown   string
		kind       MarkKind
		quote      string
		occurrence int
		change     func(t *testing.T, service *Service, document string)
		orphaned   bool
		rowQuote   string
		announced  int
	}{
		"a comment on a deleted option":                  {quote: "Leaves at eight", change: firstOptionDeleted},
		"a comment on an option that an upload took out": {quote: "Leaves at eight", change: firstOptionUploadedAway, announced: 1},
		"a comment on an option that an agent deleted":   {quote: "Leaves at eight", change: firstOptionDeletedByAnAgent, announced: 1},
		"an ask on an option that an upload took out":    {kind: MarkAsk, quote: "Leaves at eight", change: firstOptionUploadedAway, announced: 1},
		"a suggestion on an option that an upload took out": {
			kind: MarkSuggestion, quote: "Leaves at eight", change: firstOptionUploadedAway, announced: 1,
		},
		"a suggestion on a deleted option":                 {kind: MarkSuggestion, quote: "Leaves at eight", change: firstOptionDeleted},
		"a comment on an untouched option":                 {quote: "Leaves at six", change: firstOptionDeleted},
		"a comment beside the changed word of an option":   {quote: "Leaves at eight", change: typed("Morning:", "Morning", "Noon")},
		"a comment on the changed word itself":             {quote: "Morning", change: typed("Morning:", "Morning", "Noon"), orphaned: true},
		"a comment on the word that an upload changed":     {quote: "Morning", change: uploaded([]string{"- Morning:", "- Noon:"}), announced: 1},
		"a comment on the word that an agent replaced":     {quote: "Morning", change: agentReplaces("Morning", "Noon"), orphaned: true, rowQuote: "Noon"},
		"a comment beside the changed word of a paragraph": {quote: "before you", change: typed("See the", "See", "Read")},
		"an ask beside the changed word of a paragraph":    {kind: MarkAsk, quote: "before you", change: typed("See the", "See", "Read")},
		"a suggestion beside the changed word of a paragraph": {
			kind: MarkSuggestion, quote: "before you", change: typed("See the", "See", "Read"),
		},
		"a comment on an untouched paragraph": {quote: "first.", change: typed("See the", "See", "Read")},
		"a comment in the half of a paragraph that Enter cut off, which was stored so and then deleted": {
			quote: "the parcels", announced: 1,
			change: func(t *testing.T, service *Service, document string) {
				peer := newRoomPeer(t, service, document, 1, typist, nil)
				onAsk(func(ask *pmdoc.Node) {
					first := ask.Children[0]
					second := &pmdoc.Node{Type: "paragraph", Children: first.Children[1:]}
					first.Children = first.Children[:1:1]
					ask.Children = slices.Insert(ask.Children, 1, second)
				})(peer)
				if err := joinedWrite(service, func(ctx context.Context) error {
					_, err := service.SnapshotVersion(ctx, document, editingSession)
					return err
				}); err != nil {
					t.Fatalf("store a version of the cut paragraph: %v", err)
				}
				peer.sync()
				onAsk(func(ask *pmdoc.Node) { ask.Children = slices.Delete(ask.Children, 1, 2) })(peer)
			},
		},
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
		"a comment in a paragraph that somebody moves into the place of a deleted one": {
			markdown: strings.NewReplacer("Run `parcels --count` first.", "Ship on Monday.", "Closing words.", "Review on Monday.").Replace(parcelsDocument),
			quote:    "Monday", occurrence: 1, orphaned: true,
			change: func(t *testing.T, service *Service, document string) {
				newRoomPeer(t, service, document, 1, typist, nil).editTree(func(tree *pmdoc.Node) *pmdoc.Node {
					last := len(tree.Children) - 1
					firstAsk(tree).Children[2] = tree.Children[last]
					tree.Children = tree.Children[:last]
					return tree
				})
			},
		},
		"a comment whose paragraph comes back in doubt": {
			markdown: strings.Replace(parcelsDocument, "**Both trains stop at the mill.**", "Both trains stop at the mill.", 1),
			quote:    "trains stop", change: paragraphDeleted, orphaned: true,
		},
		"a comment whose words stand twice in its paragraph": {
			markdown: strings.Replace(parcelsDocument, "before you answer.", "before you answer, before you go.", 1),
			quote:    "before you", change: typed("See the", "See", "Read"), orphaned: true,
		},
		"a comment on a word that an agent replaces by another of the paragraph": {
			markdown: twoDays, quote: "Monday", orphaned: true, rowQuote: "Tuesday", change: replacedByAnAgentAnd(),
		},
		"a comment on a word that an agent replaces so and somebody types into": {
			markdown: twoDays, quote: "Monday", orphaned: true, rowQuote: "Tuesday",
			change: replacedByAnAgentAnd(typed("Ship on ", "ues", "hurs")),
		},
		"a comment on a word that an agent replaces so and somebody types over": {
			markdown: twoDays, quote: "Monday", orphaned: true, rowQuote: "Tuesday",
			change: replacedByAnAgentAnd(typed("Ship on ", "Tuesday", "Friday")),
		},
		"a comment on a word that an agent replaces so in a paragraph that somebody deletes": {
			markdown: twoDays, quote: "Monday", orphaned: true, rowQuote: "Tuesday",
			change: replacedByAnAgentAnd(changed(func(ask *pmdoc.Node) { ask.Children = slices.Delete(ask.Children, 2, 3) })),
		},
		"a comment on a word that an agent replaces so before it replaces the other": {
			markdown: twoDays, quote: "Monday", orphaned: true, rowQuote: "Tuesday",
			change: replacedByAnAgentAnd(agentReplaces("review on Tuesday", "review on Wednesday")),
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
			service, document, _ := answeredParcelsIn(t, markdown)
			blockID := anchorOn(t, service, document, kind, test.quote, test.occurrence)
			settleCurrentGeneration(t, service, document)
			before := pmdoc.FindMarks(liveTree(t, service, document), []pmdoc.MarkRef{{Type: string(kind), ID: anchorRowID}})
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
				after := pmdoc.FindMarks(tree, []pmdoc.MarkRef{{Type: string(kind), ID: anchorRowID}})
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
			requireAnchorRow(t, service, kind, rowQuote, blockID, test.orphaned)
			if after := refreshes(); !test.orphaned && after-refreshed != test.announced {
				t.Errorf("the settlement announced %d refreshes of the anchor, want %d", after-refreshed, test.announced)
			}
			if test.announced > 0 {
				var told string
				if err := service.store.Pool.QueryRow(context.Background(),
					`select coalesce(payload->'anchor'->>'block_id', '') from events where type like '%.anchor_refreshed' order by id desc limit 1`).Scan(&told); err != nil {
					t.Fatalf("read the settlement's refresh: %v", err)
				}
				if told != blockID {
					t.Errorf("the settlement's refresh names block %s, want the old %s", told, blockID)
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

func TestACommentThatWasOrphanedBeforeTheVersionItsBlockComesFromStaysOrphaned(t *testing.T) {
	t.Parallel()
	service, document := newTestService(t)
	openParcels(t, service, document, strings.Replace(parcelsDocument, "Leaves at eight from", "Leaves at eight, back at eight, from", 1))
	anchorOn(t, service, document, MarkComment, "at eight", 1)
	settleCurrentGeneration(t, service, document)
	uploadVersion(t, service, document, replacing("at eight, back at eight, from", "at eight from"))
	settleCurrentGeneration(t, service, document)
	requireAnchorRow(t, service, MarkComment, "at eight", "", true)
	decideParcels(t, service, document, true)
	settleCurrentGeneration(t, service, document)
	uploadVersion(t, service, document, replacing("- Morning: Leaves at eight from [platform two](https://trains.example/platforms).\n", ""))
	settleCurrentGeneration(t, service, document)
	if settled := storedAsk(t, service, document); !strings.Contains(settled.markdown, "- Morning: Leaves at eight from [platform two]") {
		t.Fatalf("the settled ask reads\n%s\nwant its first option back", settled.markdown)
	}
	requireAnchorRow(t, service, MarkComment, "at eight", "", true)
	if found := pmdoc.FindMarks(liveTree(t, service, document), []pmdoc.MarkRef{{Type: string(MarkComment), ID: anchorRowID}}); len(found) != 0 {
		t.Errorf("the comment stands over %+v, words that it was never on", found)
	}
}

func TestACommentOnADeletedOptionStandsAgainOnceTheAskReadsAgain(t *testing.T) {
	t.Parallel()
	service, document, _ := answeredParcels(t)
	blockID := anchorOn(t, service, document, MarkComment, "Leaves at eight", 0)
	typedInto(func(tree *pmdoc.Node) {
		list := optionsOf(tree)
		entered := *list.Children[1]
		entered.Attrs.BlockID, entered.Children = pmdoc.Attr[string]{}, []*pmdoc.Node{{Type: "paragraph"}}
		list.Children = []*pmdoc.Node{list.Children[1], &entered}
	})(t, service, document)
	settleCurrentGeneration(t, service, document)
	typedInto(func(tree *pmdoc.Node) {
		optionsOf(tree).Children[1].Children[0].Children = plainParagraph("Noon: Leaves at noon.").Children
	})(t, service, document)
	settleCurrentGeneration(t, service, document)
	key := pmdoc.MarkRef{Type: string(MarkComment), ID: anchorRowID}
	if found := pmdoc.FindMarks(persistedProofTree(t, service.store, document), []pmdoc.MarkRef{key})[key]; found.Quote != "Leaves at eight" {
		t.Errorf("the comment stands on %q, want it on its words", found.Quote)
	}
	requireAnchorRow(t, service, MarkComment, "Leaves at eight", blockID, false)
}

func TestADecidedLineIsKnownByItsIDFromAVersionThatIsNotIndexedYet(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(tree *pmdoc.Node){
		"the option is deleted": func(tree *pmdoc.Node) { optionsOf(tree).Children = optionsOf(tree).Children[1:] },
		"the labels are swapped": func(tree *pmdoc.Node) {
			optionsOf(tree).Children[0].Children[0].Children[0].Text = "Evening: Leaves at eight from "
			optionsOf(tree).Children[1].Children[0].Children[0].Text = "Morning: Leaves at six."
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcelsIn(t, parcelsWithUnderEvening(taskUnderIt))
			blockID := anchorOn(t, service, document, MarkComment, "platform two", 0)
			service.settle, service.blockIndexBound = time.Hour, 2
			uploadVersion(t, service, document, replacing("Closing words.", "Closing lines."))
			var indexed bool
			if err := service.store.Pool.QueryRow(context.Background(),
				`select exists (select 1 from document_indexed_versions where artifact_id = $1 and version = $2)`,
				document, latestVersionNumber(t, service, document)).Scan(&indexed); err != nil || indexed {
				t.Fatalf("the upload's version is indexed: %t (%v), want one that is not", indexed, err)
			}
			typedInto(change)(t, service, document)
			settleCurrentGeneration(t, service, document)
			items := optionsOf(persistedProofTree(t, service.store, document)).Children
			if line := items[0].Children[0]; pmdoc.TextContent(line) != "Morning: Leaves at eight from platform two." || line.ID() != blockID {
				t.Errorf("the first option reads %q in block %s, want its decided line in block %s", pmdoc.TextContent(line), line.ID(), blockID)
			}
			if under := typedBlocksIn(items[1]); !slices.Equal(under, []string{"plan_task load"}) {
				t.Errorf("under the second option stand %q, want its task", under)
			}
			requireAnchorRow(t, service, MarkComment, "platform two", blockID, false)
		})
	}
}

func TestACommentDoesNotFollowAnOptionThatOnlyItsPlaceTells(t *testing.T) {
	t.Parallel()
	service, document, _ := answeredParcels(t)
	line := func() string { return optionsOf(liveTree(t, service, document)).Children[1].Children[0].ID() }
	was := line()
	uploadVersion(t, service, document, replacing("Evening: Leaves at six.", "Dusk: Nobody rides after six tonight."))
	if line() == was {
		t.Fatal("the upload kept the block id of the line, want a line that only its place tells")
	}
	anchorOn(t, service, document, MarkComment, "six", 0)
	for _, forget := range []string{
		`update comments set anchor = anchor - 'block_id' where id::text = $1`,
		`update events set payload = payload #- '{anchor,block_id}' where payload->>'id' = $1`,
	} {
		if _, err := service.store.Pool.Exec(context.Background(), forget, anchorRowID); err != nil {
			t.Fatalf("leave the comment without the block it stands in: %v", err)
		}
	}
	settleCurrentGeneration(t, service, document)
	tree := persistedProofTree(t, service.store, document)
	if got := pmdoc.TextContent(optionsOf(tree).Children[1].Children[0]); got != "Evening: Leaves at six." {
		t.Fatalf("the second option reads %q, want its decided line", got)
	}
	key := pmdoc.MarkRef{Type: string(MarkComment), ID: anchorRowID}
	if found, stands := pmdoc.FindMarks(tree, []pmdoc.MarkRef{key})[key]; stands && found.Quote != "" {
		t.Errorf("the comment moved to %q of another line, want it gone", found.Quote)
	}
	requireAnchorRow(t, service, MarkComment, "six", "", true)
}

func TestACommentOverTwoParagraphsStaysOnTheOneThatKeepsItsWords(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		elsewhere bool
		rowQuote  string
	}{
		"the settlement stores a version":                                  {elsewhere: true, rowQuote: "first."},
		"the settlement stores none, so the row keeps its quote until one": {rowQuote: "first. Both trains"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcels(t)
			anchorOn(t, service, document, MarkComment, "first. Both trains", 0)
			settleCurrentGeneration(t, service, document)
			peer := newRoomPeer(t, service, document, 1, typist, nil)
			typeWord(peer, "Both trains stop", "stop", "wait")
			if test.elsewhere {
				typeWord(peer, "Closing words.", "words", "lines")
			}
			settleCurrentGeneration(t, service, document)
			settled := persistedProofTree(t, service.store, document)
			requireAnchorRow(t, service, MarkComment, test.rowQuote, firstAsk(settled).Children[2].ID(), false)
			ref := pmdoc.MarkRef{Type: string(MarkComment), ID: anchorRowID}
			if places := pmdoc.FindMarkPlaces(settled, []pmdoc.MarkRef{ref})[ref]; len(places) != 1 || places[0].Quote != "first." {
				t.Errorf("the comment stands over %+v, want \"first.\" alone", places)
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
