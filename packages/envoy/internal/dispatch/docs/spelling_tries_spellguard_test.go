package docs

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

func guardedDocumentJobs() map[string]func(*testing.T) (*Service, func()) {
	return map[string]func(*testing.T) (*Service, func()){
		"backfillAnchorBlock": func(t *testing.T) (*Service, func()) {
			service, artifact := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifact, "Target passage.\n\n"+pmdoctest.RespelledTitledParagraph+"\n")
			insertAnchoredAsk(t, service, artifact, "Target passage")
			insertAnchoredComment(t, service, artifact, "Target passage")
			return service, func() {
				var spelled atomic.Int64
				restore := SpellingsForTest(func(document, _ string, _ pmdoc.DocumentSpelling) {
					if document == artifact {
						spelled.Add(1)
					}
				})
				result, err := service.BackfillAnchorBlocks(context.Background())
				restore()
				if err != nil || result.Asks != 1 || result.Comments != 1 || result.Skipped != 0 {
					t.Fatalf("anchor backfill: %+v, %v; want both rows pinned", result, err)
				}
				if trees := spelled.Load(); trees != 0 {
					t.Errorf("anchor backfill spelled %d trees; want none: it reads block positions and writes no document", trees)
				}
			}
		},
		"restoreIssue": func(t *testing.T) (*Service, func()) {
			issue, run := guardedRestore(t, 1)
			return issue.service, run
		},
		"settleRoomWithin": func(t *testing.T) (*Service, func()) {
			service, artifact, _ := roundTripService(t)
			seedRoom(t, service, artifact, "Start.\n", pmdoctest.CraftedDocument())
			return service, func() {
				settleBrowserWrite(t, service, artifact)
				owed, err := settlementPending(context.Background(), service.store.Pool, artifact)
				if err != nil || owed {
					t.Fatalf("the settled document owes a settlement: %t, %v; want none", owed, err)
				}
			}
		},
	}
}

func runGuardedDocumentJob(t *testing.T, caller string) {
	t.Helper()
	prepare := guardedDocumentJobs()[caller]
	if prepare == nil {
		t.Fatalf("%s has no guarded document job", caller)
	}
	service, run := prepare(t)
	runDocumentSpellingGuard(t, service, caller, run)
}

func runDocumentSpellingGuard(t *testing.T, service *Service, name string, run func()) {
	t.Helper()
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	pmdoc.SearchViolations()
	run()
	counts := spellingEventCounts(t, registry)
	if counts[spellingEventUnderLock] != 0 {
		t.Errorf("%s: %d searches under the owner lock with nobody else writing; want 0", name, counts[spellingEventUnderLock])
	}
	if violations := pmdoc.SearchViolations(); len(violations) > 0 {
		t.Errorf("%s: %d searches under a lock or outside a place; first:\n%s", name, len(violations), violations[0])
	}
	t.Logf("%s: retries %d, under-lock %d", name, counts[spellingEventRetry], counts[spellingEventUnderLock])
}

