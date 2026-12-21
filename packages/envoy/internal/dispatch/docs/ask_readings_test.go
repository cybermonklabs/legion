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
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
					requireUnchanged := unchangedAskDocument(t, service, artifactID, "a2")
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
					_, err := joinedApplyOps(service, artifactID, ops, actor, precondition)
					var refusal *ErrInsertDoesNotFit
					if !errors.As(err, &refusal) {
						t.Fatalf("the first edit = %T %v, want the placement refusal", err, err)
					}
					if refusal.Op != "insert" || refusal.Field != "after" || refusal.Anchor != "block:r1" || refusal.ReadingID != "r1" {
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
					if !answered && (!path.guarded || path.table) {
						t.Run("read_error", func(t *testing.T) {
							ctx := context.Background()
							tx, err := service.store.Pool.Begin(ctx)
							if err != nil {
								t.Fatal(err)
							}
							defer tx.Rollback(ctx)
							joined, ledger := service.Join(ctx, tx)
							defer ledger.Discard()
							if _, err := service.joinLiveWrite(joined, ledger, artifactID); err != nil {
								t.Fatal(err)
							}
							if _, err := service.docTree(joined, artifactID); err != nil {
								t.Fatal(err)
							}
							if err := tx.Rollback(ctx); err != nil {
								t.Fatal(err)
							}
							if path.table {
								_, err = service.prevalidateLiveOperations(joined, tx, artifactID, ops, precondition, actor)
							} else {
								_, err = service.ApplyOps(joined, artifactID, ops, actor, nil)
							}
							var admission *ErrInvalidAskBlock
							var placement *ErrInsertDoesNotFit
							if !errors.Is(err, pgx.ErrTxClosed) || errors.As(err, &admission) || errors.As(err, &placement) ||
								!strings.Contains(err.Error(), "read the asks of document") {
								t.Fatalf("the retry's failed store read = %T %v, want its read error without placement advice", err, err)
							}
							requireUnchanged(t)
						})
					}
					t.Run("move_after_decision_reading", func(t *testing.T) {
						const decision = "::::decision{#d5}\nWe move on Monday.\n\n:::reading{#r6}\nThe agent reads it as Monday.\n:::\n::::\n\nTail."
						if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: decision}}, actor, nil); err != nil {
							t.Fatalf("prepare a decision holding a reading: %v", err)
						}
						beforeMove := liveTree(t, service, artifactID)
						requireMoveUnchanged := unchangedAskDocument(t, service, artifactID, "a2")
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
						if !errors.As(err, &placement) ||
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
							held := blockByID(stored, "d5")
							tail := blockIDOfText(t, beforeMove, "Tail.")
							if held == nil || len(held.Children) != 3 || held.Children[1].ID() != tail ||
								!slices.Equal(closingReadings(held), []askReading{{ask: "d5", reading: "r6", kind: "reading"}}) ||
								!slices.Contains(closingReadings(firstAsk(stored)), askReading{ask: "a2", reading: "r5", kind: "reading"}) {
								t.Fatalf("the admitted move batch did not store Tail before r6 and r5 in a2: %+v", stored)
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
							requireNestedUnchanged := unchangedAskDocument(t, service, artifactID, "a2")
							const nestedAsk = "::::ask{#nested urgency=\"med\" multiple=\"false\"}\nWhat happens next?\n\n:::reading{#r9}\nThe agent reads the next step.\n:::\n::::"
							nestedOps := slices.Clone(ops)
							nestedOps[index].After, nestedOps[index].Markdown = "block:r7", nestedAsk
							if path.guarded {
								precondition = liveDocumentToken(t, service, artifactID)
							}
							_, err := joinedApplyOps(service, artifactID, nestedOps, actor, precondition)
							var placement *ErrInsertDoesNotFit
							if !errors.As(err, &placement) || !strings.Contains(err.Error(), fmt.Sprintf("operation %d:", index)) ||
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
							requireNestedUnchanged(t)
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
								requireNestedUnchanged(t)
							}
						})
					}
				})
			}
		})
	}
}

