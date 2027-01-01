//go:build testhooks

package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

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

// A judgment inside an owning step runs once for each run of the step. One with no such step
// repeats itself.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestTheStepThatOwnsAWriteRepeatsTheJudgmentItRestsOn(t *testing.T) {
	for _, owned := range []bool{true, false} {
		useCalloutKindUncreatable(t)
		steps, judgments := 0, 0
		var judged pmdoc.Schema
		step := func(ctx context.Context) (_ struct{}, err error) {
			steps++
			_, judged, err = JudgeUnderSchema(ctx, func(pmdoc.Schema) (struct{}, error) {
				if judgments++; judgments == 1 {
					return struct{}{}, pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1))
				}
				return struct{}{}, nil
			})
			return struct{}{}, err
		}
		var err error
		wantSteps := 1
		if owned {
			wantSteps = 2
			_, err = UnderTransactionSchema(t.Context(), step)
		} else {
			_, err = step(t.Context())
		}
		if err != nil || steps != wantSteps || judgments != 2 || judged != pmdoc.ServedSchema() {
			t.Errorf("owned by a write %t: %d steps made %d judgments, the last under the served schema %t (%v); want %d steps and 2 judgments",
				owned, steps, judgments, judged == pmdoc.ServedSchema(), err, wantSteps)
		}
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
	ctx, end := context.WithCancel(testwait.Context(t))
	defer end()
	want, err := roomowner.Read(ctx, service.store.Pool, room)
	if err != nil {
		t.Fatal(err)
	}
	_, err = UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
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
		end()
		return struct{}{}, err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("the rebuild answered %v, want the end of its context in place of a second run", err)
	}
	requireOwnership(t, service, want, false)
}

type installAtCommitCleanup struct{ install func() }

func (c installAtCommitCleanup) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == store.ClearArguments && conn.PgConn().TxStatus() == 'T' {
		c.install()
	}
	return ctx
}

func (installAtCommitCleanup) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The second statement evicts the first from a statement cache of one, so the commit closes that
// one's preparation in a round trip of its own before it sends COMMIT.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestAnInstallDuringTheCleanupBeforeACommitRepeatsTheTransaction(t *testing.T) {
	for _, tc := range []struct {
		name string
		ctx  func(ctx context.Context) context.Context
	}{
		{"with a BeforeCommit step", func(ctx context.Context) context.Context {
			return store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error { return nil })
		}},
		{"with none", func(ctx context.Context) context.Context { return ctx }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := serveCalloutKindUncreatable(t)
			if _, err := database.Pool.Exec(t.Context(), `create table transaction_schema_probe (attempt integer)`); err != nil {
				t.Fatal(err)
			}
			installs := 0
			evicting := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.ConnConfig.StatementCacheCapacity = 1
				config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, installAtCommitCleanup{func() {
					if installs++; installs > 1 {
						return
					}
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
						t.Errorf("install a schema during the cleanup: %v", err)
					}
				}})
			})
			attempts := 0
			if _, err := UnderTransactionSchema(tc.ctx(t.Context()), func(ctx context.Context) (struct{}, error) {
				attempts++
				tx, err := evicting.Pool.Begin(ctx)
				if err != nil {
					return struct{}{}, err
				}
				tx = FenceTransactionSchema(ctx, tx)
				defer tx.Rollback(ctx)
				var held int
				if err := tx.QueryRow(ctx, `select count(*) from transaction_schema_probe`).Scan(&held); err != nil {
					return struct{}{}, err
				}
				if _, err := tx.Exec(ctx, `insert into transaction_schema_probe values ($1)`, attempts); err != nil {
					return struct{}{}, err
				}
				return struct{}{}, tx.Commit(ctx)
			}); err != nil {
				t.Fatal(err)
			}
			if installs == 0 {
				t.Fatal("no commit cleared its connection, so no install came during a cleanup")
			}
			var rows, attempt int
			if err := database.Pool.QueryRow(t.Context(), `select count(*), min(attempt) from transaction_schema_probe`).Scan(&rows, &attempt); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || attempt != 2 {
				t.Fatalf("stored rows=%d attempt=%d, want only the second attempt", rows, attempt)
			}
		})
	}
}

