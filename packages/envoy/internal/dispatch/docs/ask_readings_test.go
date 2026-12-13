package docs

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// shipAsk is seedIndexedShipAsk's ask under blockID, closing with no reading.
func shipAsk(blockID string) string {
	return ":::ask{#" + blockID + " urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we ship?\n\n" +
		"- Ship: Release it\n- Hold: Wait for review\n:::\n"
}

// readingNode is the reading r1, as a browser edit appends it to an ask (appendToAsk).
func readingNode() *pmdoc.Node {
	return &pmdoc.Node{
		Type:     "reading",
		Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("r1")},
		Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "The agent reads it so."}}}},
	}
}

// shipAskWithReading is seedIndexedShipAsk's ask closing with one reading, r1.
func shipAskWithReading(blockID string) string {
	return "::::ask{#" + blockID + " urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we ship?\n\n" +
		"- Ship: Release it\n- Hold: Wait for review\n\n" +
		":::reading{#r1}\nThe agent reads the answer as shipping this week.\n:::\n::::\n"
}

// A reading reads a decision, and a person's ask is one only once they answer it, so a reading
// inside an ask that holds no answer is refused on a write that takes markdown - a new version
// and a document's first text here; a rebuild from supplied markdown runs the same check - naming
// the reading and the ask and saying the ask has no answer yet; a browser's write, which is never
// refused, has the ask block flagged `invalid` by settlement with the same reason, and its row
// left as it was. Once the ask is answered, the same markdown is taken.
func TestAReadingInAnAskWithNoAnswerIsRefused(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedShipAsk(t, "ship")
	ctx := context.Background()
	var askID, issueKey string
	if err := service.store.Pool.QueryRow(ctx, `
		select id::text, issue_key from asks where block_artifact_id = $1 and block_id = 'ship'
	`, artifactID).Scan(&askID, &issueKey); err != nil {
		t.Fatalf("read the seeded ask: %v", err)
	}
	want := `reading "r1" stands in the ask dispatch://` + issueKey + `/ask/` + askID +
		`, and that ask has no answer yet: a reading reads a decision, and an ask is one only once a person answers it, so write the reading after the answer`
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

	_, err := joinedReplaceText(service, artifactID, shipAskWithReading("ship"), actor)
	var invalid *ErrInvalidAskBlock
	if !errors.As(err, &invalid) || invalid.Error() != want {
		t.Fatalf("a new version holding a reading in the open ask = %v, want it refused with\n%s", err, want)
	}

	second := createIssueDocument(t, service.store, 2, "# Second")
	err = joinedWrite(service, func(ctx context.Context) error {
		_, err := service.SeedText(ctx, second, shipAskWithReading("fresh"), actor)
		return err
	})
	const fresh = `reading "r1" stands in the ask of ask block "fresh", which no ask row holds yet, and that ask has no answer yet: a reading reads a decision, and an ask is one only once a person answers it, so write the reading after the answer`
	if !errors.As(err, &invalid) || invalid.Error() != fresh {
		t.Fatalf("a first text holding a reading in a new ask = %v, want it refused with\n%s", err, fresh)
	}

	editLiveTree(t, service, artifactID, appendToAsk(&pmdoc.Node{
		Type:     "reading",
		Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("r1")},
		Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "The agent reads it so."}}}},
	}))
	settleCurrentGeneration(t, service, artifactID)
	assertAskMarkedInvalidAndKept(t, service, artifactID, "ship", want)

	answerBlockAs(t, service, artifactID, "ship", "alice", []string{"Ship"})
	if _, err := joinedReplaceText(service, artifactID, shipAskWithReading("ship"), actor); err != nil {
		t.Fatalf("a new version holding a reading in the answered ask = %v, want it taken", err)
	}
}