func TestPlacementAdviceChecksEveryRetriedBatchAgainstTheStore(t *testing.T) {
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
			for _, operation := range []string{"insert", "move", "later_pointer", "requirement", "inside_reading"} {
				t.Run(operation, func(t *testing.T) {
					for _, valid := range []bool{false, true} {
						name, target := "missing_pointer", "missing"
						if valid {
							name, target = "held_pointer", "r13"
						}
						t.Run(name, func(t *testing.T) {
							for _, anchor := range []struct{ field, id string }{
								{field: "before", id: "r1"},
								{field: "after", id: "d1"},
							} {
								if operation == "requirement" && anchor.field == "before" ||
									operation == "inside_reading" && anchor.field == "before" {
									continue
								}
								t.Run(anchor.field, func(t *testing.T) {
									service, _ := newTestService(t)
									service.settle = time.Hour
									document := createIssueDocument(t, service.store, 2, "# Initial")
									ctx := context.Background()
									if _, err := service.store.Pool.Exec(ctx, `
										update artifacts set slug = 'spec', is_primary = true where id = $1;
									`, document); err != nil {
										t.Fatal(err)
									}
									const spec = ":::requirement{#r13}\nThe read succeeds.\n:::\n\n" +
										"::::decision{#d1}\nWe ship on Friday.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::\n\nRepeated.\n\nRepeated.\n"
									markdown := spec
									if path.table {
										markdown = "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\n" + markdown
									}
									seedServiceText(t, service, document, markdown)
									settleCurrentGeneration(t, service, document)
									prior := liveTree(t, service, document)
									stored, err := service.storedTree(ctx, document)
									if err != nil {
										t.Fatal(err)
									}
									var updates int
									if err := service.store.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = $1`, document).Scan(&updates); err != nil {
										t.Fatal(err)
									}
									unchanged := func(t *testing.T) {
										t.Helper()
										after, err := service.storedTree(ctx, document)
										if err != nil || !after.Equal(stored) || !liveTree(t, service, document).Equal(prior) {
											t.Fatalf("a refused batch changed the live or stored document: %v", err)
										}
										var count int
										if err := service.store.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = $1`, document).Scan(&count); err != nil || count != updates {
											t.Fatalf("a refused batch changed update count %d to %d: %v", updates, count, err)
										}
									}
									check := fmt.Sprintf(":::check{#k9 serves=\"dispatch://DOC-2/spec#b-%s\" surface=\"cli\" run=\"go test ./x\" when=\"before_merge\"}\nProves it.\n:::", target)
									first := 0
									ops := []model.EditOp{{Op: "insert", After: "Repeated.", Occurrence: &first, Markdown: "Tentative batch context."}}
									if path.table {
										ops = append(ops, model.EditOp{Op: "delete_row", Block: prior.Children[0].ID(), Index: []byte("1")})
									}
									index := len(ops)
									switch operation {
									case "move":
										ops = append(ops, model.EditOp{Op: "insert", After: "end", Markdown: check})
										index = len(ops)
										ops = append(ops, model.EditOp{Op: "move", Block: "k9", After: "block:r1"})
									case "later_pointer":
										second := 1
										ops = append(ops, model.EditOp{Op: "insert", After: "block:r1", Markdown: "Lands ahead."},
											model.EditOp{Op: "insert", After: "Repeated.", Occurrence: &second, Markdown: check})
									case "requirement":
										ops = append(ops, model.EditOp{Op: "insert", After: "block:" + blockIDOfText(t, prior, "The read succeeds."), Markdown: check})
									case "inside_reading":
										ops = append(ops, model.EditOp{Op: "insert", After: "block:" + blockIDOfText(t, prior, "The agent reads it as Friday."), Markdown: check})
									default:
										ops = append(ops, model.EditOp{Op: "insert", After: "block:r1", Markdown: check})
									}
									var precondition *model.EditPrecondition
									if path.guarded {
										precondition = liveDocumentToken(t, service, document)
									}
									actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
									_, err = joinedApplyOps(service, document, ops, actor, precondition)
									var placement *ErrInsertDoesNotFit
									if !errors.As(err, &placement) || !strings.Contains(err.Error(), fmt.Sprintf("operation %d:", index)) {
										t.Fatalf("the original batch lost its placement refusal or index %d: %v", index, err)
									}
									unchanged(t)
									offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1)
									if valid {
										want := 2
										if operation == "requirement" || operation == "inside_reading" {
											want = 1
										}
										if len(offered) != want {
											t.Fatalf("valid pointer lost its %d usable anchors: %v", want, err)
										}
									} else if len(offered) != 0 || !strings.Contains(err.Error(), "block pointer refused") {
										t.Fatalf("invalid pointer received placement advice or lost its cause: %v", err)
									}
									id := anchor.id
									if operation == "requirement" {
										id = "r13"
									}
									if valid && !strings.Contains(err.Error(), fmt.Sprintf("(%s: %q)", anchor.field, "block:"+id)) {
										t.Fatalf("the refusal did not offer the retry being tested: %v", err)
									}
									retry := slices.Clone(ops)
									retry[index].Before, retry[index].After = "", ""
									if anchor.field == "before" {
										retry[index].Before = "block:" + id
									} else {
										retry[index].After = "block:" + id
									}
									_, err = joinedApplyOps(service, document, retry, actor, precondition)
									if !valid {
										if !errors.Is(err, pmdoc.ErrBlockPointer) {
											t.Fatalf("the direct retry lost the pointer refusal: %v", err)
										}
										unchanged(t)
										return
									}
									if err != nil {
										t.Fatalf("the identical full batch at its offered anchor was refused: %v", err)
									}
									after, err := service.storedTree(ctx, document)
									if err != nil {
										t.Fatal(err)
									}
									held := blockByID(after, "k9")
									if held == nil || held.Type != "check" || !strings.Contains(pmdoc.TextContent(after), "Tentative batch context.") {
										t.Fatal("the admitted retry did not store its check and earlier operation")
									}
									repeated := slices.IndexFunc(after.Children, func(block *pmdoc.Node) bool { return pmdoc.TextContent(block) == "Repeated." })
									if repeated < 0 || repeated+1 >= len(after.Children) || pmdoc.TextContent(after.Children[repeated+1]) != "Tentative batch context." {
										t.Fatal("the admitted retry lost the earlier operation's occurrence")
									}
									if operation == "later_pointer" {
										last := len(after.Children) - 1
										if last < 1 || after.Children[last].ID() != "k9" || pmdoc.TextContent(after.Children[last-1]) != "Repeated." {
											t.Fatal("the admitted retry lost the later operation's occurrence or order")
										}
									}
									decision := blockByID(after, "d1")
									if anchor.field == "before" {
										wanted := "k9"
										if operation == "later_pointer" {
											wanted = blockIDOfText(t, after, "Lands ahead.")
										}
										if decision == nil || len(decision.Children) != 3 || decision.Children[1].ID() != wanted ||
											!slices.Equal(closingReadings(decision), []askReading{{ask: "d1", reading: "r1", kind: "reading"}}) {
											t.Fatal("the admitted retry did not store its block ahead of r1")
										}
									} else {
										at := slices.IndexFunc(after.Children, func(block *pmdoc.Node) bool { return block.ID() == id })
										wanted := "k9"
										if operation == "later_pointer" {
											wanted = blockIDOfText(t, after, "Lands ahead.")
										}
										if at < 0 || at+1 >= len(after.Children) || after.Children[at+1].ID() != wanted {
											t.Fatal("the admitted holder retry did not store its block beside the holder")
										}
									}
									if path.table && pmdoc.TextContent(after.Children[0]) == pmdoc.TextContent(prior.Children[0]) {
										t.Fatal("the admitted retry did not store its table deletion")
									}
								})
							}
						})
					}
				})
			}
		})
	}
}

func TestPlacementQualificationKeepsItsWrappedRefusal(t *testing.T) {
	t.Parallel()
	for _, admitted := range []bool{false, true} {
		t.Run(fmt.Sprint(admitted), func(t *testing.T) {
			service, document := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, document, "::::decision{#d1}\nWe ship.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::")
			settleCurrentGeneration(t, service, document)
			prior := liveTree(t, service, document)
			fragment := "More context."
			if !admitted {
				fragment = "::::ask{#a9 urgency=\"med\" multiple=\"false\"}\nWhat next?\n\n:::reading{#r9}\nThe agent reads the next step.\n:::\n::::"
			}
			ops := []model.EditOp{{Op: "insert", After: "end", Markdown: "Earlier context."},
				{Op: "insert", After: "block:r1", Markdown: fragment}}
			var wrapped error
			err := joinedWrite(service, func(ctx context.Context) error {
				return service.applyLiveOperation(ctx, document, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, liveWriteOptions{},
					func(_ *crdt.Doc, current pmdoc.ValidDocument, _ func(func(*crdt.Transaction))) error {
						_, err := applyBatch(validatedBatchTree(current), ops, nil, "")
						wrapped = errors.Join(errors.New("batch context"), err)
						return wrapped
					})
			})
			if err != wrapped || !strings.Contains(err.Error(), "operation 1:") || !strings.Contains(err.Error(), "batch context") {
				t.Fatalf("the qualified refusal lost its wrapper or emitted index: %v", err)
			}
			anchors := namedAnchor.FindAllStringSubmatch(err.Error(), -1)
			if admitted && len(anchors) != 2 || !admitted && (len(anchors) != 0 || !strings.Contains(err.Error(), "no answer yet")) {
				t.Fatalf("the emitted wrapper retained stale placement advice: %v", err)
			}
			if !liveTree(t, service, document).Equal(prior) {
				t.Fatal("a refused wrapped batch changed the document")
			}
		})
	}
}

func TestPlacementAdviceRespectsBlockGuardCoverage(t *testing.T) {
	t.Parallel()
	service, document := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, document, "::::decision{#d1}\nWe ship.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::")
	settleCurrentGeneration(t, service, document)
	prior := liveTree(t, service, document)
	blocks, err := service.Blocks(context.Background(), document)
	if err != nil {
		t.Fatal(err)
	}
	guard := &model.EditPrecondition{}
	for _, block := range blocks {
		if block.ID == "r1" {
			guard.Blocks = append(guard.Blocks, model.EditBlockPrecondition{ID: block.ID, Token: block.Token})
		}
	}
	if len(guard.Blocks) != 1 {
		t.Fatal("the reading has no block guard")
	}
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	ops := []model.EditOp{{Op: "insert", After: "block:r1", Markdown: "More context."}}
	_, err = joinedApplyOps(service, document, ops, actor, guard)
	var placement *ErrInsertDoesNotFit
	if !errors.As(err, &placement) || !strings.Contains(err.Error(), "operation 0:") ||
		!strings.Contains(err.Error(), `(before: "block:r1")`) || strings.Contains(err.Error(), `(after: "block:d1")`) {
		t.Fatalf("the refusal did not retain only the covered retry: %v", err)
	}
	if !liveTree(t, service, document).Equal(prior) {
		t.Fatal("a refused guarded batch changed the document")
	}
	ops[0].After = "block:d1"
	_, err = joinedApplyOps(service, document, ops, actor, guard)
	var uncovered *ErrInvalidPrecondition
	if !errors.As(err, &uncovered) || !liveTree(t, service, document).Equal(prior) {
		t.Fatalf("the uncovered holder retry was not refused without writing: %v", err)
	}
	ops[0].After, ops[0].Before = "", "block:r1"
	if _, err := joinedApplyOps(service, document, ops, actor, guard); err != nil {
		t.Fatalf("the offered covered retry was refused: %v", err)
	}
	stored, err := service.storedTree(context.Background(), document)
	if err != nil {
		t.Fatal(err)
	}
	held := blockByID(stored, "d1")
	if held == nil || len(held.Children) != 3 || pmdoc.TextContent(held.Children[1]) != "More context." ||
		!slices.Equal(closingReadings(held), []askReading{{ask: "d1", reading: "r1", kind: "reading"}}) {
		t.Fatal("the covered retry did not store its paragraph before r1")
	}
}

