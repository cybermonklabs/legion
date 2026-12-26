package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAskUpdateAndEmbeddingClaimFinishWithCurrentProtection(t *testing.T) {
	t.Parallel()
	runAskClaimLockCases(t, false)
	t.Run("key_change", func(t *testing.T) {
		runAskClaimLockCases(t, true)
	})
}

func runAskClaimLockCases(t *testing.T, keyChanging bool) {
	t.Helper()
	for _, filled := range []bool{true, false} {
		for _, embeddingFirst := range []bool{true, false} {
			name := fmt.Sprintf("filled=%t/embedding_first=%t", filled, embeddingFirst)
			t.Run(name, func(t *testing.T) {
				database := storetest.Open(t)
				ctx, cancel := context.WithCancel(testwait.Context(t))
				t.Cleanup(cancel)
				seedIssue(t, database, "ASKLOCK", "ASKLOCK-1", "Public issue")
				if keyChanging {
					seedIssue(t, database, "ASKNEXT", "ASKNEXT-1", "Next public issue")
				}
				var askID string
				if err := database.Pool.QueryRow(ctx, `
					insert into asks (issue_key, author, question, options, urgency)
					values ('ASKLOCK-1', '{"kind":"user","id":"alice"}', 'Ship it?', '[]', 'med')
					returning id::text`).Scan(&askID); err != nil {
					t.Fatalf("seed the ask: %v", err)
				}
				const follower = "claim-lock-follower"
				mustExec(t, database.Pool, `insert into ask_followers (ask_id, session_id) values ($1, $2)`, askID, follower)
				embeddingID := "ask/" + askID + "#b1"
				enqueueWindow(t, database.Pool, "ask_part", "ask/"+askID, "b1", "Ship it?", "b1")
				mustExec(t, database.Pool, `update embeddings set next_attempt_at = 'infinity' where kind <> 'ask_part' or id <> $1`, embeddingID)
				if !filled {
					withTableTriggersOff(t, database, "embeddings", func(q querier) {
						mustExec(t, q, `update embeddings set project_key = null, owner = null, parties = null,
							target_project_keys = null, target_owner_required = null, target_parties = null,
							reader_person = null, copied_project_keys = null, copied_owner_required = null,
							copied_parties = null, copied_reader_people = null
							where kind = 'ask_part' and id = $1`, embeddingID)
					})
				}
				var allPublic, protectionFilled bool
				if err := database.Pool.QueryRow(ctx, `
					select not exists (select from projects where visibility <> 'public'),
					       e.project_key is not null and e.target_project_keys is not null
					from embeddings e where kind = 'ask_part' and id = $1`, embeddingID).Scan(&allPublic, &protectionFilled); err != nil {
					t.Fatalf("read the fixture's protection: %v", err)
				}
				if !allPublic || protectionFilled != filled {
					t.Fatalf("fixture has all-public projects %t and filled protection %t; want true and %t", allPublic, protectionFilled, filled)
				}

				mustExec(t, database.Pool, `create function hold_row_security_claim() returns trigger language plpgsql as $$
					begin perform pg_advisory_xact_lock(10021, 1); return new; end $$`)
				mustExec(t, database.Pool, `create trigger a_hold_row_security_claim before update of next_attempt_at on embeddings
					for each row when (new.kind = 'ask_part') execute function hold_row_security_claim()`)
				mustExec(t, database.Pool, `create function hold_row_security_ask() returns trigger language plpgsql as $$
					begin perform pg_advisory_xact_lock(10021, 2); return new; end $$`)
				mustExec(t, database.Pool, `create trigger a_hold_row_security_ask before update of urgency, issue_key on asks
					for each row execute function hold_row_security_ask()`)
				begin := func() pgx.Tx {
					t.Helper()
					tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
					if err != nil {
						t.Fatalf("begin a read-committed transaction: %v", err)
					}
					t.Cleanup(func() {
						cleanupCtx, stop := context.WithTimeout(context.Background(), testwait.CleanupShare())
						defer stop()
						_ = tx.Rollback(cleanupCtx)
					})
					return tx
				}
				followerHold, claimHold, writer := begin(), begin(), begin()
				var followerPID, gatePID, writerPID uint32
				const followerSQL = `select pg_backend_pid() from ask_followers where ask_id = $1 and session_id = $2 for update`
				if err := followerHold.QueryRow(ctx, followerSQL, askID, follower).Scan(&followerPID); err != nil {
					t.Fatalf("hold the follower row: %v", err)
				}
				if err := claimHold.QueryRow(ctx, `select pg_backend_pid()`).Scan(&gatePID); err != nil {
					t.Fatalf("read the claim gate's backend: %v", err)
				}
				mustExec(t, claimHold, `select pg_advisory_xact_lock(10021, 1)`)
				askGate, err := claimHold.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the ask gate's savepoint: %v", err)
				}
				mustExec(t, askGate, `select pg_advisory_xact_lock(10021, 2)`)
				if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
					t.Fatalf("read the ask writer's backend: %v", err)
				}
				scanner := storetest.SingleConnection(t, database)
				var scanPID uint32
				var isolation string
				if err := scanner.Pool.QueryRow(ctx, `select pg_backend_pid(), current_setting('transaction_isolation')`).Scan(&scanPID, &isolation); err != nil {
					t.Fatalf("read the scanner's backend and isolation: %v", err)
				}
				if isolation != "read committed" {
					t.Fatalf("scanPending isolation = %q, want read committed", isolation)
				}
				askSQL := `update asks set urgency = 'high' where id = $1`
				wantProject, wantIssue, wantUrgency := "ASKLOCK", "ASKLOCK-1", "high"
				if keyChanging {
					askSQL = `update asks set issue_key = 'ASKNEXT-1' where id = $1`
					wantProject, wantIssue, wantUrgency = "ASKNEXT", "ASKNEXT-1", "med"
				}
				t.Logf("ask SQL: %s; args: [%s]; follower SQL: %s; args: [%s %s]; embedding: ask_part/%s; claim gate: pg_advisory_xact_lock(10021, 1); ask gate: pg_advisory_xact_lock(10021, 2); follower holder=%d gate holder=%d ask writer=%d scanner=%d",
					askSQL, askID, followerSQL, askID, follower, embeddingID, followerPID, gatePID, writerPID, scanPID)
				logLocks := func(stage string) {
					t.Helper()
					diagnosticCtx, stop := context.WithTimeout(context.Background(), testwait.CleanupShare())
					defer stop()
					var snapshot string
					err := database.Pool.QueryRow(diagnosticCtx, `
						select coalesce(jsonb_agg(jsonb_build_object('pid', a.pid, 'state', a.state,
							'blockers', pg_blocking_pids(a.pid), 'query', a.query,
							'locks', (select jsonb_agg(jsonb_build_object('type', l.locktype, 'mode', l.mode,
								'granted', l.granted, 'relation', l.relation::regclass::text,
								'page', l.page, 'tuple', l.tuple, 'transaction', l.transactionid::text,
								'class', l.classid, 'object', l.objid)) from pg_locks l where l.pid = a.pid))
							order by a.pid), '[]'::jsonb)::text
						from pg_stat_activity a where a.pid = any($1::int[])`,
						[]int32{int32(followerPID), int32(gatePID), int32(writerPID), int32(scanPID)}).Scan(&snapshot)
					t.Logf("%s: %s (diagnostic error: %v)", stage, snapshot, err)
				}
				requireHeld := func(sql string, args ...any) {
					t.Helper()
					var available bool
					if err := database.Pool.QueryRow(ctx, sql, args...).Scan(&available); err != nil {
						t.Fatalf("probe the operation's row lock: %v", err)
					}
					if available {
						t.Fatalf("the operation reached its gate without holding its row: %s; args=%v", sql, args)
					}
				}

				var claimed []pendingRow
				var settled int
				var scanErr, askErr error
				var scanned, updated chan struct{}
				t.Cleanup(func() {
					if t.Failed() {
						logLocks("failure before releasing fixture locks")
					}
					cancel()
					cleanupCtx, stop := context.WithTimeout(context.Background(), testwait.CleanupShare())
					defer stop()
					_ = followerHold.Rollback(cleanupCtx)
					_ = claimHold.Rollback(cleanupCtx)
					if scanned != nil {
						testwait.ReceiveInCleanup(t, "scanPending to finish during cleanup", scanned)
					}
					if updated != nil {
						testwait.ReceiveInCleanup(t, "the ask update to finish during cleanup", updated)
					}
				})
				startScan := func() {
					scanned = make(chan struct{})
					go func() {
						defer close(scanned)
						claimed, settled, scanErr = scanPending(ctx, Deps{Store: scanner, Embedder: newSyncEmbedder(configuredIdentity)})
					}()
					if _, early := storetest.WaitForQueuedBehind(t, claimHold, scanPID, scanned); early {
						t.Fatalf("scanPending ended before its embedding-row gate: %v", scanErr)
					}
					requireHeld(`select exists (select from embeddings where kind = 'ask_part' and id = $1 for no key update skip locked)`, embeddingID)
				}
				startAsk := func() {
					updated = make(chan struct{})
					go func() {
						defer close(updated)
						defer func() {
							cleanupCtx, stop := context.WithTimeout(context.Background(), testwait.CleanupShare())
							defer stop()
							_ = writer.Rollback(cleanupCtx)
						}()
						var tag pgconn.CommandTag
						tag, askErr = writer.Exec(ctx, askSQL, askID)
						if askErr != nil {
							return
						}
						if tag.RowsAffected() != 1 {
							askErr = fmt.Errorf("ask update changed %d rows, want 1", tag.RowsAffected())
							return
						}
						askErr = writer.Commit(ctx)
					}()
					if _, early := storetest.WaitForQueuedBehind(t, claimHold, writerPID, updated); early {
						t.Fatalf("ask update ended before its ask-row gate: %v", askErr)
					}
					requireHeld(`select exists (select from asks where id = $1 for no key update skip locked)`, askID)
				}
				if embeddingFirst {
					startScan()
					startAsk()
				} else {
					startAsk()
					startScan()
				}
				logLocks("both operations hold their source rows at the gates")
				if err := askGate.Rollback(ctx); err != nil {
					t.Fatalf("release the writer's ask-row gate: %v", err)
				}
				if keyChanging {
					if _, early := storetest.WaitForQueuedBehindBackend(t, database, scanPID, writerPID, updated); early {
						t.Fatalf("key-changing ask update ended before waiting behind scanPending %d: %v", scanPID, askErr)
					}
					t.Logf("after releasing the ask-row gate: key-changing ask update waits behind scanner %d on embeddings", scanPID)
					if err := claimHold.Rollback(ctx); err != nil {
						t.Fatalf("release the scanner's embedding-row gate: %v", err)
					}
					testwait.Receive(t, "scanPending to finish after its embedding-row gate is released", scanned)
					if _, early := storetest.WaitForQueuedBehind(t, followerHold, writerPID, updated); early {
						t.Fatalf("key-changing ask update ended before waiting behind follower holder %d: %v", followerPID, askErr)
					}
					t.Logf("after scanPending finished: key-changing ask update waits behind follower holder %d", followerPID)
					logLocks("ask writer reached its follower lock wait after scanPending finished")
					if err := followerHold.Rollback(ctx); err != nil {
						t.Fatalf("release ask propagation's follower-row gate: %v", err)
					}
					testwait.Receive(t, "the ask update to commit after the follower gate is released", updated)
				} else {
					_, askFinished := storetest.WaitForQueuedBehind(t, followerHold, writerPID, updated)
					t.Logf("after releasing the ask-row gate: ask update finished=%t; otherwise it waits behind follower holder %d", askFinished, followerPID)
					if err := claimHold.Rollback(ctx); err != nil {
						t.Fatalf("release the scanner's embedding-row gate: %v", err)
					}
					_, scanFinished := storetest.WaitForQueuedBehindBackend(t, database, writerPID, scanPID, scanned)
					t.Logf("after releasing the embedding-row gate: scanPending finished=%t; otherwise it waits behind ask writer %d", scanFinished, writerPID)
					logLocks("operations have completed or reached their production lock waits")
					if err := followerHold.Rollback(ctx); err != nil {
						t.Fatalf("release ask propagation's follower-row gate: %v", err)
					}
					testwait.Receive(t, "scanPending to finish after both gates are released", scanned)
					testwait.Receive(t, "the ask update to commit after both gates are released", updated)
				}
				var scanServer, askServer *pgconn.PgError
				errors.As(scanErr, &scanServer)
				errors.As(askErr, &askServer)
				t.Logf("scanPending: claimed=%+v settled=%d error=%v PostgreSQL=%#v; ask update: error=%v PostgreSQL=%#v",
					claimed, settled, scanErr, scanServer, askErr, askServer)
				if scanErr != nil || askErr != nil {
					t.Fatalf("both read-committed operations must succeed: scanPending=%v; ask update=%v", scanErr, askErr)
				}
				if len(claimed) != 1 || claimed[0].kind != "ask_part" || claimed[0].id != embeddingID || settled != 0 {
					t.Fatalf("scanPending claimed %+v and settled %d; want only ask_part/%s and no settled rows", claimed, settled, embeddingID)
				}
				var current bool
				var protection string
				if err := database.Pool.QueryRow(ctx, `
					select a.project_key = $3 and a.issue_key = $4 and a.urgency = $5
					       and e.project_key = $3
					       and e.project_key is not distinct from a.project_key
					       and e.owner is not distinct from a.owner
					       and e.parties is not distinct from a.parties
					       and e.reader_person is not distinct from a.reader_person
					       and e.target_project_keys = '{}'::text[]
					       and e.target_owner_required = false and e.target_parties = '{}'::text[],
					       jsonb_build_object('ask', jsonb_build_object('project', a.project_key, 'owner', a.owner,
					           'parties', a.parties, 'reader', a.reader_person, 'urgency', a.urgency, 'issue', a.issue_key),
					           'embedding', jsonb_build_object('project', e.project_key, 'owner', e.owner,
					           'parties', e.parties, 'reader', e.reader_person, 'target_projects', e.target_project_keys,
					           'target_owner_required', e.target_owner_required, 'target_parties', e.target_parties))::text
					from asks a join embeddings e on e.kind = 'ask_part' and e.id = $2 where a.id = $1`,
					askID, embeddingID, wantProject, wantIssue, wantUrgency).Scan(&current, &protection); err != nil {
					t.Fatalf("read committed ask and embedding protection: %v", err)
				}
				if !current {
					t.Fatalf("embedding protection does not match the committed ask: %s", protection)
				}
			})
		}
	}
}