func TestAnInsertRetryBeforeAskReadingsRespectsAnswerState(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name    string
		guarded bool
		table   bool
	}{
		{name: "unguarded"},
		{name: "guarded", guarded: true},
		{name: "guarded_table_prevalidation", guarded: true, table: true},
	} {
		t.Run(path.name, func(t *testing.T) {
			for _, answered := range []bool{false, true} {
				name := "unanswered"
				if answered {
					name = "answered"
				}
				t.Run(name, func(t *testing.T) {
					service, artifactID := seedIndexedShipAsk(t, "a2")
					actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
					const freeAsk = ":::ask{#a2 urgency=\"med\" multiple=\"false\"}\nShould we ship?\n:::\n"
					markdown := freeAsk
					if path.table {
						markdown = "| Key | Value |\n| --- | --- |\n| delete | row |\n| also | row |\n| retain | row |\n\n" + markdown
					}
					if _, err := joinedReplaceText(service, artifactID, markdown, actor); err != nil {
						t.Fatalf("prepare the free-text ask: %v", err)
					}
					settleCurrentGeneration(t, service, artifactID)
					editLiveTree(t, service, artifactID, appendToAsk(readingNode()))
					settleCurrentGeneration(t, service, artifactID)
					if ask := blockAskOn(t, service, artifactID, "a2"); ask.State != asks.StateOpen || ask.Answer != nil {
						t.Fatalf("the browser fixture's ask = %+v, want open with no answer", ask)
					}
					ask := firstAsk(liveTree(t, service, artifactID))
					if readings := closingReadings(ask); !slices.Equal(readings, []askReading{{ask: "a2", reading: "r1", kind: "reading"}}) {
						t.Fatalf("the browser fixture's closing readings = %+v, want r1", readings)
					}
					if answered {
						person := model.Actor{Kind: "user", ID: "alice"}
						at, words := time.Now().UTC(), "Ship on Friday."
						change := asks.Answered(model.AskAnswer{User: person.ID, Text: &words, At: at})
						change.Who, change.At = person, at
						settleAskAs(t, service, artifactID, "a2", blockAskOn(t, service, artifactID, "a2").ID, person, change)
						settleCurrentGeneration(t, service, artifactID)
					}
					beforeTree := liveTree(t, service, artifactID)
					before, err := renderTree(beforeTree)
					if err != nil {
						t.Fatal(err)
					}
					beforeAsk := blockAskOn(t, service, artifactID, "a2")
					requireUnchanged := func(t *testing.T) {
						t.Helper()
						if after := liveTree(t, service, artifactID); !after.Equal(beforeTree) {
							got, err := renderTree(after)
							t.Fatalf("a refused batch changed the document from %q to %q (%v)", before, got, err)
						}
						if after := blockAskOn(t, service, artifactID, "a2"); !reflect.DeepEqual(after, beforeAsk) {
							t.Fatalf("a refused batch changed the ask from %+v to %+v", beforeAsk, after)
						}
					}
					const tentative = "Tentative batch context."
					ops := []model.EditOp{{Op: "insert", After: "end", Markdown: tentative}}
					if path.table {
						if beforeTree.Children[0].Type != "table" {
							t.Fatal("the table prevalidation fixture has no leading table")
						}
						ops = append(ops, model.EditOp{Op: "delete_row", Block: beforeTree.Children[0].ID(), Index: []byte("1")})
					}
					const fragment = "More context.\n\n:::reading{#r9}\nThe agent reads it as Friday.\n:::"
					index := len(ops)
					ops = append(ops, model.EditOp{Op: "insert", After: "block:r1", Markdown: fragment})
					var precondition *model.EditPrecondition
					if path.guarded {
						precondition = liveDocumentToken(t, service, artifactID)
					}
					_, err = joinedApplyOps(service, artifactID, ops, actor, precondition)
					var refusal *ErrInsertDoesNotFit
					if !errors.As(err, &refusal) {
						t.Fatalf("the first edit = %T %v, want the placement refusal", err, err)
					}
					if refusal.operation == nil || *refusal.operation != index || refusal.Op != "insert" ||
						refusal.Field != "after" || refusal.Anchor != "block:r1" || refusal.ReadingID != "r1" {
						t.Fatalf("the placement refusal = %+v, want insert after r1 at operation %d", refusal, index)
					}
					if !strings.Contains(err.Error(), fmt.Sprintf("operation %d:", index)) {
						t.Fatalf("the emitted refusal lost operation %d: %v", index, err)
					}
					requireUnchanged(t)
					const retryAnchor = `(before: "block:r1")`
					if answered {
						if refusal.AheadRefused != nil || !strings.Contains(err.Error(), retryAnchor) {
							t.Fatalf("the answered ask lost its admitted retry: %v", err)
						}
					} else {
						var admission *ErrInvalidAskBlock
						if !errors.As(refusal.AheadRefused, &admission) {
							t.Fatalf("the retry's refusal = %T %v, want the ask admission refusal", refusal.AheadRefused, refusal.AheadRefused)
						}
						if strings.Contains(err.Error(), retryAnchor) || !strings.Contains(err.Error(), admission.Error()) {
							t.Fatalf("the emitted refusal recommends a rejected retry or omits its cause: %v", err)
						}
					}
					retry := slices.Clone(ops)
					retry[index].After, retry[index].Before = "", "block:"+refusal.ReadingID
					_, err = joinedApplyOps(service, artifactID, retry, actor, precondition)
					if !answered {
						var admission *ErrInvalidAskBlock
						if !errors.As(err, &admission) {
							t.Fatalf("the direct before-reading write = %T %v, want the final admission guard's refusal", err, err)
						}
						requireUnchanged(t)
					} else {
						if err != nil {
							t.Fatalf("the identical batch on the offered anchor was refused: %v", err)
						}
						afterTree, err := service.storedTree(context.Background(), artifactID)
						if err != nil {
							t.Fatalf("read the admitted batch from the store: %v", err)
						}
						after, err := renderTree(afterTree)
						if err != nil {
							t.Fatal(err)
						}
						if !strings.Contains(after, tentative) || !strings.Contains(after, "More context.") ||
							!strings.Contains(after, "The agent reads it as Friday.") ||
							!slices.Equal(closingReadings(firstAsk(afterTree)), []askReading{
								{ask: "a2", reading: "r9", kind: "reading"},
								{ask: "a2", reading: "r1", kind: "reading"},
							}) {
							t.Fatalf("the admitted batch did not store its paragraph and reading: %q", after)
						}
						if path.table && strings.Contains(after, "| delete ") {
							t.Fatalf("the admitted full batch did not delete its table row: %q", after)
						}
					}
					if !path.guarded && !answered {
						t.Run("read_error", func(t *testing.T) {
							_, placementErr := applyBatch(newBatchTree(beforeTree), ops, nil, "")
							var placement *ErrInsertDoesNotFit
							if !errors.As(placementErr, &placement) {
								t.Fatalf("prepare a retry candidate: %v", placementErr)
							}
							ctx := context.Background()
							tx, err := service.store.Pool.Begin(ctx)
							if err != nil {
								t.Fatal(err)
							}
							if err := tx.Rollback(ctx); err != nil {
								t.Fatal(err)
							}
							err = qualifyReadingRetry(ctx, tx, artifactID, beforeTree, placementErr)
							var admission *ErrInvalidAskBlock
							var refused *ErrInsertDoesNotFit
							if !errors.Is(err, pgx.ErrTxClosed) || errors.As(err, &admission) || errors.As(err, &refused) {
								t.Fatalf("the candidate's failed admission read = %T %v, want the transaction read error", err, err)
							}
						})
					}
					t.Run("move_after_decision_reading", func(t *testing.T) {
						const decision = "::::decision{#d5}\nWe move on Monday.\n\n:::reading{#r6}\nThe agent reads it as Monday.\n:::\n::::\n\nTail."
						if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: decision}}, actor, nil); err != nil {
							t.Fatalf("prepare a decision holding a reading: %v", err)
						}
						beforeMove := liveTree(t, service, artifactID)
						beforeMoveAsk := blockAskOn(t, service, artifactID, "a2")
						requireMoveUnchanged := func(t *testing.T) {
							t.Helper()
							if !liveTree(t, service, artifactID).Equal(beforeMove) {
								t.Fatal("a refused move batch changed the document")
							}
							if after := blockAskOn(t, service, artifactID, "a2"); !reflect.DeepEqual(after, beforeMoveAsk) {
								t.Fatalf("a refused move batch changed the ask from %+v to %+v", beforeMoveAsk, after)
							}
						}
						// The earlier insert puts a reading in a2, so every place the move could take
						// still introduces that reading, which only an answered a2 admits.
						moveOps := append(slices.Clone(ops[:index]),
							model.EditOp{Op: "insert", Into: "block:a2", Markdown: ":::reading{#r5}\nThe agent reads it as Monday.\n:::"},
							model.EditOp{Op: "move", Block: blockIDOfText(t, beforeMove, "Tail."), After: "block:r6"})
						moveIndex := len(moveOps) - 1
						if path.guarded {
							precondition = liveDocumentToken(t, service, artifactID)
						}
						_, err := joinedApplyOps(service, artifactID, moveOps, actor, precondition)
						var placement *ErrInsertDoesNotFit
						if !errors.As(err, &placement) || placement.operation == nil || *placement.operation != moveIndex ||
							placement.Op != "move" || placement.ReadingID != "r6" || placement.HolderID != "d5" ||
							!strings.Contains(err.Error(), fmt.Sprintf("operation %d:", moveIndex)) {
							t.Fatalf("the move's placement refusal = %T %v, want a move after r6 in d5 at operation %d", err, err, moveIndex)
						}
						requireMoveUnchanged(t)
						const moveRetry, outside = `(before: "block:r6")`, `(after: "block:d5")`
						if answered {
							if placement.AheadRefused != nil || !strings.Contains(err.Error(), moveRetry) {
								t.Fatalf("the answered ask lost the move's admitted retry: %v", err)
							}
							retry := slices.Clone(moveOps)
							retry[moveIndex].After, retry[moveIndex].Before = "", "block:r6"
							if _, err := joinedApplyOps(service, artifactID, retry, actor, precondition); err != nil {
								t.Fatalf("the identical move batch on the offered anchor was refused: %v", err)
							}
							stored, err := service.storedTree(context.Background(), artifactID)
							if err != nil {
								t.Fatalf("read the admitted move batch from the store: %v", err)
							}
							rendered, err := renderTree(stored)
							if err != nil {
								t.Fatal(err)
							}
							if !strings.Contains(rendered, "We move on Monday.\n\nTail.\n\n:::reading{#r6}") ||
								!slices.Contains(closingReadings(firstAsk(stored)), askReading{ask: "a2", reading: "r5", kind: "reading"}) {
								t.Fatalf("the admitted move batch did not store the moved block and the reading: %q", rendered)
							}
							return
						}
						var admission *ErrInvalidAskBlock
						if !errors.As(placement.AheadRefused, &admission) {
							t.Fatalf("the move's retry refusal = %T %v, want the ask admission refusal", placement.AheadRefused, placement.AheadRefused)
						}
						if strings.Contains(err.Error(), moveRetry) || strings.Contains(err.Error(), outside) || !strings.Contains(err.Error(), admission.Error()) {
							t.Fatalf("the move's refusal offers an anchor the admission cause rejects, or omits that cause: %v", err)
						}
						for _, anchor := range []struct{ before, after string }{{before: "block:r6"}, {after: "block:d5"}} {
							retry := slices.Clone(moveOps)
							retry[moveIndex].Before, retry[moveIndex].After = anchor.before, anchor.after
							if _, err := joinedApplyOps(service, artifactID, retry, actor, precondition); !errors.As(err, &admission) {
								t.Fatalf("the move batch at %+v = %T %v, want the admission refusal", anchor, err, err)
							}
							requireMoveUnchanged(t)
						}
					})
					if !answered {
						t.Run("nested_ask_reading", func(t *testing.T) {
							const decision = "::::decision{#d1}\nWe ship on Friday.\n\n:::reading{#r7}\nThe agent reads it as Friday.\n:::\n::::"
							if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: decision}}, actor, nil); err != nil {
								t.Fatalf("prepare a decision holding a reading: %v", err)
							}
							beforeNested := liveTree(t, service, artifactID)
							const nestedAsk = "::::ask{#nested urgency=\"med\" multiple=\"false\"}\nWhat happens next?\n\n:::reading{#r9}\nThe agent reads the next step.\n:::\n::::"
							nestedOps := slices.Clone(ops)
							nestedOps[index].After, nestedOps[index].Markdown = "block:r7", nestedAsk
							if path.guarded {
								precondition = liveDocumentToken(t, service, artifactID)
							}
							_, err := joinedApplyOps(service, artifactID, nestedOps, actor, precondition)
							var placement *ErrInsertDoesNotFit
							if !errors.As(err, &placement) || placement.operation == nil || *placement.operation != index ||
								placement.ReadingID != "r7" || placement.HolderID != "d1" || placement.StandsInside != "" {
								t.Fatalf("the nested ask's placement refusal = %T %v, want operation %d in d1 without a parent-only block", err, err, index)
							}
							var admission *ErrInvalidAskBlock
							if !errors.As(placement.AheadRefused, &admission) {
								t.Fatalf("the nested ask's retry refusal = %T %v, want the admission cause", placement.AheadRefused, placement.AheadRefused)
							}
							if strings.Contains(err.Error(), `(before: "block:r7")`) ||
								strings.Contains(err.Error(), `(after: "block:d1")`) || !strings.Contains(err.Error(), admission.Error()) {
								t.Fatalf("the emitted refusal offers an anchor the nested ask's admission cause also rejects: %v", err)
							}
							requireNestedUnchanged := func() {
								t.Helper()
								if !liveTree(t, service, artifactID).Equal(beforeNested) {
									t.Fatal("the refused nested ask batch changed the document")
								}
								if after := blockAskOn(t, service, artifactID, "a2"); !reflect.DeepEqual(after, beforeAsk) {
									t.Fatalf("the refused nested ask batch changed the original ask from %+v to %+v", beforeAsk, after)
								}
								if count := asksOn(t, service, artifactID); count != 1 {
									t.Fatalf("the refused nested ask batch left %d asks, want only the original ask", count)
								}
							}
							requireNestedUnchanged()
							for _, anchor := range []struct{ before, after string }{
								{before: "block:r7"},
								{after: "block:d1"},
							} {
								retry := slices.Clone(nestedOps)
								retry[index].Before, retry[index].After = anchor.before, anchor.after
								_, err := joinedApplyOps(service, artifactID, retry, actor, precondition)
								if !errors.As(err, &admission) {
									t.Fatalf("the nested ask batch at %+v = %T %v, want admission refusal", anchor, err, err)
								}
								requireNestedUnchanged()
							}
						})
					}
				})
			}
		})
	}
}

