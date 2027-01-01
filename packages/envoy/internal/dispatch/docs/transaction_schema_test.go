//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roomowner"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestATransactionSchemaRetryRollsBackItsRowsBeforeRetrying(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table transaction_schema_probe (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	_, err := UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
		attempts++
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, tx)
		defer tx.Rollback(ctx)
		batch := &pgx.Batch{}
		batch.Queue(`insert into transaction_schema_probe values ($1)`, attempts)
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return struct{}{}, err
		}
		if attempts == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, tx.Commit(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	var rows, attempt int
	if err := database.Pool.QueryRow(ctx, `select count(*), min(attempt) from transaction_schema_probe`).Scan(&rows, &attempt); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || attempt != 2 {
		t.Fatalf("stored rows=%d attempt=%d, want only the second attempt", rows, attempt)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnInstallDuringABeforeCommitStepRepeatsTheTransaction(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
	}{
		{"the step succeeds", nil},
		{"the step fails", errors.New("the step wrote no mark")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := serveCalloutKindUncreatable(t)
			if _, err := database.Pool.Exec(context.Background(), `create table transaction_schema_probe (attempt integer, marked boolean not null default false)`); err != nil {
				t.Fatal(err)
			}
			attempts, steps := 0, 0
			ctx := store.WithBeforeCommit(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
				steps++
				if _, err := tx.Exec(ctx, `update transaction_schema_probe set marked = true`); err != nil {
					return err
				}
				if steps > 1 {
					return nil
				}
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
					return err
				}
				return tc.failure
			})
			_, err := UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
				attempts++
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					return struct{}{}, err
				}
				tx = FenceTransactionSchema(ctx, tx)
				defer tx.Rollback(ctx)
				if _, err := tx.Exec(ctx, `insert into transaction_schema_probe (attempt) values ($1)`, attempts); err != nil {
					return struct{}{}, err
				}
				return struct{}{}, tx.Commit(ctx)
			})
			if err != nil {
				t.Fatal(err)
			}
			var rows, attempt int
			var marked bool
			if err := database.Pool.QueryRow(context.Background(), `select count(*), min(attempt), bool_and(marked) from transaction_schema_probe`).Scan(&rows, &attempt, &marked); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || attempt != 2 || !marked || steps != 2 {
				t.Fatalf("stored rows=%d attempt=%d marked=%t after %d steps, want only the second attempt, marked by the second step", rows, attempt, marked, steps)
			}
		})
	}
}