func guardedRestore(t *testing.T, count int) (*restoreIssue, func()) {
	t.Helper()
	if count == 1 {
		const question = ":::ask{#q1 urgency=\"med\" multiple=\"false\"}\nWhich gate?\n:::\n"
		issue := newRestoreIssue(t, "# Spec\n\n"+question+"\n"+pmdoctest.RespelledTitledParagraph+"\n")
		issue.answer(issue.spec, "q1", "North.")
		issue.replace(issue.spec, "# Spec\n\n:::callout{#q1 kind=\"note\" title=\"\"}\nKeep this id.\n:::\n\n"+pmdoctest.RespelledTitledParagraph+"\n")
		return issue, func() {
			result := issue.run(false)
			if len(result.Restored) != 1 || !result.Restored[0].NewID {
				t.Fatalf("restore: %+v; want one answered ask under a new block id", result.Restored)
			}
		}
	}
	issue := newRestoreIssue(t, "# Spec\n\n:::requirement{#r1}\nThe gate opens.\n:::\n\n"+pmdoctest.RespelledTitledParagraph+"\n")
	decisions := "# Decisions\n\n" + pmdoctest.RespelledTitledParagraph + "\n\n## Keep the route visible\n\nThe route stays visible.\n\n"
	for index := 2; index < count; index++ {
		block := fmt.Sprintf("q%d", index)
		markdown := fmt.Sprintf("# Notes %d\n\n:::ask{#%s urgency=\"med\" multiple=\"false\"}\nWhich gate %d?\n:::\n\n", index, block, index) + pmdoctest.RespelledTitledParagraph + "\n"
		notes := issue.document(fmt.Sprintf("notes%d-md", index), fmt.Sprintf("notes%d.md", index), false, "", markdown)
		ask := issue.answer(notes, block, "North.")
		settleCurrentGeneration(t, issue.service, notes)
		decisions += fmt.Sprintf("## The reading of gate %d\n\nNorth is read as the quay entrance in dispatch://DOC-1/ask/%s, which shapes dispatch://DOC-1/spec#b-r1.\n\n", index, ask)
	}
	issue.document("decisions-md", "decisions.md", false, "decisions", decisions)
	return issue, func() {
		result := issue.run(true)
		if result.Decisions != 1 || result.Readings != count-2 || result.OtherVersions != count-2 || !result.Retired {
			t.Fatalf("restore of %d documents: %+v; want one decision, %d readings and other versions, and decisions retired", count, result, count-2)
		}
	}
}

//nolint:paralleltest // SpellingsForTest and pmdoc.SearchViolations record process-wide spellings.
func TestAnchorBackfillSpellsBeforeItsLock(t *testing.T) {
	runGuardedDocumentJob(t, "backfillAnchorBlock")
}

//nolint:paralleltest // pmdoc.SearchViolations empties the process-wide search record.
func TestDecisionRestoreSpellsBeforeItsLock(t *testing.T) {
	t.Run("1 documents", func(t *testing.T) { runGuardedDocumentJob(t, "restoreIssue") })
	for _, count := range []int{2, 4, 5} {
		t.Run(fmt.Sprintf("%d documents", count), func(t *testing.T) {
			issue, run := guardedRestore(t, count)
			runDocumentSpellingGuard(t, issue.service, fmt.Sprintf("restore of %d documents", count), run)
		})
	}
}

//nolint:paralleltest // pmdoc.SearchViolations empties the process-wide search record.
func TestSettlementSpellsBeforeItsLock(t *testing.T) { runGuardedDocumentJob(t, "settleRoomWithin") }

//nolint:paralleltest // the anchor backfill's row records process-wide spellings (SpellingsForTest).
func TestNoDocumentJobWaitsForASpellingPlaceWhileItHoldsOne(t *testing.T) {
	jobs := guardedDocumentJobs()
	jobs["restoreIssue of 4 documents"] = func(t *testing.T) (*Service, func()) {
		issue, run := guardedRestore(t, 4)
		return issue.service, run
	}
	for name, prepare := range jobs {
		t.Run(name, func(t *testing.T) {
			service, run := prepare(t)
			service.SetSpellPlacesForTest(1, time.Minute)
			forgotten := service.ForgetSpellingsForTest(1)
			forget := service.beforeSpellingTry
			service.beforeSpellingTry = func(number int, run *spellRun) {
				forget(number, run)
				if number != 2 {
					return
				}
				if _, err := service.store.Pool.Exec(context.Background(), `insert into doc_settlements_pending (artifact_id) select id from artifacts where kind = 'doc' on conflict do nothing`); err != nil {
					t.Errorf("owe the documents a settlement between two tries: %v", err)
				}
			}
			stop, waited := make(chan struct{}), make(chan int, 1)
			go func() {
				granted := 0
				tick := time.NewTicker(time.Millisecond)
				defer tick.Stop()
				for {
					select {
					case <-stop:
						waited <- granted
						return
					case <-tick.C:
						granted += service.GrantSpellPlaceWaitsForTest()
					}
				}
			}()
			func() {
				defer close(stop)
				run()
			}()
			if granted := <-waited; granted != 0 {
				t.Errorf("the job waited %d times for a spelling place while it held the only one, which never ends on a server with one; want no wait", granted)
			}
			if held, _ := service.SpellPlacesHeldForTest(); held != 0 {
				t.Errorf("the job left %d spelling places held", held)
			}
			t.Logf("%d tries forgot their spellings", forgotten())
		})
	}
}