// An ask whose row names no node - one a process of the release before wrote, until the boot
// step marks it, or one whose relations are past the store's bound - holds its answer on its row
// alone (asks.Settle), and a reading's check reads it there as every read of an answer does
// (asks.NodeStateOf): a reading in such an ask is taken once a person answers it, though the ask's
// node states no answer.
func TestAReadingInAnAnsweredAskWhoseRowNamesNoNodeIsTaken(t *testing.T) {
	t.Parallel()
	service, artifactID := seedIndexedShipAsk(t, "ship")
	ctx := context.Background()
	if tag, err := service.store.Pool.Exec(ctx, `
		update asks set node_kind = null, node_address = null where block_artifact_id = $1 and block_id = 'ship'
	`, artifactID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("leave the ask's row naming no node: %v", err)
	}
	answerBlockAs(t, service, artifactID, "ship", "alice", []string{"Ship"})
	var state string
	var stated bool
	if err := service.store.Pool.QueryRow(ctx, `
		select k.state, exists (
			select 1 from graph_tuples t
			where t.from_kind = $2 and t.from_id = k.id::text and t.kind = $3 and t.to_id = $4 and t.asserted)
		from asks k where k.block_artifact_id = $1 and k.block_id = 'ship'
	`, artifactID, graphstore.KindAsk, graphstore.TupleAnswerState, asks.StateAnswered).Scan(&state, &stated); err != nil ||
		state != asks.StateAnswered || stated {
		t.Fatalf("the ask's row reads %q and its node states it answered %t (%v), want the answer on the row alone", state, stated, err)
	}

	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	if _, err := joinedReplaceText(service, artifactID, shipAskWithReading("ship"), actor); err != nil {
		t.Fatalf("a new version holding a reading in the answered ask whose row names no node = %v, want it taken", err)
	}
}