// A paragraph whose only text item is a string embed reads as that string (pmdoc.Read), but the
// writer refuses to write over it (pmdoc.UpdateDocument), and the write of a heading after the
// requirement reaches it. The refused insert names no anchor there: it answers the writer's
// refusal and changes nothing, on both entry paths - an apply refused the ordinary batch, and the
// table check refused the conditional one (prevalidateLiveOperations).
func TestPlacementAdviceNamesNoAnchorTheWriterRefuses(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name        string
		conditional bool
	}{
		{name: "ordinary"},
		{name: "conditional_table_prevalidation", conditional: true},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			markdown := ":::requirement{#r1}\nRule.\n:::\n\nCarried.\n"
			if path.conditional {
				markdown = "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\n" + markdown
			}
			document := createDocument(t, database, markdown)
			seeder := New(testServiceDeps(database))
			seeder.SetFormGate(formKept)
			seedServiceText(t, seeder, document, markdown)
			if err := seeder.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			if err := AppendStoredChangeForTest(ctx, database, document, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
				children := fragment.Children()
				paragraph, isElement := children[len(children)-1].(*crdt.YXmlElement)
				if !isElement {
					return fmt.Errorf("the document's last block is %T, want the paragraph", children[len(children)-1])
				}
				text := crafted.FirstText(&paragraph.YXmlFragment)
				if text == nil {
					return errors.New("the paragraph holds no text")
				}
				text.Delete(transaction, 0, len("Carried."))
				text.InsertEmbed(transaction, 0, "Carried.", nil)
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			service := newTestServiceOnTo(t, database, nil)
			service.settle = time.Hour
			prior, err := service.storedTree(ctx, document)
			if err != nil {
				t.Fatal(err)
			}
			if text := pmdoc.TextContent(prior.Children[len(prior.Children)-1]); text != "Carried." {
				t.Fatalf("the embed paragraph reads %q, want its string as text", text)
			}
			history := historyCountOf(t, service, document)

			actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
			var ops []model.EditOp
			var precondition *model.EditPrecondition
			if path.conditional {
				precondition = liveDocumentToken(t, service, document)
				ops = append(ops, model.EditOp{Op: "delete_row", Block: prior.Children[0].ID(), Index: []byte("1")})
			}
			ops = append(ops, model.EditOp{Op: "insert", After: "Rule.", Markdown: "## H"})
			_, err = joinedApplyOps(service, document, ops, actor, precondition)
			var placement *ErrInsertDoesNotFit
			if !errors.Is(err, pmdoc.ErrSchema) || errors.As(err, &placement) || namedAnchor.MatchString(err.Error()) {
				t.Fatalf("the refused insert = %T %v, want the writer's schema refusal and no anchor", err, err)
			}
			after, err := service.storedTree(ctx, document)
			if err != nil || !after.Equal(prior) {
				t.Fatalf("the refused insert changed the stored document: %v", err)
			}
			if now := historyCountOf(t, service, document); now != history {
				t.Fatalf("the refused insert left the stored history %+v, want it as it was, %+v", now, history)
			}
		})
	}
}

// A list item whose paragraph's only text item is a string embed reads as that string
// (pmdoc.Read), and the writer refuses to write over it (pmdoc.UpdateDocument). A heading inserted
// in a requirement does not fit there, and its retry at the requirement's own anchor also moves
// that item to the end of its list. The write cuts the item and pastes it fresh (editBatch.write),
// so it writes over no embed and takes the batch; a final-tree diff of the same trees pairs the
// item's element with another item and rewrites the embed's text in place, which the writer
// refuses. The trial of the anchor writes the batch as the write does (refuseUnwritableRetry), so
// the refusal names the anchor the write then takes; the control, the trial written as that diff
// from the tree the batch started from, is refused.
func TestPlacementTrialWritesAListItemMoveAsTheWriteDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const markdown = ":::requirement{#r1}\nRule.\n:::\n\n- Carried.\n- Second.\n- Third.\n"
	document := createDocument(t, database, markdown)
	seeder := New(testServiceDeps(database))
	seeder.SetFormGate(formKept)
	seedServiceText(t, seeder, document, markdown)
	if err := seeder.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := AppendStoredChangeForTest(ctx, database, document, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		children := fragment.Children()
		list, isElement := children[len(children)-1].(*crdt.YXmlElement)
		if !isElement {
			return fmt.Errorf("the document's last block is %T, want the list", children[len(children)-1])
		}
		text := crafted.FirstText(&list.YXmlFragment)
		if text == nil {
			return errors.New("the list holds no text")
		}
		text.Delete(transaction, 0, len("Carried."))
		text.InsertEmbed(transaction, 0, "Carried.", nil)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	fork := loadDocument(t, NewPgVersioned(database), document).Doc
	prior, err := treeOf(fork)
	if err != nil {
		t.Fatal(err)
	}
	ops := []model.EditOp{
		{Op: "move", Block: listItemBlockID(t, prior, "Carried."), After: "Third."},
		{Op: "insert", After: "Rule.", Markdown: "## H"},
	}
	_, err = applyBatch(newBatchTree(prior), ops, nil, "")
	var tried *ErrInsertDoesNotFit
	if !errors.As(err, &tried) || tried.outsideRetry == nil || tried.outsideRetry.ops[1].After != "block:r1" {
		t.Fatalf("the batch = %v, want a placement refusal whose retry anchors the insert after r1", err)
	}
	retry := tried.outsideRetry
	if err := refuseUnwritableRetry(fork, retry.valid, retry.batch); err != nil {
		t.Errorf("the trial refused the retry's batch: %v", err)
	}
	finalTreeDiff := func() error {
		copied := fork.Clone(documentCopyOptions(maxUpdateItems)...)
		fragment := copied.GetXmlFragment(fragmentName)
		return copied.TransactE(func(transaction *crdt.Transaction) error {
			return pmdoc.UpdateDocument(transaction, fragment, retry.valid, retry.batch.beforeTree)
		})
	}
	if err := finalTreeDiff(); !errors.Is(err, pmdoc.ErrSchema) {
		t.Errorf("the control, the trial written as one final-tree diff, = %v, want the writer's refusal of the embed", err)
	}

	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	_, err = joinedApplyOps(service, document, ops, actor, nil)
	var placement *ErrInsertDoesNotFit
	if !errors.As(err, &placement) || placement.OutsideRefused != nil {
		t.Fatalf("the refused insert = %T %v, want a placement refusal whose anchor beside the requirement has no cause", err, err)
	}
	if offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1); len(offered) != 1 || offered[0][1] != "after" || offered[0][2] != "r1" {
		t.Fatalf("the refusal offers %v, want (after: \"block:r1\"): %v", offered, err)
	}
	if after, err := service.storedTree(ctx, document); err != nil || !after.Equal(prior) {
		t.Fatalf("the refused insert changed the stored document: %v", err)
	}
	if _, err := joinedApplyOps(service, document, retry.ops, actor, nil); err != nil {
		t.Fatalf("the batch at the named anchor was refused: %v", err)
	}
	stored, err := service.storedTree(ctx, document)
	if err != nil {
		t.Fatal(err)
	}
	got, err := documentMarkdown(stored)
	if err != nil {
		t.Fatal(err)
	}
	wantTree, err := pmdoc.Parse(":::requirement{#r1}\nRule.\n:::\n\n## H\n\n- Second.\n- Third.\n- Carried.\n")
	if err != nil {
		t.Fatal(err)
	}
	want, err := documentMarkdown(wantTree)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("the batch at the named anchor stored %q, want %q", got, want)
	}
}