//nolint:paralleltest // pmdoc.SearchViolations empties the process-wide search record.
func TestRestoredPointersReuseTheFreshBlockIDBeforeTheLock(t *testing.T) {
	issue := newRestoreIssue(t, "# Spec\n\n:::requirement{#r1}\nThe gate opens.\n:::\n\n:::ask{#q-b urgency=\"high\" multiple=\"false\"}\nWhich tide opens first?\n:::\n\n"+pmdoctest.RespelledTitledParagraph+"\n")
	returned := issue.answer(issue.spec, "q-b", "High tide.")
	issue.replace(issue.spec, "# Spec\n\n:::requirement{#r1}\nThe gate opens.\n:::\n\n:::callout{#q-b kind=\"note\" title=\"\"}\nKeep this id.\n:::\n\n"+pmdoctest.RespelledTitledParagraph+"\n")
	decisions := issue.document("decisions-md", "decisions.md", false, "decisions", "# Decisions\n\n"+pmdoctest.RespelledTitledParagraph+"\n\n## The first gate\n\n:::ask{#q-a urgency=\"med\" multiple=\"false\" shaped=\"dispatch://DOC-1/artifact/decisions-md#b-q-b\"}\nWhich gate is first?\n:::\n\n## The second gate\n\n:::ask{#q-b urgency=\"med\" multiple=\"false\"}\nWhich gate is second?\n:::\n")
	moved := blockAskOn(t, issue.service, decisions, "q-b").ID
	runDocumentSpellingGuard(t, issue.service, "restore with a pointer to a renamed block", func() {
		result := issue.run(false)
		if len(result.Restored) != 3 {
			t.Fatalf("restore: %+v, want three blocks", result.Restored)
		}
		returnedBlock, returnedDoc := issue.askRow(returned)
		movedBlock, movedDoc := issue.askRow(moved)
		if returnedBlock == "q-b" || movedBlock == "q-b" || returnedBlock == movedBlock || returnedDoc != issue.spec || movedDoc != issue.spec {
			t.Fatalf("two sources named q-b became %s (%s) and %s (%s), want two distinct fresh ids in %s", returnedBlock, returnedDoc, movedBlock, movedDoc, issue.spec)
		}
		if !strings.Contains(openerOf(issue.latest(issue.spec), "q-a"), "dispatch://DOC-1/spec#b-"+movedBlock) {
			t.Fatalf("the moved pointer does not name the new id %s in the spec %s", movedBlock, movedDoc)
		}
	})
}

func TestTwoDocumentsStillReachTheLastTryWhenOneChangesEachTime(t *testing.T) {
	t.Parallel()
	for _, changedFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed first %t", changedFirst), func(t *testing.T) {
			t.Parallel()
			logs, logger := testLogger(slog.LevelInfo)
			issue := newRestoreIssueTo(t, "# First\n\n:::ask{#q1 urgency=\"med\" multiple=\"false\"}\nWhich gate?\n:::\n\n"+pmdoctest.RespelledTitledParagraph+"\n", logger)
			other := issue.document("notes-md", "notes.md", false, "", "# Other\n\n:::ask{#q2 urgency=\"med\" multiple=\"false\"}\nWhich quay?\n:::\n\n"+pmdoctest.RespelledTitledParagraph+"\n")
			documents := []string{issue.spec, other}
			slices.Sort(documents)
			changing := documents[1]
			if changedFirst {
				changing = documents[0]
			}
			asks := []model.Ask{withdrawnAsk(blockAskOn(t, issue.service, issue.spec, "q1"), spellRunAuthor), withdrawnAsk(blockAskOn(t, issue.service, other, "q2"), spellRunAuthor)}
			registry := metrics.New()
			issue.service.RegisterSpellingEvents(registry)
			tries := 0
			var tryErr error
			err := issue.service.SpellingTries(context.Background(), nil, func(ctx context.Context) {
				tries++
				editAsPeer(t, issue.service, changing, appendParagraph(fmt.Sprintf("Typed %d.", tries)))
				tryErr = func() error {
					tx, err := issue.database.Pool.Begin(ctx)
					if err != nil {
						return err
					}
					defer tx.Rollback(ctx)
					joined, ledger := issue.service.Join(ctx, tx)
					defer ledger.Discard()
					if err := store.LockOwner(joined, tx, store.IssueOwner(issue.key)); err != nil {
						return err
					}
					if _, err := issue.service.WriteIssueAskStates(joined, issue.key, asks, spellRunAuthor, false); err != nil {
						return err
					}
					return ledger.Commit(ctx)
				}()
			})
			counts := spellingEventCounts(t, registry)
			if err != nil || tryErr != nil || counts[spellingEventUnderLock] != 1 || tries > maxSpellingTries+2 {
				t.Fatalf("two documents, one changing: %d tries, counts %v, run %v, write %v; want one search under the lock after bounded tries", tries, counts, err, tryErr)
			}
			line := linesHolding(logs.String(), underLockMessage)
			if lossField(line, "artifact") != changing || lossField(line, "issue") != issue.key || lossField(line, "path") != "ask" {
				t.Fatalf("the under-lock line %q must name the changing document %s, issue %s and path ask", line, changing, issue.key)
			}
		})
	}
}