// A block copied from an answered ask on another document of its issue opens no ask of its own
// and shows its source's answer (copiedAskSources), so a reading inside it stands in an ask that
// holds an answer. A browser's write of such a reading into a copy settled without one is kept by
// settlement: the block opens no ask, shows the source's answer, names its source, keeps its
// reading and is flagged nothing. A copy's first text carrying the reading (SeedText, a write that
// takes markdown with no tree before it, so every reading in it is introduced) is taken, and
// settlement keeps the block the same way.
func TestAReadingInACopyOfAnAnsweredAskIsKept(t *testing.T) {
	t.Parallel()
	service, original := seedIndexedShipAsk(t, "ship")
	answerBlockAsk(t, service, original)
	source := blockAskOn(t, service, original, "ship")
	if source.State != asks.StateAnswered {
		t.Fatalf("the source ask reads %s, want it answered, so this test would prove nothing", source.State)
	}

	edited := createIssueDocument(t, service.store, 1, "# Edited copy")
	seedServiceText(t, service, edited, "Record\n\n"+shipAsk("ship"))
	settleCurrentGeneration(t, service, edited)
	editLiveTree(t, service, edited, appendToAsk(readingNode()))
	settleCurrentGeneration(t, service, edited)
	requireCopyKeptWithReading(t, service, edited, source.ID, "the copy a browser wrote the reading into")

	written := createIssueDocument(t, service.store, 1, "# Copy")
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.SeedText(ctx, written, "Record\n\n"+shipAskWithReading("ship"), actor)
		return err
	}); err != nil {
		t.Fatalf("a first text holding a reading in a copy of the answered ask = %v, want it taken", err)
	}
	settleCurrentGeneration(t, service, written)
	requireCopyKeptWithReading(t, service, written, source.ID, "the copy written with its reading")
}