func TestPlacementAdviceDoesNotRecordDroppedAnsweredAsks(t *testing.T) {
	t.Parallel()
	for _, person := range []bool{false, true} {
		for _, anchor := range []struct{ field, id string }{{field: "before", id: "r1"}, {field: "after", id: "d1"}} {
			t.Run(fmt.Sprintf("person_%t/%s", person, anchor.field), func(t *testing.T) {
				service, document := seedIndexedShipAsk(t, "a2")
				answerBlockAsk(t, service, document)
				actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
				const decision = "::::decision{#d1}\nWe ship.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::"
				if _, err := joinedApplyOps(service, document, []model.EditOp{{Op: "insert", After: "end", Markdown: decision}}, actor, nil); err != nil {
					t.Fatal(err)
				}
				settleCurrentGeneration(t, service, document)
				if person {
					actor = model.Actor{Kind: "user", ID: "alice"}
				}
				unchanged := unchangedAskDocument(t, service, document, "a2")
				ops := []model.EditOp{{Op: "insert", After: "block:r1", Markdown: "More context."}, {Op: "delete", Block: "a2"}}
				_, err := joinedApplyOps(service, document, ops, actor, nil)
				var placement *ErrInsertDoesNotFit
				if !errors.As(err, &placement) || !strings.Contains(err.Error(), "operation 0:") {
					t.Fatalf("the original batch lost its placement refusal: %v", err)
				}
				unchanged(t)
				offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1)
				if person && len(offered) != 2 || !person && len(offered) != 0 {
					t.Fatalf("the advice ignored the original caller's answered-ask protection: %v", err)
				}
				ops[0].Before, ops[0].After = "", ""
				if anchor.field == "before" {
					ops[0].Before = "block:" + anchor.id
				} else {
					ops[0].After = "block:" + anchor.id
				}
				_, err = joinedApplyOps(service, document, ops, actor, nil)
				if !person {
					var protected *ErrAnsweredAskKept
					if !errors.As(err, &protected) {
						t.Fatalf("the direct retry lost the answered-ask refusal: %v", err)
					}
					unchanged(t)
					return
				}
				if err != nil {
					t.Fatalf("the person's offered retry was refused: %v", err)
				}
				stored, err := service.storedTree(context.Background(), document)
				if err != nil {
					t.Fatal(err)
				}
				if blockByID(stored, "a2") != nil || !strings.Contains(pmdoc.TextContent(stored), "More context.") {
					t.Fatal("the person's admitted retry did not store its insertion and removal")
				}
			})
		}
	}
}

// A document only the renderer refuses - a callout with no block id
// (AppendRenderOnlySchemaViolationForTest) - is repaired by any edit that writes over it, and that
// edit stamps the callout's id before its batch runs. An insert refused there keeps
// INSERT_DOES_NOT_FIT and its operation index on each edit path, and names no anchor while the
// document holds a block without an id, giving that as each anchor's cause.
func TestPlacementAdviceOnADocumentOnlyTheRendererRefuses(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name           string
		guarded, table bool
	}{
		{name: "unguarded"},
		{name: "guarded", guarded: true},
		{name: "guarded_table_prevalidation", guarded: true, table: true},
	} {
		t.Run(path.name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			document := createDocument(t, database, "")
			markdown := "::::decision{#d1}\nWe ship.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::"
			if path.table {
				markdown = "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\n" + markdown
			}
			// The hook appends its tree while no room holds the document, so the seeding
			// service stops first.
			seeder := New(testServiceDeps(database))
			seeder.SetFormGate(formKept)
			seedServiceText(t, seeder, document, markdown)
			if err := seeder.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			if err := AppendRenderOnlySchemaViolationForTest(ctx, database, document); err != nil {
				t.Fatal(err)
			}
			service := newTestServiceOnTo(t, database, nil)
			// A settlement stamps the callout's id, which repairs the document.
			service.settle = time.Hour
			if _, err := service.Text(ctx, document); !errors.Is(err, ErrDocOutsideSchema) {
				t.Fatalf("a read of the fixture = %v, want the renderer's refusal", err)
			}
			prior := liveTree(t, service, document)
			actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
			var ops []model.EditOp
			if path.table {
				table := slices.IndexFunc(prior.Children, func(block *pmdoc.Node) bool { return block.Type == "table" })
				if table < 0 {
					t.Fatal("the table prevalidation fixture holds no table")
				}
				ops = append(ops, model.EditOp{Op: "delete_row", Block: prior.Children[table].ID(), Index: []byte("1")})
			}
			index := len(ops)
			ops = append(ops, model.EditOp{Op: "insert", After: "block:r1", Markdown: "More context."})
			var precondition *model.EditPrecondition
			if path.guarded {
				// No read answers this document's token; a stale guard's refusal names it.
				_, err := joinedApplyOps(service, document, nil, actor, &model.EditPrecondition{Document: "sha256:" + strings.Repeat("0", 64)})
				var stale *ErrPreconditionFailed
				if !errors.As(err, &stale) || stale.CurrentDocument == "" {
					t.Fatalf("a stale guard = %T %v, want the current token", err, err)
				}
				precondition = &model.EditPrecondition{Document: stale.CurrentDocument}
			}
			_, err := joinedApplyOps(service, document, ops, actor, precondition)
			var placement *ErrInsertDoesNotFit
			if !errors.As(err, &placement) || !strings.Contains(err.Error(), fmt.Sprintf("operation %d:", index)) {
				t.Fatalf("the refused insert = %T %v, want INSERT_DOES_NOT_FIT at operation %d", err, err, index)
			}
			var ahead, outside *ErrUnkeptBlockIDs
			if offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1); len(offered) != 0 ||
				!errors.As(placement.AheadRefused, &ahead) || !errors.As(placement.OutsideRefused, &outside) {
				t.Fatalf("the refusal offers %v with the causes %v and %v, want no anchor and the unkept ids as each anchor's cause: %v", offered, placement.AheadRefused, placement.OutsideRefused, err)
			}
			if !liveTree(t, service, document).Equal(prior) {
				t.Fatal("a refused edit changed the document")
			}
		})
	}
}

