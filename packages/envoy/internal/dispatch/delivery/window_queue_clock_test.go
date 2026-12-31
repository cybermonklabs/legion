package delivery

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestQueueHistoryUsesDatabaseTimeDespitePodClockSkew(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	fake.mu.Lock()
	fake.queue = []any{map[string]any{"headCommit": map[string]any{"oid": "group-7"}, "pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"}}}
	fake.mu.Unlock()
	var before, after, recorded time.Time
	if err := r.pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	podNow := before.Add(7 * time.Minute)
	r.clock = clocktest.New(podNow)
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	read, err := r.readQueue(t.Context(), repo, &windowPassCost{})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if err := r.pool.QueryRow(t.Context(), `select read_at from merge_bot_queue_reads where repo = 'acme/widgets'`).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded.Before(before) || recorded.After(after) || !recorded.Equal(read.started) {
		t.Fatalf("queue read_at=%v, read.started=%v; want one database time within [%v, %v]", recorded, read.started, before, after)
	}
	if !r.clock.Now().Equal(podNow) || !podNow.After(after) || recorded.Equal(podNow) {
		t.Fatalf("skew control did not separate the clocks: pod=%v database read=%v upper bound=%v", r.clock.Now(), recorded, after)
	}
}
