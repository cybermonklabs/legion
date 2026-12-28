//go:build unix

package privacyanswer

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

type guardRig struct {
	db     *store.Store
	client *envoybus.PrivacyAnswer
	url    string
	server *testnats.Server
	js     nats.JetStreamContext
	kv     nats.KeyValue
	fake   *clocktest.Fake
	guard  Guard
}

func newGuardRig(t *testing.T) *guardRig {
	t.Helper()
	server, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	client := connectPrivacyAnswer(t, uri, "")
	kv := testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bus.PrivacyAnswerBucket, Storage: nats.MemoryStorage})
	fake := clocktest.New(time.Now())
	db := storetest.Open(t)
	storetest.TurnRowSecurityOn(t, db)
	_, err = db.Pool.Exec(t.Context(), `insert into projects(key, name, default_assignee) values ('FIRST', 'First', 'alice'), ('SECOND', 'Second', 'alice')`)
	require.NoError(t, err)
	return &guardRig{db: db, client: client, url: uri, server: server, js: js, kv: kv, fake: fake, guard: Guard{Client: client, Clock: clocktest.TimeoutsAtGiveUp(t, fake)}}
}

func (r *guardRig) anotherServer(t *testing.T) *Guard {
	t.Helper()
	return &Guard{Client: connectPrivacyAnswer(t, r.url, ""), Clock: clocktest.TimeoutsAtGiveUp(t, r.fake)}
}

func connectPrivacyAnswer(t *testing.T, uri, seed string) *envoybus.PrivacyAnswer {
	t.Helper()
	client, err := envoybus.ConnectPrivacyAnswer(t.Name(), []string{uri}, testnats.SeedOnly(seed))
	require.NoError(t, err)
	t.Cleanup(func() { testwait.Returns(t, "the privacy-answer connection to close", client.Close) })
	testwait.Eventually(t, "the privacy-answer connection to connect", client.Connected)
	return client
}

func beginGuardTx(t *testing.T, db *store.Store) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.Begin(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func answerOf(t *testing.T, client *envoybus.PrivacyAnswer, value string) uint64 {
	t.Helper()
	answer, err := client.Read(testwait.Context(t))
	require.NoError(t, err)
	require.Equal(t, envoybus.PrivacyAnswerPut, answer.Kind)
	require.Equal(t, value, string(answer.Value))
	return answer.Revision
}

func runGuardCall(call func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- call() }()
	return done
}

func TestTwoRestrictionsEachPublishAndOnlyTheFirstWaitsAcrossDispatchProcesses(t *testing.T) {
	r := newGuardRig(t)
	require.NoError(t, r.guard.Check(t.Context(), r.db))
	opened := answerOf(t, r.client, bus.PrivacyAnswerOpen)
	first := beginGuardTx(t, r.db)
	firstDone := runGuardCall(func() error { return r.guard.Restrict(t.Context(), first) })
	r.fake.AwaitArmedAt(t, "the first restriction to wait", r.fake.Now().Add(35*time.Second))
	firstRevision := answerOf(t, r.client, bus.PrivacyAnswerRestricted)
	require.Greater(t, firstRevision, opened)

	otherGuard := r.anotherServer(t)
	other := otherGuard.Client
	second := beginGuardTx(t, r.db)
	secondDone := runGuardCall(func() error { return otherGuard.Restrict(t.Context(), second) })
	if err, early := storetest.WaitForQueuedBehindBackend(t, r.db, first.Conn().PgConn().PID(), second.Conn().PgConn().PID(), secondDone); early {
		t.Fatalf("the second restriction bypassed the first transaction's lock: %v", err)
	}
	require.NoError(t, otherGuard.Check(t.Context(), r.db))
	require.Equal(t, firstRevision, answerOf(t, r.client, bus.PrivacyAnswerRestricted))
	r.fake.Advance(34 * time.Second)
	select {
	case err := <-firstDone:
		t.Fatalf("restriction returned before 35 seconds: %v", err)
	default:
	}
	r.fake.Advance(time.Second)
	require.NoError(t, testwait.Receive(t, "the first guard to finish", firstDone))
	_, err := first.Exec(t.Context(), `update projects set visibility = 'private' where key = 'FIRST'`)
	require.NoError(t, err)
	require.NoError(t, first.Commit(t.Context()))
	require.NoError(t, testwait.Receive(t, "the second guard to finish with no wait of its own", secondDone))
	secondRevision := answerOf(t, other, bus.PrivacyAnswerRestricted)
	require.Greater(t, secondRevision, firstRevision)
	require.NoError(t, otherGuard.Check(t.Context(), r.db))
	require.Greater(t, answerOf(t, other, bus.PrivacyAnswerRestricted), secondRevision)
	_, err = second.Exec(t.Context(), `update projects set visibility = 'private' where key = 'SECOND'`)
	require.NoError(t, err)
	require.NoError(t, second.Commit(t.Context()))
}

