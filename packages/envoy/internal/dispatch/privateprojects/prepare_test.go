//go:build unix

package privateprojects

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

func (r *rig) finishSwitch(t *testing.T, key string) {
	t.Helper()
	var revision int64
	require.NoError(t, r.database.Pool.QueryRow(t.Context(), `select max(revision)
		from project_privacy_preparations where project_key = $1`, key).Scan(&revision))
	require.NoError(t, pgx.BeginFunc(t.Context(), r.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `insert into project_privacy_acks values ($1, $2, 'fixture', 'held', now())
			on conflict do nothing`, key, revision); err != nil {
			return err
		}
		finished, err := access.FinishSwitch(t.Context(), tx, key, revision, access.SwitchConditions{
			Events: events.NewBroker(), Stores: []string{"fixture"},
			Checks:  []access.SwitchCondition{func(context.Context, pgx.Tx, string, int64) (string, error) { return "", nil }},
			Confirm: func(context.Context) (bool, error) { return true, nil },
		})
		if err == nil && !finished.Finished {
			return fmt.Errorf("fixture switch did not finish: %v", finished.Missing)
		}
		return err
	}))
}

func (r *rig) finishedPrivate(t *testing.T, writer *Writer, key string) {
	t.Helper()
	r.setVisibility(t, key, "private")
	writer.pass(t.Context())
	r.finishSwitch(t, key)
	writer.pass(t.Context())
	require.Contains(t, r.newestRow(t, key), " committed")
	r.requireCurrentEntry(t, key)
}

func TestLostCommittedEntriesGetAllRowsBeforeTheFirstKeyWrite(t *testing.T) {
	r := newPublicRig(t)
	for _, key := range []string{"AA", "BB", "CC"} {
		r.create(t, key, owner)
		r.setVisibility(t, key, "private")
		r.finishSwitch(t, key)
	}
	proxy := testnats.StartProxy(t, r.server)
	r.server = proxy.URL()
	r.bucket = r.connect(t, "held-first-key")
	writer := r.restarted(t)
	held := proxy.Withhold("$KV.envoy_private_projects.AA", "")
	done := make(chan struct{})
	go func() {
		defer close(done)
		writer.pass(t.Context())
	}()
	testwait.Receive(t, "the first entry write", held.Held())
	for _, key := range []string{"AA", "BB", "CC"} {
		require.Contains(t, r.newestRow(t, key), " preparing", "a later project still says Private while an earlier entry is written")
	}
	held.Release()
	testwait.Receive(t, "the pass", done)
	r.requireKeys(t, "AA", "BB", "CC")
}

func TestAHeldMissingEntryWaitsUntilOtherRowsEntriesAndRepairs(t *testing.T) {
	r := newPublicRig(t)
	for _, key := range []string{"AA", "BB"} {
		r.create(t, key, owner)
		r.setVisibility(t, key, "private")
		r.finishSwitch(t, key)
	}
	r.putByHand(t, "ONE")
	held := r.holdProject(t, "AA")
	writer := r.restarted(t)
	done := held.queue(t, r, "the missing-entry preparation", func() { writer.pass(t.Context()) })
	require.Contains(t, r.newestRow(t, "AA"), " committed")
	require.Contains(t, r.newestRow(t, "BB"), " preparing")
	keys, _ := r.keys(t)
	require.Contains(t, keys, "BB")
	require.Equal(t, "private", r.visibility(t, "ONE"), "a held missing entry delayed the restore repair")
	held.release(t, done)
	writer.pass(t.Context())
	r.requireKeys(t, "AA", "BB", "ONE")
}

func (r *rig) refusePreparationsOf(t *testing.T, key string) (allow func()) {
	t.Helper()
	r.exec(t, `create function refuse_preparation() returns trigger language plpgsql as $$ begin raise exception 'refused preparation'; end $$`)
	r.exec(t, fmt.Sprintf(`create trigger refuse_preparation before insert on project_privacy_preparations
		for each row when (new.project_key = '%s') execute function refuse_preparation()`, key))
	return func() { r.exec(t, `drop trigger refuse_preparation on project_privacy_preparations`) }
}