// A transaction that two installs overtake stores what its third attempt wrote and nothing of
// the two before it.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestATransactionTwoInstallsOvertakeStoresItsThirdAttemptAlone(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table transaction_schema_probe (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	made, err := UnderTransactionSchema(ctx, func(ctx context.Context) (int, error) {
		attempts++
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return 0, err
		}
		tx = FenceTransactionSchema(ctx, tx)
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `insert into transaction_schema_probe values ($1)`, attempts); err != nil {
			return 0, err
		}
		if attempts <= 2 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, attempts)); err != nil {
				return 0, err
			}
		}
		return attempts, tx.Commit(ctx)
	})
	if err != nil || made != 3 {
		t.Fatalf("the transaction answered attempt %d, %v; want the third's answer", made, err)
	}
	var rows, attempt int
	if err := database.Pool.QueryRow(ctx, `select count(*), coalesce(min(attempt), 0) from transaction_schema_probe`).Scan(&rows, &attempt); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || attempt != 3 {
		t.Fatalf("stored rows=%d attempt=%d, want only the third attempt", rows, attempt)
	}
}

// Once its caller's context has ended, a transaction that an install overtakes answers the
// context's error, makes no further attempt and stores nothing.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestAnOvertakenTransactionEndsWithItsCaller(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	if _, err := database.Pool.Exec(context.Background(), `create table transaction_schema_probe (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	attempts := 0
	_, err := UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
		attempts++
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, tx)
		defer tx.Rollback(context.Background())
		if _, err := tx.Exec(ctx, `insert into transaction_schema_probe values ($1)`, attempts); err != nil {
			return struct{}{}, err
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
			return struct{}{}, err
		}
		cancel()
		return struct{}{}, tx.Commit(ctx)
	})
	if !errors.Is(err, context.Canceled) || IsTransactionSchemaChanged(err) || attempts != 1 {
		t.Fatalf("the transaction answered %v after %d attempts, want %v after one", err, attempts, context.Canceled)
	}
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from transaction_schema_probe`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("stored %d rows for a caller that ended, want none", rows)
	}
}

type schemaCommitAnswer struct {
	pgx.Tx
	answer func(error) error
}

func (tx schemaCommitAnswer) Unwrapped() pgx.Tx { return tx.Tx }

func (tx schemaCommitAnswer) Commit(ctx context.Context) error {
	return tx.answer(tx.Tx.Commit(ctx))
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
		tx = FenceTransactionSchema(ctx, schemaCommitAnswer{Tx: tx, answer: func(err error) error {
			return cmp.Or(err, pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)), ambiguous)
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

// PostgreSQL refuses the first COMMIT at its deferred constraint, so nothing of that run is stored,
// and an install lands before the answer does.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestARefusedCommitThatAnInstallOvertakesRunsAgain(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table transaction_schema_probe (attempt integer primary key,
		after integer references transaction_schema_probe (attempt) deferrable initially deferred)`); err != nil {
		t.Fatal(err)
	}
	attempts, answered := 0, error(nil)
	if _, err := UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
		attempts++
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, schemaCommitAnswer{Tx: tx, answer: func(err error) error {
			if attempts == 1 {
				answered = err
				if installed := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); installed != nil {
					return installed
				}
			}
			return err
		}})
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `insert into transaction_schema_probe values ($1, case when $1 = 1 then 0 end)`, attempts); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, tx.Commit(ctx)
	}); err != nil {
		t.Fatalf("the write after %d runs: %v", attempts, err)
	}
	if !store.ReadSQLState(answered).Is(pgerrcode.ForeignKeyViolation) {
		t.Fatalf("the first COMMIT answered %v, want the deferred constraint's refusal", answered)
	}
	var stored []int
	if err := database.Pool.QueryRow(ctx, `select array_agg(attempt) from transaction_schema_probe`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || !slices.Equal(stored, []int{2}) {
		t.Fatalf("%d runs stored the rows %v, want the second run's alone", attempts, stored)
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
