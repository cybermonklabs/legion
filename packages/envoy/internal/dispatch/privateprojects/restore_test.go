//go:build unix

package privateprojects

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

const (
	owner       = "olga@example.com"
	firstAdmin  = "ada@example.com"
	secondAdmin = "bea@example.com"
	member      = "mia@example.com"

	restoredLine = "dispatch: restored a private project in the database"
	unownedLine  = "dispatch: a private project is missing from the database, and no administrator who has signed in can own it"
	foreignLine  = "dispatch: the private-projects bucket held an entry that Dispatch did not write"
)

func newPublicRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, dispatchAnswer())
	r.fillPublic(t)
	return r
}

func (r *rig) fillPublic(t *testing.T) {
	t.Helper()
	r.provision(t)
	r.exec(t, `delete from projects`)
	r.exec(t, `insert into people (email, member_kind) values
		('olga@example.com', 'full'), ('ada@example.com', 'full'), ('bea@example.com', 'full'), ('mia@example.com', 'full')`)
	r.create(t, "PUB", owner)
	r.create(t, "ONE", owner)
}

func (r *rig) create(t *testing.T, key, by string) {
	t.Helper()
	r.exec(t, fmt.Sprintf(`insert into projects (key, name, default_assignee) values ('%s', '%s', '%s')`, key, key, by))
}

func (r *rig) backup(t *testing.T) (database string) {
	t.Helper()
	r.database.Pool.Close()
	source := r.database.Pool.Config().ConnString()
	require.NoError(t, storetest.WaitForNoClientSessions(t, source))
	copied, err := pgconn.ParseConfig(storetest.CopyOf(t, source))
	require.NoError(t, err)
	r.database = storetest.SecondProcess(t, r.database)
	return copied.Database
}

func (r *rig) restore(t *testing.T, backup string) {
	t.Helper()
	r.database = storetest.Reopened(t, r.database, func(config *pgxpool.Config) { config.ConnConfig.Database = backup })
}

func (r *rig) setVisibility(t *testing.T, key, visibility string) {
	t.Helper()
	require.NoError(t, switchTo(t.Context(), r.database, key, visibility))
}

func switchTo(ctx context.Context, database *store.Store, key string, visibilities ...string) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, visibility := range visibilities {
			if _, _, err := access.SetVisibility(ctx, tx, events.NewBroker(), key, visibility, model.Actor{Kind: "user", ID: owner}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *rig) addRow(t *testing.T, key, state string) {
	t.Helper()
	r.exec(t, fmt.Sprintf(`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		values ('%s', (extract(epoch from clock_timestamp()) * 1000000)::bigint, '%s', '%s', now())`, key, state, owner))
}

func (r *rig) restarted(t *testing.T) *Writer {
	t.Helper()
	logs := &logtest.Buffer{}
	t.Cleanup(func() { t.Log("the pass logged:\n" + logs.String()) })
	r.logs = logs
	return r.process(t, logs)
}

func (r *rig) process(t *testing.T, logs *logtest.Buffer) *Writer {
	t.Helper()
	writer := r.writer(Interval, nil)
	writer.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	writer.lockWait = time.Minute
	return writer
}

func (r *rig) visibility(t *testing.T, key string) string {
	t.Helper()
	var visibility string
	require.NoError(t, r.database.Pool.QueryRow(t.Context(),
		`select coalesce((select visibility from projects where key = $1), 'no project')`, key).Scan(&visibility))
	return visibility
}

func (r *rig) value(t *testing.T, key string) string {
	t.Helper()
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	entry, err := kv.Get(key)
	require.NoError(t, err)
	return string(entry.Value())
}

func (r *rig) newestRow(t *testing.T, key string) string {
	t.Helper()
	var row string
	require.NoError(t, r.database.Pool.QueryRow(t.Context(),
		`select coalesce((select revision || ' ' || state from project_privacy_preparations
			where project_key = $1 order by revision desc limit 1), 'no row')`, key).Scan(&row))
	return row
}

func (r *rig) dispatchEvents(t *testing.T, key string) []string {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(), `
		select type || ' ' || (payload->>'visibility') from events
		where project_key = $1 and actor->>'kind' = 'system' order by id`, key)
	require.NoError(t, err)
	types, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return types
}

func (r *rig) alerts(t *testing.T) []string {
	t.Helper()
	return alertsIn(t, r.logs)
}

func alertsIn(t *testing.T, logs *logtest.Buffer) []string {
	t.Helper()
	alerts := []string{}
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["level"] == slog.LevelInfo.String() {
			continue
		}
		alerts = append(alerts, fmt.Sprint(line["msg"], ": ", line["project"]))
	}
	return alerts
}

func (r *rig) requireRestoredOnce(t *testing.T) {
	t.Helper()
	require.Equal(t, "private", r.visibility(t, "ONE"))
	r.requireKeys(t, "ONE")
	require.Equal(t, []string{restoredLine + ": ONE"}, r.alerts(t))
	require.Equal(t, []string{"project.access_changed private"}, r.dispatchEvents(t, "ONE"))
}

func (r *rig) requireKeys(t *testing.T, want ...string) {
	t.Helper()
	keys, ok := r.keys(t)
	require.True(t, ok)
	require.Equal(t, append([]string{}, want...), keys)
}

func (r *rig) requireFivePassesChangeNothing(t *testing.T, writer *Writer) {
	t.Helper()
	before, alerts, stored := r.everything(t), len(r.alerts(t)), r.dispatchEvents(t, "ONE")
	for range 5 {
		writer.pass(t.Context())
	}
	require.Equal(t, before, r.everything(t))
	require.Len(t, r.alerts(t), alerts)
	require.Equal(t, stored, r.dispatchEvents(t, "ONE"))
}

func (r *rig) everything(t *testing.T) []string {
	t.Helper()
	keys, ok := r.keys(t)
	require.True(t, ok)
	state := []string{r.visibility(t, "ONE"), r.newestRow(t, "ONE")}
	for _, key := range keys {
		state = append(state, key+" "+r.value(t, key))
	}
	return state
}

