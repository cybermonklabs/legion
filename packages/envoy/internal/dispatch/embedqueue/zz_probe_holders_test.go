package embedqueue

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embed/embedtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

type probeModel struct {
	bedrockShaped
	call func(n int, text string) ([][]float32, error)
	n    atomic.Int32
}

func (m *probeModel) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	return m.call(int(m.n.Add(1)), texts[0])
}

func probeVector(first float32) [][]float32 {
	v := fakeVectors(1)
	v[0][0] = first
	return v
}

func probeBad(kind string) ([][]float32, error) {
	if kind == "throttled" {
		return nil, embedtest.FakeThrottleError{Code: "ThrottlingException"}
	}
	v := fakeVectors(1)
	v[0][0] = float32(math.NaN())
	return v, nil
}

func probePut(t *testing.T, db *store.Store, id, text string) {
	t.Helper()
	sum := sha256.Sum256([]byte(text))
	mustExec(t, db.Pool, `update issues set title = $2 where key = $1 and title <> $2`, id, text)
	mustExec(t, db.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash, project_key, pending_since)
		values ('issue', $1, $2, $3, embeddings_owner_project_key('issue', $1), now())
		on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash,
		pending_since = excluded.pending_since, attempt_count = 0, confirmed_failures = 0, next_attempt_at = now(), dead = false`,
		id, text, hex.EncodeToString(sum[:]))
}

func probeHistory(t *testing.T, db *store.Store) {
	t.Helper()
	storetest.WitnessVectorWrites(t, db)
	mustExec(t, db.Pool, `create table probe_attempts (n bigint generated always as identity, attempts int, confirmed int);
		create function probe_attempt() returns trigger language plpgsql as $$ begin
			if new.attempt_count is distinct from old.attempt_count and new.attempt_count > 0 then
				insert into public.probe_attempts (attempts, confirmed) values (new.attempt_count, new.confirmed_failures);
			end if; return null; end $$;
		create trigger probe_attempt after update on embedding_queue for each row execute function probe_attempt()`)
}

func probeAttempts(t *testing.T, db *store.Store) []string {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `select attempts || '/' || confirmed from probe_attempts order by n`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func probeStores(t *testing.T, db *store.Store) (n int, first float64) {
	t.Helper()
	if err := db.Pool.QueryRow(context.Background(), `select (select count(*) from vector_writes where embedded),
		coalesce((select (embedding::real[])[1] from embeddings where embedding is not null limit 1), 0)`).Scan(&n, &first); err != nil {
		t.Fatal(err)
	}
	return n, first
}

func probeHolder(t *testing.T, db *store.Store) (id uuid.UUID) {
	t.Helper()
	if err := db.Pool.QueryRow(context.Background(), `select coalesce((select holder from duty_holds where name = $1 and expires_at > now()),
		'00000000-0000-0000-0000-000000000000')`, HoldName).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func probeRun(t *testing.T, deps Deps) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); Run(ctx, deps) }()
	stop = sync.OnceFunc(func() { cancel(); testwait.ReceiveInCleanup(t, "a holder to stop", done) })
	t.Cleanup(stop)
	return stop
}

func probeUntil(t *testing.T, what string, limit time.Duration, ok func() bool) time.Duration {
	t.Helper()
	start := time.Now()
	for !ok() {
		if time.Since(start) > limit {
			t.Fatalf("after %s still waiting for %s", limit, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return time.Since(start)
}

func probeIssue(t *testing.T) *store.Store {
	t.Helper()
	db := storetest.Open(t)
	activateTestQueue(t, db)
	seedIssue(t, db, "KEEP", "KEEP-1", "text A")
	mustExec(t, db.Pool, `delete from embedding_queue; delete from embeddings`)
	probePut(t, db, "KEEP-1", "text A")
	probeHistory(t, db)
	return db
}

func TestProbeAProcessThatEndsBeforeItsRecordCountsNoAttemptTwice(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"throttled", "unusable"} {
		for _, passes := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, a pass under the writer %t", kind, passes), func(t *testing.T) {
				t.Parallel()
				db := probeIssue(t)
				writer, err := db.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = writer.Rollback(context.Background()) }()
				failed := make(chan struct{}, 9)
				a := &probeModel{call: func(int, string) ([][]float32, error) {
					if err := store.LockOwners(t.Context(), writer, store.IssueOwner("KEEP-1")); err != nil {
						t.Errorf("hold the owner lock: %v", err)
					}
					defer func() { failed <- struct{}{} }()
					return probeBad(kind)
				}}
				stopA := probeRun(t, Deps{Store: db, Embedder: a, Leases: storetest.RawLeases(t, db.Pool)})
				testwait.Receive(t, "the first process's failed call", failed)
				time.Sleep(time.Second)
				if passes {
					time.Sleep(2 * retryInterval)
				}
				if got := probeAttempts(t, db); len(got) != 0 {
					t.Fatalf("attempts recorded under the writer's lock: %v", got)
				}
				stopA()
				if err := writer.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				b := &probeModel{call: func(n int, _ string) ([][]float32, error) {
					if n == 1 {
						return probeBad(kind)
					}
					return probeVector(2), nil
				}}
				probeRun(t, Deps{Store: db, Embedder: b, Leases: storetest.RawLeases(t, db.Pool)})
				probeUntil(t, "the second process to store the text", 40*time.Second, func() bool { return pendingCount(t, db) == 0 })
				attempts, want := probeAttempts(t, db), []string{"1/0"}
				if kind == "unusable" {
					want = []string{"1/1"}
				}
				n, first := probeStores(t, db)
				t.Logf("PROBE calls a=%d b=%d attempts=%v stores=%d by=%v", a.n.Load(), b.n.Load(), attempts, n, first)
				if a.n.Load() != 1 || b.n.Load() != 2 || !slices.Equal(attempts, want) || n != 1 || first != 2 {
					t.Errorf("want 1 and 2 calls, attempts %v and one store by the second process", want)
				}
			})
		}
	}
}

type probeCut struct {
	net.Conn
	armed *atomic.Bool
	cut   atomic.Bool
	retry atomic.Bool
}

func (c *probeCut) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("attempt_count = q.attempt_count")) {
		c.retry.Store(true)
	}
	if bytes.Contains(bytes.ToLower(b), []byte("commit\x00")) && c.retry.Load() && c.armed.CompareAndSwap(true, false) {
		c.cut.Store(true)
	}
	return c.Conn.Write(b)
}

func (c *probeCut) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if c.cut.Load() {
		_ = c.Conn.Close()
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

func TestProbeACommitWhoseAnswerIsLostCountsItsAttemptOnce(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"throttled", "unusable"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			db := probeIssue(t)
			var armed atomic.Bool
			own := storetest.Reopened(t, db, func(config *pgxpool.Config) {
				config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
					conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
					if err != nil {
						return nil, err
					}
					return &probeCut{Conn: conn, armed: &armed}, nil
				}
			})
			model := &probeModel{call: func(n int, _ string) ([][]float32, error) {
				if n == 1 {
					armed.Store(true)
					return probeBad(kind)
				}
				return probeVector(1), nil
			}}
			start := time.Now()
			probeRun(t, Deps{Store: own, Embedder: model, Leases: storetest.RawLeases(t, db.Pool)})
			probeUntil(t, "the text to be stored", 60*time.Second, func() bool { return pendingCount(t, db) == 0 })
			attempts := probeAttempts(t, db)
			t.Logf("PROBE calls=%d attempts=%v stored after %s, cut used %t", model.n.Load(), attempts, time.Since(start).Round(100*time.Millisecond), !armed.Load())
			if armed.Load() {
				t.Fatal("no commit was cut, so this case shows nothing")
			}
			if len(attempts) != 1 || model.n.Load() != 2 {
				t.Errorf("one failed call is on record as %v", attempts)
			}
		})
	}
}

func TestProbeATextThatComesBackIsNotChargedWithItsOldFailure(t *testing.T) {
	t.Parallel()
	db := probeIssue(t)
	writer, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	failed := make(chan struct{}, 9)
	model := &probeModel{call: func(n int, _ string) ([][]float32, error) {
		if n != 1 {
			return probeVector(float32(n)), nil
		}
		if err := store.LockOwners(t.Context(), writer, store.IssueOwner("KEEP-1")); err != nil {
			t.Errorf("hold the owner lock: %v", err)
		}
		defer func() { failed <- struct{}{} }()
		return probeBad("throttled")
	}}
	wake := make(chan struct{}, 1)
	probeRun(t, Deps{Store: db, Embedder: model, Leases: storetest.RawLeases(t, db.Pool), Wake: wake})
	testwait.Receive(t, "the failed call", failed)
	time.Sleep(time.Second)
	mustExec(t, writer, `update issues set title = 'text B' where key = 'KEEP-1'`)
	if err := writer.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	probePut(t, db, "KEEP-1", "text B")
	probeUntil(t, "text B to be stored", 40*time.Second, func() bool { return pendingCount(t, db) == 0 })
	probePut(t, db, "KEEP-1", "text A")
	wake <- struct{}{}
	took := probeUntil(t, "text A to be stored", 40*time.Second, func() bool { return pendingCount(t, db) == 0 })
	attempts := probeAttempts(t, db)
	t.Logf("PROBE calls=%d attempts=%v text A stored after %s", model.n.Load(), attempts, took.Round(100*time.Millisecond))
	if len(attempts) != 0 || model.n.Load() != 3 {
		t.Errorf("the text that came back is charged with %v, want no attempt and three calls", attempts)
	}
}

type probeOutage struct {
	upkeep.Leases
	reads, renewals atomic.Bool
	hangs           atomic.Bool
	failed          atomic.Int32
}

var errProbe = errors.New("the probe fails this statement")

type probeRow struct{}

func (probeRow) Scan(...any) error { return errProbe }

func (o *probeOutage) fails(ctx context.Context, read bool) bool {
	if read && o.hangs.Load() {
		<-ctx.Done()
	}
	if (read && o.reads.Load()) || (!read && o.renewals.Load()) {
		o.failed.Add(1)
		return true
	}
	return false
}

func (o *probeOutage) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if o.fails(ctx, true) {
		return nil, errProbe
	}
	return o.Leases.BeginTx(ctx, options)
}

func (o *probeOutage) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if o.fails(ctx, bytes.Contains([]byte(sql), []byte("from embedder_active"))) {
		return probeRow{}
	}
	return o.Leases.QueryRow(ctx, sql, args...)
}

func (o *probeOutage) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if o.fails(ctx, false) {
		return pgconn.CommandTag{}, errProbe
	}
	return o.Leases.Exec(ctx, sql, args...)
}

func TestProbeAtMostOneOfTwoHoldersStores(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"while the second calls", "after the second stored", "both at once"} {
		t.Run("nothing answers, the first ends "+when, func(t *testing.T) {
			t.Parallel()
			db := probeIssue(t)
			inFlight, finish := make(chan struct{}, 9), make(chan struct{})
			release := sync.OnceFunc(func() { close(finish) })
			defer release()
			a := &probeModel{call: func(int, string) ([][]float32, error) {
				inFlight <- struct{}{}
				<-finish
				return probeVector(1), nil
			}}
			outage := &probeOutage{Leases: storetest.RawLeases(t, db.Pool)}
			probeRun(t, Deps{Store: db, Embedder: a, Leases: outage})
			testwait.Receive(t, "the first holder's call", inFlight)
			first := probeHolder(t, db)
			b := &probeModel{call: func(int, string) ([][]float32, error) {
				if when != "after the second stored" {
					release()
				}
				if when == "while the second calls" {
					time.Sleep(2 * time.Second)
				}
				return probeVector(2), nil
			}}
			outage.reads.Store(true)
			outage.renewals.Store(true)
			start := time.Now()
			probeRun(t, Deps{Store: db, Embedder: b, Leases: storetest.RawLeases(t, db.Pool)})
			probeUntil(t, "the second process to store", 50*time.Second, func() bool { return pendingCount(t, db) == 0 })
			took := time.Since(start)
			release()
			time.Sleep(3 * time.Second)
			n, by := probeStores(t, db)
			t.Logf("PROBE first=%v now=%v after %s, failed reads %d, calls a=%d b=%d, stores=%d by=%v, attempts=%v",
				first, probeHolder(t, db), took.Round(100*time.Millisecond), outage.failed.Load(), a.n.Load(), b.n.Load(), n, by, probeAttempts(t, db))
			if n != 1 || by != 2 || probeHolder(t, db) == first || a.n.Load() != 1 || b.n.Load() != 1 || took < 8*time.Second {
				t.Error("want one store, by the second process, after the first one's hold ran out")
			}
		})
	}
	for _, answer := range []string{"a vector", "a failure"} {
		t.Run("the outage is over when the first answers with "+answer+", and the second still waits", func(t *testing.T) {
			t.Parallel()
			db := probeIssue(t)
			aIn, aOut, bIn, bOut := make(chan struct{}, 9), make(chan struct{}), make(chan struct{}, 9), make(chan struct{})
			releaseA, releaseB := sync.OnceFunc(func() { close(aOut) }), sync.OnceFunc(func() { close(bOut) })
			defer releaseB()
			defer releaseA()
			a := &probeModel{call: func(int, string) ([][]float32, error) {
				aIn <- struct{}{}
				<-aOut
				if answer == "a failure" {
					return nil, errProbe
				}
				return probeVector(1), nil
			}}
			outage := &probeOutage{Leases: storetest.RawLeases(t, db.Pool)}
			probeRun(t, Deps{Store: db, Embedder: a, Leases: outage})
			testwait.Receive(t, "the first holder's call", aIn)
			first := probeHolder(t, db)
			outage.reads.Store(true)
			outage.renewals.Store(true)
			b := &probeModel{call: func(int, string) ([][]float32, error) {
				bIn <- struct{}{}
				<-bOut
				return probeVector(2), nil
			}}
			probeRun(t, Deps{Store: db, Embedder: b, Leases: storetest.RawLeases(t, db.Pool)})
			select {
			case <-bIn:
			case <-time.After(50 * time.Second):
				t.Fatal("the second process did not ask within 50s")
			}
			second, before := probeHolder(t, db), fmt.Sprint(probeAttempts(t, db))
			outage.reads.Store(false)
			outage.renewals.Store(false)
			time.Sleep(time.Second)
			releaseA()
			time.Sleep(3 * time.Second)
			early, by := probeStores(t, db)
			after, queued, holder := fmt.Sprint(probeAttempts(t, db)), pendingCount(t, db), probeHolder(t, db)
			releaseB()
			probeUntil(t, "the second process to store", 20*time.Second, func() bool { return pendingCount(t, db) == 0 })
			n, last := probeStores(t, db)
			t.Logf("PROBE late answer %s: stores %d by=%v, attempts %s then %s, queued %d; at the end stores=%d by=%v, calls a=%d b=%d", answer, early, by, before, after, queued, n, last, a.n.Load(), b.n.Load())
			if second == first || holder != second || early != 0 || after != before || queued != 1 || n != 1 || last != 2 || a.n.Load() != 1 || b.n.Load() != 1 {
				t.Error("want nothing of the first process's late answer, and one store by the second")
			}
		})
	}
	t.Run("only the checks fail, for longer than the hold", func(t *testing.T) {
		t.Parallel()
		db := probeIssue(t)
		inFlight, finish := make(chan struct{}, 9), make(chan struct{})
		release := sync.OnceFunc(func() { close(finish) })
		defer release()
		a := &probeModel{call: func(int, string) ([][]float32, error) {
			inFlight <- struct{}{}
			<-finish
			return probeVector(1), nil
		}}
		outage := &probeOutage{Leases: storetest.RawLeases(t, db.Pool)}
		probeRun(t, Deps{Store: db, Embedder: a, Leases: outage})
		testwait.Receive(t, "the first holder's call", inFlight)
		first := probeHolder(t, db)
		b := &probeModel{call: func(int, string) ([][]float32, error) { return probeVector(2), nil }}
		probeRun(t, Deps{Store: db, Embedder: b, Leases: storetest.RawLeases(t, db.Pool)})
		outage.reads.Store(true)
		time.Sleep(20 * time.Second)
		still, reads := probeHolder(t, db), outage.failed.Load()
		release()
		probeUntil(t, "the second process to store the text", 20*time.Second, func() bool { return pendingCount(t, db) == 0 })
		second := probeHolder(t, db)
		time.Sleep(3 * time.Second)
		during := probeHolder(t, db)
		outage.reads.Store(false)
		time.Sleep(3 * time.Second)
		n, by := probeStores(t, db)
		t.Logf("PROBE the first held while its call ran %t, failed reads %d, then %d, calls a=%d b=%d, stores=%d by=%v", still == first, reads, outage.failed.Load(), a.n.Load(), b.n.Load(), n, by)
		if reads < 12 || reads > 18 {
			t.Errorf("the first process gave up after %d failed checks, want about 15, one each second", reads)
		}
		if n != 1 || by != 2 || a.n.Load() != 1 || b.n.Load() != 1 || second == first || during != second || probeHolder(t, db) != second {
			t.Error("want one store, by the second process, which then keeps the queue, and nothing of the first process's late answer")
		}
	})
	t.Run("the gate goes off while its reads fail", func(t *testing.T) {
		t.Parallel()
		db := probeIssue(t)
		inFlight, finish := make(chan struct{}, 9), make(chan struct{})
		release := sync.OnceFunc(func() { close(finish) })
		defer release()
		a := &probeModel{call: func(int, string) ([][]float32, error) {
			inFlight <- struct{}{}
			<-finish
			return probeVector(1), nil
		}}
		outage := &probeOutage{Leases: storetest.RawLeases(t, db.Pool)}
		probeRun(t, Deps{Store: db, Embedder: a, Leases: outage})
		testwait.Receive(t, "the first holder's call", inFlight)
		outage.reads.Store(true)
		mustExec(t, db.Pool, `update search_upkeep_state set marking = false, activated_at = null where id`)
		release()
		time.Sleep(3 * retryInterval)
		n, _ := probeStores(t, db)
		during := a.n.Load()
		held := probeHolder(t, db) != uuid.Nil
		outage.reads.Store(false)
		took := probeUntil(t, "the hold to end once the gate can be read", 10*time.Second, func() bool { return probeHolder(t, db) == uuid.Nil })
		t.Logf("PROBE stores=%d calls=%d held through the outage %t, given up %s after it, attempts=%v", n, during, held, took.Round(100*time.Millisecond), probeAttempts(t, db))
		var queued int
		if err := db.Pool.QueryRow(t.Context(), `select count(*) from embedding_queue`).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if n != 0 || during != 1 || queued != 1 {
			t.Error("want no store, no further call and the text still queued after the gate went off")
		}
	})
}