// TestAnInstallDoesNotRepeatAnAttemptThatAnswersTheFencesRefusal: a schema is installed while the
// fence's step of the first attempt runs, and the step refuses each transaction. An attempt that
// returns that refusal is the last, whether its transaction is fenced by the schema too or is one of
// its own on the pool. An attempt that drops the refusal, and whose own transaction the new schema
// then refuses, is repeated, and the repeat returns the fence's refusal.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestAnInstallDoesNotRepeatAnAttemptThatAnswersTheFencesRefusal(t *testing.T) {
	ofItsOwn := func(_ context.Context, tx pgx.Tx) pgx.Tx { return tx }
	for _, tc := range []struct {
		name     string
		dropped  bool
		begin    func(ctx context.Context, tx pgx.Tx) pgx.Tx
		attempts int
	}{
		{name: "a transaction the schema fences too", begin: FenceTransactionSchema, attempts: 1},
		{name: "a transaction of its own", begin: ofItsOwn, attempts: 1},
		{name: "a dropped refusal before the schema's", dropped: true, begin: FenceTransactionSchema, attempts: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := serveCalloutKindUncreatable(t)
			if _, err := database.Pool.Exec(context.Background(), `create table transaction_schema_probe (attempt integer)`); err != nil {
				t.Fatal(err)
			}
			refusal := fmt.Errorf("a raise overtook the write: %w", store.ErrFenceRefused)
			attempts := 0
			ctx := store.WithFenceStep(context.Background(), func(context.Context, pgx.Tx) error {
				if attempts == 1 {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
						return err
					}
				}
				return refusal
			})
			write := func(ctx context.Context, begin func(context.Context, pgx.Tx) pgx.Tx) error {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					return err
				}
				tx = begin(ctx, tx)
				defer func() { _ = tx.Rollback(ctx) }()
				if _, err := tx.Exec(ctx, `insert into transaction_schema_probe values ($1)`, attempts); err != nil {
					return err
				}
				return tx.Commit(ctx)
			}
			_, err := UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
				attempts++
				if tc.dropped {
					if err := write(ctx, ofItsOwn); !errors.Is(err, refusal) {
						return struct{}{}, fmt.Errorf("the dropped write answered %w, want the fence's refusal", err)
					}
				}
				return struct{}{}, write(ctx, tc.begin)
			})
			if attempts != tc.attempts || !errors.Is(err, refusal) {
				t.Fatalf("%d attempts answered %v, want %d and the fence's refusal", attempts, err, tc.attempts)
			}
			var rows int
			if err := database.Pool.QueryRow(context.Background(), `select count(*) from transaction_schema_probe`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if rows != 0 {
				t.Fatalf("the refused transactions stored %d rows, want none", rows)
			}
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestADocumentWriteThatAnInstallRefusesAtItsCommitKeepsItsRoom(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	browser := connectWriter(t, httpServer.URL, artifactID, "alice")
	if err := browser.AwaitText(t, peerMarkdown, "First.\n"); err != nil {
		t.Fatal(err)
	}
	var answers []error
	_, err := UnderTransactionSchema(testwait.Context(t), func(ctx context.Context) (struct{}, error) {
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, tx)
		defer func() { _ = tx.Rollback(ctx) }()
		joined, ledger := service.Join(ctx, tx)
		defer ledger.Discard()
		_, err = service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "insert", Markdown: "Agent's words.", After: "First."}},
			model.Actor{Kind: "session", ID: "agent-session"}, nil)
		if err == nil {
			err = ledger.CommitReading(ctx, func(context.Context, pgx.Tx) error {
				if len(answers) == 0 {
					installRespellingSchema(t)
				}
				return nil
			})
		}
		answers = append(answers, err)
		if failed := service.roomFailure(artifactID); failed != nil {
			t.Errorf("attempt %d answered %v and left the room failed: %v", len(answers), err, failed)
		}
		if _, open := tx.Exec(ctx, `select 1`); !errors.Is(open, pgx.ErrTxClosed) {
			t.Errorf("attempt %d answered %v with its transaction still open (%v), and it holds the document's lock", len(answers), err, open)
		}
		return struct{}{}, err
	})
	if err != nil || len(answers) != 2 || !IsTransactionSchemaChanged(answers[0]) || !store.CommitStoredNothing(answers[0]) {
		t.Fatalf("the write answered %v after the attempts %v, want one schema refusal that stored nothing, then a commit", err, answers)
	}
	const want = "First.\n\nAgent's words.\n"
	if err := browser.AwaitText(t, peerMarkdown, want); err != nil {
		t.Fatal(err)
	}
	requireRoomAnswers(t, browser, "the write that its second attempt committed")
	if stored, err := renderTree(persistedProofTree(t, service.store, artifactID)); err != nil || stored != want {
		t.Fatalf("the stored document reads %q (%v), want %q", stored, err, want)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestARebuildThatAnInstallRefusesAtItsCommitLeavesNoOwnership(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, room := unloadableDocument(t, false)
	ctx := testwait.Context(t)
	want, err := roomowner.Read(ctx, service.store.Pool, room)
	if err != nil {
		t.Fatal(err)
	}
	_, err = underTransactionSchema(ctx, 1, func(ctx context.Context) (struct{}, error) {
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, tx)
		defer func() { _ = tx.Rollback(ctx) }()
		joined, ledger := service.Join(ctx, tx)
		defer ledger.Discard()
		if _, _, err := service.RebuildDocument(joined, room, nil, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
			t.Fatalf("rebuild before its commit: %v", err)
		}
		if !service.roomOwners.Owns(room) {
			t.Fatal("the rebuild took no ownership, so its refusal has none to forget")
		}
		err = ledger.CommitReading(ctx, func(context.Context, pgx.Tx) error {
			installRespellingSchema(t)
			return nil
		})
		if !IsTransactionSchemaChanged(err) {
			t.Fatalf("Commit answered %v, want the schema refusal", err)
		}
		return struct{}{}, err
	})
	if !errors.Is(err, ErrSchemaChangedDuringWrite) {
		t.Fatalf("the rebuild answered %v, want the retryable schema refusal", err)
	}
	requireOwnership(t, service, want, false)
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestTwoSchemaMovesLeaveNoTransactionRows(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table transaction_schema_probe (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	_, err := UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
		attempts++
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, tx)
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `insert into transaction_schema_probe values ($1)`, attempts); err != nil {
			return struct{}{}, err
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, attempts)); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, tx.Commit(ctx)
	})
	if !errors.Is(err, ErrSchemaChangedDuringWrite) {
		t.Fatalf("refusal=%v, want the retryable schema refusal", err)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from transaction_schema_probe`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("stored %d rows after two installs, want none", rows)
	}
}

type ambiguousSchemaCommit struct {
	pgx.Tx
	after func() error
}

func (tx ambiguousSchemaCommit) Unwrapped() pgx.Tx { return tx.Tx }

func (tx ambiguousSchemaCommit) Commit(ctx context.Context) error {
	if err := tx.Tx.Commit(ctx); err != nil {
		return err
	}
	return tx.after()
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnAmbiguousTransactionCommitIsNeverRetriedAfterAnInstall(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table transaction_schema_probe (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	ambiguous := errors.New("the commit response was lost")
	attempts := 0
	_, err := UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
		attempts++
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, ambiguousSchemaCommit{Tx: tx, after: func() error {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				return err
			}
			return ambiguous
		}})
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `insert into transaction_schema_probe values ($1)`, attempts); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, tx.Commit(ctx)
	})
	if !errors.Is(err, ambiguous) {
		t.Fatalf("commit error=%v, want the lost response", err)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from transaction_schema_probe`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || attempts != 1 {
		t.Fatalf("stored rows=%d attempts=%d, want one committed attempt", rows, attempts)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnInstallInvalidatesATransactionRefusalBeforeItEscapes(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table transaction_schema_probe (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("the old schema refuses this write")
	attempts := 0
	_, err := UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
		attempts++
		if attempts == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, refused
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, tx)
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `insert into transaction_schema_probe values ($1)`, attempts); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, tx.Commit(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	var attempt int
	if err := database.Pool.QueryRow(ctx, `select attempt from transaction_schema_probe`).Scan(&attempt); err != nil {
		t.Fatal(err)
	}
	if attempt != 2 {
		t.Fatalf("stored attempt=%d, want the new schema's accepted second attempt", attempt)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAFencedWriteKeepsItsTurnUntilItsPublishIsOver(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	lock := func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner("DOC-1"))
	}
	next := make(chan error, 1)
	if _, err := UnderTransactionSchema(t.Context(), func(ctx context.Context) (struct{}, error) {
		tx, err := database.Pool.BeginInTurn(ctx, lock)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, tx)
		defer tx.Rollback(ctx)
		published := store.HoldTurn(tx)
		defer published()
		if err := tx.Commit(ctx); err != nil {
			return struct{}{}, err
		}
		go func() {
			tx, err := database.Pool.BeginInTurn(ctx, lock)
			if err == nil {
				err = tx.Rollback(ctx)
			}
			next <- err
		}()
		if err, early := storetest.AwaitWriterInMemory(t, database, "the next writer", next); early {
			t.Errorf("the next writer ended with %v during the publish, want it to wait for its turn", err)
			next <- err
		}
		return struct{}{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the next writer once the publish is over", next); err != nil {
		t.Errorf("the next writer ended with %v, want its turn", err)
	}
}

func TestAFencedTransactionGoesOnAfterItsSavepointIsReleased(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `create table transaction_schema_probe (place text)`); err != nil {
		t.Fatal(err)
	}
	if _, err := UnderTransactionSchema(t.Context(), func(ctx context.Context) (struct{}, error) {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, tx)
		defer tx.Rollback(ctx)
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		if _, err := savepoint.Exec(ctx, `insert into transaction_schema_probe values ('savepoint')`); err != nil {
			return struct{}{}, err
		}
		if err := store.RollbackAndRelease(ctx, savepoint); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.Exec(ctx, `insert into transaction_schema_probe values ('transaction')`); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, tx.Commit(ctx)
	}); err != nil {
		t.Fatalf("a write whose savepoint was rolled back and released: %v", err)
	}
	var places []string
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(place) from transaction_schema_probe`).Scan(&places); err != nil {
		t.Fatal(err)
	}
	if len(places) != 1 || places[0] != "transaction" {
		t.Fatalf("stored %q, want the write outside the savepoint alone", places)
	}
}