func TestARestoreLeavesAPrivateProjectPrivate(t *testing.T) {
	switched := func(t *testing.T, r *rig, visibilities ...string) {
		for _, visibility := range visibilities {
			r.setVisibility(t, "ONE", visibility)
			r.process(t, &logtest.Buffer{}).pass(t.Context())
		}
	}
	for _, row := range []struct {
		name          string
		before, after func(t *testing.T, r *rig)
	}{
		{"before the project turned private",
			func(*testing.T, *rig) {},
			func(t *testing.T, r *rig) { switched(t, r, "private") }},
		{"after private and public, before private again",
			func(t *testing.T, r *rig) { switched(t, r, "private", "public") },
			func(t *testing.T, r *rig) { switched(t, r, "private") }},
		{"while the switch was preparing, before its commit",
			func(t *testing.T, r *rig) {
				r.addRow(t, "ONE", "preparing")
				r.process(t, &logtest.Buffer{}).pass(t.Context())
			},
			func(t *testing.T, r *rig) {
				r.setVisibility(t, "ONE", "private")
				r.process(t, &logtest.Buffer{}).pass(t.Context())
			}},
		{"before the switch began, with the key still at preparing",
			func(*testing.T, *rig) {},
			func(t *testing.T, r *rig) {
				r.addRow(t, "ONE", "preparing")
				r.process(t, &logtest.Buffer{}).pass(t.Context())
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPublicRig(t)
			row.before(t, r)
			backup := r.backup(t)
			row.after(t, r)
			r.requireKeys(t, "ONE")
			r.restore(t, backup)
			require.Equal(t, "public", r.visibility(t, "ONE"), "control: the backup calls the project public")
			writer := r.restarted(t)
			writer.pass(t.Context())
			r.requireRestoredOnce(t)
			require.Equal(t, r.newestRow(t, "ONE"), r.value(t, "ONE"))
			r.requireFivePassesChangeNothing(t, writer)
		})
	}
}

func TestALaterBackupOfARepairedPreparationOpensNoProject(t *testing.T) {
	for _, key := range []string{"ONE", "LOST"} {
		t.Run(key, func(t *testing.T) {
			r := newPublicRig(t)
			older := r.backup(t)
			if key == "LOST" {
				r.create(t, key, owner)
			}
			r.addRow(t, key, "preparing")
			r.process(t, &logtest.Buffer{}).pass(t.Context())
			for _, backup := range []string{older, r.backup(t)} {
				r.restore(t, backup)
				r.restarted(t).pass(t.Context())
				require.Equal(t, "private", r.visibility(t, key))
				require.Equal(t, []string{restoredLine + ": " + key}, r.alerts(t))
				require.Equal(t, r.newestRow(t, key), r.value(t, key))
			}
		})
	}
}

func (r *rig) restoredBeforePrivate(t *testing.T) {
	t.Helper()
	backup := r.backup(t)
	r.setVisibility(t, "ONE", "private")
	r.process(t, &logtest.Buffer{}).pass(t.Context())
	r.requireKeys(t, "ONE")
	r.restore(t, backup)
}

type heldLock struct {
	tx      pgx.Tx
	waiting int
}

func (r *rig) hold(t *testing.T) *heldLock {
	t.Helper()
	tx, err := r.database.Pool.Begin(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	return &heldLock{tx: tx}
}

func (r *rig) holdProject(t *testing.T, key string) *heldLock {
	t.Helper()
	held := r.hold(t)
	require.NoError(t, store.LockOwner(t.Context(), held.tx, store.ProjectOwner(key)))
	return held
}

func (h *heldLock) queue(t *testing.T, r *rig, what string, act func()) (done chan struct{}) {
	t.Helper()
	h.waiting++
	done = make(chan struct{})
	go func() {
		defer close(done)
		act()
	}()
	testwait.Eventually(t, what+" to wait for the project's lock", func() bool {
		waiting, _ := storetest.OwnerLockWaiters(t, r.database)
		return waiting == h.waiting
	})
	return done
}

func (h *heldLock) release(t *testing.T, queued ...chan struct{}) {
	t.Helper()
	require.NoError(t, h.tx.Rollback(t.Context()))
	for _, done := range queued {
		storetest.AwaitStopped(t, "a write that waited for the project's lock", done)
	}
}

func (r *rig) secondWriter(t *testing.T) (*Writer, *logtest.Buffer) {
	t.Helper()
	logs := &logtest.Buffer{}
	writer := r.process(t, logs)
	writer.Bucket, writer.DB = r.connect(t, "second"), storetest.SecondProcess(t, r.database).Pool
	return writer, logs
}

func TestTwoProcessesThatReadBeforeEitherRepairsMakeOneRepair(t *testing.T) {
	r := newPublicRig(t)
	r.restoredBeforePrivate(t)
	first := r.restarted(t)
	second, secondLogs := r.secondWriter(t)
	held := r.holdProject(t, "ONE")
	a := held.queue(t, r, "the first process's repair", func() { first.pass(t.Context()) })
	b := held.queue(t, r, "the second process's repair", func() { second.pass(t.Context()) })
	held.release(t, a, b)
	r.requireRestoredOnce(t)
	require.Empty(t, alertsIn(t, secondLogs))
}

func TestARepairThatWaitsForItsProjectHoldsUpNoOther(t *testing.T) {
	r := newPublicRig(t)
	for _, key := range []string{"HELDA", "HELDB"} {
		r.create(t, key, owner)
	}
	backup := r.backup(t)
	for _, key := range []string{"HELDA", "HELDB", "ONE"} {
		r.setVisibility(t, key, "private")
	}
	r.process(t, &logtest.Buffer{}).pass(t.Context())
	r.requireKeys(t, "HELDA", "HELDB", "ONE")
	r.restore(t, backup)
	first, second := r.holdProject(t, "HELDA"), r.hold(t)
	_, err := second.tx.Exec(t.Context(), `select 1 from projects where key = 'HELDB' for update`)
	require.NoError(t, err)
	writer := r.restarted(t)
	compared := make(chan error, 1)
	writer.Compared = compared
	pass := first.queue(t, r, "the pass", func() { writer.pass(t.Context()) })
	require.Equal(t, "private", r.visibility(t, "ONE"), "a project whose lock is free waits for one that is held")
	require.Equal(t, "public", r.visibility(t, "HELDA"))
	require.Equal(t, "public", r.visibility(t, "HELDB"))
	require.Empty(t, compared, "a pass that has yet to store a repair reads as a comparison that ended")
	second.release(t)
	first.release(t, pass)
	require.Equal(t, "private", r.visibility(t, "HELDA"))
	require.Equal(t, "private", r.visibility(t, "HELDB"))
	r.requireKeys(t, "HELDA", "HELDB", "ONE")
	require.Len(t, compared, 1)
	require.NoError(t, <-compared)
}

func TestARepairWaitsForItsBusyProjectWithNoConnection(t *testing.T) {
	r := newPublicRig(t)
	r.putByHand(t, "ONE")
	writer := r.restarted(t)
	storetest.RequireWaitWithoutConnection(t, r.database, store.ProjectOwner("ONE"), "the repair of a private project", func(ctx context.Context) error {
		writer.pass(ctx)
		return nil
	})
	r.requireRestoredOnce(t)
}

func TestARepairGivesUpItsWaitInMemory(t *testing.T) {
	r := newPublicRig(t)
	r.putByHand(t, "ONE")
	holder, err := r.database.Pool.BeginInTurn(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.ProjectOwner("ONE"))
	})
	require.NoError(t, err)
	defer holder.Rollback(context.Background())
	writer := r.restarted(t)
	writer.lockWait = time.Millisecond
	compared := make(chan error, 1)
	writer.Compared = compared
	writer.pass(t.Context())
	require.True(t, writer.locked, "a pass that gave up a busy project does not follow at once")
	require.Empty(t, compared, "a pass that could not store a repair reads as a comparison that ended")
	require.Contains(t, r.logs.String(), errLocked.Error())
	require.Equal(t, "public", r.visibility(t, "ONE"))
	require.NoError(t, holder.Rollback(t.Context()))
	writer.pass(t.Context())
	r.requireRestoredAfterAFailure(t)
}