// requireCopyKeptWithReading holds document, a copy, to its settlement having kept its ask block
// ship as a copy of source: no ask of its own, the block's entry in the asks member an agent reads
// beside the text (TextWithAsks) showing the source's answer and naming it, while the block in the
// document holds only what a version keeps of it on a fleet of one build - the source's state and
// its provenance (keptAskState) - and none of the answer's words or selection, its reading r1 still
// in it, and no block.invalid written.
func requireCopyKeptWithReading(t *testing.T, service *Service, document, source, what string) {
	t.Helper()
	if count := asksOn(t, service, document); count != 0 {
		t.Errorf("%s opened %d asks, want none", what, count)
	}
	ask := firstAsk(liveTree(t, service, document))
	if invalid, flagged := ask.Attrs.Block["invalid"]; flagged && invalid != nil {
		t.Errorf("%s is flagged invalid: %v", what, invalid)
	}
	if state, copied := ask.Attrs.Block["state"], ask.Attrs.Block["copied_from"]; state != asks.StateAnswered || copied != source {
		t.Errorf("%s holds state %v copied from %v in the document, want what a version keeps of its source's ask: answered, copied from %s", what, state, copied, source)
	}
	for _, name := range []string{"selected", "answer"} {
		if value, held := ask.Attrs.Block[name]; held {
			t.Errorf("%s holds %s=%v in the document, want none of the answer's words", what, name, value)
		}
	}
	text, err := service.TextWithAsks(context.Background(), document, false)
	if err != nil {
		t.Fatalf("read %s as an agent reads it: %v", what, err)
	}
	requireNoAskServerAttributes(t, document, text.Markdown)
	if len(text.Asks) != 1 || text.Asks[0].BlockID != "ship" || text.Asks[0].State != asks.StateAnswered || text.Asks[0].CopiedFrom != source {
		t.Errorf("%s shows an agent the asks %s, want ship answered as its source %s is, naming it", what, askLines(text.Asks), source)
	}
	if readings := closingReadings(ask); !slices.Equal(readings, []askReading{{ask: "ship", reading: "r1", kind: "reading"}}) {
		t.Errorf("%s closes with %+v, want its reading r1 kept", what, readings)
	}
	requireNoBlockInvalid(t, service, what)
}