//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestThePrivacyAnswerLockWaitsPastTheRolesDefault(t *testing.T) {
	r := newGuardRig(t)
	r.fake.MoveAtEachArm(t)
	storetest.RequireLockWaitsPastTheRolesDefault(t, r.db, []storetest.LockWait{{
		Name: "a restriction behind a holder that stores open (Guard.Restrict)",
		Hold: func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(`+lockKey+`)`); err != nil {
				return err
			}
			_, err := r.kv.Put(bus.PrivacyAnswerKey, []byte(bus.PrivacyAnswerOpen))
			return err
		},
		Wait: r.guard.Restrict,
	}})
	answerOf(t, r.client, bus.PrivacyAnswerRestricted)
}

func TestOpenCheckRereadsDatabaseAfterHubRevisionOnSameConnection(t *testing.T) {
	r := newGuardRig(t)
	_, err := r.kv.Put(bus.PrivacyAnswerKey, []byte(bus.PrivacyAnswerRestricted))
	require.NoError(t, err)
	gate := storetest.NewStatementGate()
	var reads atomic.Int32
	reached, release := make(chan *pgx.Conn, 1), make(chan struct{})
	defer close(release)
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, RequiredSQL) && reads.Add(1) == 2
	}, func(ctx context.Context, conn *pgx.Conn) {
		reached <- conn
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	checked := &store.Store{Pool: storetest.Traced(t, r.db.Pool, gate, nil)}
	done := runGuardCall(func() error { return r.guard.Check(t.Context(), checked) })
	conn := testwait.Receive(t, "the separate database read after the hub revision", reached)
	require.Equal(t, byte('T'), conn.PgConn().TxStatus(), "the final database read must remain on the lock-holding transaction connection")
	var owns bool
	err = r.db.Pool.QueryRow(t.Context(), `select exists(select 1 from pg_locks where pid = $1 and locktype = 'advisory' and granted)`, conn.PgConn().PID()).Scan(&owns)
	require.NoError(t, err)
	require.True(t, owns)
	_, err = r.db.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'FIRST'`)
	require.NoError(t, err)
	release <- struct{}{}
	require.NoError(t, testwait.Receive(t, "the check to retain restriction after a new database snapshot", done))
	answerOf(t, r.client, bus.PrivacyAnswerRestricted)
}

func TestOpenCheckCASCannotReplaceLaterRestrictedWrite(t *testing.T) {
	r := newGuardRig(t)
	_, err := r.kv.Put(bus.PrivacyAnswerKey, []byte(bus.PrivacyAnswerRestricted))
	require.NoError(t, err)
	gate := storetest.NewStatementGate()
	var reads atomic.Int32
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, RequiredSQL) && reads.Add(1) == 2
	}, func(ctx context.Context, _ *pgx.Conn) {
		_, err := r.client.Write(ctx, bus.PrivacyAnswerRestricted, nil)
		require.NoError(t, err)
	})
	checked := &store.Store{Pool: storetest.Traced(t, r.db.Pool, gate, nil)}
	require.NoError(t, r.guard.Check(t.Context(), checked))
	answerOf(t, r.client, bus.PrivacyAnswerRestricted)
}

