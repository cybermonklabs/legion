//go:build testhooks

package session

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

var reapedOnce = map[eventline.SessionEndHow]int{eventline.SessionEndReaped: 1}

type unprovenReads struct {
	natsgo.KeyValue
	inner   bus.KeyValue
	key     string
	failing atomic.Bool
}

func (u *unprovenReads) wrap(kv bus.KeyValue) bus.KeyValue {
	u.KeyValue, u.inner = kv.Legacy(), kv
	return bus.NewKeyValue(u, kv.WatchHandle(), kv.Streams())
}

func (u *unprovenReads) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key == u.key && u.failing.Load() {
		return nil, errLeaderSilent
	}
	return u.inner.NewestFromLeader(ctx, key)
}

// The reaper ends a session gone past the horizon with one reaped line where the leader's read of
// the key before the delete proves the revision the pass judged and deleted is a writer's
// registration of the session: this build's, naming its key, and an earlier build's, naming none,
// whether the pass judged it on its copy or read it again (judgeGone). A record the server wrote
// that reads as the session's registration (a RePublish), and a record whose proving read fails,
// are reaped as before - deleted, counted and logged - and write no line. Control: the line written
// on every reaper delete that landed fails the RePublish and failed-read rows.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAReapWritesAnEndOnlyForAWritersRegistration(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "reap-ends", time.Hour)
	const bound, legacy, judged, republished, unproven = "ses_reap_end_bound", "ses_reap_end_legacy", "ses_reap_end_judged", "ses_reap_end_republished", "ses_reap_end_unproven"
	client := setupNATS(t)
	now := clocktest.New(time.Now())
	logs := &lockedWriter{}
	reads := &unprovenReads{key: unproven}
	r := reapingRegistry(t, client, now.Now, WithSessionLogger(slog.New(slog.NewTextHandler(logs, nil))), WithSessionBucketWrap(reads.wrap))
	kv, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	for _, key := range []string{bound, judged, republished, unproven} {
		if err := r.Put(key, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}); err != nil {
			t.Fatalf("register %s: %v", key, err)
		}
	}
	revision, err := kv.Put(legacy, registrationBody(t, "", now.Now()))
	if err != nil {
		t.Fatalf("store %s's registration: %v", legacy, err)
	}
	awaitApplied(t, r, legacy, revision)
	awaitApplied(t, r, republished, testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, republished, registrationBody(t, republished, now.Now())))
	now.Advance(3 * time.Minute)
	reads.failing.Store(true)

	if _, deleted, err := r.deleteGone(testwait.Context(t), goneCandidate{sessionID: judged, entry: SessionEntry{UpdatedAt: 1}}, nil); err != nil || !deleted {
		t.Fatalf("delete %s with no judged revision = %t, %v; want it judged again and deleted", judged, deleted, err)
	}
	met := metrics.New()
	if got := r.ReapSessions(testwait.Context(t), SessionReaper{Reaped: met.NewCounter("envoy_sessions_reaped_total", "Reaped sessions")}); got != 4 {
		t.Fatalf("the pass reaped %d records, want %s, %s, %s and %s", got, bound, legacy, republished, unproven)
	}
	if got := counterValue(t, met, "envoy_sessions_reaped_total"); got != 4 {
		t.Errorf("envoy_sessions_reaped_total = %d, want 4", got)
	}
	for _, key := range []string{bound, legacy, judged, republished, unproven} {
		requireGone(t, kv, key, "the pass")
	}
	if logged := logs.Lines("session_id=" + unproven); !strings.Contains(logged, "session reaper deleted the record of a session that reached the gone horizon") {
		t.Errorf("the pass logged %q for %s, want its reap", logged, unproven)
	}
	lines.RequireSessionEnds(t, bound, "the reap of this build's registration", reapedOnce)
	lines.RequireSessionEnds(t, legacy, "the reap of an earlier build's registration", reapedOnce)
	lines.RequireSessionEnds(t, judged, "the reap of a registration judged again", reapedOnce)
	lines.RequireSessionEnds(t, republished, "the reap of a RePublished record", nil)
	lines.RequireSessionEnds(t, unproven, "the reap of a record whose leader read failed", nil)
}