func TestAFailedPreparationHoldsBackItsOwnProjectAlone(t *testing.T) {
	r := newPublicRig(t)
	for _, key := range []string{"AA", "BB"} {
		r.create(t, key, owner)
		r.setVisibility(t, key, "private")
	}
	r.finishSwitch(t, "AA")
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	_, err = kv.Put("ONE", fmt.Appendf(nil, "%d committed", time.Now().UnixMicro()))
	require.NoError(t, err)
	allow := r.refusePreparationsOf(t, "AA")
	writer := r.restarted(t)
	writer.Count = NewCount(CountConfig{Bucket: writer.Bucket, DB: writer.DB, Events: writer.Events, Logger: writer.Logger})
	compared := make(chan error, 1)
	writer.Compared = compared
	writer.pass(t.Context())
	require.Contains(t, r.newestRow(t, "AA"), " committed", "control: the database refused AA's new preparation")
	require.Equal(t, "private", r.visibility(t, "ONE"), "AA's failed preparation left the restored ONE public")
	r.requireKeys(t, "BB", "ONE")
	r.requireCurrentEntry(t, "BB")
	_, err = kv.Get(envoybustest.PrivateProjectsSyncedKey)
	require.ErrorIs(t, err, nats.ErrKeyNotFound, "the list is marked complete without AA's key")
	require.Empty(t, compared, "a pass that could not store AA's preparation reads as a comparison that ended")
	require.False(t, writer.Count.Compared(), "AA reads as private although its lost key began no new switch")
	require.Equal(t, failed, writer.state)
	require.False(t, writer.again, "a failed preparation asks for the next pass without the usual wait")
	allow()
	writer.pass(t.Context())
	require.Len(t, compared, 1, "a pass that stored every repair ends no start's wait")
	require.NoError(t, <-compared)
	require.True(t, writer.Count.Compared())
	r.requireKeys(t, "AA", "BB", "ONE")
	require.Contains(t, r.newestRow(t, "AA"), " preparing")
	r.requireCurrentEntry(t, "AA")
	r.requireCurrentEntry(t, "ONE")
	_, err = kv.Get(envoybustest.PrivateProjectsSyncedKey)
	require.NoError(t, err)
}

func TestAFailedPreparationBesideARefusedKeyReadsAsNoRefusedList(t *testing.T) {
	grant := natsgrant.Dispatch("example-dispatch", natslayout.StoreAccountWords())
	grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsRead()...)
	r := newRig(t, grant)
	r.fillPublic(t)
	r.create(t, "AA", owner)
	r.setVisibility(t, "AA", "private")
	r.finishSwitch(t, "AA")
	r.setVisibility(t, "PUB", "private")
	allow := r.refusePreparationsOf(t, "AA")
	writer := r.restarted(t)
	compared := make(chan error, 1)
	writer.Compared = compared
	writer.pass(t.Context())
	require.Empty(t, compared, "the start's wait ended before AA's preparation was stored")
	require.Equal(t, refused, writer.state, "control: NATS lets the pass read the list and refuses PUB's key")
	allow()
	writer.pass(t.Context())
	require.Len(t, compared, 1, "a refused key holds up a start whose repairs are all stored")
	require.NoError(t, <-compared)
	require.Contains(t, r.newestRow(t, "AA"), " preparing")
}

func TestALostEntryLineNamesOnlyTheSameRow(t *testing.T) {
	r := newPublicRig(t)
	writer := r.restarted(t)
	r.setVisibility(t, "ONE", "private")
	writer.pass(t.Context())
	r.setVisibility(t, "ONE", "public")
	r.setVisibility(t, "ONE", "private")
	kv, err := r.admin.KeyValue("envoy_private_projects")
	require.NoError(t, err)
	require.NoError(t, r.admin.PurgeStream("KV_envoy_private_projects", &nats.StreamPurgeRequest{Subject: "$KV.envoy_private_projects.ONE"}))
	writer.pass(t.Context())
	require.NotContains(t, r.logs.String(), "entry was lost", "a fresh switch inherited an earlier row's loss")
	require.NoError(t, r.admin.PurgeStream("KV_envoy_private_projects", &nats.StreamPurgeRequest{Subject: "$KV.envoy_private_projects.ONE"}))
	writer.pass(t.Context())
	require.Equal(t, 1, strings.Count(r.logs.String(), "entry was lost"))
	entry, err := kv.Get("ONE")
	require.NoError(t, err)
	require.Contains(t, string(entry.Value()), " preparing []")
}

