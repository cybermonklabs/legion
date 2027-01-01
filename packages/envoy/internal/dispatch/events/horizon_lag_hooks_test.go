//go:build testhooks

package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestHorizonLagLineNamesTheLongestCallOfEachStageSinceTheLineBefore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const acquire, observe, persist = 2 * time.Second, 3 * time.Second, 5 * time.Second
	seen := scriptedObservation{newest: 8, newestAt: horizonTestStart, xid: 101, selfProves: true}
	rig := newPersistHeldHorizon(t, nil, seen, seen, seen)
	logged := &storetest.LockedLog{}
	rig.horizon.logger = slog.New(slog.NewTextHandler(logged, nil))
	acquiring := takes(rig.fake, acquire)
	rig.db.acquiring = func(context.Context) error { acquiring(); return nil }
	rig.db.observed = takes(rig.fake, observe)
	blocks := NewHorizon(&scriptedHorizonDB{script: []scriptedObservation{seen}}).Named("block_index")
	blocks.clock, blocks.logger = rig.fake, rig.horizon.logger

	first := safeInBackground(ctx, rig.horizon)
	testwait.Receive(t, "observation 1's persist write to start", rig.persistEntered)
	rig.fake.Advance(persist)
	rig.releasePersist()
	if got := testwait.Receive(t, "the caller that started observation 1 to return", first); got.err != nil {
		t.Fatalf("observation 1: %v", got.err)
	}
	if _, err := blocks.Safe(ctx); err != nil {
		t.Fatalf("the observation of the other horizon: %v", err)
	}
	for number := 2; number <= 3; number++ {
		if _, err := rig.horizon.Safe(ctx); err != nil {
			t.Fatalf("observation %d: %v", number, err)
		}
		rig.fake.Advance(horizonLagEvery)
	}

	lines := lagLines(logged, "events")
	if len(lines) != 3 {
		t.Fatalf("three observations a second or more apart logged %d lag lines, want 3:\n%s", len(lines), logged.String())
	}
	wantLongest(t, lines[0], acquire, observe, 0)
	wantLongest(t, lines[1], 0, 0, persist)
	wantLongest(t, lines[2], 0, 0, 0)
	others := lagLines(logged, "block_index")
	if len(others) != 1 {
		t.Fatalf("the other horizon's observation logged %d lag lines, want 1:\n%s", len(others), logged.String())
	}
	wantLongest(t, others[0], 0, 0, 0)
}

func TestHorizonLagLineCountsAWriteOfTheHorizonThatFailed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const persist = 5 * time.Second
	seen := scriptedObservation{newest: 8, newestAt: horizonTestStart, xid: 101, selfProves: true}
	rig := newPersistHeldHorizon(t, nil, seen, seen)
	rig.db.persistErr = errors.New("connection refused")
	logged := &storetest.LockedLog{}
	rig.horizon.logger = slog.New(slog.NewTextHandler(logged, nil))
	first := safeInBackground(ctx, rig.horizon)
	testwait.Receive(t, "observation 1's persist write to start", rig.persistEntered)
	rig.fake.Advance(persist)
	rig.releasePersist()
	if got := testwait.Receive(t, "the caller that started observation 1 to return", first); got.err != nil {
		t.Fatalf("observation 1: %v", got.err)
	}
	if !strings.Contains(logged.String(), "could not persist the event horizon") {
		t.Fatalf("the write of the horizon did not fail:\n%s", logged.String())
	}
	if _, err := rig.horizon.Safe(ctx); err != nil {
		t.Fatalf("observation 2: %v", err)
	}
	lines := lagLines(logged, "events")
	if len(lines) != 2 {
		t.Fatalf("two observations %s apart logged %d lag lines, want 2:\n%s", persist, len(lines), logged.String())
	}
	wantLongest(t, lines[1], 0, 0, persist)
}

func TestHorizonLagLineCountsAPassedOverObservationOnceItEnds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hung := newObservationHold()
	rig := startPassOver(ctx, t, map[int32]observationHold{1: hung}, func() {},
		scriptedObservation{newest: 8, newestAt: horizonTestStart, xid: 101, selfProves: true},
		scriptedObservation{newest: 8, newestAt: horizonTestStart, xid: 102, selfProves: true},
		scriptedObservation{newest: 8, newestAt: horizonTestStart, xid: 103, selfProves: true},
	)
	rig.passTheBound(t)
	for i := range 2 {
		if got := testwait.Receive(t, fmt.Sprintf("caller %d of 2 to return past the hung observation", i+1), rig.answers); got.err != nil {
			t.Fatalf("observe past the hung observation: %v", got.err)
		}
	}
	rig.fake.Advance(horizonLagEvery)
	close(hung.release)
	testwait.Receive(t, "the hung observation's run to end", rig.first.finished)
	if _, err := rig.horizon.Safe(ctx); err != nil {
		t.Fatalf("the observation after the hung one ended: %v", err)
	}
	var passed, lines []string
	for _, line := range lagLines(rig.logged, "events") {
		if strings.Contains(line, "passed_over=true") {
			passed = append(passed, line)
		} else {
			lines = append(lines, line)
		}
	}
	if len(passed) != 1 || len(lines) != 2 {
		t.Fatalf("a pass-over and two observations that ended a second apart logged %d and %d lag lines, want 1 and 2:\n%s", len(passed), len(lines), rig.logged.String())
	}
	wantLongest(t, passed[0], 0, 0, 0)
	wantLongest(t, lines[0], 0, 0, 0)
	wantLongest(t, lines[1], 0, horizonObservationBound+horizonLagEvery, 0)
}