// A document only the renderer refuses holds a callout with no block id, so a refusal there names
// no anchor and gives that as each anchor's cause, ahead of anything a trial would find: here a
// check whose serves names a missing block, which the repair write judges against no prior tree
// (applyLiveOperation), so the identical batch at each anchor is refused for the pointer too.
func TestPlacementAdviceOnADocumentOnlyTheRendererRefusesJudgesPointersAgainstNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	document := createIssueDocument(t, database, 2, "")
	if _, err := database.Pool.Exec(ctx, `update artifacts set slug = 'spec', is_primary = true where id = $1`, document); err != nil {
		t.Fatal(err)
	}
	// The check's pointer is written while its requirement stands, and stays once the requirement
	// goes, since a removal introduces no pointer.
	seeder := New(testServiceDeps(database))
	seeder.SetFormGate(formKept)
	seedServiceText(t, seeder, document, ":::requirement{#r13}\nThe read succeeds.\n:::\n\n"+
		":::check{#k9 serves=\"dispatch://DOC-2/spec#b-r13\" surface=\"cli\" run=\"go test ./x\" when=\"before_merge\"}\nProves it.\n:::\n\n"+
		"::::decision{#d1}\nWe ship.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::")
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	if _, err := joinedApplyOps(seeder, document, []model.EditOp{{Op: "delete", Block: "r13"}}, actor, nil); err != nil {
		t.Fatalf("remove the check's requirement: %v", err)
	}
	if err := seeder.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := AppendRenderOnlySchemaViolationForTest(ctx, database, document); err != nil {
		t.Fatal(err)
	}
	service := newTestServiceOnTo(t, database, nil)
	// A settlement stamps the callout's id, which repairs the document.
	service.settle = time.Hour
	prior := liveTree(t, service, document)
	if blockByID(prior, "k9") == nil || blockByID(prior, "r13") != nil {
		t.Fatal("the fixture does not hold the check without its requirement")
	}
	ops := []model.EditOp{{Op: "insert", After: "block:r1", Markdown: "More context."}}
	_, err := joinedApplyOps(service, document, ops, actor, nil)
	var placement *ErrInsertDoesNotFit
	if !errors.As(err, &placement) || !strings.Contains(err.Error(), "operation 0:") {
		t.Fatalf("the refused insert = %T %v, want INSERT_DOES_NOT_FIT at operation 0", err, err)
	}
	var ahead, outside *ErrUnkeptBlockIDs
	if offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1); len(offered) != 0 ||
		!errors.As(placement.AheadRefused, &ahead) || !errors.As(placement.OutsideRefused, &outside) {
		t.Fatalf("the refusal offers %v, want no anchor and the unkept ids as each anchor's cause: %v", offered, err)
	}
	if !liveTree(t, service, document).Equal(prior) {
		t.Fatal("a refused edit changed the document")
	}
	for _, anchor := range []struct{ field, id string }{{field: "before", id: "r1"}, {field: "after", id: "d1"}} {
		retry := slices.Clone(ops)
		retry[0].After = ""
		if anchor.field == "before" {
			retry[0].Before = "block:" + anchor.id
		} else {
			retry[0].After = "block:" + anchor.id
		}
		if _, err := joinedApplyOps(service, document, retry, actor, nil); !errors.Is(err, pmdoc.ErrBlockPointer) {
			t.Fatalf("the identical batch at %s %s = %v, want the pointer refusal", anchor.field, anchor.id, err)
		}
		if !liveTree(t, service, document).Equal(prior) {
			t.Fatalf("the refused batch at %s %s changed the document", anchor.field, anchor.id)
		}
	}
}

// A block a client that does not stamp block ids wrote carries no id until the closer stamps it,
// and of two blocks sharing an id the later one is the closer's to stamp too; an edit stamps both
// before its batch runs (stampAskBlockIDs). A refusal names an anchor on a block's own id while
// every block keeps its own, and names none, giving the unkept ids as the cause, while the document
// needs that repair.
func TestPlacementAdviceNamesNoIdTheRefusedEditMinted(t *testing.T) {
	t.Parallel()
	for _, fixture := range []string{"held", "missing", "shared"} {
		t.Run(fixture, func(t *testing.T) {
			service, document := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, document, ":::requirement{#r5}\nDraft.\n:::\n\nOther.")
			settleCurrentGeneration(t, service, document)
			switch fixture {
			case "missing":
				editLiveTree(t, service, document, func(tree *pmdoc.Node) *pmdoc.Node {
					blockByID(tree, "r5").Attrs.BlockID = pmdoc.Attr[string]{}
					return tree
				})
			case "shared":
				editLiveTree(t, service, document, func(tree *pmdoc.Node) *pmdoc.Node {
					other := slices.IndexFunc(tree.Children, func(block *pmdoc.Node) bool { return pmdoc.TextContent(block) == "Other." })
					tree.Children[other].Attrs.BlockID = pmdoc.Some("r5")
					return tree
				})
			}
			prior := liveTree(t, service, document)
			actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
			ops := []model.EditOp{{Op: "insert", After: "Draft.", Markdown: "## A heading"}}
			_, err := joinedApplyOps(service, document, ops, actor, nil)
			var placement *ErrInsertDoesNotFit
			if !errors.As(err, &placement) || !strings.Contains(err.Error(), "operation 0:") {
				t.Fatalf("the refused insert = %T %v, want INSERT_DOES_NOT_FIT at operation 0", err, err)
			}
			if !liveTree(t, service, document).Equal(prior) {
				t.Fatal("a refused edit changed the document")
			}
			offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1)
			for _, anchor := range offered {
				retry := slices.Clone(ops)
				retry[0].After = ""
				if anchor[1] == "before" {
					retry[0].Before = "block:" + anchor[2]
				} else {
					retry[0].After = "block:" + anchor[2]
				}
				if _, err := joinedApplyOps(service, document, retry, actor, nil); err != nil {
					t.Fatalf("the identical batch at the named anchor %s was refused: %v", anchor[0], err)
				}
			}
			var unkept *ErrUnkeptBlockIDs
			switch {
			case fixture == "held" && (len(offered) != 1 || offered[0][2] != "r5"):
				t.Fatalf("the refusal offers %v, want the requirement's own id r5: %v", offered, err)
			case fixture != "held" && (len(offered) != 0 || !errors.As(placement.OutsideRefused, &unkept)):
				t.Fatalf("the refusal offers %v with the cause %T %v, want no anchor and the unkept ids as its cause: %v", offered, placement.OutsideRefused, placement.OutsideRefused, err)
			}
		})
	}
}

// An earlier operation of a batch can write a block with an id its caller chose, which every run
// of the batch writes again, and a later operation can be refused for its placement inside that
// block. The stamp made no such id, so the trial proves the anchor on it: it is named, and its retry
// is taken. A block the earlier operation writes with no id of the caller's gets a new one on each
// run, so no anchor on it is named.
func TestPlacementAdviceOnABlockAnEarlierOperationWrote(t *testing.T) {
	t.Parallel()
	for _, chosen := range []bool{true, false} {
		t.Run(fmt.Sprintf("id_chosen_%t", chosen), func(t *testing.T) {
			service, document := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, document, "Intro.")
			settleCurrentGeneration(t, service, document)
			prior := liveTree(t, service, document)
			requirement := ":::requirement{}\nRule.\n:::"
			if chosen {
				requirement = ":::requirement{#r9}\nRule.\n:::"
			}
			actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
			ops := []model.EditOp{{Op: "insert", After: "end", Markdown: requirement}, {Op: "insert", After: "Rule.", Markdown: "## H"}}
			_, err := joinedApplyOps(service, document, ops, actor, nil)
			var placement *ErrInsertDoesNotFit
			if !errors.As(err, &placement) || !strings.Contains(err.Error(), "operation 1:") {
				t.Fatalf("the batch = %T %v, want INSERT_DOES_NOT_FIT at operation 1", err, err)
			}
			if !liveTree(t, service, document).Equal(prior) {
				t.Fatal("a refused edit changed the document")
			}
			offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1)
			if !chosen {
				if len(offered) != 0 {
					t.Fatalf("the refusal offers %v on a block whose id no retry writes again: %v", offered, err)
				}
				return
			}
			if len(offered) != 1 || offered[0][1] != "after" || offered[0][2] != "r9" {
				t.Fatalf("the refusal offers %v, want after r9, the id the caller chose: %v", offered, err)
			}
			retry := slices.Clone(ops)
			retry[1].After = "block:r9"
			if _, err := joinedApplyOps(service, document, retry, actor, nil); err != nil {
				t.Fatalf("the identical batch at after r9 was refused: %v", err)
			}
			stored, err := service.storedTree(context.Background(), document)
			if err != nil {
				t.Fatal(err)
			}
			at := slices.IndexFunc(stored.Children, func(block *pmdoc.Node) bool { return block.ID() == "r9" })
			if at < 0 || at+1 >= len(stored.Children) || stored.Children[at+1].Type != "heading" {
				t.Fatal("the retry did not store its heading after r9")
			}
		})
	}
}

