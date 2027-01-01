//go:build testhooks

package docs

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestBackgroundItemIndexesCheckTheSchemaAtTheirActualCommit(t *testing.T) {
	for _, kind := range []string{"grammar", "blocks", "scope"} {
		t.Run(kind, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			database, service := blockIndexService(t)
			ctx := context.Background()
			comment := createRawComment(t, database, ":::callout{#c-schema}\nSee #q1 and dispatch://CORE-1/spec.\n:::\n")
			listed, err := refs.ListOwed(ctx, database.Pool, refs.RefsFormsOwed, 10)
			if err != nil || len(listed) != 1 || listed[0].ID != comment {
				t.Fatalf("owed=%+v error=%v, want the comment", listed, err)
			}
			run := func() (bool, error) {
				switch kind {
				case "grammar":
					return service.reindexOwed(ctx, listed[0])
				case "blocks":
					return service.indexOwedItemBlocks(ctx, refs.OwedItemBlock{Kind: refs.ItemComment, ID: comment})
				default:
					return service.reindexScopeSource(ctx, "comment", comment, refs.ScopeChange{WholeBecause: "a test"})
				}
			}
			checks := 0
			OnTransactionSchemaCheckForTest(func() {
				checks++
				if checks == 1 {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
						t.Errorf("install at index commit: %v", err)
					}
				}
			})
			testcleanup.Add(t, func() { OnTransactionSchemaCheckForTest(nil) })
			indexed, err := run()
			if kind == "scope" {
				if err != errIndexSchemaOvertaken {
					t.Fatalf("scope refusal=%v, want deferred work", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if indexed || checks != 1 {
				t.Fatalf("indexed=%t commit checks=%d, want one deferred attempt", indexed, checks)
			}
			var blocks, links, owed int
			if err := database.Pool.QueryRow(ctx, `select
				(select count(*) from comment_blocks where comment_id = $1),
				(select count(*) from refs where from_kind = 'comment' and from_id = $1::text),
				(select count(*) from refs_forms_owed where kind = 'comment' and id = $1::uuid)`, comment).Scan(&blocks, &links, &owed); err != nil {
				t.Fatal(err)
			}
			if blocks != 0 || links != 0 || owed != 1 {
				t.Fatalf("refused index stored blocks=%d links=%d owed=%d, want 0, 0, 1", blocks, links, owed)
			}
			OnTransactionSchemaCheckForTest(nil)
			if indexed, err := run(); err != nil || !indexed {
				t.Fatalf("next pass: indexed=%t error=%v", indexed, err)
			}
			if err := database.Pool.QueryRow(ctx, `select count(*) from comment_blocks where comment_id = $1`, comment).Scan(&blocks); err != nil || blocks == 0 {
				t.Fatalf("next pass stored blocks=%d error=%v", blocks, err)
			}
		})
	}
}

// A document's background index that an install overtakes at its commit runs once in its pass and
// stores nothing. The pass leaves the document owed and logs no failure, and the next pass
// indexes it.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestAnOvertakenDocumentIndexLeavesTheDocumentOwedWithNoFailure(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	database, service := blockIndexService(t)
	logs, logger := testLogger(slog.LevelWarn)
	service.logger = logger
	document := createOwedDocument(t, database, service, "CORE-1", "", "notes", calloutsDocument, "")
	settle(t, database, document)
	checks := 0
	OnTransactionSchemaCheckForTest(func() {
		checks++
		if checks == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install at document index commit: %v", err)
			}
		}
	})
	testcleanup.Add(t, func() { OnTransactionSchemaCheckForTest(nil) })
	if first := reconcileBlockIndex(t, service, ""); first.Documents != 0 || checks != 1 {
		t.Fatalf("indexed documents=%d commit checks=%d, want one deferred attempt", first.Documents, checks)
	}
	if at := blockIndexAt(t, database, document); at != nil {
		t.Fatalf("the stale index committed version %d", *at)
	}
	owed, err := service.owedDocuments(context.Background(), "")
	if err != nil || !slices.ContainsFunc(owed, func(owes owedDocument) bool { return owes.id == document }) {
		t.Fatalf("after the overtaken pass the owed documents are %+v (%v), want %s among them", owed, err, document)
	}
	if failures := linesHolding(logs.String(), "dispatch: block index skipped"); failures != "" {
		t.Fatalf("the overtaken pass logged a failure, want none:\n%s", failures)
	}
	var blocks, events int
	if err := database.Pool.QueryRow(context.Background(), `select
		(select count(*) from document_blocks where artifact_id = $1::uuid),
		(select count(*) from events where type = 'references.published' and payload ->> 'artifact_id' = $1::text)`, document).Scan(&blocks, &events); err != nil {
		t.Fatal(err)
	}
	if blocks != 0 || events != 0 {
		t.Fatalf("the stale document index stored blocks=%d events=%d", blocks, events)
	}
	OnTransactionSchemaCheckForTest(nil)
	if next := reconcileBlockIndex(t, service, ""); next.Documents != 1 {
		t.Fatalf("the next tick indexed %d documents, want one", next.Documents)
	}
	if at := blockIndexAt(t, database, document); at == nil || *at != 1 {
		t.Fatalf("the next tick's index version=%v, want 1", at)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestASeedBatchThatAnInstallOvertakesReadsItsSourcesAgain(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	database, service := blockIndexService(t)
	storeCodeComments(t, database)
	seeder := newOneSourceSeeder()
	committed, comments, atComments := 0, 0, false
	seeder.held = func(batch refs.OneSourceSeedBatch) time.Duration {
		committed++
		if batch.Kind == "comment" {
			comments += batch.Read
		}
		atComments = batch.Kind == "ask" && batch.NewKind
		return 0
	}
	checks, installed := 0, false
	OnTransactionSchemaCheckForTest(func() {
		checks++
		if atComments && !installed {
			installed = true
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install at a seed batch's commit: %v", err)
			}
		}
	})
	testcleanup.Add(t, func() { OnTransactionSchemaCheckForTest(nil) })
	if _, err := service.seedOneSource(context.Background(), seeder, 0); err != nil || !seeder.done {
		t.Fatalf("the seed across an install: done %t, %v", seeder.done, err)
	}
	if !installed || checks != committed+1 {
		t.Fatalf("installed %t, %d commit checks for %d committed batches, want one batch refused and read again", installed, checks, committed)
	}
	if owed := len(owedRowsOf(t, database, refs.RefsOneSourceSeedOwed.Table())); comments != codeComments || int64(owed) != seeder.seeded {
		t.Fatalf("the committed batches read %d comments and owed %d sources, %d of them stored; want %d comments and each source once", comments, seeder.seeded, owed, codeComments)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnOvertakenSeedBatchSpendsItsPassesTime(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	database, service := blockIndexService(t)
	storeCodeComments(t, database)
	checks := 0
	OnTransactionSchemaCheckForTest(func() {
		if checks++; checks == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install at a seed batch's commit: %v", err)
			}
		}
	})
	testcleanup.Add(t, func() { OnTransactionSchemaCheckForTest(nil) })
	seeder := newOneSourceSeeder()
	spent, err := service.seedOneSource(t.Context(), seeder, time.Nanosecond)
	if err != nil || spent <= 0 || checks != 1 || seeder.seeded != 0 || seeder.done {
		t.Fatalf("the pass spent %v over %d batches, seeded %d sources and is done %t (%v); want it to end after the overtaken batch with nothing seeded",
			spent, checks, seeder.seeded, seeder.done, err)
	}
	if _, err := service.seedOneSource(t.Context(), seeder, 0); err != nil || !seeder.done {
		t.Fatalf("the next pass is done %t (%v), want the whole seed", seeder.done, err)
	}
}

// An index step that an install overtakes runs once and answers errIndexSchemaOvertaken in place
// of what it made or refused, which its pass reads as work still owed; a step that no install
// overtakes keeps its own answer.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestAnOvertakenIndexStepRunsOnceAndAnswersThatItWasOvertaken(t *testing.T) {
	useCalloutKindUncreatable(t)
	refused := errors.New("the step refused its source")
	for _, stepErr := range []error{nil, refused} {
		for _, overtaken := range []bool{false, true} {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			steps := 0
			made, err := underIndexSchema(t.Context(), func(context.Context) (bool, error) {
				steps++
				if overtaken {
					installRespellingSchema(t)
				}
				return true, stepErr
			})
			want, wantErr := true, stepErr
			if overtaken {
				want, wantErr = false, errIndexSchemaOvertaken
			}
			if made != want || !errors.Is(err, wantErr) || steps != 1 {
				t.Errorf("a step that ends in %v, overtaken %t, answered %t, %v after %d runs; want %t, %v after one", stepErr, overtaken, made, err, steps, want, wantErr)
			}
		}
	}
}
