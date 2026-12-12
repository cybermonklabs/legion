//go:build natslive

// Absence: the clock of each context, on the active-owner stream-time clock, counted only once the
// owner has read the presence bucket to its tail and paused across owner outages; the fenced
// retirement it owes at 72 hours; and the wake a copy owes a session absent for 60 seconds.

package protocol_test

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
)

// absenceRun is a partition an absence row drives, and the retirements its ticks owed.
type absenceRun struct {
	t           *testing.T
	p           *protocol.Partition
	seq         uint64
	retirements []string
}

// hours is t0 and h hours.
func hours(h float64) time.Time {
	return t0.Add(time.Duration(h * float64(time.Hour)))
}

// The absence clock's cases, one row each: session ses_a's context c1 and what the owner reads and
// ticks. Each row names the retirement requests its ticks owe, by the tick's hour and the record
// each names.
func TestTheAbsenceClockDecidesEachCase(t *testing.T) {
	const sid = "ses_a"
	ctx := ctxID(1)
	register := func(h float64) func(*absenceRun) {
		return func(r *absenceRun) {
			r.seq++
			step(r.t, r.p, contextSource(r.t, r.seq, sid, ctx, hours(h), protocol.ContextRecord{Kind: protocol.RecordRegistration, Scope: scope("INFRA")}))
		}
	}
	record := func(h float64, rec protocol.ContextRecord) func(*absenceRun) {
		return func(r *absenceRun) {
			r.seq++
			step(r.t, r.p, contextSource(r.t, r.seq, sid, ctx, hours(h), rec))
		}
	}
	presence := func(h float64) func(*absenceRun) {
		return func(r *absenceRun) { r.p.Presence(sid, hours(h)) }
	}
	tail := func(r *absenceRun) { r.p.PresenceTailRead() }
	tick := func(h float64) func(*absenceRun) {
		return func(r *absenceRun) {
			for _, w := range r.p.Tick(hours(h)) {
				if w.Kind != protocol.WriteRetirement || w.Session != sid || w.Context != ctx {
					r.t.Errorf("a tick owes %+v, want only c1's retirement", w)
					continue
				}
				r.retirements = append(r.retirements, timeAndSeq(h, w.NamedSeq))
			}
		}
	}
	restart := func(r *absenceRun) {
		p, err := protocol.New(config(protocol.Config{}, 0, 1), r.p.State())
		if err != nil {
			r.t.Fatal(err)
		}
		r.p = p
	}
	rows := []struct {
		name string
		ops  []func(*absenceRun)
		want []string
	}{
		{
			name: "a session absent just under 72 hours owes no retirement",
			ops:  []func(*absenceRun){register(0), presence(0), tail, tick(0), tick(72 - 1.0/3600)},
		},
		{
			name: "72 hours of absence while an owner is active owe one fenced retirement naming the record read",
			ops:  []func(*absenceRun){register(0), presence(0), tail, tick(0), tick(72), tick(73)},
			want: []string{timeAndSeq(72, 1)},
		},
		{
			name: "no absence is counted before the owner has read the presence tail",
			ops:  []func(*absenceRun){register(0), presence(0), tick(73), tail, tick(73), tick(144.5), tick(145)},
			want: []string{timeAndSeq(145, 1)},
		},
		{
			name: "an owner outage pauses the clock, which a new owner resumes from the state it recovered",
			ops:  []func(*absenceRun){register(0), presence(0), tail, tick(0), tick(40), restart, tail, tick(140), tick(171.9), tick(172)},
			want: []string{timeAndSeq(172, 1)},
		},
		{
			name: "a presence record starts the clock again",
			ops:  []func(*absenceRun){register(0), presence(0), tail, tick(0), tick(70), presence(70), tick(141), tick(142)},
			want: []string{timeAndSeq(142, 1)},
		},
		{
			name: "a context with no presence starts its clock at its record's stored time",
			ops:  []func(*absenceRun){tail, tick(0), register(10), tick(81.9), tick(82)},
			want: []string{timeAndSeq(82, 1)},
		},
		{
			name: "a record stored after the owner read the subject is named by the next retirement",
			ops: []func(*absenceRun){
				register(0), presence(0), tail, tick(0), tick(72),
				record(72.1, protocol.ContextRecord{Kind: protocol.RecordFollow, Cut: 1, Scope: scope("INFRA"), Topics: []string{"notifications.team.alpha"}}),
				tick(73),
			},
			want: []string{timeAndSeq(72, 1), timeAndSeq(73, 2)},
		},
		{
			name: "an owner retirement that takes effect stops the clock",
			ops: []func(*absenceRun){
				register(0), presence(0), tail, tick(0), tick(72),
				record(72.1, protocol.ContextRecord{Kind: protocol.RecordOwnerRetirement, NamedSeq: 1}),
				tick(200),
			},
			want: []string{timeAndSeq(72, 1)},
		},
		{
			name: "a retired context owes no retirement",
			ops: []func(*absenceRun){
				register(0), record(1, protocol.ContextRecord{Kind: protocol.RecordRetirement, Cut: 1, Scope: scope("INFRA")}),
				tail, tick(1), tick(200),
			},
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				run := &absenceRun{t: t, p: onePartition(t, protocol.Config{})}
				for _, op := range row.ops {
					op(run)
				}
				if !slices.Equal(run.retirements, row.want) {
					t.Errorf("the ticks owe retirements %q, want %q", run.retirements, row.want)
				}
			})
		})
	}
}