// The table prevalidation reads the document ahead of the ids the live write stamps
// (stampAskBlockIDs), where a removal's guard passes over a block with no id, and the live write
// stamps first, so its guard finds the stamped blocks of that removal uncovered. A refusal names no
// anchor while the document holds a block with no id, so it names none whose retry the guard
// refuses, and gives the unkept ids as the cause.
func TestPlacementAdviceJudgesATableBatchsGuardOnTheStampedTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, document := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, document, "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\n"+
		":::requirement{#r1}\nRule.\n:::\n\n- Item A\n  - Nested\n")
	settleCurrentGeneration(t, service, document)
	list := func(tree *pmdoc.Node) *pmdoc.Node {
		return tree.Children[slices.IndexFunc(tree.Children, func(block *pmdoc.Node) bool { return block.Type == "bullet_list" })]
	}
	// The nested list arrives from a client that does not stamp block ids, and the closer stamps
	// them at settlement.
	editLiveTree(t, service, document, func(tree *pmdoc.Node) *pmdoc.Node {
		pmdoc.Walk(list(tree).Children[0].Children[1], func(node *pmdoc.Node) bool {
			node.Attrs.BlockID = pmdoc.Attr[string]{}
			return true
		})
		return tree
	})
	prior := liveTree(t, service, document)
	table := prior.Children[slices.IndexFunc(prior.Children, func(block *pmdoc.Node) bool { return block.Type == "table" })]
	item := list(prior).Children[0]
	if item.Children[1].ID() != "" {
		t.Fatal("the fixture's nested list carries an id")
	}
	guarded := map[string]bool{table.ID(): true, "r1": true, blockByID(prior, "r1").Children[0].ID(): true, item.Children[0].ID(): true}
	blocks, err := service.Blocks(ctx, document)
	if err != nil {
		t.Fatal(err)
	}
	guard := &model.EditPrecondition{}
	for _, block := range blocks {
		if guarded[block.ID] {
			guard.Blocks = append(guard.Blocks, model.EditBlockPrecondition{ID: block.ID, Token: block.Token})
		}
	}
	if len(guard.Blocks) != len(guarded) {
		t.Fatalf("the guard names %d blocks, want %d", len(guard.Blocks), len(guarded))
	}
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	ops := []model.EditOp{{Op: "delete_row", Block: table.ID(), Index: []byte("1")},
		{Op: "insert", After: "Rule.", Markdown: "## H"},
		{Op: "delete", Find: "- Item A"}}
	_, err = joinedApplyOps(service, document, ops, actor, guard)
	var placement *ErrInsertDoesNotFit
	if !errors.As(err, &placement) || !strings.Contains(err.Error(), "operation 1:") {
		t.Fatalf("the guarded batch = %T %v, want INSERT_DOES_NOT_FIT at operation 1", err, err)
	}
	if !liveTree(t, service, document).Equal(prior) {
		t.Fatal("a refused edit changed the document")
	}
	for _, anchor := range namedAnchor.FindAllStringSubmatch(err.Error(), -1) {
		retry := slices.Clone(ops)
		retry[1].After = ""
		if anchor[1] == "before" {
			retry[1].Before = "block:" + anchor[2]
		} else {
			retry[1].After = "block:" + anchor[2]
		}
		if _, err := joinedApplyOps(service, document, retry, actor, guard); err != nil {
			t.Fatalf("the identical batch at the named anchor %s was refused: %v", anchor[0], err)
		}
	}
	var unkept *ErrUnkeptBlockIDs
	if offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1); len(offered) != 0 || !errors.As(placement.OutsideRefused, &unkept) {
		t.Fatalf("the refusal offers %v with the cause %T %v, want no anchor and the unkept ids as its cause: %v", offered, placement.OutsideRefused, placement.OutsideRefused, err)
	}
}

// Two blocks can carry one id until the closer stamps the later one, as a copy a client that does
// not stamp block ids writes keeps the id of its source. The live write checks a guard's tokens
// before its stamp, where the id's token is its last holder's (checkEditPrecondition), so a guard
// naming the id at its first holder's token is refused. A refusal names no anchor while the
// document holds an id two blocks share, so it names none whose retry answers PRECONDITION_FAILED,
// and gives the unkept ids as the cause.
func TestPlacementAdviceChecksATableBatchsGuardTokensBeforeTheStamp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, document := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, document, "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\nAlpha.\n\n"+
		":::requirement{#r1}\nRule.\n:::\n\nBeta.\n")
	settleCurrentGeneration(t, service, document)
	read := liveTree(t, service, document)
	table := read.Children[slices.IndexFunc(read.Children, func(block *pmdoc.Node) bool { return block.Type == "table" })]
	alpha := blockIDOfText(t, read, "Alpha.")
	guarded := map[string]bool{table.ID(): true, "r1": true, blockByID(read, "r1").Children[0].ID(): true, alpha: true}
	blocks, err := service.Blocks(ctx, document)
	if err != nil {
		t.Fatal(err)
	}
	guard := &model.EditPrecondition{}
	for _, block := range blocks {
		if guarded[block.ID] {
			guard.Blocks = append(guard.Blocks, model.EditBlockPrecondition{ID: block.ID, Token: block.Token})
		}
	}
	if len(guard.Blocks) != len(guarded) {
		t.Fatalf("the guard names %d blocks, want %d", len(guard.Blocks), len(guarded))
	}
	editLiveTree(t, service, document, func(tree *pmdoc.Node) *pmdoc.Node {
		beta := slices.IndexFunc(tree.Children, func(block *pmdoc.Node) bool { return pmdoc.TextContent(block) == "Beta." })
		tree.Children[beta].Attrs.BlockID = pmdoc.Some(alpha)
		return tree
	})
	prior := liveTree(t, service, document)
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	ops := []model.EditOp{{Op: "delete_row", Block: table.ID(), Index: []byte("1")},
		{Op: "insert", After: "Rule.", Markdown: "## H"}}
	_, err = joinedApplyOps(service, document, ops, actor, guard)
	var placement *ErrInsertDoesNotFit
	if !errors.As(err, &placement) || !strings.Contains(err.Error(), "operation 1:") {
		t.Fatalf("the guarded batch = %T %v, want INSERT_DOES_NOT_FIT at operation 1", err, err)
	}
	if !liveTree(t, service, document).Equal(prior) {
		t.Fatal("a refused edit changed the document")
	}
	for _, anchor := range namedAnchor.FindAllStringSubmatch(err.Error(), -1) {
		retry := slices.Clone(ops)
		retry[1].After = ""
		if anchor[1] == "before" {
			retry[1].Before = "block:" + anchor[2]
		} else {
			retry[1].After = "block:" + anchor[2]
		}
		if _, err := joinedApplyOps(service, document, retry, actor, guard); err != nil {
			t.Fatalf("the identical batch at the named anchor %s was refused: %v", anchor[0], err)
		}
	}
	var unkept *ErrUnkeptBlockIDs
	if offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1); len(offered) != 0 || !errors.As(placement.OutsideRefused, &unkept) {
		t.Fatalf("the refusal offers %v with the cause %T %v, want no anchor and the unkept ids as its cause: %v", offered, placement.OutsideRefused, placement.OutsideRefused, err)
	}
}

