package marks_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type result struct {
	name string
	// needs are the calls without which the result cannot come. With any other call failing it has to come.
	needs []string
	holds func(r *rig) bool
}

// TestEachResultNeedsItsOwnCallsAlone has one call fail without end while something happens to a frozen agent. All that
// can be done without that call has to be done.
func TestEachResultNeedsItsOwnCallsAlone(t *testing.T) {
	t.Parallel()
	calls := []string{"none", "mark", "end", "log end", "first held", "last of list", "record", "moves", "read mail", "write mail"}
	with := func(more ...string) []string { return append([]string{"read mail", "write mail"}, more...) }
	lists := func(l marks.List) func(*rig) {
		return func(r *rig) {
			r.slice.mu.Lock()
			r.slice.list, r.slice.last = l, l
			r.slice.mu.Unlock()
			r.marks.ListChanged(session)
		}
	}
	hasEnded := func(r *rig) bool { return r.standing().State == native.MarkStateEnded }
	waits := func(needs ...string) []result {
		return []result{
			{"mail waits", needs, func(r *rig) bool {
				a := r.answer()
				return a != nil && a.ID == r.standing().ID && a.State == native.AnswerStateWaits
			}},
			{"the wait is measured", needs, func(r *rig) bool { return !r.marks.Measure().WaitsSince.IsZero() }},
		}
	}
	notCounted := result{"a mark that has ended is not counted", []string{"mark"}, func(r *rig) bool { return !hasEnded(r) || r.marks.Measure() == marks.Measure{} }}
	for name, row := range map[string]struct {
		happens func(*rig)
		results []result
	}{
		"mail":    {(*rig).arrives, waits(with()...)},
		"no list": {lists(marks.List{}), waits(with()...)},
		"the listener serves": {func(r *rig) {
			r.slice.mu.Lock()
			r.slice.served = true
			r.slice.mu.Unlock()
			r.marks.ListChanged(session)
		}, waits(with("moves")...)},
		"another owner": {lists(marks.List{IsStated: true, Owner: "legion", Log: "log-1"}), []result{
			{"the agent is told", with(), func(r *rig) bool { return r.answer().State != native.AnswerStateNone }}}},
		"the list ends": {lists(marks.List{IsEnded: true, Log: "log-1"}), []result{notCounted,
			{"the mark ends", []string{"mark", "end", "last of list", "log end"}, hasEnded},
			{"the agent is told", with(), func(r *rig) bool { return hasEnded(r) || r.answer().State == native.AnswerStateWaits }}}},
		"the owner ends the mark": {(*rig).ends, []result{notCounted,
			{"the answer goes", with("mark"), func(r *rig) bool { return r.answer() == nil }}}},
		"mail, and then a new mark": {func(r *rig) {
			next := r.mark(second)
			next.At = now.Add(time.Hour)
			r.store.put(session, next)
			r.marks.MarkChanged(owner, session)
		}, []result{
			{"the new mark is counted, and no wait of the last one", []string{"mark"}, func(r *rig) bool {
				return r.marks.Measure() == marks.Measure{Standing: 1, Oldest: now.Add(time.Hour)}
			}}}},
	} {
		for _, call := range calls {
			t.Run(name+"/"+call, func(t *testing.T) {
				t.Parallel()
				bubble(t, func(r *rig) {
					r.frozen()
					if name == "mail, and then a new mark" {
						r.arrives()
						r.works()
						r.slice.mu.Lock()
						r.slice.record.Place.Number = r.slice.newest[session]
						r.slice.mu.Unlock()
					}
					r.store.fail(map[string]string{"mark": "read", "end": "end"}[call], errNoLeader)
					r.slice.fail(call, errNoLeader)
					made := func() int {
						return r.slice.count(call) + r.store.count(map[string]string{"mark": "read", "end": "end"}[call])
					}
					before := made()
					row.happens(r)
					r.passes(5 * time.Second)
					isTold := len(r.takesFailures()) > 0
					if made() > before && call != "none" && !isTold {
						t.Errorf("%q has failed, and nobody is told", call)
					}
					for _, want := range row.results {
						switch isNeeded := slices.Contains(want.needs, call); {
						case want.holds(r):
						case !isNeeded:
							t.Errorf("%s: it does not hold, and it needs no %q", want.name, call)
						case !isTold:
							t.Errorf("%s: it does not hold, and nobody is told", want.name)
						}
					}
					r.slice.heals()
					r.store.heals()
					r.passes(2 * time.Second)
					for _, want := range row.results {
						if !want.holds(r) {
							t.Errorf("%s: not two seconds after every call answers again", want.name)
						}
					}
				})
			})
		}
	}
}

// TestMarksWhoseCallsHangHoldBackNoOther has every read of a record hang, for more marks than there are workers.
func TestMarksWhoseCallsHangHoldBackNoOther(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		others := make([]string, 100)
		for i := range others {
			others[i] = fmt.Sprintf("ses_%d", i)
			r.has(others[i], 7)
			r.sets(others[i], first)
		}
		r.works()
		r.frozen()
		r.slice.hang("record")
		for _, other := range others {
			r.marks.ListChanged(other)
		}
		r.passes(6 * time.Second)
		r.ends()
		r.passes(6 * time.Second)
		require.Nil(r, r.answer(), "no record is needed to clear what is left of a mark that has ended")
	})
}

// TestAWakeThatFailedOnceStillGoesFirst has the first write of a wake fail while many marks are due.
func TestAWakeThatFailedOnceStillGoesFirst(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.then(func(call string) {
			if call == "read mail" {
				time.Sleep(10 * time.Millisecond)
			}
		})
		for n := range 5000 {
			r.marks.MarkChanged(owner, fmt.Sprintf("ses_%d", n))
		}
		r.slice.fail("write mail "+session, errNoLeader)
		r.arrives()
		r.passes(100 * time.Millisecond)
		require.NotEmpty(r, r.takesFailures())
		r.slice.heals()
		r.passes(1100 * time.Millisecond)
		require.Equal(r, native.AnswerStateWaits, r.answer().State)
		r.passes(time.Minute)
	})
}