func TestAYoungerDeleteMarkerAsksTheStoresForANewerRow(t *testing.T) {
	r := newPublicRig(t)
	_, err := r.database.Pool.Exec(t.Context(), `insert into project_privacy_preparations values ('ONE', $1, 'cancelled', $2, now())`, time.Now().Add(time.Hour).UnixMicro(), owner)
	require.NoError(t, err)
	writer := r.restarted(t)
	r.setVisibility(t, "ONE", "private")
	writer.pass(t.Context())
	before := r.newestRow(t, "ONE")
	kv, err := r.admin.KeyValue("envoy_private_projects")
	require.NoError(t, err)
	require.NoError(t, kv.Delete("ONE"))
	writer.pass(t.Context())
	require.NotEqual(t, before, r.newestRow(t, "ONE"))
	r.requireCurrentEntry(t, "ONE")
	require.Equal(t, 1, strings.Count(r.logs.String(), "entry was lost"))
	r.requireFivePassesChangeNothing(t, writer)
}

func TestARefusedKeyDoesNotRequestAnImmediatePass(t *testing.T) {
	r := newPublicRig(t)
	r.setVisibility(t, "ONE", "private")
	r.boundMessages(t, 1)
	writer := r.restarted(t)
	writer.pass(t.Context())
	require.False(t, writer.again)
	require.Equal(t, failed, writer.state)
}

func TestTheNextPassAfterARefusedKeyComesAfterTheUsualWait(t *testing.T) {
	r := newPublicRig(t)
	r.setVisibility(t, "ONE", "private")
	r.boundMessages(t, 1)
	proxy := testnats.StartProxy(t, r.server)
	r.server = proxy.URL()
	r.bucket = r.connect(t, "refused-key")
	proxy.SetLatency(300 * time.Millisecond)
	writer := r.restarted(t)
	timers := clocktest.New(time.Now())
	writer.Clock = timers
	refused := proxy.Withhold("$KV.envoy_private_projects.ONE", "")
	start(t, writer)
	testwait.Receive(t, "the first pass's write of the key", refused.Held())
	timers.Advance(2 * Interval)
	again := proxy.Withhold("$KV.envoy_private_projects.ONE", "")
	refused.Release()
	testwait.Eventually(t, "the loop's wait after the refused key, or the next write of the key", func() bool {
		return len(timers.Armed()) > 0 || again.Requests() > 0
	})
	require.Contains(t, r.logs.String(), "message size exceeds maximum allowed", "control: NATS refused the key")
	require.Zero(t, again.Requests(), "a pass that outlasted the usual wait and stored nothing is followed by the next at once")
	next := timers.Armed()
	require.Equal(t, Interval, next[0].Sub(timers.Now()), "a pass that outlasted the usual wait and stored nothing is not followed by that wait")
	timers.Set(next[0])
	testwait.Receive(t, "the next pass's write of the key", again.Held())
}

func TestTheUsualWaitCountsFromTheStartOfAPassThatStoredItsKeys(t *testing.T) {
	r := newPublicRig(t)
	r.setVisibility(t, "ONE", "private")
	proxy := testnats.StartProxy(t, r.server)
	r.server = proxy.URL()
	r.bucket = r.connect(t, "slow-key")
	writer := r.restarted(t)
	timers := clocktest.New(time.Now())
	writer.Clock = timers
	began := timers.Now()
	slow := proxy.Withhold("$KV.envoy_private_projects.ONE", "")
	start(t, writer)
	testwait.Receive(t, "the first pass's write of the key", slow.Held())
	timers.Advance(Interval / 2)
	slow.Release()
	next := timers.AwaitArmed(t, "the loop's wait after the stored key", 1)
	r.requireKeys(t, "ONE")
	require.Equal(t, Interval, next[0].Sub(began), "the next pass comes later than the usual wait after the start of the one before")
}