func (r *rig) requireRestoredAfterAFailure(t *testing.T) {
	t.Helper()
	require.Equal(t, "private", r.visibility(t, "ONE"))
	require.Equal(t, []string{"project.access_changed private"}, r.dispatchEvents(t, "ONE"))
}

// With the timed pass an hour away, only the pass that follows a held lock at once can repair the
// project after its release.
func TestAProjectThatStaysLockedIsRepairedSoonAfterItsRelease(t *testing.T) {
	r := newPublicRig(t)
	r.putByHand(t, "ONE")
	held := r.holdProject(t, "ONE")
	writer := r.restarted(t)
	writer.Interval, writer.lockWait = time.Hour, time.Millisecond
	compared := make(chan error, 1)
	writer.Compared = compared
	start(t, writer)
	logtest.AwaitLogged(t, r.logs, "a pass that gave up its wait for the lock", errLocked.Error())
	require.Empty(t, compared, "a pass that could not store a repair reads as a comparison that ended")
	require.Equal(t, "public", r.visibility(t, "ONE"))
	held.release(t)
	testwait.Eventually(t, "the released project to be private", func() bool { return r.visibility(t, "ONE") == "private" })
	require.NoError(t, <-compared)
}

// The alert's line is written before the repair commits, so a process that dies at the commit has
// written it.
func TestARepairThatDoesNotCommitHasWrittenItsLine(t *testing.T) {
	r := newPublicRig(t)
	r.putByHand(t, "ONE")
	r.exec(t, `create function refuse_commit() returns trigger language plpgsql as $$ begin raise exception 'refused at the commit'; end $$`)
	r.exec(t, `create constraint trigger refuse_commit after insert on project_privacy_preparations
		deferrable initially deferred for each row execute function refuse_commit()`)
	r.restarted(t).pass(t.Context())
	require.Equal(t, "public", r.visibility(t, "ONE"))
	require.Contains(t, r.alerts(t), restoredLine+": ONE")
}

// The event of a repair reaches this process's own readers once it is stored.
func TestARepairPublishesItsEvent(t *testing.T) {
	r := newPublicRig(t)
	r.putByHand(t, "ONE")
	writer := r.restarted(t)
	published, stop := writer.Events.Subscribe()
	defer stop()
	writer.pass(t.Context())
	select {
	case event := <-published:
		require.Equal(t, "project.access_changed", event.Type)
	default:
		t.Fatal("the repair published no event")
	}
}

func (r *rig) takeNoNewKey(t *testing.T) {
	t.Helper()
	stream, err := r.admin.StreamInfo("KV_" + topology.PrivateProjectsBucket)
	require.NoError(t, err)
	r.boundKeys(t, int64(stream.State.Msgs))
}

func (r *rig) boundKeys(t *testing.T, keys int64) {
	t.Helper()
	stream, err := r.admin.StreamInfo("KV_" + topology.PrivateProjectsBucket)
	require.NoError(t, err)
	stream.Config.MaxMsgs = keys
	_, err = r.admin.UpdateStream(&stream.Config)
	require.NoError(t, err)
}

func TestARefusedKeyKeepsNoOtherKeyOnTheList(t *testing.T) {
	r := newPublicRig(t)
	r.create(t, "ZED", owner)
	r.setVisibility(t, "ZED", "private")
	writer := r.restarted(t)
	writer.pass(t.Context())
	r.requireKeys(t, "ZED")
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	require.NoError(t, kv.Delete(envoybustest.PrivateProjectsSyncedKey))
	r.takeNoNewKey(t)
	r.setVisibility(t, "ONE", "private")
	r.setVisibility(t, "ZED", "public")
	writer.pass(t.Context())
	require.Contains(t, r.logs.String(), "write ONE in KV bucket", "control: the full bucket takes no key of ONE")
	r.requireKeys(t)
	_, err = kv.Get(envoybustest.PrivateProjectsSyncedKey)
	require.ErrorIs(t, err, nats.ErrKeyNotFound, "the list is marked complete without the key of a private project, so a listener that starts reads it as public")
	_, err = kv.Put(envoybustest.PrivateProjectsSyncedKey, []byte("by hand"))
	require.NoError(t, err, "control: the full bucket takes the marker")
	r.boundKeys(t, -1)
	writer.pass(t.Context())
	r.requireKeys(t, "ONE")
}