// checkHeldUnderItsLock starts a check of guard and holds it once it has its lock and has read the answer's revision. It
// answers the backend that holds the lock.
func checkHeldUnderItsLock(t *testing.T, db *store.Store, guard *Guard, release <-chan struct{}) (pid uint32, done <-chan error) {
	t.Helper()
	gate := storetest.NewStatementGate()
	reached := make(chan uint32, 1)
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "pg_catalog.pg_locks")
	}, func(ctx context.Context, conn *pgx.Conn) {
		reached <- conn.PgConn().PID()
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	held := &store.Store{Pool: storetest.Traced(t, db.Pool, gate, nil)}
	done = runGuardCall(func() error { return guard.Check(t.Context(), held) })
	return testwait.Receive(t, "the check to hold its lock", reached), done
}

func TestTwoChecksAtOnceLeaveOpenStored(t *testing.T) {
	r := newGuardRig(t)
	require.NoError(t, r.guard.Check(t.Context(), r.db))
	stored := answerOf(t, r.client, bus.PrivacyAnswerOpen)
	release := make(chan struct{})
	var checks []<-chan error
	servers := []*Guard{r.anotherServer(t), r.anotherServer(t)}
	for _, server := range servers {
		_, done := checkHeldUnderItsLock(t, r.db, server, release)
		checks = append(checks, done)
	}
	close(release)
	for i, done := range checks {
		require.NoError(t, testwait.Receive(t, "both checks to end", done))
		require.True(t, servers[i].HeldOpen())
	}
	require.Equal(t, stored+1, answerOf(t, r.client, bus.PrivacyAnswerOpen), "the check that stores second leaves the first one's answer")
}

func TestARestrictionOutlastsTheAnswersOfChecksThatShareTheirLock(t *testing.T) {
	r := newGuardRig(t)
	began := r.fake.Now()
	first, second := r.anotherServer(t), r.anotherServer(t)
	release := make(chan struct{})
	holder, checked := checkHeldUnderItsLock(t, r.db, first, release)
	require.NoError(t, second.Check(t.Context(), r.db))
	require.True(t, second.HeldOpen(), "a check beside another one opens its own answer")

	tx := beginGuardTx(t, r.db)
	restricted := runGuardCall(func() error { return r.guard.Restrict(t.Context(), tx) })
	if err, early := storetest.WaitForQueuedBehindBackend(t, r.db, holder, tx.Conn().PgConn().PID(), restricted); early {
		t.Fatalf("the restriction passed a check that holds the lock: %v", err)
	}
	r.fake.Advance(RefreshEvery)
	require.NoError(t, second.Check(t.Context(), r.db), "a check behind the waiting restriction")
	close(release)
	require.NoError(t, testwait.Receive(t, "the held check to end", checked))
	r.fake.AwaitArmedAt(t, "the restriction to wait", r.fake.Now().Add(RestrictWait))
	for range int(RestrictWait / RefreshEvery) {
		for _, server := range []*Guard{first, second} {
			require.NoError(t, server.Check(t.Context(), r.db))
			require.Equal(t, r.fake.Now().Sub(began) < ListenerLifetime, server.HeldOpen(), "no check renews its answer once a restriction asks for the lock")
		}
		r.fake.Advance(RefreshEvery)
	}
	require.NoError(t, testwait.Receive(t, "the restriction to finish its wait", restricted))
	for _, server := range []*Guard{first, second} {
		require.NoError(t, server.Check(t.Context(), r.db))
		require.False(t, server.HeldOpen(), "the restriction may commit now, so no server may still hold the answer open")
	}
	answerOf(t, r.client, bus.PrivacyAnswerRestricted)
}