func TestAPassThatRanOutOfTimeForItsWritesIsFollowedByTheNextAtOnce(t *testing.T) {
	r := newPublicRig(t)
	const projects = 12
	keys := make([]string, projects)
	for i := range keys {
		keys[i] = fmt.Sprintf("K%c", 'A'+i)
		r.create(t, keys[i], owner)
		r.setVisibility(t, keys[i], "private")
	}
	proxy := testnats.StartProxy(t, r.server)
	r.server = proxy.URL()
	r.bucket = r.connect(t, "slow-keys")
	proxy.SetLatency(300 * time.Millisecond)
	writer := r.restarted(t)
	began := time.Now()
	for passes := 1; ; passes++ {
		writer.pass(t.Context())
		stored, _ := r.keys(t)
		if len(stored) >= projects {
			require.Greater(t, passes, 1, "control: one pass had the time to store every key")
			break
		}
		require.True(t, writer.again, "pass %d ended after %s with %d of %d keys and does not ask for the next one at once", passes, time.Since(began), len(stored), projects)
	}
	r.requireKeys(t, keys...)
}

func TestAPassThatRanOutOfTimeWaitsAsUsualOnlyWhereNATSRefusedEachKey(t *testing.T) {
	for _, row := range []struct {
		name          string
		refused, good int
		unanswered    bool
		want          time.Duration
	}{
		{"each key refused", 12, 0, false, Interval},
		{"one key refused before the good ones", 1, 11, false, MinGap},
		{"the first key unanswered", 0, 1, true, MinGap},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPublicRig(t)
			for i := range row.refused + row.good {
				key := fmt.Sprintf("K%c", 'A'+i)
				r.create(t, key, owner)
				if i < row.refused {
					r.exec(t, fmt.Sprintf(`update projects set slack_channels = (
						select array_agg('C' || lpad((100 * %d + n)::text, 20, '0')) from generate_series(1, 16) n) where key = '%s'`, i, key))
				}
				r.setVisibility(t, key, "private")
			}
			r.boundMessages(t, 300)
			proxy := testnats.StartProxy(t, r.server)
			r.server = proxy.URL()
			r.bucket = r.connect(t, "slow-refusals")
			if row.unanswered {
				defer proxy.Withhold("$KV.envoy_private_projects.KA", "").Release()
			} else {
				proxy.SetLatency(300 * time.Millisecond)
			}
			writer := r.restarted(t)
			timers := clocktest.New(time.Now())
			writer.Clock = timers
			start(t, writer)
			next := timers.AwaitArmed(t, "the loop's wait after the first pass", 1)
			require.Contains(t, r.logs.String(), "write KA in KV bucket", "control: the first key was not written")
			require.Equal(t, row.refused > 0, strings.Contains(r.logs.String(), "message size exceeds maximum allowed"), "control: NATS refuses a key by its size")
			require.Contains(t, r.logs.String(), "deadline exceeded", "control: the pass ran out of time")
			stored, _ := r.keys(t)
			require.Equal(t, row.good > 0 && !row.unanswered, len(stored) > 0, "control: the pass stored %v", stored)
			require.Equal(t, row.want, next[0].Sub(timers.Now()), "the wait before the next pass")
		})
	}
}

func TestAPassWhoseWriteTheGrantRefusesIsFollowedByTheUsualWait(t *testing.T) {
	for _, row := range []struct {
		name    string
		keys    int
		latency time.Duration
	}{
		{"one key", 1, 0},
		{"twelve keys", 12, 0},
		{"one key, and NATS answers slowly", 1, 300 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			grant := natsgrant.Dispatch("example-dispatch", natslayout.StoreAccountWords())
			grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsRead()...)
			r := newRig(t, grant)
			r.fillPublic(t)
			for i := range row.keys {
				key := fmt.Sprintf("K%c", 'A'+i)
				r.create(t, key, owner)
				r.setVisibility(t, key, "private")
			}
			proxy := testnats.StartProxy(t, r.server)
			r.server = proxy.URL()
			r.bucket = r.connect(t, "refused-by-the-grant")
			proxy.SetLatency(row.latency)
			writer := r.restarted(t)
			timers := clocktest.New(time.Now())
			writer.Clock = timers
			start(t, writer)
			next := timers.AwaitArmed(t, "the loop's wait after the first pass", 1)
			require.Contains(t, r.logs.String(), "write KA in KV bucket", "control: the first key was not written")
			require.Contains(t, r.logs.String(), "Permissions Violation for Publish", "control: the grant refused the write")
			require.Equal(t, Interval, next[0].Sub(timers.Now()), "the wait before the next pass")
		})
	}
}