func TestARepairNeedsNoWriteToTheList(t *testing.T) {
	r := newPublicRig(t)
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	_, err = kv.Put("ONE", []byte("1 committed"))
	require.NoError(t, err)
	r.takeNoNewKey(t)
	r.setVisibility(t, "PUB", "private")
	writer := r.restarted(t)
	compared := make(chan error, 1)
	writer.Compared = compared
	writer.pass(t.Context())
	require.Equal(t, failed, writer.state, "control: the full bucket takes no key of PUB")
	require.Len(t, compared, 1, "the pass read both stores and stored its repair, so the start's wait ends")
	require.NoError(t, <-compared, "the start warns that the list was not compared")
	r.requireKeys(t, "ONE")
	require.Equal(t, "private", r.visibility(t, "ONE"))
	require.Equal(t, []string{"project.access_changed private"}, r.dispatchEvents(t, "ONE"))
}

func TestARepairWaitsForNoWriteThatNATSDoesNotTake(t *testing.T) {
	grant := natsgrant.Dispatch("example-dispatch", natslayout.StoreAccountWords())
	grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsRead()...)
	r := newRig(t, grant)
	r.fillPublic(t)
	r.putByHand(t, "ONE")
	r.setVisibility(t, "PUB", "private")
	writer := r.restarted(t)
	began := time.Now()
	writer.pass(t.Context())
	require.Less(t, time.Since(began), 5*time.Second, "the repair of ONE waited for the refused key of PUB")
	require.Equal(t, refused, writer.state, "control: the grant lets the pass read the list and refuses the key of PUB")
	require.Equal(t, "private", r.visibility(t, "ONE"))
}

func TestAPersonsDecisionToMakeARepairedProjectPublicHolds(t *testing.T) {
	for _, row := range []struct {
		name   string
		before func(r *rig, t *testing.T)
		alerts []string
	}{
		{"after a restore", (*rig).restoredBeforePrivate, []string{restoredLine + ": ONE"}},
		{"after somebody wrote the key by hand", func(r *rig, t *testing.T) { r.putByHand(t, "ONE") }, []string{restoredLine + ": ONE"}},
		{"after somebody wrote the key of a private project by hand", func(r *rig, t *testing.T) {
			r.setVisibility(t, "ONE", "private")
			r.putByHand(t, "ONE")
		}, []string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPublicRig(t)
			row.before(r, t)
			r.requireThatAPersonsDecisionHolds(t, row.alerts)
		})
	}
}

func (r *rig) requireThatAPersonsDecisionHolds(t *testing.T, alerts []string) {
	t.Helper()
	first := r.restarted(t)
	stale, staleLogs := r.secondWriter(t)
	held := r.holdProject(t, "ONE")
	repair := held.queue(t, r, "the repair", func() { first.pass(t.Context()) })
	var opened error
	decision := held.queue(t, r, "the person's write", func() { opened = switchTo(t.Context(), r.database, "ONE", "public") })
	late := held.queue(t, r, "the repair of the process that read both stores first", func() { stale.pass(t.Context()) })
	held.release(t, repair, decision, late)
	require.NoError(t, opened)
	require.Equal(t, alerts, r.alerts(t))
	require.Empty(t, alertsIn(t, staleLogs))
	require.Equal(t, "public", r.visibility(t, "ONE"))
	first.pass(t.Context())
	r.requireKeys(t)
	r.requireFivePassesChangeNothing(t, first)
	stale.pass(t.Context())
	r.requireKeys(t)
	require.Equal(t, "public", r.visibility(t, "ONE"))
}

func TestNoWriteBeforeTheFirstPassOpensARestoredProject(t *testing.T) {
	for _, before := range []struct {
		name string
		run  func(t *testing.T, r *rig)
	}{
		{"a clock ahead of the switches", func(*testing.T, *rig) {}},
		{"a clock behind them", func(t *testing.T, r *rig) {
			r.exec(t, fmt.Sprintf(`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
				values ('ONE', %d, 'cancelled', '%s', now())`, time.Now().Add(time.Hour).UnixMicro(), owner))
		}},
		{"an open preparation", func(t *testing.T, r *rig) { r.addRow(t, "ONE", "preparing") }},
	} {
		for _, writes := range [][]string{{"public"}, {"private", "public"}} {
			t.Run(before.name+", then "+strings.Join(writes, " and "), func(t *testing.T) {
				r := newPublicRig(t)
				before.run(t, r)
				r.restoredBeforePrivate(t)
				for _, visibility := range writes {
					r.setVisibility(t, "ONE", visibility)
					require.NotEqual(t, strings.Fields(r.value(t, "ONE"))[0], strings.Fields(r.newestRow(t, "ONE"))[0], "the restored database gave the lost switch's revision to another one")
				}
				writer := r.restarted(t)
				writer.pass(t.Context())
				r.requireRestoredOnce(t)
				require.Equal(t, r.newestRow(t, "ONE"), r.value(t, "ONE"))
				r.requireFivePassesChangeNothing(t, writer)
			})
		}
	}
}

func TestAPreparedProjectIsOnTheListUntilItsSwitchIsCancelled(t *testing.T) {
	r := newPublicRig(t)
	writer := r.restarted(t)
	r.addRow(t, "ONE", "preparing")
	writer.pass(t.Context())
	r.requireKeys(t, "ONE")
	require.Equal(t, "public", r.visibility(t, "ONE"))
	r.requireFivePassesChangeNothing(t, writer)
	r.addRow(t, "ONE", "cancelled")
	writer.pass(t.Context())
	r.requireKeys(t)
	require.Equal(t, "public", r.visibility(t, "ONE"))
	require.Empty(t, r.dispatchEvents(t, "ONE"))
	require.Empty(t, r.alerts(t))
}

func TestAKeyThatIsNoProjectsIsNeverTouched(t *testing.T) {
	r := newPublicRig(t)
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	revision, err := kv.Put("session.x", []byte("projects"))
	require.NoError(t, err)
	r.setVisibility(t, "ONE", "private")
	writer := r.restarted(t)
	writer.pass(t.Context())
	r.requireKeys(t, "ONE", "session.x")
	r.setVisibility(t, "ONE", "public")
	writer.pass(t.Context())
	r.requireKeys(t, "session.x")
	r.requireFivePassesChangeNothing(t, writer)
	entry, err := kv.Get("session.x")
	require.NoError(t, err)
	require.Equal(t, revision, entry.Revision())
	require.Empty(t, r.alerts(t))
}

