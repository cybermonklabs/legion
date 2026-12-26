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

// absenceRun is a partition an absence row drives, the context's heads, and the retirement
// requests its ticks owed.
type absenceRun struct {
	t           *testing.T
	p           *protocol.Partition
	h           *contextHeads
	seq         uint64
	retirements []string
}

// hours is t0 and h hours.
func hours(h float64) time.Time {
	return t0.Add(time.Duration(h * float64(time.Hour)))
}

// The absence clock's cases, one row each: session ses_a's context c1 and what the owner reads and
// ticks. Each row names the retirement requests its ticks owe, by the tick's hour and the head
// key's revision each names.
func TestTheAbsenceClockDecidesEachCase(t *testing.T) {
	const sid = "ses_a"
	ctx := ctxID(1)
	head := func(h float64, next func(r *absenceRun) protocol.Source) func(*absenceRun) {
		return func(r *absenceRun) {
			r.seq++
			src := next(r)
			src.StoredAt = hours(h)
			step(r.t, r.p, src)
		}
	}
	register := func(h float64) func(*absenceRun) {
		return head(h, func(r *absenceRun) protocol.Source { return r.h.register(r.seq) })
	}
	follow := func(h float64) func(*absenceRun) {
		return head(h, func(r *absenceRun) protocol.Source { return r.h.follow(r.seq, "notifications.team.alpha") })
	}
	retire := func(h float64) func(*absenceRun) {
		return head(h, func(r *absenceRun) protocol.Source { return r.h.retire(r.seq) })
	}
	confirm := func(h float64) func(*absenceRun) {
		return head(h, func(r *absenceRun) protocol.Source { return r.h.confirm(r.seq, 1) })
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
				r.retirements = append(r.retirements, timeAndSeq(h, w.Revision))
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
			name: "72 hours of absence while an owner is active owe one retirement request naming the head key's revision read",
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
			name: "a head stored after the owner read the key moves the revision the next request names",
			ops: []func(*absenceRun){
				register(0), presence(0), tail, tick(0), tick(72), follow(72.1), tick(73),
			},
			want: []string{timeAndSeq(72, 1), timeAndSeq(73, 2)},
		},
		{
			name: "a head that takes no effect moves the revision too: a confirmation",
			ops: []func(*absenceRun){
				register(0), presence(0), tail, tick(0), tick(72), confirm(72.1), tick(73),
			},
			want: []string{timeAndSeq(72, 1), timeAndSeq(73, 2)},
		},
		{
			name: "the retirement catch-up commits on the request stops the clock",
			ops: []func(*absenceRun){
				register(0), presence(0), tail, tick(0), tick(72), retire(72.1), tick(200),
			},
			want: []string{timeAndSeq(72, 1)},
		},
		{
			name: "a retired context owes no retirement",
			ops: []func(*absenceRun){
				register(0), retire(1), tail, tick(1), tick(200),
			},
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				run := &absenceRun{t: t, p: onePartition(t, protocol.Config{}), h: newContext(t, sid, ctx, scope("INFRA"))}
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

// A retirement request a tick answered stays owed while the core holds its context registered at
// the revision it names and the session shows no presence (Partition.RetirementOwed): a presence
// record, a head that moves the revision and the retirement's commit each end it, and a context
// whose absence has not reached the limit owes none.
func TestARetirementRequestStaysOwedWhileItsSessionStaysAbsentAtItsRevision(t *testing.T) {
	const sid = "ses_a"
	ctx := ctxID(1)
	head := func(h float64, next func(r *absenceRun) protocol.Source) func(*absenceRun) {
		return func(r *absenceRun) {
			r.seq++
			src := next(r)
			src.StoredAt = hours(h)
			step(r.t, r.p, src)
		}
	}
	register := head(0, func(r *absenceRun) protocol.Source { return r.h.register(r.seq) })
	follow := head(72.1, func(r *absenceRun) protocol.Source { return r.h.follow(r.seq, "notifications.team.alpha") })
	retire := head(72.1, func(r *absenceRun) protocol.Source { return r.h.retire(r.seq) })
	presence := func(r *absenceRun) { r.p.Presence(sid, hours(72.5)) }
	tick := func(h float64) func(*absenceRun) {
		return func(r *absenceRun) { r.p.Tick(hours(h)) }
	}
	absent := []func(*absenceRun){register, func(r *absenceRun) { r.p.Presence(sid, hours(0)) }, func(r *absenceRun) { r.p.PresenceTailRead() }, tick(0), tick(72)}
	for _, row := range []struct {
		name string
		ops  []func(*absenceRun)
		owed map[uint64]bool
	}{
		{"the request a tick answered is owed", absent, map[uint64]bool{1: true, 2: false}},
		{"a presence record ends it", append(slices.Clone(absent), presence), map[uint64]bool{1: false}},
		{"a head that moves the revision ends it", append(slices.Clone(absent), follow), map[uint64]bool{1: false, 2: false}},
		{"the next tick owes the request of the revision the head moved to", append(slices.Clone(absent), follow, tick(73)), map[uint64]bool{1: false, 2: true}},
		{"the retirement's commit ends it", append(slices.Clone(absent), retire), map[uint64]bool{1: false, 2: false}},
		{"a context absent under the limit owes none", absent[:4:4], map[uint64]bool{1: false}},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				run := &absenceRun{t: t, p: onePartition(t, protocol.Config{}), h: newContext(t, sid, ctx, scope("INFRA"))}
				for _, op := range row.ops {
					op(run)
				}
				for revision, want := range row.owed {
					if got := run.p.RetirementOwed(sid, ctx, revision); got != want {
						t.Errorf("the request naming revision %d is owed %t, want %t", revision, got, want)
					}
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

func TestConfiguredAbsenceAndWakeBoundsKeepTheirDefaultsOrUseTheirOverrides(t *testing.T) {
	for _, row := range []struct {
		name          string
		override      bool
		absence, wake time.Duration
	}{
		{"defaults", false, 72 * time.Hour, 60 * time.Second},
		{"overrides", true, 3 * time.Second, 2 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg := protocol.Config{}
			if row.override {
				cfg.AbsenceLimit, cfg.WakeAfter = row.absence, row.wake
			}
			p := onePartition(t, cfg)
			registered := registration(t, 1, "ses_a", ctxID(1), scope("INFRA"), "notifications.dispatch.>")
			registered.StoredAt = t0
			step(t, p, registered)
			p.Presence("ses_a", t0)
			p.PresenceTailRead()
			p.Tick(t0)
			if writes := p.Tick(t0.Add(row.absence - time.Nanosecond)); len(writes) != 0 {
				t.Fatalf("retirement before the absence bound: %+v", writes)
			}
			if writes := p.Tick(t0.Add(row.absence)); len(writes) != 1 || writes[0].Kind != protocol.WriteRetirement {
				t.Fatalf("retirement at the absence bound: %+v; want one request", writes)
			}
			topic := "notifications.dispatch.issue.INFRA.INFRA-1.updated"
			before := step(t, p, source(2, topic, t0.Add(row.wake-time.Nanosecond)))
			if wakes := writesOf(before.Writes, protocol.WriteWake); len(wakes) != 0 {
				t.Fatalf("wake before its bound: %+v", wakes)
			}
			atBound := step(t, p, source(3, topic, t0.Add(row.wake)))
			if wakes := writesOf(atBound.Writes, protocol.WriteWake); len(wakes) != 1 {
				t.Fatalf("wake at its bound: %+v; want one", wakes)
			}
		})
	}
}