func TestAPrivateProjectWhoseEntryIsLostReadsAsGoingPrivateUntilItsNewSwitchStands(t *testing.T) {
	r := newPublicRig(t)
	r.create(t, "AA", owner)
	writer := r.restarted(t)
	writer.Count = NewCount(CountConfig{Bucket: writer.Bucket, DB: writer.DB, Events: writer.Events, Logger: writer.Logger})
	r.finishedPrivate(t, writer, "AA")
	committed := r.newestRevision(t, "AA")
	require.True(t, writer.Count.Compared())
	require.False(t, writer.Count.Lost("AA", committed), "a project whose entry stands reads as lost")

	r.loseEntry(t, "AA")
	allow := r.refusePreparationsOf(t, "AA")
	for range 2 {
		writer.pass(t.Context())
		require.Equal(t, committed, r.newestRevision(t, "AA"), "control: the database refused AA's new preparation")
		require.True(t, writer.Count.Lost("AA", committed), "AA reads as private although its entry is lost and no new switch has begun")
	}
	allow()
	writer.pass(t.Context())
	require.Contains(t, r.newestRow(t, "AA"), " preparing")
	r.requireCurrentEntry(t, "AA")
	require.False(t, writer.Count.Lost("AA", r.newestRevision(t, "AA")), "AA's new switch reads as lost")
	require.True(t, writer.Count.Lost("AA", committed), "a read from before the new switch takes AA for private")
}

func (r *rig) countedWriter(t *testing.T) *Writer {
	t.Helper()
	writer := r.restarted(t)
	writer.Count = NewCount(CountConfig{Bucket: writer.Bucket, DB: writer.DB, Events: writer.Events, Logger: writer.Logger})
	return writer
}

func TestASecondLossLeavesTheFirstLostRowLost(t *testing.T) {
	r := newPublicRig(t)
	writer := r.countedWriter(t)
	r.finishedPrivate(t, writer, "ONE")
	first := r.newestRevision(t, "ONE")
	r.loseEntry(t, "ONE")
	writer.pass(t.Context())
	require.True(t, writer.Count.Lost("ONE", first))
	r.finishSwitch(t, "ONE")
	writer.pass(t.Context())
	second := r.newestRevision(t, "ONE")
	r.loseEntry(t, "ONE")
	writer.pass(t.Context())
	require.True(t, writer.Count.Lost("ONE", second))
	require.True(t, writer.Count.Lost("ONE", first), "an answer that read the first lost row takes ONE for private after the second loss")
	require.Contains(t, r.newestRow(t, "ONE"), " preparing")
	require.False(t, writer.Count.Lost("ONE", r.newestRevision(t, "ONE")), "ONE's new switch reads as lost")
}

func TestALostEntryThatStandsAgainNoLongerReadsAsLost(t *testing.T) {
	r := newPublicRig(t)
	writer := r.countedWriter(t)
	r.finishedPrivate(t, writer, "ONE")
	earlier := r.newestRevision(t, "ONE")
	r.loseEntry(t, "ONE")
	writer.pass(t.Context())
	r.finishSwitch(t, "ONE")
	writer.pass(t.Context())
	committed, entry := r.newestRevision(t, "ONE"), r.value(t, "ONE")
	r.loseEntry(t, "ONE")
	r.refusePreparationsOf(t, "ONE")
	writer.pass(t.Context())
	require.True(t, writer.Count.Lost("ONE", committed))
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	_, err = kv.Put("ONE", []byte(entry))
	require.NoError(t, err)
	writer.pass(t.Context())
	require.Equal(t, committed, r.newestRevision(t, "ONE"))
	require.False(t, writer.Count.Lost("ONE", committed), "ONE reads as lost although its entry stands again")
	require.True(t, writer.Count.Lost("ONE", earlier), "an answer that read the row before takes ONE for private")
}