func TestSQLAloneMakesAProjectPrivateAndNeverPublic(t *testing.T) {
	r := newPublicRig(t)
	writer := r.restarted(t)
	private := func(t *testing.T) {
		t.Helper()
		r.exec(t, `update projects set visibility = 'private' where key = 'ONE'`)
		writer.pass(t.Context())
		r.requireKeys(t, "ONE")
		require.Equal(t, r.newestRow(t, "ONE"), r.value(t, "ONE"))
		require.Contains(t, r.newestRow(t, "ONE"), " committed")
		r.requireFivePassesChangeNothing(t, writer)
		require.Empty(t, r.alerts(t))
	}
	private(t)
	r.setVisibility(t, "ONE", "public")
	writer.pass(t.Context())
	r.requireKeys(t)
	require.Contains(t, r.newestRow(t, "ONE"), " cancelled")
	private(t)
	r.exec(t, `update projects set visibility = 'public' where key = 'ONE'`)
	writer.pass(t.Context())
	r.requireRestoredOnce(t)
	r.requireFivePassesChangeNothing(t, writer)
}

func TestNoPassWritesAnAlertWithNoPrivateProject(t *testing.T) {
	r := newPublicRig(t)
	writer := r.restarted(t)
	writer.pass(t.Context())
	backup := r.backup(t)
	writer.DB = r.database.Pool
	r.exec(t, `update projects set name = 'Renamed' where key = 'ONE'`)
	r.create(t, "NEW", owner)
	writer.pass(t.Context())
	r.restore(t, backup)
	writer.DB = r.database.Pool
	r.requireFivePassesChangeNothing(t, writer)
	r.requireKeys(t)
	require.Empty(t, r.alerts(t))
}

func (r *rig) ownerOf(t *testing.T, key string) string {
	t.Helper()
	var stored string
	require.NoError(t, r.database.Pool.QueryRow(t.Context(), `select owner from projects where key = $1`, key).Scan(&stored))
	return stored
}

func (r *rig) requireMadeAgainOnce(t *testing.T, by string) {
	t.Helper()
	require.Equal(t, "private", r.visibility(t, "LOST"))
	require.Equal(t, by, r.ownerOf(t, "LOST"))
	r.requireKeys(t, "LOST")
	require.Equal(t, r.newestRow(t, "LOST"), r.value(t, "LOST"))
	require.Equal(t, []string{restoredLine + ": LOST"}, r.alerts(t))
	require.Equal(t, []string{"project.created private"}, r.dispatchEvents(t, "LOST"))
	var name string
	var stored int
	require.NoError(t, r.database.Pool.QueryRow(t.Context(),
		`select name, (select count(*) from events where project_key = 'LOST') from projects where key = 'LOST'`).Scan(&name, &stored))
	require.Equal(t, "LOST", name)
	require.Equal(t, 1, stored)
}

func (r *rig) restoredBeforeCreated(t *testing.T) {
	t.Helper()
	backup := r.backup(t)
	r.create(t, "LOST", owner)
	r.setVisibility(t, "LOST", "private")
	r.process(t, &logtest.Buffer{}).pass(t.Context())
	r.requireKeys(t, "LOST")
	r.restore(t, backup)
	require.Equal(t, "no project", r.visibility(t, "LOST"))
}

func TestAProjectTheRestoredDatabaseDoesNotHaveIsMadeAgainPrivate(t *testing.T) {
	r := newPublicRig(t)
	r.restoredBeforeCreated(t)
	named := r.value(t, "LOST")
	r.exec(t, `insert into project_rank_orders (project_key) values ('LOST')`)
	writer := r.restarted(t)
	writer.pass(t.Context())
	r.requireMadeAgainOnce(t, firstAdmin)
	require.Contains(t, r.logs.String(), `"project":"LOST","found":"no project"`)
	require.Equal(t, named, r.newestRow(t, "LOST"), "the key names the row the new project has")
	r.requireFivePassesChangeNothing(t, writer)
	r.requireMadeAgainOnce(t, firstAdmin)
	r.setVisibility(t, "LOST", "public")
	writer.pass(t.Context())
	r.requireKeys(t)
	require.Equal(t, "public", r.visibility(t, "LOST"))
}

func TestAKeyDeletedByHandOfAProjectThatTheRestoredDatabaseLacksIsWrittenAgain(t *testing.T) {
	t.Parallel()
	r := newPublicRig(t)
	r.restoredBeforeCreated(t)
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	require.NoError(t, kv.Delete("LOST"))
	writer := r.restarted(t)
	writer.pass(t.Context())
	r.requireKeys(t, "LOST")
	const writtenAgain = "dispatch: wrote a project's key in the private-projects bucket again, since its deletion is not Dispatch's and the database does not have the project; the next pass makes the project as a private one"
	require.Equal(t, []string{writtenAgain + ": LOST"}, r.alerts(t))
	r.logs = &logtest.Buffer{}
	writer.Logger = slog.New(slog.NewJSONHandler(r.logs, nil))
	named := r.value(t, "LOST")
	writer.pass(t.Context())
	r.requireMadeAgainOnce(t, firstAdmin)
	require.Equal(t, named, r.newestRow(t, "LOST"))
	r.requireFivePassesChangeNothing(t, writer)
}

func TestTwoProcessesMakeALostProjectAgainOnce(t *testing.T) {
	r := newPublicRig(t)
	r.restoredBeforeCreated(t)
	first := r.restarted(t)
	second, secondLogs := r.secondWriter(t)
	held := r.holdProject(t, "LOST")
	a := held.queue(t, r, "the first process", func() { first.pass(t.Context()) })
	b := held.queue(t, r, "the second process", func() { second.pass(t.Context()) })
	held.release(t, a, b)
	r.requireMadeAgainOnce(t, firstAdmin)
	require.Empty(t, alertsIn(t, secondLogs))
}