func TestASearchWithoutPrelockNamesItsDocumentUnderTheLock(t *testing.T) {
	t.Parallel()
	service, artifact, logs := roundTripService(t)
	seedRoom(t, service, artifact, craftedDocument, nil)
	service.beforeSpellingTry = func(_ int, run *spellRun) {
		stopThreeTimes(t, run)
		run.mu.Lock()
		run.document, run.path = "a-previous-document", pathEdit
		run.mu.Unlock()
	}
	var tryErr error
	err := service.SpellingTries(context.Background(), nil, func(ctx context.Context) {
		tryErr = func() error {
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if _, err := service.MarkQuote(joined, artifact, MarkSpec{Kind: MarkComment, ID: "fixed-mark", By: spellRunAuthor}, "First.", nil); err != nil {
				return err
			}
			return ledger.Commit(ctx)
		}()
	})
	if err != nil || tryErr != nil {
		t.Fatalf("mark: run %v, write %v", err, tryErr)
	}
	line := linesHolding(logs.String(), underLockMessage)
	if lossField(line, "artifact") != artifact || lossField(line, "issue") == "" || lossField(line, "issue") == "\"\"" || lossField(line, "path") != pathMark {
		t.Fatalf("the search line %q must name its artifact, its issue and the path of a mark, not those of an earlier write", line)
	}
}

func TestEveryDocumentSpellingTryCallerHasAGuard(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	rows := guardedDocumentJobs()
	seen := map[string]bool{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				selection, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || selection.Sel.Name != "SpellingTries" && selection.Sel.Name != "spellMissed" || function.Name.Name == "SpellingTries" {
					return true
				}
				seen[function.Name.Name] = true
				if rows[function.Name.Name] == nil {
					t.Errorf("%s calls %s but has no guarded document job", function.Name.Name, selection.Sel.Name)
				}
				return true
			})
		}
	}
	named := map[string][]string{}
	file, err := parser.ParseFile(token.NewFileSet(), "spelling_tries_spellguard_test.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Body == nil || !strings.HasPrefix(function.Name.Name, "Test") {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if name, ok := call.Fun.(*ast.Ident); !ok || name.Name != "runGuardedDocumentJob" {
				return true
			}
			job, ok := call.Args[1].(*ast.BasicLit)
			if !ok {
				t.Errorf("%s must name its guarded job in a string literal", function.Name.Name)
				return true
			}
			named[strings.Trim(job.Value, `"`)] = append(named[strings.Trim(job.Value, `"`)], function.Name.Name)
			return true
		})
	}
	for caller := range rows {
		if !seen[caller] {
			t.Errorf("guarded job %s no longer runs spelling tries", caller)
		}
		if len(named[caller]) != 1 {
			t.Errorf("tests %v run the guarded job %s; want exactly one", named[caller], caller)
		}
	}
	if len(seen) == 0 {
		t.Fatal("no document spelling try callers found")
	}
}