// The live write stamps the ids its tree lacks before it runs the batch (stampAskBlockIDs), where
// the second of two ask blocks carrying one id gets a fresh id, as a copy a client that does not
// stamp block ids writes keeps the id of its source until the closer stamps it. A delete of that id
// then removes the first block, whose ask is open. A refusal names no anchor while the document
// holds an id two blocks share, so it names none whose retry the dropped-ask check refuses, and
// gives the unkept ids as the cause.
func TestPlacementAdviceRunsATableBatchsTrialOnTheStampedTree(t *testing.T) {
	t.Parallel()
	service, document := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, document, "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\n"+
		":::requirement{#r1}\nRule.\n:::\n\n"+shipAsk("a1"))
	settleCurrentGeneration(t, service, document)
	assertShipAskRow(t, service, document, "a1")
	editLiveTree(t, service, document, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, parsedBlock(t, shipAsk("a1")))
		return tree
	})
	prior := liveTree(t, service, document)
	table := prior.Children[slices.IndexFunc(prior.Children, func(block *pmdoc.Node) bool { return block.Type == "table" })]
	guard := liveDocumentToken(t, service, document)
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	ops := []model.EditOp{{Op: "delete_row", Block: table.ID(), Index: []byte("1")},
		{Op: "insert", After: "Rule.", Markdown: "## H"},
		{Op: "delete", Block: "a1"}}
	_, err := joinedApplyOps(service, document, ops, actor, guard)
	var placement *ErrInsertDoesNotFit
	if !errors.As(err, &placement) || !strings.Contains(err.Error(), "operation 1:") {
		t.Fatalf("the guarded batch = %T %v, want INSERT_DOES_NOT_FIT at operation 1", err, err)
	}
	if !liveTree(t, service, document).Equal(prior) {
		t.Fatal("a refused edit changed the document")
	}
	for _, anchor := range namedAnchor.FindAllStringSubmatch(err.Error(), -1) {
		retry := slices.Clone(ops)
		retry[1].After = ""
		if anchor[1] == "before" {
			retry[1].Before = "block:" + anchor[2]
		} else {
			retry[1].After = "block:" + anchor[2]
		}
		if _, err := joinedApplyOps(service, document, retry, actor, guard); err != nil {
			t.Fatalf("the identical batch at the named anchor %s was refused: %v", anchor[0], err)
		}
	}
	var unkept *ErrUnkeptBlockIDs
	if offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1); len(offered) != 0 || !errors.As(placement.OutsideRefused, &unkept) {
		t.Fatalf("the refusal offers %v with the cause %T %v, want no anchor and the unkept ids as its cause: %v", offered, placement.OutsideRefused, placement.OutsideRefused, err)
	}
}

// The live write checks a guard's tokens on the tree before its stamp, where an id two blocks carry
// has its last holder's token (checkEditPrecondition), and the stamp then gives that holder a fresh
// id. A refusal names no anchor while the document holds an id two blocks share, even where the
// guard names the id at the token a read lists and the holder anchor's retry would be taken, and
// gives the unkept ids as the cause.
func TestPlacementAdviceChecksAGuardsTokensOnTheTreeTheRequestRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, document := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, document, "Alpha.\n\n:::requirement{#r1}\nRule.\n:::\n\nBeta.\n")
	settleCurrentGeneration(t, service, document)
	seeded := liveTree(t, service, document)
	alpha, rule := blockIDOfText(t, seeded, "Alpha."), blockByID(seeded, "r1").Children[0].ID()
	tokenOf := func(id string) (string, []model.EditBlockPrecondition) {
		blocks, err := service.Blocks(ctx, document)
		if err != nil {
			t.Fatal(err)
		}
		var token string
		var others []model.EditBlockPrecondition
		for _, block := range blocks {
			switch block.ID {
			case id:
				token = block.Token
			case "r1", rule:
				others = append(others, model.EditBlockPrecondition{ID: block.ID, Token: block.Token})
			}
		}
		return token, others
	}
	own, _ := tokenOf(alpha)
	editLiveTree(t, service, document, func(tree *pmdoc.Node) *pmdoc.Node {
		beta := slices.IndexFunc(tree.Children, func(block *pmdoc.Node) bool { return pmdoc.TextContent(block) == "Beta." })
		tree.Children[beta].Attrs.BlockID = pmdoc.Some(alpha)
		return tree
	})
	prior := liveTree(t, service, document)
	// A read lists the id at its last holder's token, Beta's, which the guard names as read.
	read, others := tokenOf(alpha)
	if read == "" || read == own || len(others) != 2 {
		t.Fatalf("the read lists %s at %q (Alpha's own token %q) and %d other guarded blocks, want Beta's token and 2", alpha, read, own, len(others))
	}
	guard := &model.EditPrecondition{Blocks: append(others, model.EditBlockPrecondition{ID: alpha, Token: read})}
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	ops := []model.EditOp{{Op: "insert", After: "Rule.", Markdown: "## H"}}
	_, err := joinedApplyOps(service, document, ops, actor, guard)
	var placement *ErrInsertDoesNotFit
	if !errors.As(err, &placement) || !strings.Contains(err.Error(), "operation 0:") {
		t.Fatalf("the guarded insert = %T %v, want INSERT_DOES_NOT_FIT at operation 0", err, err)
	}
	if !liveTree(t, service, document).Equal(prior) {
		t.Fatal("a refused edit changed the document")
	}
	var unkept *ErrUnkeptBlockIDs
	if offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1); len(offered) != 0 || !errors.As(placement.OutsideRefused, &unkept) {
		t.Fatalf("the refusal offers %v with the cause %T %v, want no anchor and the unkept ids as its cause: %v", offered, placement.OutsideRefused, placement.OutsideRefused, err)
	}
}