// requireNoBlockInvalid fails the test where any settlement wrote a block.invalid.
func requireNoBlockInvalid(t *testing.T, service *Service, what string) {
	t.Helper()
	var reasons []string
	rows, err := service.store.Pool.Query(context.Background(), `select payload->>'reason' from events where type = 'block.invalid' order by id`)
	if err == nil {
		reasons, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		t.Fatalf("read the block.invalid events: %v", err)
	}
	if len(reasons) > 0 {
		t.Errorf("after %s the settlements wrote block.invalid %q, want none", what, reasons)
	}
}

// A copy that keeps its reading after its source is reopened or resolved holds a reading in an ask
// that holds no answer, so settlement flags its block (flagReadingsWithoutAnswers), and it is
// still a copy of its source (R3, R10): the block keeps what a version keeps of the source - its
// copied_from and copied_from_document whatever the source's state, and the source's state where
// that is not open (keptAskState) - and its block node keeps its copied_from tuple (claimCopies).
// So the release before's request-approval still names the ask and the document where a person
// answers it, and a `#id` of the copy still resolves to its source.
func TestACopyFlaggedForItsReadingStaysACopyOfItsSource(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		// state is the state the copy's block shows once its source changed, "" for none.
		state  string
		change func(t *testing.T, service *Service, original, source string)
	}{
		{"its source reopened", "", func(t *testing.T, service *Service, original, _ string) {
			reopenBlockAsk(t, service, original)
		}},
		// The asks table holds a resolved row to no answer (asks_answer_state_check), so the
		// source's answer is taken back before the person declines it.
		{"its source declined", asks.StateResolved, func(t *testing.T, service *Service, original, source string) {
			reopenBlockAsk(t, service, original)
			resolveAskOnItsNode(t, service, source, model.AskResolution{Kind: model.AskResolutionDeclined, Reason: "Not now.", Actor: model.Actor{Kind: "user", ID: "alice"}, At: time.Now().UTC()})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, original := seedIndexedShipAsk(t, "ship")
			answerBlockAsk(t, service, original)
			source := blockAskOn(t, service, original, "ship")
			copied := createIssueDocument(t, service.store, 1, "# Copy")
			seedServiceText(t, service, copied, "Record\n\n"+shipAsk("ship"))
			settleCurrentGeneration(t, service, copied)
			editLiveTree(t, service, copied, appendToAsk(readingNode()))
			settleCurrentGeneration(t, service, copied)
			requireCopyKeptWithReading(t, service, copied, source.ID, "the copy before its source changed")

			test.change(t, service, original, source.ID)
			editLiveTree(t, service, copied, replaceRun("Record", "Record again"))
			settleCurrentGeneration(t, service, copied)

			ask := firstAsk(liveTree(t, service, copied))
			if reason, flagged := ask.Attrs.Block["invalid"].(string); !flagged || reason == "" {
				t.Fatalf("the copy's block holds invalid=%v, want it flagged for its reading, whose ask holds no answer", ask.Attrs.Block["invalid"])
			}
			want := map[string]any{"copied_from": source.ID, "copied_from_document": documentAddress(t, service, original)}
			if test.state != "" {
				want["state"] = test.state
			}
			for _, name := range pmdoc.ServerAttributesInMarkdown(ask.Type) {
				if got, held := ask.Attrs.Block[name]; got != want[name] || held != (want[name] != nil) {
					t.Errorf("the flagged copy's block holds %s=%v (held %v), want %v: what a version keeps of its source", name, got, held, want[name])
				}
			}
			if opener := askOpeningLine(latestVersionMarkdown(t, service, copied), "ship"); !strings.Contains(opener, copiedFrom(t, service, source.ID, original)) {
				t.Errorf("the copy's latest version opens its block with %q, want it naming its source, %s", opener, copiedFrom(t, service, source.ID, original))
			}

			ctx := context.Background()
			var kind, address string
			if err := service.store.Pool.QueryRow(ctx, `
				select node_kind, node_address from document_blocks where artifact_id = $1 and block_id = 'ship'
			`, copied).Scan(&kind, &address); err != nil {
				t.Fatalf("read the copy's block node: %v", err)
			}
			tuples, err := graphstore.CurrentOut(ctx, service.store.Pool, kind, address, []string{graphstore.TupleCopiedFrom})
			if err != nil {
				t.Fatalf("read the copy's copied_from: %v", err)
			}
			if len(tuples) != 1 || tuples[0].ToKind != graphstore.KindAsk || tuples[0].ToID != source.ID {
				t.Fatalf("the flagged copy's block node holds the copied_from tuples %+v, want one to its source, ask %s", tuples, source.ID)
			}
		})
	}
}