func TestAnOpenCheckHoldsItsAnswerForOneListenerLifetimeFromItsStart(t *testing.T) {
	r := newGuardRig(t)
	var ended atomic.Int32
	r.guard.OnRestricted(func() { ended.Add(1) })
	require.False(t, r.guard.HeldOpen(), "no check has stored open yet")

	gate := storetest.NewStatementGate()
	reached, release := make(chan struct{}), make(chan struct{})
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "pg_try_advisory_xact_lock")
	}, func(ctx context.Context, _ *pgx.Conn) {
		close(reached)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	slow := &store.Store{Pool: storetest.Traced(t, r.db.Pool, gate, nil)}
	done := runGuardCall(func() error { return r.guard.Check(t.Context(), slow) })
	testwait.Receive(t, "the slow check to reach its lock", reached)
	const took = 10 * time.Second
	r.fake.Advance(took)
	close(release)
	require.NoError(t, testwait.Receive(t, "the slow check to store open", done))
	answerOf(t, r.client, bus.PrivacyAnswerOpen)
	r.fake.Advance(ListenerLifetime - took - time.Nanosecond)
	require.True(t, r.guard.HeldOpen())

	holder := beginGuardTx(t, r.db)
	require.NoError(t, store.ExecLockWait(t.Context(), holder, `select pg_advisory_xact_lock(`+lockKey+`)`))
	require.NoError(t, r.guard.Check(t.Context(), r.db), "a check that does not get the lock")
	stopped, stop := context.WithCancel(t.Context())
	stop()
	require.Error(t, r.guard.Check(stopped, r.db))
	r.fake.Advance(time.Nanosecond)
	require.False(t, r.guard.HeldOpen(), "neither a check without the lock nor a failed one renews the answer")
	require.Zero(t, ended.Load(), "an answer that expires is no restriction")
}

func TestARestrictionEndsTheAnswerHeldOpenAtOnce(t *testing.T) {
	r := newGuardRig(t)
	var ended atomic.Int32
	r.guard.OnRestricted(func() { ended.Add(1) })
	require.NoError(t, r.guard.Check(t.Context(), r.db))
	require.True(t, r.guard.HeldOpen())
	_, err := r.db.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'FIRST'`)
	require.NoError(t, err)
	for range 2 {
		require.NoError(t, r.guard.Check(t.Context(), r.db))
		require.False(t, r.guard.HeldOpen())
		require.EqualValues(t, 1, ended.Load(), "only the check that ends a held answer tells of it")
	}

	_, err = r.db.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key = 'FIRST'`)
	require.NoError(t, err)
	require.NoError(t, r.guard.Check(t.Context(), r.db))
	require.True(t, r.guard.HeldOpen())
	tx := beginGuardTx(t, r.db)
	done := runGuardCall(func() error { return r.guard.Restrict(t.Context(), tx) })
	r.fake.AwaitArmedAt(t, "the restriction to wait", r.fake.Now().Add(RestrictWait))
	require.False(t, r.guard.HeldOpen())
	require.EqualValues(t, 2, ended.Load())
	r.fake.Advance(RestrictWait)
	require.NoError(t, testwait.Receive(t, "the restriction to finish its wait", done))
}

func TestARestrictionWaitsUnlessOneStandsAlready(t *testing.T) {
	const private = `update projects set visibility = 'private' where key = 'FIRST'`
	for _, stands := range []struct {
		name, sql string
		isolation pgx.TxIsoLevel
		waits     bool
	}{
		{"a private project", private, pgx.ReadCommitted, false},
		{"a limited person", `insert into people(email, member_kind) values ('limited@example.com', 'restricted')`, pgx.ReadCommitted, false},
		{"a private project, read through a snapshot", private, pgx.RepeatableRead, true},
		{"a project in preparation", `insert into project_privacy_preparations(project_key, revision, state, asked_by, asked_at) values ('FIRST', 1, 'preparing', 'alice', now())`, pgx.ReadCommitted, true},
	} {
		t.Run(stands.name, func(t *testing.T) {
			r := newGuardRig(t)
			_, err := r.db.Pool.Exec(t.Context(), stands.sql)
			require.NoError(t, err)
			tx, err := r.db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: stands.isolation})
			require.NoError(t, err)
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			done := runGuardCall(func() error { return r.guard.Restrict(t.Context(), tx) })
			if stands.waits {
				r.fake.AwaitArmedAt(t, "the restriction to wait", r.fake.Now().Add(RestrictWait))
				r.fake.Advance(RestrictWait)
			}
			require.NoError(t, testwait.Receive(t, "the restriction to finish", done))
			answerOf(t, r.client, bus.PrivacyAnswerRestricted)
		})
	}
}

