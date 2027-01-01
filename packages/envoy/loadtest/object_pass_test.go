//go:build testhooks

package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const objectPassBuild = "8b249cb88048373307a5bc64df8d1a91037ca459"

func newObjectPassRig(t *testing.T, statements ...string) *startTablesRig {
	return newStartTablesRig(t, append([]string{`alter table public.block_index_event_cursors add column if not exists object_nodes_finished_at timestamptz`}, statements...)...)
}

func objectPassRow(build, finished string) string {
	return `insert into public.block_index_event_cursors (build_commit, event_id, marking_rule, object_nodes_finished_at) values ('` + build + `', 0, 1, ` + finished + `)`
}

func (r *startTablesRig) waitObjectPass(started time.Duration, limit string) error {
	return r.run(r.clk, "-out", filepath.Join(r.dir, "object-pass.json"), "-object-pass-since", time.Now().Add(-started).Format(time.RFC3339), "-build-commit", objectPassBuild, "-limit", limit)
}

func (r *startTablesRig) objectPass() objectPass {
	r.t.Helper()
	p, err := readObjectPass(filepath.Join(r.dir, "object-pass.json"), "null")
	if err != nil {
		r.t.Fatal(err)
	}
	return *p
}

func TestALoadWaitsForAnObjectPassOfItsOwnWorker(t *testing.T) {
	r := newObjectPassRig(t, objectPassRow(objectPassBuild, `now() - interval '3 hours'`), objectPassRow("another build", `now()`))
	ended := make(chan error, 1)
	go func() { ended <- r.waitObjectPass(time.Hour, "30m") }()
	r.clk.AwaitArmed(t, "the wait for an end after the worker's start", 1)
	r.exec(`update public.block_index_event_cursors set object_nodes_finished_at = now() - interval '30 minutes' where build_commit = '` + objectPassBuild + `'`)
	r.clk.Advance(startTablesPoll)
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	if p := r.objectPass(); p.Ended != objectPassSinceStart || p.WaitedS != 5 || p.AgeS == nil || *p.AgeS < 1800 || *p.AgeS > 1860 {
		t.Errorf("an end half an hour old and after the worker's start left the record %+v", p)
	}
}

func TestAnObjectPassOfTheLastTenMinutesLetsALoadStart(t *testing.T) {
	r := newObjectPassRig(t, objectPassRow(objectPassBuild, `now() - interval '9 minutes'`))
	if err := r.waitObjectPass(4*time.Minute, "30m"); err != nil {
		t.Fatal(err)
	}
	if p := r.objectPass(); r.clk.Arms() != 0 || p.Ended != objectPassNotDue || p.AgeS == nil || *p.AgeS < 540 || *p.AgeS > 600 {
		t.Errorf("an end of nine minutes ago, before the worker's start, took %d waits and left the record %+v", r.clk.Arms(), p)
	}
}

func TestAnObjectPassDueAtTheCheckAndNotAtTheWorkersStartIsWaitedFor(t *testing.T) {
	r := newObjectPassRig(t, objectPassRow(objectPassBuild, `now() - interval '11 minutes'`))
	r.clk.MoveAtEachArm(t)
	if err := r.waitObjectPass(4*time.Minute, "12s"); !errors.Is(err, errObjectPass) {
		t.Errorf("an end seven minutes before the worker's start and eleven before the check ended with %v, want %v", err, errObjectPass)
	}
}

func TestAnObjectPassThatDoesNotEndEndsTheWaitAtItsLimit(t *testing.T) {
	r := newObjectPassRig(t, objectPassRow(objectPassBuild, `null`))
	r.clk.MoveAtEachArm(t)
	err := r.waitObjectPass(time.Hour, "12s")
	if !errors.Is(err, errObjectPass) {
		t.Fatalf("a row with no end ended with %v, want %v", err, errObjectPass)
	}
	for _, want := range []string{"block_index_event_cursors.object_nodes_finished_at", objectPassBuild, "12 s"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure %q names no %s", err, want)
		}
	}
	if p := r.objectPass(); !p.Column || p.FinishedAt != nil || p.Ended != "" || p.LimitS != 12 || p.WaitedS != 12 {
		t.Errorf("the record past the limit is %+v", p)
	}
}

func TestARunsRecordSaysWhatItsObjectPassesWrote(t *testing.T) {
	r := newObjectPassRig(t, objectPassRow(objectPassBuild, `now()`))
	for _, c := range []struct{ statement, lines, want string }{
		{`select 1`, `{"lines":0,"object_nodes":0,"orphans_gone":0,"stale_lenses_gone":0}`, "no pass has written anything"},
		{`select 1`, `{"lines":2,"object_nodes":435,"orphans_gone":4,"stale_lenses_gone":1}`, "WROTE 435 object nodes, 4 orphans gone and 1 stale lenses gone (2 lines)"},
		{`select 1`, `null`, "was not read from the workers' logs"},
		{`alter table public.block_index_event_cursors drop column object_nodes_finished_at`, `null`, "the database has no block_index_event_cursors.object_nodes_finished_at"},
	} {
		r.exec(c.statement)
		if err := r.waitObjectPass(time.Hour, "30m"); err != nil || r.clk.Arms() != 0 {
			t.Fatalf("after %q the wait took %d waits and ended with %v", c.statement, r.clk.Arms(), err)
		}
		if err := r.run(r.clk, "-limit", "30m", "-object-pass", filepath.Join(r.dir, "object-pass.json"), "-object-pass-lines", c.lines); err != nil {
			t.Fatal(err)
		}
		if lines := strings.Join(startTablesText(r.dir), "\n"); !strings.Contains(lines, c.want) {
			t.Errorf("with the lines %s the report says no %q:\n%s", c.lines, c.want, lines)
		}
	}
}