// An ask settlement retracted while it held an answer, whose block comes back holding a reading,
// is restored with that answer (restoreRetractedAsk, which gives the ask back the state its newest
// ask.answered records), so the reading stands in an ask that holds one. Settlement restores the
// ask and flags nothing, whether a browser's write brought the block back or a write that takes
// markdown did, which is taken.
func TestARetractedAnsweredAskReturningWithAReadingIsRestored(t *testing.T) {
	t.Parallel()
	for _, back := range []struct {
		name  string
		write func(t *testing.T, service *Service, artifactID string)
	}{
		{"a browser's write", func(t *testing.T, service *Service, artifactID string) {
			editLiveTree(t, service, artifactID, appendBlocks(t, shipAskWithReading("ship")))
		}},
		{"a new version", func(t *testing.T, service *Service, artifactID string) {
			actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
			if _, err := joinedReplaceText(service, artifactID, "Context\n\n"+shipAskWithReading("ship"), actor); err != nil {
				t.Fatalf("a new version bringing the retracted answered ask back with a reading = %v, want it taken", err)
			}
		}},
	} {
		t.Run(back.name, func(t *testing.T) {
			service, artifactID := seedIndexedShipAsk(t, "ship")
			answerAsRecorded(t, service, artifactID, "ship", []string{"Ship"})
			editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node {
				return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Context"}}}}}
			})
			settleCurrentGeneration(t, service, artifactID)
			retractAnswered(t, service, artifactID, "ship")
			if retracted := blockAskOn(t, service, artifactID, "ship"); !settlementRetracted(retracted) {
				t.Fatalf("the ask reads %s after its retraction, want settlement's retraction", retracted.State)
			}

			back.write(t, service, artifactID)
			settleCurrentGeneration(t, service, artifactID)
			restored := blockAskOn(t, service, artifactID, "ship")
			if restored.State != asks.StateAnswered || restored.Resolution != nil || restored.Answer == nil || !slices.Equal(restored.Answer.Selected, []string{"Ship"}) {
				t.Errorf("the ask reads state %s, resolution %+v and answer %+v once its block came back, want it restored with its answer Ship",
					restored.State, restored.Resolution, restored.Answer)
			}
			ask := firstAsk(liveTree(t, service, artifactID))
			if invalid, flagged := ask.Attrs.Block["invalid"]; flagged && invalid != nil {
				t.Errorf("the returning ask block is flagged invalid: %v", invalid)
			}
			if readings := closingReadings(ask); !slices.Equal(readings, []askReading{{ask: "ship", reading: "r1", kind: "reading"}}) {
				t.Errorf("the returning ask block closes with %+v, want its reading r1 kept", readings)
			}
			requireNoBlockInvalid(t, service, "the block's return")
		})
	}
}

