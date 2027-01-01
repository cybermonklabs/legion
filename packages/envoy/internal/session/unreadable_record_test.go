package session

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestASessionWhoseRecordTheLeaderCannotReadIsNotAbsentWhileTheLeaderListsIt(t *testing.T) {
	t.Parallel()
	entry := func(title string) string {
		value, err := json.Marshal(SessionEntry{Port: 1, MachineID: "m1", Title: title, UpdatedAt: time.Now().UnixMilli()})
		if err != nil {
			t.Fatal(err)
		}
		return string(value)
	}
	const unread = "ses_unread"
	damaged := entry(unread)
	conn := kvwatchtest.StartDamagedBucket(t, bus.SessionBucket, damaged,
		[2]string{"ses_before", entry("ses_before")}, [2]string{unread, damaged}, [2]string{"ses_after", entry("ses_after")})
	ctx := testwait.Context(t)
	r, err := OpenSessionRegistry(ctx, conn, WithSessionReplicas(1), WithSessionScanIdleTimeout(time.Second))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	if err := r.watcher.WaitComplete(ctx); err != nil {
		t.Fatalf("the registry's read beside the damaged record: %v", err)
	}
	if _, absent, err := r.RefreshNewestFromLeader(ctx, unread); absent || !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Errorf("the session of the damaged record is absent %t (%v), want %v", absent, err, bus.ErrUnreadableSubject)
	}
	js, err := jetStreamUntilGiveUp(t, conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.PurgeStream("KV_" + bus.SessionBucket); err != nil {
		t.Fatalf("empty the bucket: %v", err)
	}
	if _, absent, err := r.RefreshNewestFromLeader(ctx, unread); !absent || !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("the session of a removed record is absent %t (%v), want it absent and not found", absent, err)
	}
}
