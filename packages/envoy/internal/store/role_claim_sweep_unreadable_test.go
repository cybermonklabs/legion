package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/kvwatch/kvwatchtest"
	natsgo "github.com/nats-io/nats.go"
)

const (
	degradedUndecodableClaims = 30
	degradedRefusedKeys       = 5
	degradedMixedUndecodable  = 3
)

func unreadableRoleBucketRegistry(t *testing.T, session string, held []string) (*Registry, natsgo.KeyValue) {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, rawInterests := coldRegistry(t, conn)
	rawRoles := reg.roles().Legacy()
	for _, role := range held {
		putRenewedRoleClaim(t, rawRoles, role, session, roleClaimInstance, reg.now())
	}
	putInterest(t, rawInterests, Interest{SessionID: session, MachineID: "m1", Topics: []string{"notifications.chat"}}, reg.now)
	if err := reg.RoleViewErr(); err == nil {
		t.Fatal("the registry's role claim view can be served, so these cases would never reach the fallback")
	}
	return reg, rawRoles
}

func TestARoleClaimPassBesideADamagedClaimOfAQuietBucketFreesTheOthers(t *testing.T) {
	t.Parallel()
	const liveWindow = time.Minute
	expired := func(grant string) string {
		at := registryClockStart.Add(-2 * liveWindow).UnixMilli()
		value, err := json.Marshal(RoleClaim{HolderSessionID: "ses_gone", ClientInstanceID: roleClaimInstance, ClaimedAt: at, RenewedAt: at, GrantID: grant})
		if err != nil {
			t.Fatalf("encode the %s claim: %v", grant, err)
		}
		return string(value)
	}
	damaged := expired("damaged")
	reg, _ := coldRegistry(t, kvwatchtest.StartDamagedBucket(t, bus.RoleClaimBucket, damaged,
		[2]string{"before", expired("before")}, [2]string{"damaged", damaged}, [2]string{"after", expired("after")}))
	idle := clocktest.New(registryClockStart)
	reg.timers = idle
	type passed struct {
		sweep RoleClaimSweep
		err   error
	}
	done := make(chan passed, 1)
	go func() {
		sweep, err := reg.ReapRoleClaims(testwait.Context(t), func(string) bool { return false }, 0, liveWindow)
		done <- passed{sweep, err}
	}()
	testwait.Until(t, "the pass's scan to arm its idle wait after the two healthy claims", func() (int, bool) { return idle.Arms(), idle.Arms() > 2 })
	idle.Advance(kvwatch.ScanIdleTimeout)
	if got := testwait.Receive(t, "the pass to end", done); got.err != nil || got.sweep != (RoleClaimSweep{Reaped: 2}) {
		t.Fatalf("the pass beside the damaged claim = %+v, %v; want the two healthy claims freed and no error", got.sweep, got.err)
	}
	if _, err := reg.roles().GetListedFromLeader(testwait.Context(t), "damaged"); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the damaged claim reads %v after the pass, want it left as it was (%v)", err, bus.ErrUnreadableSubject)
	}
}

func storeUndecodableRoleClaims(t *testing.T, kv natsgo.KeyValue, prefix string, count int) []string {
	t.Helper()
	roles := make([]string, 0, count)
	for i := range count {
		role := fmt.Sprintf("%s-%02d", prefix, i)
		if _, err := kv.Put(role, []byte(`["not a role claim"]`)); err != nil {
			t.Fatalf("store a record this build cannot decode under %s: %v", role, err)
		}
		roles = append(roles, role)
	}
	return roles
}