// answerAsRecorded answers the ask of blockID on artifactID as alice the way the answer route
// records an answer: through the one writer of an ask's answer state (asks.Settle), with the
// ask.answered event that records it - the event a restoration reads the state back from
// (stateBeforeRetraction) - and the block kept in step with it (KeepAskBlockInStep, which on a
// fleet of one build writes the ones a version keeps, R3), in one joined transaction.
func answerAsRecorded(t *testing.T, service *Service, artifactID, blockID string, selected []string) {
	t.Helper()
	ask := blockAskOn(t, service, artifactID, blockID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	answer := model.AskAnswer{User: alice.ID, Selected: selected, At: time.Now().UTC()}
	joined(t, service, func(ctx context.Context, tx pgx.Tx) error {
		owner, _, err := lockArtifactOwner(ctx, tx, artifactID)
		if err != nil {
			return err
		}
		var held graphstore.Uncaused
		change := asks.Answered(answer)
		change.Who, change.At, change.Held = alice, answer.At, &held
		settled, err := asks.Settle(ctx, tx, ask.ID, change)
		if err != nil {
			return err
		}
		ask.State, ask.Answer, ask.Resolution = settled.State, settled.Answer, settled.Resolution
		appended, err := service.events.Append(ctx, tx, documentAskEvent(owner, artifactID, "ask.answered", alice,
			model.NewAskEventPayload(ask, model.ReferenceChanges{}, artifactID)))
		if err != nil {
			return err
		}
		if err := graphstore.Caused(ctx, tx, held, appended.ID); err != nil {
			return err
		}
		return service.KeepAskBlockInStep(ctx, ask, alice)
	})
}

// retractAnswered writes onto the answered ask of blockID on artifactID the retraction settlement
// writes when an ask's block leaves its document (nameVersion: by SettlementActor, its reason
// naming the document's latest version), with the ask.resolved that records it. The answer goes
// with it, since the asks table holds a resolved row to no answer (asks_answer_state_check). No
// writer of this release retracts an answered ask - settlement retracts an open one alone - so the
// test writes the store as such a retraction leaves it; the restoration of one reads the answer
// back from its ask.answered (stateBeforeRetraction).
func retractAnswered(t *testing.T, service *Service, artifactID, blockID string) {
	t.Helper()
	ask := blockAskOn(t, service, artifactID, blockID)
	if ask.State != asks.StateAnswered {
		t.Fatalf("the ask of %s reads %s, want it answered before its retraction", blockID, ask.State)
	}
	joined(t, service, func(ctx context.Context, tx pgx.Tx) error {
		owner, _, err := lockArtifactOwner(ctx, tx, artifactID)
		if err != nil {
			return err
		}
		var version int
		if err := tx.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&version); err != nil {
			return err
		}
		resolution := model.AskResolution{
			Kind: "retracted", Reason: fmt.Sprintf("%s %d", SettlementRetractionReason, version), Actor: SettlementActor, At: time.Now().UTC(),
		}
		var held graphstore.Uncaused
		change := asks.Recorded(asks.StateResolved, nil, &resolution)
		change.Who, change.At, change.Held = SettlementActor, resolution.At, &held
		settled, err := asks.Settle(ctx, tx, ask.ID, change)
		if err != nil {
			return err
		}
		ask.State, ask.Answer, ask.Resolution = settled.State, settled.Answer, settled.Resolution
		appended, err := service.events.Append(ctx, tx, documentAskEvent(owner, artifactID, "ask.resolved", SettlementActor,
			model.NewAskEventPayload(ask, model.ReferenceChanges{}, artifactID)))
		if err != nil {
			return err
		}
		return graphstore.Caused(ctx, tx, held, appended.ID)
	})
}