// timeAndSeq names a retirement by its tick's hour and the record it names.
func timeAndSeq(h float64, seq uint64) string {
	return time.Duration(h*float64(time.Hour)).String() + " names " + string(rune('0'+seq))
}

// A copy to a session that has had no presence for 60 seconds owes one wake of that session, after
// the source's copies, on the lane of each project its copies carry; a session present within the
// 60 seconds owes none.
func TestACopyToASessionWithNoPresenceForSixtySecondsOwesOneWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onePartition(t, protocol.Config{})
		const topic = "notifications.dispatch.issue.INFRA.INFRA-1.updated"
		step(t, p, registration(t, 1, "ses_a", ctxID(1), scope("INFRA"), "notifications.dispatch.>"))
		step(t, p, registration(t, 2, "ses_a", ctxID(2), scope("INFRA", "LEGION"), "notifications.dispatch.>"))
		step(t, p, registration(t, 3, "ses_b", ctxID(3), scope("INFRA", "LEGION")))
		p.Presence("ses_a", at(100))
		p.PresenceTailRead()

		present := step(t, p, source(10, topic, at(159)))
		if wakes := writesOf(present.Writes, protocol.WriteWake); len(wakes) != 0 {
			t.Fatalf("a copy 59 s after the session's presence owes wakes %+v, want none", wakes)
		}
		absent := step(t, p, source(11, topic, at(160)))
		wakes := writesOf(absent.Writes, protocol.WriteWake)
		if len(wakes) != 1 || wakes[0].Session != "ses_a" || !slices.Equal(wakes[0].Projects, []string{"INFRA"}) {
			t.Fatalf("two copies 60 s after the session's presence owe wakes %+v, want one of ses_a on INFRA's lane", wakes)
		}
		if last := absent.Writes[len(absent.Writes)-1]; last.Kind != protocol.WriteWake {
			t.Errorf("the wake is owed before the copies: %+v", absent.Writes)
		}
		never := step(t, p, source(12, contracts.AgentSubject(contracts.NoProject, "ses_b"), at(161)))
		wakes = writesOf(never.Writes, protocol.WriteWake)
		if len(wakes) != 1 || wakes[0].Session != "ses_b" || !slices.Equal(wakes[0].Projects, []string{"INFRA", "LEGION"}) {
			t.Fatalf("a project-less copy to a session never present owes wakes %+v, want one of ses_b on each project's lane", wakes)
		}
	})
}