func storeRoleClaimsUnderRefusedKeys(t *testing.T, kv natsgo.KeyValue, holder string, letters []string) []string {
	t.Helper()
	keys := make([]string, 0, len(letters))
	for i, letter := range letters {
		_, key := testnats.LegacyKeys(bus.RoleClaimBucket, letter)
		key = key[:len(key)-i]
		if _, err := kv.Put(key, []byte(`{"holder_session_id":"`+holder+`"}`)); err != nil {
			t.Fatalf("store the %d-byte key an earlier listener left: %v", len(key), err)
		}
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// If this test fails because it is brittle, delete it.
func TestTheDeregistrationsFallbackSummarizesTheClaimsItCannotReadInOneLinePerClass(t *testing.T) {
	t.Parallel()
	const (
		undecodableLine = "role registry could not read stored claims while releasing a session's claims; they stay in the bucket, unreleased by this deregistration, and role and error are the first claim's"
		refusedLine     = "role registry left stored claims it cannot read to the role reaper while releasing a session's claims; key_bytes and error are the first claim's"
	)

	t.Run("every claim of the bucket but the session's own is a record it cannot decode and one line carries them all", func(t *testing.T) {
		t.Parallel()
		const session = "ses_degraded_undecodable"
		held := []string{"degraded-held-a", "degraded-held-b"}
		reg, rawRoles := unreadableRoleBucketRegistry(t, session, held)
		logs, logger := ownLogs()
		reg.log = logger
		undecodable := storeUndecodableRoleClaims(t, rawRoles, "unreadable", degradedUndecodableClaims)

		if _, err := reg.Remove(testwait.Context(t), session, nil, releasedByItsProcess, nil); err != nil {
			t.Fatalf("Remove(%s) over a bucket whose every other claim is a record this build cannot decode: %v, want both of its own claims released and no error", session, err)
		}
		if wrote := logLines(logs, undecodableLine); wrote != 1 {
			t.Fatalf("the sweep wrote %d lines over %d claims it could not read, want the one summary line a degraded deregistration pays for. the log is:\n%s",
				wrote, len(undecodable), logs.String())
		}
		line := logLine(t, logs, undecodableLine)
		for _, want := range []string{
			"session_id=" + session,
			fmt.Sprintf("claims=%d", len(undecodable)),
			"role=" + undecodable[0],
			ErrMalformedRoleClaim.Error(),
		} {
			if !strings.Contains(line, want) {
				t.Fatalf("the sweep's one line for the %d claims it could not read = %s; want it to carry %q, which is how many it left, the first it met and why",
					len(undecodable), line, want)
			}
		}
		if wrote := logLines(logs, refusedLine); wrote != 0 {
			t.Fatalf("the sweep wrote %d lines about claims under keys the bus refuses, over a bucket holding none; want none", wrote)
		}
		for _, role := range held {
			assertRoleHolder(t, reg, role, "")
		}
		assertInterestTopicsForSession(t, reg, session)
		scanned, err := reg.roleClaimsUntil(context.Background())
		if err != nil {
			t.Fatalf("list the role bucket's keys after the deregistration: %v", err)
		}
		if kept := scannedRoleNames(scanned); !slices.Equal(kept, undecodable) {
			t.Fatalf("the bucket holds %v after the deregistration, want the %d records it could not read with both of %s's claims released",
				kept, len(undecodable), session)
		}
	})

	t.Run("claims under keys the bus refuses and records it cannot decode are counted apart, one line each", func(t *testing.T) {
		t.Parallel()
		const session = "ses_degraded_both_classes"
		held := []string{"both-held-a", "both-held-b"}
		reg, rawRoles := unreadableRoleBucketRegistry(t, session, held)
		logs, logger := ownLogs()
		reg.log = logger
		refused := storeRoleClaimsUnderRefusedKeys(t, rawRoles, "ses_legacy_holder", []string{"a", "b", "c", "d", "e"})
		undecodable := storeUndecodableRoleClaims(t, rawRoles, "unreadable", degradedMixedUndecodable)

		if _, err := reg.Remove(testwait.Context(t), session, nil, releasedByItsProcess, nil); err != nil {
			t.Fatalf("Remove(%s) over a bucket holding claims of both classes it cannot read: %v, want both of its own claims released and no error", session, err)
		}

		if wrote := logLines(logs, refusedLine); wrote != 1 {
			t.Fatalf("the sweep wrote %d lines over %d claims stored under keys it cannot read, want one. the log is:\n%s", wrote, len(refused), logs.String())
		}
		line := logLine(t, logs, refusedLine)
		for _, want := range []string{
			"session_id=" + session,
			fmt.Sprintf("claims=%d", len(refused)),
			fmt.Sprintf("key_bytes=%d", len(refused[0])),
			fmt.Sprintf("a key of %d bytes", len(refused[0])),
		} {
			if !strings.Contains(line, want) {
				t.Fatalf("the sweep's one line for the %d claims under keys it cannot read = %s; want it to carry %q",
					len(refused), line, want)
			}
		}

		if wrote := logLines(logs, undecodableLine); wrote != 1 {
			t.Fatalf("the sweep wrote %d lines over %d records it could not decode, want one. the log is:\n%s", wrote, len(undecodable), logs.String())
		}
		line = logLine(t, logs, undecodableLine)
		for _, want := range []string{
			"session_id=" + session,
			fmt.Sprintf("claims=%d", len(undecodable)),
			"role=" + undecodable[0],
			ErrMalformedRoleClaim.Error(),
		} {
			if !strings.Contains(line, want) {
				t.Fatalf("the sweep's one line for the %d records it could not decode = %s; want it to carry %q",
					len(undecodable), line, want)
			}
		}

		for _, role := range held {
			assertRoleHolder(t, reg, role, "")
		}
		assertInterestTopicsForSession(t, reg, session)
		scanned, err := reg.roleClaimsUntil(context.Background())
		if err != nil {
			t.Fatalf("list the role bucket's keys after the deregistration: %v", err)
		}
		kept := scannedRoleNames(scanned)
		if len(kept) != len(refused)+len(undecodable) {
			t.Fatalf("the bucket holds %d claims after the deregistration, want the %d it could not read with both of %s's claims released",
				len(kept), len(refused)+len(undecodable), session)
		}
		for _, role := range held {
			if slices.Contains(kept, role) {
				t.Fatalf("%s's claim on %s is still in the bucket, want it released by the deregistration", session, role)
			}
		}
	})
}