func TestNoSocketKeepsAnOpenAnswerWhenARestrictionCommits(t *testing.T) {
	for _, row := range []struct {
		name        string
		hasDatabase bool
	}{{"a process with its database", true}, {"a process that only the hub answers", false}} {
		t.Run(row.name, func(t *testing.T) {
			r := newGuardRig(t)
			require.NoError(t, r.guard.Check(t.Context(), r.db), "store the open answer")
			sockets := r.anotherServer(t)
			reads := r.db
			if !row.hasDatabase {
				reads = unansweringStore(t, r.db)
			}
			check := func() {
				t.Helper()
				if err := sockets.Check(t.Context(), reads); (err == nil) != row.hasDatabase {
					t.Fatalf("the check of %s answered %v", row.name, err)
				}
			}
			check()
			require.True(t, sockets.HeldOpen(), "the other process has just renewed its answer")
			tx := beginGuardTx(t, r.db)
			done := runGuardCall(func() error { return r.guard.Restrict(t.Context(), tx) })
			r.fake.AwaitArmedAt(t, "the restriction to wait", r.fake.Now().Add(RestrictWait))
			check()
			require.True(t, sockets.HeldOpen(), "nothing has told the other process")
			r.fake.Advance(RestrictWait)
			require.NoError(t, testwait.Receive(t, "the restriction to finish its wait", done))
			check()
			require.False(t, sockets.HeldOpen(), "the restriction may commit now, so no process may still hold the answer open")
		})
	}
}

// unansweringStore is db with no way to its database.
func unansweringStore(t *testing.T, db *store.Store) *store.Store {
	t.Helper()
	pool := storetest.Traced(t, db.Pool, storetest.NewStatementGate(), nil)
	pool.Close()
	return &store.Store{Pool: pool}
}

func TestRestrictionRefusesCancellationAndLostTransaction(t *testing.T) {
	for _, failure := range []string{"cancel", "rollback", "terminate"} {
		t.Run(failure, func(t *testing.T) {
			r := newGuardRig(t)
			tx := beginGuardTx(t, r.db)
			pid := tx.Conn().PgConn().PID()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := runGuardCall(func() error { return r.guard.Restrict(ctx, tx) })
			r.fake.AwaitArmedAt(t, "the restriction to publish and wait", r.fake.Now().Add(35*time.Second))
			answerOf(t, r.client, bus.PrivacyAnswerRestricted)
			switch failure {
			case "cancel":
				cancel()
			case "rollback":
				_, err := tx.Conn().Exec(t.Context(), "rollback")
				require.NoError(t, err)
			case "terminate":
				var terminated bool
				err := r.db.Pool.QueryRow(t.Context(), `select pg_terminate_backend($1)`, pid).Scan(&terminated)
				require.NoError(t, err)
				require.True(t, terminated)
			}
			if failure != "cancel" {
				r.fake.Advance(35 * time.Second)
			}
			err := testwait.Receive(t, "the failed guard to refuse", done)
			require.Error(t, err)
			if failure == "cancel" {
				require.ErrorIs(t, err, context.Canceled)
			}
			if failure == "terminate" {
				_, err := tx.Exec(t.Context(), `update projects set visibility = 'private' where key = 'FIRST'`)
				require.Error(t, err)
			}
			_ = tx.Rollback(context.Background())
			require.NoError(t, r.guard.Check(t.Context(), r.db))
			answerOf(t, r.client, bus.PrivacyAnswerOpen)
		})
	}
}