func TestAProjectAPersonCreatesDuringThePassBecomesPrivate(t *testing.T) {
	for _, row := range []struct {
		name string
		key  func(t *testing.T, r *rig)
	}{
		{"its key names a row", func(*testing.T, *rig) {}},
		{"its key names no row", func(t *testing.T, r *rig) { r.putByHand(t, "LOST") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPublicRig(t)
			r.restoredBeforeCreated(t)
			row.key(t, r)
			writer := r.restarted(t)
			held := r.holdProject(t, "LOST")
			pass := held.queue(t, r, "the pass", func() { writer.pass(t.Context()) })
			_, err := held.tx.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('LOST', 'Taken', $1)`, member)
			require.NoError(t, err)
			require.NoError(t, held.tx.Commit(t.Context()))
			storetest.AwaitStopped(t, "the pass", pass)
			require.Equal(t, "private", r.visibility(t, "LOST"))
			require.Equal(t, member, r.ownerOf(t, "LOST"))
			require.Equal(t, r.newestRow(t, "LOST"), r.value(t, "LOST"))
			require.Equal(t, []string{restoredLine + ": LOST"}, r.alerts(t))
			require.Contains(t, r.logs.String(), `"project":"LOST","found":"public"`, "the line says what the pass read before the person's create")
			require.Equal(t, []string{"project.access_changed private"}, r.dispatchEvents(t, "LOST"))
		})
	}
}

func TestALostProjectWithNoAdministratorKeepsItsKeyUntilItIsThere(t *testing.T) {
	r := newPublicRig(t)
	r.restoredBeforeCreated(t)
	writer := r.restarted(t)
	writer.Admins = nil
	for range 5 {
		writer.pass(t.Context())
	}
	require.Equal(t, "no project", r.visibility(t, "LOST"))
	r.requireKeys(t, "LOST")
	require.Equal(t, []string{unownedLine + ": LOST"}, r.alerts(t))
	held := r.holdProject(t, "LOST")
	writer.lockWait = time.Millisecond
	writer.pass(t.Context())
	require.Equal(t, failed, writer.state, "control: the pass could not read the project under its lock")
	held.release(t)
	writer.pass(t.Context())
	require.Equal(t, 1, strings.Count(r.logs.String(), unownedLine), "a pass that failed made the next one name the project again")
	r.create(t, "LOST", member)
	writer.pass(t.Context())
	require.Equal(t, "private", r.visibility(t, "LOST"))
	require.Equal(t, member, r.ownerOf(t, "LOST"))
	r.requireKeys(t, "LOST")
	require.Equal(t, 1, strings.Count(r.logs.String(), unownedLine))
	require.Equal(t, restoredLine+": LOST", r.alerts(t)[len(r.alerts(t))-1])
}

func TestALostProjectNobodyCanOwnKeepsNoListenerFromTheList(t *testing.T) {
	r := newPublicRig(t)
	r.restoredBeforeCreated(t)
	r.setVisibility(t, "ONE", "private")
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	require.NoError(t, kv.Delete(envoybustest.PrivateProjectsSyncedKey))
	writer := r.restarted(t)
	writer.Admins = nil
	writer.pass(t.Context())
	r.requireKeys(t, "LOST", "ONE")
	marker, err := kv.Get(envoybustest.PrivateProjectsSyncedKey)
	require.NoError(t, err, "the bucket holds each private project's key and no completion marker, so a listener that starts reads every project as public")
	writer.pass(t.Context())
	again, err := kv.Get(envoybustest.PrivateProjectsSyncedKey)
	require.NoError(t, err)
	require.Equal(t, marker.Revision(), again.Revision(), "a pass that changed nothing moved the marker")
}

func TestALostProjectIsMadeAgainOnceAnAdministratorHasSignedIn(t *testing.T) {
	r := newPublicRig(t)
	r.restoredBeforeCreated(t)
	r.exec(t, `delete from people where email in ('ada@example.com', 'bea@example.com')`)
	writer := r.restarted(t)
	writer.pass(t.Context())
	require.Equal(t, "no project", r.visibility(t, "LOST"))
	require.Equal(t, []string{unownedLine + ": LOST"}, r.alerts(t))
	r.exec(t, `insert into people (email, member_kind) values ('bea@example.com', 'full')`)
	writer.pass(t.Context())
	require.Equal(t, "private", r.visibility(t, "LOST"))
	require.Equal(t, secondAdmin, r.ownerOf(t, "LOST"))
	require.Equal(t, []string{"project.created private"}, r.dispatchEvents(t, "LOST"))
}

func (r *rig) putByHand(t *testing.T, key string) {
	t.Helper()
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	_, err = kv.Put(key, []byte("private"))
	require.NoError(t, err)
}

func TestAKeyWrittenByHandMakesItsProjectPrivate(t *testing.T) {
	for _, row := range []struct {
		name   string
		key    string
		before func(t *testing.T, r *rig)
	}{
		{"a person made the project public", "ONE", func(t *testing.T, r *rig) {
			r.setVisibility(t, "ONE", "private")
			r.setVisibility(t, "ONE", "public")
		}},
		{"the project has no row", "ONE", func(*testing.T, *rig) {}},
		{"the project turns private", "ONE", func(t *testing.T, r *rig) { r.addRow(t, "ONE", "preparing") }},
		{"the database has no such project", "LOST", func(*testing.T, *rig) {}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPublicRig(t)
			row.before(t, r)
			r.putByHand(t, row.key)
			writer := r.restarted(t)
			writer.pass(t.Context())
			require.Equal(t, "private", r.visibility(t, row.key))
			require.Equal(t, r.newestRow(t, row.key), r.value(t, row.key))
			require.Contains(t, r.value(t, row.key), " committed")
			require.Equal(t, []string{restoredLine + ": " + row.key}, r.alerts(t))
			if row.key == "LOST" {
				require.Equal(t, firstAdmin, r.ownerOf(t, row.key))
			}
			r.requireFivePassesChangeNothing(t, writer)
		})
	}
}

func TestAKeyWrittenByHandOfAPrivateProjectGetsARowOfItsOwn(t *testing.T) {
	r := newPublicRig(t)
	r.setVisibility(t, "ONE", "private")
	switched := r.newestRow(t, "ONE")
	r.putByHand(t, "ONE")
	writer := r.restarted(t)
	writer.pass(t.Context())
	require.NotEqual(t, switched, r.newestRow(t, "ONE"), "nothing records that the key was taken up")
	require.Equal(t, r.newestRow(t, "ONE"), r.value(t, "ONE"))
	require.Empty(t, r.alerts(t))
	require.Empty(t, r.dispatchEvents(t, "ONE"))
	r.requireFivePassesChangeNothing(t, writer)
}

func TestAKeyWrittenByHandIsTakenUpOnceWhereTheListRefusesEveryWrite(t *testing.T) {
	for _, row := range []struct {
		visibility string
		lines      int
	}{
		{"public", 1},
		{"private", 0},
	} {
		t.Run(row.visibility, func(t *testing.T) {
			r := newPublicRig(t)
			r.setVisibility(t, "ONE", row.visibility)
			r.putByHand(t, "ONE")
			r.boundMessages(t, 1)
			writer := r.restarted(t)
			writer.pass(t.Context())
			require.Equal(t, "private", r.visibility(t, "ONE"))
			require.Equal(t, row.lines, strings.Count(r.logs.String(), restoredLine))
			r.setVisibility(t, "ONE", "public")
			r.requireFivePassesChangeNothing(t, writer)
			require.Equal(t, "public", r.visibility(t, "ONE"))
			require.Equal(t, "private", r.value(t, "ONE"), "control: the list took no write")
			r.boundMessages(t, -1)
			writer.pass(t.Context())
			require.Equal(t, "public", r.visibility(t, "ONE"))
			r.requireKeys(t)
		})
	}
}

func (r *rig) boundMessages(t *testing.T, size int32) {
	t.Helper()
	stream, err := r.admin.StreamInfo("KV_" + topology.PrivateProjectsBucket)
	require.NoError(t, err)
	stream.Config.MaxMsgSize = size
	_, err = r.admin.UpdateStream(&stream.Config)
	require.NoError(t, err)
}

func (r *rig) databaseSays(t *testing.T, key string) string {
	t.Helper()
	var says string
	require.NoError(t, r.database.Pool.QueryRow(t.Context(), `
		select json_build_object(
			'project', (select row_to_json(p) from projects p where p.key = $1),
			'switches', (select json_agg(s order by s.revision) from project_privacy_preparations s where s.project_key = $1),
			'events', (select count(*) from events where project_key = $1))::text`, key).Scan(&says))
	return says
}

func (r *rig) stored(t *testing.T, key string) *nats.RawStreamMsg {
	t.Helper()
	message, err := r.admin.GetLastMsg("KV_"+topology.PrivateProjectsBucket, testnats.KVSubject(topology.PrivateProjectsBucket, key))
	require.NoError(t, err)
	return message
}

// TestAnEntryThatTheServerWroteChangesNoProject: an entry of the NATS server stands under the name of a public
// project, of a private one and of none, and then in place of the completion marker. The pass takes none of
// them for a person's, and writes each one again as the database asks, also where its value was right.
func TestAnEntryThatTheServerWroteChangesNoProject(t *testing.T) {
	for _, written := range testnats.ServerWrites() {
		t.Run(written.Name, func(t *testing.T) {
			r := newPublicRig(t)
			r.create(t, "SHUT", owner)
			r.setVisibility(t, "SHUT", "private")
			writer := r.restarted(t)
			writer.pass(t.Context())
			r.requireKeys(t, "SHUT")
			projects := []string{"ONE", "SHUT", "LOST"}
			said, planted := map[string]string{}, map[string]uint64{}
			for _, key := range projects {
				said[key] = r.databaseSays(t, key)
				planted[key] = written.Write(t, r.conn, topology.PrivateProjectsBucket, key, r.newestRow(t, "SHUT"))
			}
			writer.pass(t.Context())
			for _, key := range projects {
				t.Run(key, func(t *testing.T) {
					require.Equal(t, said[key], r.databaseSays(t, key), "the entry changed the database")
					stored := r.stored(t, key)
					require.Greater(t, stored.Sequence, planted[key], "the server's entry still stands")
					value, operation := "", "DEL"
					if key == "SHUT" {
						value, operation = r.newestRow(t, key), ""
					}
					require.Equal(t, value, string(stored.Data))
					require.Equal(t, operation, stored.Header.Get("KV-Operation"))
					require.Equal(t, 1, strings.Count(r.logs.Lines(foreignLine), `"key":"`+key+`"`), "the lines of the pass:\n%s", r.logs.String())
				})
			}
			require.NotContains(t, r.logs.String(), "a stored message", "the log shows a message's text")
			for i, marker := range []struct {
				name  string
				plant func() uint64
			}{
				{"the server's marker", func() uint64 {
					return written.Write(t, r.conn, topology.PrivateProjectsBucket, envoybustest.PrivateProjectsSyncedKey, time.Now().UTC().Format(time.RFC3339Nano))
				}},
				{"a marker by hand that holds no time", func() uint64 {
					kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
					require.NoError(t, err)
					revision, err := kv.Put(envoybustest.PrivateProjectsSyncedKey, []byte("by hand"))
					require.NoError(t, err)
					return revision
				}},
			} {
				t.Run(marker.name, func(t *testing.T) {
					planted := marker.plant()
					writer.pass(t.Context())
					stored := r.stored(t, envoybustest.PrivateProjectsSyncedKey)
					require.Greater(t, stored.Sequence, planted, "the marker was not written again")
					require.Empty(t, stored.Header.Get("KV-Operation"))
					_, err := time.Parse(time.RFC3339Nano, string(stored.Data))
					require.NoError(t, err)
					require.Equal(t, i+1, strings.Count(r.logs.Lines(foreignLine), `"key":"synced"`), "the lines of the passes:\n%s", r.logs.String())
				})
			}
			r.requireKeys(t, "SHUT")
			stands, err := r.admin.StreamInfo("KV_" + topology.PrivateProjectsBucket)
			require.NoError(t, err)
			r.requireFivePassesChangeNothing(t, writer)
			after, err := r.admin.StreamInfo("KV_" + topology.PrivateProjectsBucket)
			require.NoError(t, err)
			require.Equal(t, stands.State.LastSeq, after.State.LastSeq, "a pass with nothing to repair wrote to the bucket")
		})
	}
}

// TestAPrivateProjectWithoutItsSwitchGetsItsKeyOverTheServersEntry: the database alone says that the project is
// private and no switch says why, so the pass records one as it does beside no key.
func TestAPrivateProjectWithoutItsSwitchGetsItsKeyOverTheServersEntry(t *testing.T) {
	for _, written := range testnats.ServerWrites() {
		t.Run(written.Name, func(t *testing.T) {
			r := newPublicRig(t)
			r.exec(t, `update projects set visibility = 'private' where key = 'ONE'`)
			planted := written.Write(t, r.conn, topology.PrivateProjectsBucket, "ONE", "5 committed")
			writer := r.restarted(t)
			writer.pass(t.Context())
			require.Equal(t, "private", r.visibility(t, "ONE"))
			require.NotContains(t, r.databaseSays(t, "ONE"), `"revision":5,`, "the entry's revision became a switch")
			require.Greater(t, r.stored(t, "ONE").Sequence, planted)
			require.Equal(t, r.newestRow(t, "ONE"), r.value(t, "ONE"))
			require.Empty(t, r.dispatchEvents(t, "ONE"))
			r.requireFivePassesChangeNothing(t, writer)
		})
	}
}

func TestAPassThatCannotReadEndsNoStart(t *testing.T) {
	r := newPublicRig(t)
	r.putByHand(t, "ONE")
	writer := r.restarted(t)
	compared := make(chan error, 1)
	writer.Compared = compared
	r.exec(t, `alter table project_privacy_preparations rename to project_privacy_preparations_away`)
	writer.pass(t.Context())
	require.Equal(t, failed, writer.state, "control: the pass cannot read the switches")
	require.Empty(t, compared, "a start serves although the list was not compared and time is left")
	r.exec(t, `alter table project_privacy_preparations_away rename to project_privacy_preparations`)
	writer.pass(t.Context())
	require.Len(t, compared, 1)
	require.NoError(t, <-compared)
	require.Equal(t, "private", r.visibility(t, "ONE"))
}

func TestManyHeldProjectsShareOneWait(t *testing.T) {
	r := newPublicRig(t)
	held := r.hold(t)
	for i := range 8 {
		key := fmt.Sprintf("HELD%c", 'A'+i)
		r.create(t, key, owner)
		r.putByHand(t, key)
	}
	_, err := held.tx.Exec(t.Context(), `select 1 from projects where key like 'HELD%' for update`)
	require.NoError(t, err)
	writer := r.restarted(t)
	writer.lockWait = 2 * time.Second
	began := time.Now()
	writer.pass(t.Context())
	require.True(t, writer.locked, "control: the projects stayed held")
	require.Less(t, time.Since(began), 8*time.Second, "each held project takes the whole wait, so a later one passes the ten seconds of a repair")
	held.release(t)
}

func TestUnreadPrivacyMetadataNeverChangesTheProjectsDecision(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"public deletion marker", "private value", "completion marker"} {
		t.Run(kind, func(t *testing.T) {
			r := newPublicRig(t)
			r.setVisibility(t, "ONE", "private")
			r.process(t, &logtest.Buffer{}).pass(t.Context())
			key, visibility := "ONE", "private"
			if kind == "public deletion marker" {
				r.setVisibility(t, "ONE", "public")
				r.process(t, &logtest.Buffer{}).pass(t.Context())
				r.requireKeys(t)
				visibility = "public"
			} else if kind == "completion marker" {
				key = envoybustest.PrivateProjectsSyncedKey
			}
			const stream = "KV_" + topology.PrivateProjectsBucket
			before, err := r.admin.StreamInfo(stream, &nats.StreamInfoRequest{SubjectsFilter: testnats.KVSubject(topology.PrivateProjectsBucket, key)})
			require.NoError(t, err)
			require.Equal(t, uint64(1), before.State.Subjects[testnats.KVSubject(topology.PrivateProjectsBucket, key)],
				"control: the stream lists the unread subject, including a public project's deletion marker")
			value, err := r.admin.GetLastMsg(stream, testnats.KVSubject(topology.PrivateProjectsBucket, key))
			require.NoError(t, err)
			newest, systemEvents := r.newestRow(t, "ONE"), r.dispatchEvents(t, "ONE")
			unread := envoybustest.StartUnreadableCopies(t, r.server, topology.PrivateProjectsBucket)
			unread.FailWhere(func(read envoybustest.StoredRead) bool {
				if read.Kind != envoybustest.LastRead || read.Subject != testnats.KVSubject(topology.PrivateProjectsBucket, key) {
					return false
				}
				current, err := r.admin.GetLastMsg(stream, read.Subject)
				if err != nil {
					t.Errorf("read the faulted message's sequence: %v", err)
					return true
				}
				return current.Sequence == value.Sequence
			})
			relayed := *r
			relayed.server = unread.URL()
			r.bucket = relayed.connect(t, "unread-metadata")
			writer := r.restarted(t)
			type observed struct {
				visibility, newest string
				events             []string
				sequence           uint64
				state              outcome
			}
			var passes []observed
			for range 2 {
				writer.pass(t.Context())
				info, err := r.admin.StreamInfo(stream)
				require.NoError(t, err)
				passes = append(passes, observed{
					visibility: r.visibility(t, "ONE"), newest: r.newestRow(t, "ONE"),
					events: r.dispatchEvents(t, "ONE"), sequence: info.State.LastSeq, state: writer.state,
				})
			}
			require.Equal(t, visibility, r.visibility(t, "ONE"), "two passes must not turn a public deletion marker into a private switch")
			for i, pass := range passes {
				require.Equal(t, visibility, pass.visibility, "pass %d", i+1)
				require.Equal(t, newest, pass.newest, "pass %d changed the newest switch", i+1)
				require.Equal(t, systemEvents, pass.events, "pass %d wrote a system event", i+1)
				require.Equal(t, before.State.LastSeq, pass.sequence, "pass %d wrote project metadata or the completion marker", i+1)
				require.Equal(t, failed, pass.state, "pass %d did not report the unread listing", i+1)
			}
			require.Contains(t, r.logs.String(), envoybustest.ErrUnreadableSubject.Error())
			require.Contains(t, r.logs.String(), key)
			result, err := writer.sync(t.Context())
			require.ErrorIs(t, err, envoybustest.ErrUnreadableSubject)
			var named *envoybustest.UnreadKeysError
			require.ErrorAs(t, err, &named)
			require.Equal(t, []string{key}, named.Keys)
			require.False(t, result.Compared)
			stored, err := r.admin.GetLastMsg(stream, testnats.KVSubject(topology.PrivateProjectsBucket, key))
			require.NoError(t, err)
			require.Equal(t, value, stored)
			unread.Heal()
			writer.pass(t.Context())
			require.Equal(t, synced, writer.state)
			require.Equal(t, visibility, r.visibility(t, "ONE"))
			require.Equal(t, newest, r.newestRow(t, "ONE"))
			require.Equal(t, systemEvents, r.dispatchEvents(t, "ONE"))
			after, err := r.admin.StreamInfo(stream)
			require.NoError(t, err)
			require.Equal(t, before.State.LastSeq, after.State.LastSeq)
		})
	}
}
