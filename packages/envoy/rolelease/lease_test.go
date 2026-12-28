package rolelease_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var (
	now       = time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	architect = rolelease.Role{Project: "ACME", Name: "legion-acme-acme-12-architect"}
)

const (
	ctxA     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	ctxB     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	oldEpoch = uint64(1798390800000000)
)

func ago(d time.Duration) time.Time { return now.Add(-d) }

func seeing(projects ...string) native.Visibility {
	return native.Visibility{Known: true, Projects: append([]string{}, projects...)}
}

func heldBy(change ...func(*rolelease.Lease)) rolelease.Lease {
	l := rolelease.Lease{Role: architect, Epoch: oldEpoch, Holder: &rolelease.Holder{
		Session: "s1", Process: "p1", Principal: "ann", Context: ctxA, Owner: "watch-1", Sees: seeing("ACME"), ClaimedAt: ago(time.Hour),
	}}
	for _, c := range change {
		c(&l)
	}
	return l
}

func released(at, gap time.Time) rolelease.Lease {
	return rolelease.Lease{Role: architect, Epoch: oldEpoch, ReleasedAt: at, GapAt: gap}
}

func TestEpochStartsAtTheClock(t *testing.T) {
	clock := uint64(now.UnixMicro())
	if clock-oldEpoch != uint64(time.Hour/time.Microsecond) {
		t.Fatalf("oldEpoch is %d, and the clock %d", oldEpoch, clock)
	}
	for _, row := range []struct {
		what       string
		last, want uint64
	}{
		{"no epoch is known", 0, clock},
		{"the last one is older", oldEpoch, clock},
		{"the last one is this microsecond", clock, clock + 1},
		{"the last one is ahead of the clock", clock + 7, clock + 8},
	} {
		if got := rolelease.NextEpoch(row.last, now); got != row.want {
			t.Errorf("%s: %d, want %d", row.what, got, row.want)
		}
	}
}

func TestAGapIsNotedAndShown(t *testing.T) {
	for _, row := range []struct {
		what                 string
		lease                rolelease.Lease
		note, restored, want time.Time
	}{
		{"no gap", heldBy(), time.Time{}, time.Time{}, time.Time{}},
		{"noted in a lease", heldBy(), ago(time.Minute), time.Time{}, ago(time.Minute)},
		{"noted without a lease", rolelease.Lease{Role: architect}, ago(time.Minute), time.Time{}, ago(time.Minute)},
		{"an older one comes late", released(ago(time.Hour), ago(time.Minute)), ago(time.Hour), time.Time{}, ago(time.Minute)},
		{"the group was restored since", heldBy(), ago(time.Hour), ago(time.Minute), ago(time.Minute)},
		{"the group was restored before", heldBy(), ago(time.Minute), ago(time.Hour), ago(time.Minute)},
		{"the group was restored 72 hours ago", heldBy(), time.Time{}, ago(72 * time.Hour), time.Time{}},
	} {
		noted := row.lease
		if !row.note.IsZero() {
			noted = noted.WithGap(row.note)
		}
		if got := noted.Gap(row.restored, now); !got.Equal(row.want) {
			t.Errorf("%s: shows %v, want %v", row.what, got, row.want)
		}
		if noted.Epoch != row.lease.Epoch || noted.None() != row.lease.None() || noted.Holder != row.lease.Holder {
			t.Errorf("%s: the gap changed the holder or its epoch: %+v", row.what, noted)
		}
	}
}

func TestACopyOlderThanTheClaimIsARepeat(t *testing.T) {
	claimed := heldBy().Holder.ClaimedAt
	for first, want := range map[time.Time]bool{claimed.Add(-time.Millisecond): true, claimed: false, now: false} {
		if got := heldBy().Repeat(first); got != want {
			t.Errorf("a copy of %v: repeat %v", first, got)
		}
	}
}