func TestMissingBucketAndWriteGrantRefuseRestriction(t *testing.T) {
	for _, missing := range []string{"bucket", "write grant"} {
		t.Run(missing, func(t *testing.T) {
			r := newGuardRig(t)
			_, err := r.db.Pool.Exec(t.Context(), `insert into people(email, member_kind) values ('reader@example.com', 'full')`)
			require.NoError(t, err)
			if missing == "bucket" {
				require.NoError(t, r.js.DeleteKeyValue(bus.PrivacyAnswerBucket))
			} else {
				seed, public := testnats.User(t)
				server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
					Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: []string{"$KV." + bus.PrivacyAnswerBucket + "." + bus.PrivacyAnswerKey}},
					Subscribe: testnats.GrantRules{Allow: []string{">"}},
				}})
				admin := testnats.Connect(t, server.AdminURL)
				t.Cleanup(admin.Close)
				adminJS, err := admin.JetStream(testnats.MaxWait(t))
				require.NoError(t, err)
				_, err = adminJS.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
				require.NoError(t, err)
				testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: bus.PrivacyAnswerBucket, Storage: nats.MemoryStorage})
				r.guard.Client = connectPrivacyAnswer(t, server.URL(), seed)
			}
			for _, setter := range []string{"project", "member"} {
				tx := beginGuardTx(t, r.db)
				if setter == "project" {
					_, _, err := access.SetVisibility(testwait.Context(t), tx, events.NewBroker(), "FIRST", model.ProjectPrivate, model.BrowserActor("alice"), r.guard.Restrict)
					require.Error(t, err)
				} else {
					_, err := access.SetMemberKind(testwait.Context(t), tx, "reader@example.com", model.MemberRestricted, r.guard.Restrict)
					require.Error(t, err)
				}
				require.NoError(t, tx.Commit(t.Context()))
			}
			require.Empty(t, r.fake.Armed(), "a refused write must never start the restriction wait")
			var private bool
			require.NoError(t, r.db.Pool.QueryRow(t.Context(), `select visibility = 'private' from projects where key = 'FIRST'`).Scan(&private))
			require.False(t, private)
			var restricted bool
			require.NoError(t, r.db.Pool.QueryRow(t.Context(), `select member_kind = 'restricted' from people where email = 'reader@example.com'`).Scan(&restricted))
			require.False(t, restricted)
		})
	}
}

func TestAGuardWithoutNATSAnswersForItsSocketsFromTheDatabase(t *testing.T) {
	r := newGuardRig(t)
	guard := Guard{Clock: r.fake}
	ended := 0
	guard.OnRestricted(func() { ended++ })
	require.NoError(t, guard.Check(t.Context(), r.db))
	require.True(t, guard.HeldOpen())
	_, err := r.db.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'FIRST'`)
	require.NoError(t, err)
	require.NoError(t, guard.Check(t.Context(), r.db))
	require.False(t, guard.HeldOpen())
	require.Equal(t, 1, ended)
	require.Error(t, guard.Restrict(t.Context(), beginGuardTx(t, r.db)), "no listener would hear of the restriction")
	_, err = r.kv.Get(bus.PrivacyAnswerKey)
	require.ErrorIs(t, err, nats.ErrKeyNotFound)
}

func TestCheckReturnsWithoutHubAndRunChecksOnlyAtTicks(t *testing.T) {
	r := newGuardRig(t)
	disconnected := connectPrivacyAnswer(t, r.url, "")
	disconnected.Close()
	unavailable := Guard{Client: disconnected, Clock: r.fake}
	require.Error(t, unavailable.Check(t.Context(), r.db))
	require.True(t, unavailable.HeldOpen(), "the database alone says that nothing is restricted")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); r.guard.Run(ctx, r.db) }()
	r.fake.AwaitArmedAt(t, "the first refresh tick", r.fake.Now().Add(5*time.Second))
	_, err := r.kv.Get(bus.PrivacyAnswerKey)
	require.ErrorIs(t, err, nats.ErrKeyNotFound)
	r.fake.Advance(5 * time.Second)
	testwait.Until(t, "the periodic check to store open", func() (error, bool) {
		entry, err := r.kv.Get(bus.PrivacyAnswerKey)
		return err, err == nil && string(entry.Value()) == bus.PrivacyAnswerOpen
	})
	cancel()
	testwait.Receive(t, "the periodic guard to end on cancellation", done)
}
