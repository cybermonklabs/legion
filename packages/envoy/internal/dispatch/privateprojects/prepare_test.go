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

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
