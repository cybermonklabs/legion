package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each cutoff holds a value that some reader took for a claim: a text is the holder of an old claim, and an
// object without a holder is a claim that nobody can read.
func TestNoReaderOfTheRoleBucketTakesACutoffForAClaim(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(registryClockStart)
	hourAgo := func() time.Time { return registryClockStart.Add(-time.Hour) }
	cutoffs := map[string]uint64{}
	for group, value := range map[contracts.CutoffGroup]string{contracts.CutoffSmall: "ses_gone", contracts.CutoffRest: `{"v":1}`} {
		key := contracts.CutoffKey(group)
		if cutoffs[key], err = raw.Put(key, []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	putRoleClaim(t, raw, "planner", "ses_gone", hourAgo)
	putRoleClaim(t, raw, "reviewer", "ses_live", hourAgo)
	logs, logger := ownLogs()
	registry, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1), WithClock(fake.Now), WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}

	if held, err := registry.RolesHeldBy("ses_gone"); err != nil || !slices.Equal(held, []string{"planner"}) {
		t.Errorf("the cache of claims lets ses_gone hold %q (%v), want planner alone", held, err)
	}
	if raise, err := registry.RaiseHolderEpochs(context.Background()); err != nil || raise.Raised != 2 || raise.Unreadable != 0 || raise.Changed != 0 || len(raise.Failures) != 0 {
		t.Errorf("the raise of the epochs answered %+v, %v, want the two claims raised and nothing else met", raise, err)
	}
	sweep, err := registry.ReapRoleClaims(context.Background(), func(session string) bool { return session == "ses_live" }, 0, 0)
	if want := (RoleClaimSweep{Reaped: 1}); err != nil || sweep != want {
		t.Errorf("the reaper answered %+v, %v, want planner's claim reaped and nothing skipped", sweep, err)
	}
	for key, revision := range cutoffs {
		if entry, err := raw.Get(key); err != nil || entry.Revision() != revision {
			t.Errorf("the cutoff %s is %v (%v) after them, want it as it was written, at %d", key, entry, err, revision)
		}
	}
	if text := logs.String(); strings.Contains(text, "cutoff") {
		t.Errorf("a cutoff is in the log:\n%s", text)
	}
}