// A refusal names no anchor while the tree the request read holds a block with no id the document
// keeps, or an id two blocks share, even where the anchor names a block that keeps its own id: the
// retry's write stamps those blocks before its batch runs (stampAskBlockIDs), on a tree no trial ran
// on. Each case's holder keeps its id, and another block has none, a NUL id or another's id, with
// no guard and on the table prevalidation path, or the batch deletes a list item with no id.
func TestPlacementAdviceNamesNoAnchorWhileTheDocumentNeedsAnIDRepair(t *testing.T) {
	t.Parallel()
	const table = "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\n"
	const draft = ":::requirement{#r5}\nDraft.\n:::\n\nFirst.\n\nOther.\n"
	const rule = ":::requirement{#r1}\nRule.\n:::\n\n"
	topLevel := func(tree *pmdoc.Node, text string) *pmdoc.Node {
		return tree.Children[slices.IndexFunc(tree.Children, func(block *pmdoc.Node) bool { return pmdoc.TextContent(block) == text })]
	}
	other := func(id func(*pmdoc.Node) pmdoc.Attr[string]) func(*pmdoc.Node) *pmdoc.Node {
		return func(tree *pmdoc.Node) *pmdoc.Node {
			topLevel(tree, "Other.").Attrs.BlockID = id(tree)
			return tree
		}
	}
	missing := other(func(*pmdoc.Node) pmdoc.Attr[string] { return pmdoc.Attr[string]{} })
	nul := other(func(*pmdoc.Node) pmdoc.Attr[string] { return pmdoc.Some("other\x00") })
	shared := other(func(tree *pmdoc.Node) pmdoc.Attr[string] { return pmdoc.Some(topLevel(tree, "First.").ID()) })
	insertDraft := func(*pmdoc.Node) []model.EditOp {
		return []model.EditOp{{Op: "insert", After: "Draft.", Markdown: "## A heading"}}
	}
	tableBatch := func(last ...model.EditOp) func(*pmdoc.Node) []model.EditOp {
		return func(prior *pmdoc.Node) []model.EditOp {
			rows := prior.Children[slices.IndexFunc(prior.Children, func(block *pmdoc.Node) bool { return block.Type == "table" })]
			return append([]model.EditOp{{Op: "delete_row", Block: rows.ID(), Index: []byte("1")},
				{Op: "insert", After: "Rule.", Markdown: "## H"}}, last...)
		}
	}
	for _, fixture := range []struct {
		name, seed, holder string
		edit               func(*pmdoc.Node) *pmdoc.Node
		ops                func(*pmdoc.Node) []model.EditOp
		guarded            bool
	}{
		{name: "missing", seed: draft, holder: "r5", edit: missing, ops: insertDraft},
		{name: "nul", seed: draft, holder: "r5", edit: nul, ops: insertDraft},
		{name: "shared", seed: draft, holder: "r5", edit: shared, ops: insertDraft},
		{name: "table_shared", seed: table + rule + "First.\n\nOther.\n", holder: "r1", edit: shared, ops: tableBatch(), guarded: true},
		{name: "table_item_b", seed: table + rule + "- Item A\n- Item B\n", holder: "r1", guarded: true,
			ops: tableBatch(model.EditOp{Op: "delete", Find: "- Item B"}),
			edit: func(tree *pmdoc.Node) *pmdoc.Node {
				list := tree.Children[slices.IndexFunc(tree.Children, func(block *pmdoc.Node) bool { return block.Type == "bullet_list" })]
				pmdoc.Walk(list.Children[1], func(node *pmdoc.Node) bool {
					node.Attrs.BlockID = pmdoc.Attr[string]{}
					return true
				})
				return tree
			}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			service, document := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, document, fixture.seed)
			settleCurrentGeneration(t, service, document)
			editLiveTree(t, service, document, fixture.edit)
			prior := liveTree(t, service, document)
			if pmdoc.BlockIDRepairCount(prior) == 0 || blockByID(prior, fixture.holder) == nil {
				t.Fatalf("the fixture needs no id repair, or %s lost its id", fixture.holder)
			}
			var guard *model.EditPrecondition
			if fixture.guarded {
				guard = liveDocumentToken(t, service, document)
			}
			actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
			ops := fixture.ops(prior)
			refused := slices.IndexFunc(ops, func(op model.EditOp) bool { return op.Op == "insert" })
			_, err := joinedApplyOps(service, document, ops, actor, guard)
			var placement *ErrInsertDoesNotFit
			if !errors.As(err, &placement) || !strings.Contains(err.Error(), fmt.Sprintf("operation %d:", refused)) {
				t.Fatalf("the refused insert = %T %v, want INSERT_DOES_NOT_FIT at operation %d", err, err, refused)
			}
			if !liveTree(t, service, document).Equal(prior) {
				t.Fatal("a refused edit changed the document")
			}
			var unkept *ErrUnkeptBlockIDs
			if offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1); len(offered) != 0 || !errors.As(placement.OutsideRefused, &unkept) {
				t.Fatalf("the refusal offers %v with the cause %T %v, want no anchor and the unkept ids as its cause: %v", offered, placement.OutsideRefused, placement.OutsideRefused, err)
			}
		})
	}
}

// A trial of an anchor runs the identical batch, and a later operation of it can be refused for
// its own placement. A trial makes no advice of its own (runBatch), so the refusal names anchors of
// the refused operation alone: each it names takes the identical batch, and each it does not is
// refused for the cause it states.
func TestPlacementAdviceNamesOnlyAnchorsOfTheRefusedOperation(t *testing.T) {
	t.Parallel()
	service, document := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, document, "::::decision{#d1}\nWe ship.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::\n\n"+
		"::::decision{#d2}\nWe move.\n\n:::reading{#r2}\nThe agent reads it as Monday.\n:::\n::::")
	settleCurrentGeneration(t, service, document)
	prior := liveTree(t, service, document)
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	ops := []model.EditOp{{Op: "insert", After: "block:r1", Markdown: "More context."},
		{Op: "insert", After: "block:r2", Markdown: "Other context."}}
	_, err := joinedApplyOps(service, document, ops, actor, nil)
	var placement *ErrInsertDoesNotFit
	if !errors.As(err, &placement) || !strings.Contains(err.Error(), "operation 0:") {
		t.Fatalf("the batch = %T %v, want operation 0's placement refusal", err, err)
	}
	if !liveTree(t, service, document).Equal(prior) {
		t.Fatal("a refused batch changed the document")
	}
	named := map[string]bool{}
	for _, anchor := range namedAnchor.FindAllStringSubmatch(err.Error(), -1) {
		if !(anchor[1] == "before" && anchor[2] == "r1" || anchor[1] == "after" && anchor[2] == "d1") {
			t.Fatalf("the refusal names %s, which is no anchor of operation 0: %v", anchor[0], err)
		}
		named[anchor[1]] = true
	}
	// The anchors the refusal does not name first, so each is retried on the document as it was.
	for _, offered := range []bool{false, true} {
		for _, anchor := range []struct{ field, id string }{{field: "before", id: "r1"}, {field: "after", id: "d1"}} {
			if named[anchor.field] != offered {
				continue
			}
			retry := slices.Clone(ops)
			retry[0].After = ""
			if anchor.field == "before" {
				retry[0].Before = "block:" + anchor.id
			} else {
				retry[0].After = "block:" + anchor.id
			}
			_, err := joinedApplyOps(service, document, retry, actor, nil)
			if offered {
				if err != nil {
					t.Fatalf("the identical batch at the named anchor %s %s was refused: %v", anchor.field, anchor.id, err)
				}
				continue
			}
			var later *ErrInsertDoesNotFit
			if !errors.As(err, &later) || later.Anchor != "block:r2" || !strings.Contains(err.Error(), "operation 1:") {
				t.Fatalf("the identical batch at %s %s = %T %v, want operation 1's placement refusal, the cause the refusal states", anchor.field, anchor.id, err, err)
			}
			if !liveTree(t, service, document).Equal(prior) {
				t.Fatalf("the refused batch at %s %s changed the document", anchor.field, anchor.id)
			}
		}
	}
}

func unchangedAskDocument(t *testing.T, service *Service, artifactID, askBlock string) func(*testing.T) {
	t.Helper()
	before := liveTree(t, service, artifactID)
	beforeAsk := blockAskOn(t, service, artifactID, askBlock)
	count := asksOn(t, service, artifactID)
	return func(t *testing.T) {
		t.Helper()
		if after := liveTree(t, service, artifactID); !after.Equal(before) {
			t.Fatal("a refused batch changed the document")
		}
		if after := blockAskOn(t, service, artifactID, askBlock); !reflect.DeepEqual(after, beforeAsk) {
			t.Fatalf("a refused batch changed the ask from %+v to %+v", beforeAsk, after)
		}
		if after := asksOn(t, service, artifactID); after != count {
			t.Fatalf("a refused batch changed the ask count from %d to %d", count, after)
		}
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