func TestALossBesideAKeyThatNobodyCanReadReadsAsGoingPrivate(t *testing.T) {
	r := newPublicRig(t)
	r.create(t, "AA", owner)
	unread := bustest.StartUnreadableCopies(t, r.server, topology.PrivateProjectsBucket)
	relayed := *r
	relayed.server = unread.URL()
	r.bucket = relayed.connect(t, "unread-beside-a-loss")
	writer := r.countedWriter(t)
	r.finishedPrivate(t, writer, "AA")
	r.finishedPrivate(t, writer, "ONE")
	lost, standing := r.newestRevision(t, "AA"), r.newestRevision(t, "ONE")
	unread.Fail(bustest.LastRead, testnats.KVSubject(topology.PrivateProjectsBucket, "ONE"), -1)
	r.loseEntry(t, "AA")
	for range 2 {
		writer.pass(t.Context())
		require.Equal(t, failed, writer.state, "control: nobody can read ONE's entry")
		require.Equal(t, lost, r.newestRevision(t, "AA"), "a pass that cannot read every key changed a project's switch")
		require.True(t, writer.Count.Lost("AA", lost), "AA reads as private although its entry is lost")
		require.False(t, writer.Count.Lost("ONE", standing), "ONE reads as lost although the leader lists its key")
	}
	require.Equal(t, 1, strings.Count(r.logs.String(), "entry was lost"))
	unread.Heal()
	writer.pass(t.Context())
	r.requireCurrentEntry(t, "AA")
	require.False(t, writer.Count.Lost("AA", r.newestRevision(t, "AA")), "AA's new switch reads as lost")
}

func TestASwitchThatAnotherProcessEndsBesideALostEntryIsPutOffToTheNextPass(t *testing.T) {
	r := newPublicRig(t)
	writer := r.countedWriter(t)
	r.setVisibility(t, "ONE", "private")
	writer.pass(t.Context())
	r.requireKeys(t, "ONE")
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	require.NoError(t, kv.Delete("ONE"))
	afterTheRead := storetest.NewCommitBetweenReads("project_privacy_preparations")
	writer.DB = storetest.TracedStore(t, r.database, afterTheRead).Pool
	afterTheRead.Arm(func() { r.finishSwitch(t, "ONE") })
	writer.pass(t.Context())
	require.True(t, afterTheRead.Fired())
	require.Contains(t, r.newestRow(t, "ONE"), " committed", "control: the other process ended the switch after this pass had read it")
	r.requireKeys(t)
	require.True(t, writer.again, "a key that was put off waits for the usual time")
	require.True(t, writer.Count.Lost("ONE", r.newestRevision(t, "ONE")), "ONE reads as private although its entry is lost and no new switch has begun")
	writer.pass(t.Context())
	require.Contains(t, r.newestRow(t, "ONE"), " preparing")
	r.requireCurrentEntry(t, "ONE")
	require.Equal(t, 1, strings.Count(r.logs.String(), "entry was lost"))
}

func TestALostEntryPreparationDoesNotReplaceAPersonsNewerDecision(t *testing.T) {
	r := newPublicRig(t)
	r.setVisibility(t, "ONE", "private")
	r.finishSwitch(t, "ONE")
	projects, err := access.ReadPrivacy(t.Context(), r.database.Pool, map[string]int64{"ONE": 0})
	require.NoError(t, err)
	old := projects["ONE"]
	r.setVisibility(t, "ONE", "public")
	writer := r.restarted(t)
	_, err = writer.prepare(t.Context(), []envoybus.MissingProject{{Project: "ONE", Revision: old.Newest, State: old.NewestState}})
	require.NoError(t, err)
	require.Equal(t, "public", r.visibility(t, "ONE"))
	require.Contains(t, r.newestRow(t, "ONE"), " cancelled")
	require.NotContains(t, r.logs.String(), "entry was lost")
}

func TestALostEntryEmitsItsProductionAlertLine(t *testing.T) {
	r := newPublicRig(t)
	var output bytes.Buffer
	writer := r.restarted(t)
	writer.Logger = slog.New(logging.NewCloudHandler(&output))
	r.setVisibility(t, "ONE", "private")
	writer.pass(t.Context())
	require.NoError(t, r.admin.PurgeStream("KV_envoy_private_projects", &nats.StreamPurgeRequest{Subject: "$KV.envoy_private_projects.ONE"}))
	writer.pass(t.Context())
	found := false
	for _, line := range strings.Split(strings.TrimSpace(output.String()), "\n") {
		if strings.Contains(line, "entry was lost") {
			found = true
			t.Log("PRIVATE_PROJECT_LOST_ENTRY_LOG " + line)
		}
	}
	require.True(t, found, "the real pass emitted no production alert line")
}
