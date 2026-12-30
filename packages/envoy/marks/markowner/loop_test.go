package markowner_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markowner"
	"github.com/sjawhar/envoy/marks/markstore"
)

func TestAnAgentSleepsUntilMailWaitsAndItsMarkEndsOnceItRuns(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.record.title = "a\ntitle " + strings.Repeat("é", 200) }, func(r *rig) {
		began := time.Now()
		r.freezes()
		mark, agent := r.mark(), r.record.get()
		require.Equal(r, native.MarkStateStands, mark.State)
		require.Equal(r, agent.MarkID, mark.ID)
		require.WithinRange(r, mark.At, began, began.Add(2*marks.SecondLookAfter))
		require.Equal(r, "a machine", mark.Host)
		require.Equal(r, "a title "+strings.Repeat("é", 124), mark.Title)

		r.after(10 * time.Minute)
		require.Equal(r, agent, r.record.get(), "the agent sleeps on")
		require.Equal(r, mark, r.mark())

		r.answers(native.MarkKindMail, native.Answer{ID: mark.ID, State: native.AnswerStateWaits, Since: time.Now()})
		require.Equal(r, marks.AgentStarting, r.record.get().State)
		require.Equal(r, []string{"mail: waits since " + time.Now().UTC().Format(time.RFC3339)}, r.record.whys)
		r.after(10 * time.Minute)
		require.Equal(r, native.MarkStateStands, r.mark().State, "the mark stands until the agent has reported back")

		r.record.changes(reportsBack)
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.Equal(r, native.MarkEndResumed, r.mark().Reason)
		r.rests()
		require.Empty(r, r.failures)
	})
}

func TestAnAgentIsFrozenAtItsSecondAnswerThoughItsRowIsBusy(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.suspends()
		id := r.record.get().MarkID
		for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
			r.record.mu.Lock()
			r.record.busy = 2
			r.record.mu.Unlock()
			r.answers(kind, native.Answer{ID: id, State: native.AnswerStateNone})
		}
		require.Equal(r, marks.AgentSuspended, r.record.get().State, "without the next pass")
		require.Empty(r, r.failures)
	})
}

func TestTheProgramAndAPassAtOnceWriteOneMark(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.hub.mu.Lock()
		r.delay, r.isDeaf, r.writes = 10*time.Millisecond, true, nil
		r.hub.mu.Unlock()
		r.record.changes(marks.Agent.Suspend)
		time.Sleep(markowner.PassEvery)
		require.NoError(r, r.loop.Look(r.Context(), session))
		r.after(2 * marks.SecondLookAfter)
		require.Equal(r, []string{"mark of a1 in one"}, r.wrote())
		r.hub.mu.Lock()
		r.delay = time.Second
		r.hub.mu.Unlock()
		go func() { _ = r.loop.Look(r.Context(), session) }()
		time.Sleep(r.delay / 2)
		ends, stop := context.WithTimeout(r.Context(), r.delay/2)
		defer stop()
		began := time.Now()
		err := r.loop.Look(ends, session)
		require.Equal(r, r.delay, time.Since(began), "it ends with its look, while another part has the turn")
		r.after(3 * time.Second)
		require.ErrorIs(r, err, context.DeadlineExceeded)
	})
}

func TestAPassLeavesAMarkAloneThatIsJustWritten(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.after(markowner.PassEvery - time.Second)
		r.suspends()
		id := r.mark().ID
		r.hub.mu.Lock()
		r.next[keyOf(native.MarkKindMark, session)] = []marks.Found{{}}
		r.hub.mu.Unlock()
		r.after(2 * time.Second)
		require.Equal(r, 2, r.passes)
		require.Equal(r, id, r.mark().ID)
		require.Equal(r, id, r.record.get().MarkID)
		r.loses(native.MarkKindMark)
		r.after(markowner.PassEvery + 2*marks.SecondLookAfter)
		require.Equal(r, native.MarkStateEnded, r.mark().State, "a mark that is lost later")
	})
}

func TestAnAnswerThatRefusesTheMarkLeavesTheAgentAtWork(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.suspends()
		r.answers(native.MarkKindMail, native.Answer{ID: r.mark().ID, State: native.AnswerStateRefused, Reason: native.AnswerRefusalNotOwner})
		require.Equal(r, native.MarkStateEnded, r.mark().State)
		r.rests()
		require.Equal(r, native.MarkEndGaveUp, r.mark().Reason)
		require.Equal(r, []string{"mail: refused: not_owner"}, r.record.whys)
	})
}

func TestAnOwedEndIsMadeByTheNextPassWhateverTheReaderBrings(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.suspends()
		require.Equal(r, native.MarkStateStands, r.mark().State)
		r.record.changes(marks.Agent.Start)
		r.after(markowner.PassEvery)
		require.Equal(r, native.MarkEndGaveUp, r.mark().Reason)
		r.rests()
	})
}

func TestAnOwedEndIsNotOverBecauseOneServerIsBehind(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.suspends()
		key := keyOf(native.MarkKindMark, session)
		r.record.changes(marks.Agent.Start)
		r.finds(key, marks.Found{})
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.False(r, r.record.get().IsAtRest())
		r.after(marks.SecondLookAfter + time.Second)
		require.Equal(r, native.MarkStateEnded, r.mark().State)
		r.rests()
	})
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.suspends()
		r.loses(native.MarkKindMark)
		r.record.changes(marks.Agent.Start)
		require.NoError(r, r.loop.Look(r.Context(), session))
		r.after(marks.SecondLookAfter - time.Second)
		require.False(r, r.record.get().IsAtRest())
		id := r.record.get().MarkID
		r.after(2 * time.Second)
		require.Equal(r, native.MarkStateEnded, r.mark().State, "the store has taken an end where no mark was")
		require.Equal(r, id, r.mark().ID)
		r.rests()
	})
}

func TestAnOwedEndStaysOwedWhileTheStoreHoldsAMarkThatTheLooksDoNotFind(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		stands := r.mark()
		looks := make([]marks.Found, 6)
		r.finds(keyOf(native.MarkKindMark, session), looks...)
		r.record.changes(startsAndReports)
		r.after(markowner.PassEvery + 2*marks.SecondLookAfter)
		require.False(r, r.record.get().IsAtRest(), "the store has refused the end")
		require.Equal(r, stands, r.mark())
		require.Zero(r, r.unreadable, "another process can have been faster once")

		r.after(markowner.PassEvery)
		require.False(r, r.record.get().IsAtRest())
		require.Positive(r, r.unreadable)

		r.after(3 * markowner.PassEvery)
		require.Equal(r, native.MarkStateEnded, r.mark().State, "a server that can read it has answered")
		require.Equal(r, stands.ID, r.mark().ID)
		require.True(r, r.record.get().IsAtRest())
	})
}

func TestADeletedAgentIsAtRestOnlyOnceItsMarkHasEnded(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		stands := r.mark()
		r.finds(keyOf(native.MarkKindMark, session), make([]marks.Found, 2)...)
		r.record.changes(marks.Agent.Delete)
		r.after(markowner.PassEvery + marks.SecondLookAfter)
		require.False(r, r.record.get().IsAtRest())
		require.Equal(r, stands, r.mark())
		r.after(2 * markowner.PassEvery)
		require.True(r, r.record.get().IsAtRest())
		require.Equal(r, marks.AgentRunning, r.record.get().State)
		require.Equal(r, []string{native.MarkStateEnded, native.MarkEndDeleted, stands.ID}, []string{r.mark().State, r.mark().Reason, r.mark().ID})
	})
}

func TestAnAnswerAboutAnAgentAtRestLeadsToAMarkThatTheReaderDoesNotBring(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
		for name, forgets := range map[string]func(*rig){
			"at rest": func(*rig) {},
			"gone":    func(r *rig) { delete(r.record.agents, session) },
		} {
			begins(t, func(r *rig) {
				forgets(r)
				data, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: older, At: time.Now(), Host: "h", Title: "t"})
				require.NoError(r, err)
				r.isDeaf = true
				r.values[keyOf(native.MarkKindMark, session)] = marks.Found{Data: data, Revision: 1}
			}, func(r *rig) {
				r.after(markowner.PassEvery)
				require.Equal(r, native.MarkStateStands, r.mark().State, "the reader left it out")
				waits := r.encoded(native.Answer{ID: older, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)})
				r.news[kind] <- markstore.Look{Key: keyOf(kind, session), Found: marks.Found{Data: waits, Revision: 2}}
				synctest.Wait()
				if name == "at rest" {
					require.Equal(r, native.MarkStateStands, r.mark().State, "its record can be from before the suspend")
					require.NotEmpty(r, r.record.get().ReportID)
					require.Equal(r, []string{"mark: stands, and the record does not name it"}, r.record.whys)
					r.record.changes(reportsBack)
					require.NoError(r, r.loop.Look(r.Context(), session))
				}
				require.Equal(r, native.MarkStateEnded, r.mark().State, name)
			})
		}
	}
}

// The runtime gives no answer after a loss of the store. An agent can then sleep against its record, without a mark.
func TestCompleteWaitsUntilTheRuntimeHasGivenEveryState(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.record.mu.Lock()
		r.record.unknown = fmt.Errorf("no answer: %w", markowner.ErrUnknownState)
		r.record.mu.Unlock()
		r.losesTheStore()
		before := len(r.wrote())
		r.after(3 * markowner.PassEvery)
		require.Equal(r, []string{"mark of a1 in two"}, r.wrote()[before:], "the other agents have theirs")
		require.ErrorIs(r, errors.Join(r.failures...), markowner.ErrUnknownState)
		r.record.changes(startsAndReports)
		r.after(markowner.PassEvery)
		require.Equal(r, native.MarkStateEnded, r.mark().State, "each act that needs no other agent goes on")
		require.False(r, r.isComplete())
		r.failures = nil
		r.record.mu.Lock()
		r.record.unknown = nil
		r.record.mu.Unlock()
		r.after(markowner.PassEvery)
		require.True(r, r.isComplete())
	})
}

// The owner owes the end of its last mark. A server that is behind shows an earlier one, which the record notes.
func TestAnOwedEndOutlivesAnEarlierMarkThatIsTakenIn(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		slept, reports := r.mark().ID, func() { r.record.changes(reportsBack) }
		r.record.changes(marks.Agent.Start)
		stands, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: older, At: time.Now(), Host: "h", Title: "t"})
		require.NoError(r, err)
		r.finds(keyOf(native.MarkKindMark, session), marks.Found{Data: stands, Revision: 1})
		reports()
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.Equal(r, []string{slept, older}, []string{r.record.get().MarkID, r.record.get().FoundID})
		require.Equal(r, []string{slept, native.MarkStateStands}, []string{r.mark().ID, r.mark().State})
		r.after(2 * markowner.PassEvery)
		require.Equal(r, []string{slept, native.MarkStateStands}, []string{r.mark().ID, r.mark().State}, "nothing ends before the next report")
		reports()
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.Equal(r, []string{slept, native.MarkStateEnded}, []string{r.mark().ID, r.mark().State})
		require.Empty(r, r.record.get().FoundID, "the store has taken an end over whatever its key held")
		r.rests()
	})
}

// A mark stands that the record does not name, and mail waits under it. A server that cannot read the mark shows none, so the
// owner looks at the answers. That one of them names the mark says nothing about its agent, which can sleep.
func TestAFoundMarkStandsUntilTheReportWhateverItsAnswersSay(t *testing.T) {
	t.Parallel()
	mark, mail := keyOf(native.MarkKindMark, session), keyOf(native.MarkKindMail, session)
	stands := func(r *rig, id string, revision uint64) marks.Found {
		data, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: id, At: time.Now(), Host: "h", Title: "t"})
		require.NoError(r, err)
		return marks.Found{Data: data, Revision: revision}
	}
	const earlier = "33333333333333333333333333333333"
	for name, looks := range map[string]func(*rig){
		"each look finds it":                              func(*rig) {},
		"one look finds nothing":                          func(r *rig) { r.finds(mark, marks.Found{}) },
		"one look finds nothing, and one an earlier mark": func(r *rig) { r.finds(mark, marks.Found{}, stands(r, earlier, 3)) },
		"one look finds nothing, and then nobody can decode it": func(r *rig) {
			r.finds(mark, marks.Found{})
			r.after(markowner.PassEvery)
			r.puts(mark, []byte(`{"state":"later"}`))
		},
	} {
		begins(t, func(r *rig) {
			r.keepsAnswers = true
			r.revision = 9
			r.values[mail] = marks.Found{Data: r.encoded(native.Answer{ID: older, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)}), Revision: 8}
			r.values[mark] = stands(r, older, 9)
		}, func(r *rig) {
			r.after(2 * markowner.PassEvery)
			require.Equal(r, older, r.record.get().FoundID)
			looks(r)
			r.hub.mu.Lock()
			written := len(r.writes)
			r.hub.mu.Unlock()
			r.after(4 * markowner.PassEvery)
			require.Len(r, r.wrote(), written, "%s: the agent can sleep under it", name)
			for range 2 {
				r.record.changes(reportsBack)
				r.after(3 * markowner.PassEvery)
			}
			require.Equal(r, []string{older, native.MarkEndResumed}, []string{r.mark().ID, r.mark().Reason}, name)
		})
	}
}

// The end of the mark is stored, and an answer to it is left. Two looks at both answers miss it, and in between another look has
// found it. So the two are no proof that it has gone, whoever has looked meanwhile.
func TestALookThatFindsAnAnswerUndoesTheOneThatMissedIt(t *testing.T) {
	t.Parallel()
	mail := keyOf(native.MarkKindMail, session)
	for name, finds := range map[string]func(*rig){
		"the pass itself":      func(*rig) {},
		"another look at both": func(r *rig) { require.NoError(r, r.loop.Look(r.Context(), session)) },
	} {
		for _, isBeside := range []bool{false, true} {
			begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
				r.freezesByLooks()
				slept := r.mark().ID
				r.record.changes(startsAndReports)
				r.after(markowner.PassEvery)
				if !isBeside {
					r.removes(native.MarkKindRoles)
				}
				require.True(r, r.record.get().IsOver())
				misses := func() {
					r.finds(mail, marks.Found{})
					for range 2 * markowner.PassEvery / time.Second {
						if r.after(time.Second); len(r.next[mail]) == 0 {
							return
						}
					}
					require.Fail(r, "nobody has looked")
				}
				misses()
				finds(r)
				misses()
				require.Equal(r, []string{slept, slept}, []string{r.record.get().MarkID, r.mark().ID}, "%s: the answer is there, and so is its end", name)
				require.False(r, r.record.get().IsAtRest(), name)
			})
		}
	}
}

// The end of the mark is stored, and an answer to it is left. A server that is behind shows an older answer in two looks, and
// in between the owner's reader has brought the one that is there. The older one says nothing then, however often this happens.
func TestAReaderThatBringsAnAnswerUndoesAnOlderOne(t *testing.T) {
	t.Parallel()
	mail := keyOf(native.MarkKindMail, session)
	for name, isOlder := range map[string]bool{"an earlier answer": true, "none": false} {
		begins(t, func(r *rig) { r.keepsAnswers = true }, func(r *rig) {
			r.freezesByLooks()
			slept := r.mark().ID
			r.record.changes(startsAndReports)
			r.after(markowner.PassEvery)
			r.removes(native.MarkKindRoles)
			require.True(r, r.record.get().IsOver())
			var missed marks.Found
			if isOlder {
				missed = marks.Found{Data: r.encoded(native.Answer{ID: older, State: native.AnswerStateWaits, Since: time.Now()}), Revision: 1}
			}
			misses := func() {
				r.finds(mail, missed)
				for range 2 * markowner.PassEvery / time.Second {
					if r.after(time.Second); len(r.next[mail]) == 0 {
						return
					}
				}
				require.Fail(r, "nobody has looked")
			}
			for range 6 {
				misses()
				r.news[native.MarkKindMail] <- markstore.Look{Key: mail, Found: r.values[mail]}
				r.after(time.Second)
				misses()
				r.after(6 * time.Second)
				require.Empty(r, r.record.get().ReportID, "%s: nothing is asked about an earlier mark", name)
				require.Equal(r, []string{slept, slept}, []string{r.record.get().MarkID, r.mark().ID}, "%s: the answer is there, and so is its end", name)
				require.False(r, r.record.get().IsAtRest(), name)
			}
		})
	}
}

// The owner's reader brings each answer once, and a pass goes through no agent at rest. So the record says that an answer is left
// before anybody looks, and it is looked at until two looks have shown what is there: after an outage of any length, by another
// process, and also for a session that has no row.
func TestAnAnswerOfAnAgentAtRestIsLookedAtUntilItIsFound(t *testing.T) {
	t.Parallel()
	mail := keyOf(native.MarkKindMail, session)
	for name, fails := range map[string]func(*rig) (heals func()){
		"no server answers": func(r *rig) func() {
			r.silent = func(native.MarkKeyName) bool { return true }
			return func() { r.silent = nil }
		},
		"the record cannot be read": func(r *rig) func() {
			r.record.names(true)
			r.record.hang(func(call, _ string) bool { return call == "load" })
			return func() {
				r.record.names(false)
				r.record.hang(nil)
			}
		},
		"the record cannot be written while a pass goes through it": func(r *rig) func() {
			r.record.names(true)
			r.record.hang(func(call, _ string) bool { return call == "save" })
			return func() {
				r.record.names(false)
				r.record.hang(nil)
			}
		},
		"a server is behind": func(r *rig) func() {
			r.next[mail] = []marks.Found{{}}
			return func() {}
		},
	} {
		for _, hasRow := range []bool{true, false} {
			begins(t, func(r *rig) {
				r.keepsAnswers = true
				if !hasRow {
					r.record.agents = map[string]marks.Agent{}
				}
			}, func(r *rig) {
				r.after(markowner.PassEvery + time.Second)
				r.hub.mu.Lock()
				heals := fails(r)
				r.revision++
				answer := marks.Found{Data: r.encoded(native.Answer{ID: older, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)}), Revision: r.revision}
				r.values[mail] = answer
				r.hub.mu.Unlock()
				r.news[native.MarkKindMail] <- markstore.Look{Key: mail, Found: answer}
				r.after(10 * time.Minute)
				r.hub.mu.Lock()
				heals()
				r.failures = nil
				r.hub.mu.Unlock()
				r.after(2 * markowner.PassEvery)
				if hasRow {
					require.Equal(r, older, r.record.get().FoundID, "%s: the agent can sleep under the mark that this answer names", name)
					return
				}
				require.Equal(r, []string{older, native.MarkEndDeleted}, []string{r.mark().ID, r.mark().Reason}, "%s: nobody sleeps, and the answer waits for that end", name)
				require.False(r, r.record.get().IsAtRest(), name)
				r.removes(native.MarkKindMail)
				r.restsAfterALoss()
			})
		}
	}
	for _, hasRow := range []bool{true, false} {
		begins(t, func(r *rig) {
			r.isDeaf, r.keepsAnswers = true, true
			left := marks.Agent{IsDeleted: !hasRow}.Owes("", false)
			r.record.agents[session] = left
			r.revision = 9
			r.values[mail] = marks.Found{Data: r.encoded(native.Answer{ID: older, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)}), Revision: 7}
		}, func(r *rig) {
			r.after(2 * markowner.PassEvery)
			require.True(r, r.record.get().FoundID == older || r.mark().ID == older, "a process that starts later finds what the last one has noted")
		})
	}
}

// Each look at both answers reads mail's first, at a server that is behind. The owner's reader brings the answer that is there while
// the look still waits for the role service's. Nobody has noted that look by then, and it says nothing all the same. The owner
// does none of what it does once no answer is left.
func TestAReaderThatBringsAnAnswerUndoesALookThatIsHalfDone(t *testing.T) {
	t.Parallel()
	mail, roles := keyOf(native.MarkKindMail, session), keyOf(native.MarkKindRoles, session)
	rests := func(r *rig) bool { return r.record.get().IsAtRest() }
	for name, row := range map[string]struct {
		prepares func(*rig)
		hasActed func(*rig) bool
	}{
		"the agent rests": {func(r *rig) {}, rests},
		"another end goes out": {func(r *rig) {
			r.somebodyEnds(older, native.MarkEndResumed)
			r.record.changes(func(a marks.Agent) marks.Agent { a.IsMarkOver = false; return a })
		}, func(r *rig) bool { return r.mark().ID != older }},
		"a suspend gets its mark": {func(r *rig) {
			r.record.changes(func(marks.Agent) marks.Agent { return marks.Agent{}.Suspend() })
		}, func(r *rig) bool { return r.mark().State == native.MarkStateStands }},
	} {
		for _, isBrought := range []bool{true, false} {
			begins(t, func(r *rig) { r.keepsAnswers = true }, func(r *rig) {
				r.freezesByLooks()
				r.record.changes(startsAndReports)
				r.after(markowner.PassEvery)
				require.True(r, r.record.get().IsOver())
				r.puts(mail, r.encoded(native.Answer{ID: older, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)}))
				r.hub.mu.Lock()
				answer := r.values[mail]
				delete(r.values, mail)
				delete(r.values, roles)
				r.hub.mu.Unlock()
				r.after(2*markowner.PassEvery - time.Second)
				require.False(r, rests(r), "%s: the owner has seen both answers in the last two passes", name)
				row.prepares(r)
				r.hub.mu.Lock()
				r.slows, r.looked[roles] = map[native.MarkKeyName]time.Duration{roles: 2 * time.Second}, 0
				r.hub.mu.Unlock()
				isLooking := func() bool {
					r.hub.mu.Lock()
					defer r.hub.mu.Unlock()
					return r.looked[roles] > 0
				}
				for !isLooking() {
					r.after(100 * time.Millisecond)
				}
				if isBrought {
					r.news[native.MarkKindMail] <- markstore.Look{Key: mail, Found: answer}
				}
				r.after(markowner.PassEvery + 10*time.Second)
				require.Equal(r, !isBrought, row.hasActed(r), "%s, brought %t", name, isBrought)
			})
		}
	}
}

// Two looks at both answers miss one that is left. The owner's reader brings it while the second one is under way.
func TestAReaderThatBringsAnAnswerUndoesALookThatIsUnderWay(t *testing.T) {
	t.Parallel()
	mail := keyOf(native.MarkKindMail, session)
	for name, isBrought := range map[string]bool{"it is brought": true, "nothing is": false} {
		begins(t, func(r *rig) { r.keepsAnswers = true }, func(r *rig) {
			r.freezesByLooks()
			r.record.changes(startsAndReports)
			r.after(markowner.PassEvery)
			require.True(r, r.record.get().IsOver())
			looked := func() int {
				r.hub.mu.Lock()
				defer r.hub.mu.Unlock()
				return r.looked[mail]
			}
			looks := func(step time.Duration) {
				for before := looked(); looked() == before; {
					r.after(step)
				}
			}
			r.hub.mu.Lock()
			answer := r.values[mail]
			delete(r.values, mail)
			delete(r.values, keyOf(native.MarkKindRoles, session))
			r.hub.mu.Unlock()
			r.after(2*markowner.PassEvery - time.Second)
			looks(time.Second)
			r.after(time.Second)
			r.hub.mu.Lock()
			r.slow = 2 * time.Second
			r.hub.mu.Unlock()
			looks(100 * time.Millisecond)
			if isBrought {
				r.news[native.MarkKindMail] <- markstore.Look{Key: mail, Found: answer}
			}
			r.after(5 * time.Second)
			require.Equal(r, !isBrought, r.record.get().IsAtRest(), name)
		})
	}
}

// While no server answers, the look that has to follow a first one waits for the next pass, and not for the next moment.
func TestASecondLookThatFailsWaitsForTheNextPass(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
		r.freezesByLooks()
		r.record.changes(startsAndReports)
		r.after(markowner.PassEvery)
		r.removes(native.MarkKindMail)
		r.removes(native.MarkKindRoles)
		mark := keyOf(native.MarkKindMark, session)
		require.NoError(r, r.loop.Look(r.Context(), session))
		r.hub.mu.Lock()
		r.isDown, r.failures = true, nil
		before := r.looked[mark]
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery - time.Second)
		r.hub.mu.Lock()
		defer r.hub.mu.Unlock()
		r.failures = nil
		require.LessOrEqual(r, r.looked[mark]-before, 3)
	})
}

// The record has come back from before a suspend and is at rest. An answer names the mark that stands, and the look at that mark
// misses it.
func TestAnAnswerDoesNotEndAMarkThatTheRecordNeverHad(t *testing.T) {
	t.Parallel()
	mark, mail := keyOf(native.MarkKindMark, session), keyOf(native.MarkKindMail, session)
	begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
		stands, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: older, At: time.Now(), Host: "h", Title: "t"})
		require.NoError(r, err)
		r.puts(mark, stands)
		r.puts(mail, r.encoded(native.Answer{ID: older, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)}))
		r.finds(mark, make([]marks.Found, 4)...)
		r.news[native.MarkKindMail] <- markstore.Look{Key: mail, Found: r.values[mail]}
		r.after(markowner.PassEvery - time.Second)
		r.finds(mark)
		r.after(3 * markowner.PassEvery)
		require.Equal(r, []string{older, native.MarkStateStands}, []string{r.mark().ID, r.mark().State}, "the agent can sleep under it")
		r.record.changes(reportsBack)
		r.after(2 * markowner.PassEvery)
		require.Equal(r, []string{older, native.MarkEndResumed}, []string{r.mark().ID, r.mark().Reason})
	})
}

// The key shows the end of one mark, and the owner owes that of another. An answer can wait for the one that is there, whoever
// has written it, and whether the record knows its mark.
func TestNoEndTakesThePlaceOfOneThatAnAnswerWaitsFor(t *testing.T) {
	t.Parallel()
	mail, roles := keyOf(native.MarkKindMail, session), keyOf(native.MarkKindRoles, session)
	for name, prepares := range map[string]func(*rig){
		"somebody else has ended the open mark": func(r *rig) {
			r.record.changes(func(a marks.Agent) marks.Agent { return a.Start().Opens(older, a.MarkStore, time.Now()) })
			r.record.changes(reportsBack)
			r.somebodyEnds(older, native.MarkEndMoved)
		},
		"the record does not know that mark": func(r *rig) {
			r.record.changes(startsAndReports)
			r.somebodyEnds(older, native.MarkEndResumed)
		},
	} {
		for _, isMissed := range []bool{false, true} {
			begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
				r.freezesByLooks()
				slept := r.mark().ID
				prepares(r)
				reason := r.mark().Reason
				r.puts(mail, r.encoded(native.Answer{ID: older, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)}))
				if isMissed {
					r.finds(mail, marks.Found{})
				}
				require.NoError(r, r.loop.Look(r.Context(), session))
				for range 4 {
					r.after(markowner.PassEvery)
					require.Equal(r, []string{older, reason}, []string{r.mark().ID, r.mark().Reason}, name)
				}
				r.removes(mail.Kind)
				r.after(2 * markowner.PassEvery)
				require.Equal(r, []string{slept, native.MarkStateEnded}, []string{r.mark().ID, r.mark().State}, "%s: and then the other", name)
				r.removes(roles.Kind)
				r.restsAfterALoss()
			})
		}
	}
}

// A suspend from before takes effect after the end of its mark, and the owner deletes the agent before a new mark is written.
// One look misses the answer to the mark that has ended, and the other answer names another one.
func TestARecoveryLeavesTheEndThatAnAnswerWaitsFor(t *testing.T) {
	t.Parallel()
	mail, roles := keyOf(native.MarkKindMail, session), keyOf(native.MarkKindRoles, session)
	begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
		r.freezesByLooks()
		slept := r.mark().ID
		r.record.changes(startsAndReports)
		r.passesOnce()
		require.Equal(r, []string{slept, native.MarkStateEnded}, []string{r.mark().ID, r.mark().State})
		r.puts(mail, r.encoded(native.Answer{ID: older, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)}))
		r.record.changes(func(a marks.Agent) marks.Agent { return a.FoundSuspended().Delete() })
		r.finds(roles, marks.Found{})
		for range 4 {
			r.after(markowner.PassEvery)
			require.Equal(r, slept, r.mark().ID)
		}
		r.removes(roles.Kind)
		r.after(2 * markowner.PassEvery)
		require.Equal(r, older, r.mark().ID)
	})
}

// The record has forgotten a mark whose end the store had taken. The servers then lose that end, and an earlier mark stands again.
// The role service's answer still names the one that the record has forgotten, and that is enough.
func TestAnAnswerNamesTheEndThatItsRecordHasForgotten(t *testing.T) {
	t.Parallel()
	mark := keyOf(native.MarkKindMark, session)
	begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
		r.freezesByLooks()
		slept := r.mark().ID
		r.record.changes(startsAndReports)
		r.passesOnce()
		r.removes(native.MarkKindMail)
		r.record.changes(func(a marks.Agent) marks.Agent { return a.FoundSuspended().Delete() })
		require.False(r, r.record.get().HasMark(slept))
		stands, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: older, At: time.Now(), Host: "h", Title: "t"})
		require.NoError(r, err)
		r.puts(mark, stands)
		r.after(3 * markowner.PassEvery)
		require.Equal(r, []string{slept, native.MarkStateEnded}, []string{r.mark().ID, r.mark().State})
		require.False(r, r.record.get().IsAtRest())
		r.removes(native.MarkKindRoles)
		r.restsAfterALoss()
	})
}

// Somebody else has ended the open mark, and the store has refused the owner's own end of it. A server that is behind shows the end
// of a third mark and an answer to that one. Neither takes away what the record says of the end that it has seen.
func TestAnOlderLookTakesNoReasonAway(t *testing.T) {
	t.Parallel()
	const third = "33333333333333333333333333333333"
	mark, mail := keyOf(native.MarkKindMark, session), keyOf(native.MarkKindMail, session)
	begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
		r.freezesByLooks()
		r.record.changes(func(a marks.Agent) marks.Agent { return a.Start().Opens(older, a.MarkStore, time.Now()) })
		r.record.changes(reportsBack)
		r.somebodyEnds(older, native.MarkEndMoved)
		r.forbidden = session
		require.Error(r, r.loop.Look(r.Context(), session))
		noted := r.record.get()
		require.Equal(r, []string{older, native.MarkEndMoved}, []string{noted.MarkID, noted.MarkEndedAs})
		ended, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: third, At: time.Now(), Host: "h", Title: "t", Reason: native.MarkEndResumed})
		require.NoError(r, err)
		r.finds(mark, marks.Found{Data: ended, Revision: 1})
		r.finds(mail, marks.Found{Data: r.encoded(native.Answer{ID: third, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)}), Revision: 1})
		_ = r.loop.Look(r.Context(), session)
		require.Equal(r, noted, r.record.get())
		r.hub.mu.Lock()
		r.forbidden, r.failures = "", nil
		r.hub.mu.Unlock()
		before := len(r.wrote())
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.Len(r, r.wrote(), before+1)
		require.Equal(r, []string{older, native.MarkEndMoved}, []string{r.mark().ID, r.mark().Reason})
	})
}

// The record notes a reason for its own marks alone. That of any other end is in the end itself.
func TestTheOwnersEndKeepsTheReasonOfTheEndThatIsThere(t *testing.T) {
	t.Parallel()
	mail := keyOf(native.MarkKindMail, session)
	begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
		r.after(time.Second)
		stands, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: older, At: time.Now(), Host: "h", Title: "t"})
		require.NoError(r, err)
		r.puts(keyOf(native.MarkKindMark, session), stands)
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.Equal(r, older, r.record.get().FoundID)
		r.somebodyEnds(older, native.MarkEndMoved)
		r.record.changes(reportsBack)
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.True(r, r.record.get().IsOver())
		require.Equal(r, []string{older, native.MarkEndMoved}, []string{r.mark().ID, r.mark().Reason}, "a mark that the record has found")
	})
	begins(t, func(r *rig) { r.keepsAnswers, r.record.agents = true, map[string]marks.Agent{} }, func(r *rig) {
		r.somebodyEnds(older, native.MarkEndMoved)
		r.after(native.MarkEndedTTLSeconds*time.Second - time.Hour)
		r.puts(mail, r.encoded(native.Answer{ID: older, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)}))
		r.after(2 * markowner.PassEvery)
		require.Equal(r, []string{older, native.MarkEndMoved}, []string{r.mark().ID, r.mark().Reason}, "an agent without a row")
		require.WithinDuration(r, time.Now(), r.mark().At, 2*markowner.PassEvery, "the end is written again before it goes")
	})
	begins(t, func(r *rig) { r.keepsAnswers, r.record.agents = true, map[string]marks.Agent{} }, func(r *rig) {
		before := len(r.wrote())
		r.puts(mail, []byte(`{"state":"later"}`))
		r.after(2 * markowner.PassEvery)
		require.Equal(r, []string{native.MarkKindMail}, r.wrote()[before:], "an answer that names no mark waits for no end")
	})
}

// A suspend begins while an answer to the last mark is left, and the key shows the end of that mark. It is given up for that, and
// nothing has to be asked: the end says that the agent has run since.
func TestASuspendThatFindsAnAnswerBesideItsEndAsksForNoReport(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
		r.after(time.Second)
		r.somebodyEnds(older, native.MarkEndResumed)
		r.puts(keyOf(native.MarkKindMail, session), r.encoded(native.Answer{ID: older, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)}))
		r.record.changes(marks.Agent.Suspend)
		require.NoError(r, r.loop.Look(r.Context(), session))
		r.after(2 * marks.SecondLookAfter)
		now := r.record.get()
		require.Equal(r, marks.AgentRunning, now.State)
		require.Equal(r, []any{true, ""}, []any{now.MayHaveAnswers, now.ReportID})
	})
}

// A starting agent has an answer to its mark from one service and one to the mark that was written again from the other. The
// key holds one end at a time, so each stays there until its own answer has gone.
func TestEachEndStaysUntilItsAnswerHasGone(t *testing.T) {
	t.Parallel()
	mail, roles := keyOf(native.MarkKindMail, session), keyOf(native.MarkKindRoles, session)
	begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
		r.freezesByLooks()
		slept := r.mark().ID
		r.record.changes(func(a marks.Agent) marks.Agent { return a.Start().Opens(older, a.MarkStore, time.Now()) })
		stands, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: older, At: time.Now(), Host: "h", Title: "t"})
		require.NoError(r, err)
		r.puts(keyOf(native.MarkKindMark, session), stands)
		r.puts(mail, r.encoded(native.Answer{ID: older, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)}))
		r.record.changes(reportsBack)
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.Equal(r, []string{slept, native.MarkStateEnded}, []string{r.mark().ID, r.mark().State}, "no other end comes first")
		for _, last := range []struct {
			id  string
			key native.MarkKeyName
		}{{slept, roles}, {older, mail}} {
			for range 3 {
				r.after(2 * markowner.PassEvery)
				require.Equal(r, []string{last.id, native.MarkStateEnded}, []string{r.mark().ID, r.mark().State})
				require.False(r, r.record.get().IsAtRest())
			}
			r.removes(last.key.Kind)
		}
		r.restsAfterALoss()
	})
}

// The record is from before the suspend, and its owner deletes the agent right after the runtime has shown it asleep. An
// answer to the forgotten mark is left.
func TestADeletedAgentThatWasFoundSuspendedWaitsForItsAnswers(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) {
		r.keepsAnswers = true
		r.values[keyOf(native.MarkKindMail, session)] = marks.Found{Data: r.encoded(native.Answer{ID: older, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)}), Revision: 2}
		r.record.agents[session] = marks.Agent{}.FoundSuspended().Delete()
	}, func(r *rig) {
		require.False(r, r.record.get().IsAtRest(), "nobody has looked at its answers")
		r.after(3 * markowner.PassEvery)
		require.Equal(r, []string{older, native.MarkStateEnded}, []string{r.mark().ID, r.mark().State}, "the answer has the end that it waits for")
	})
}

// An answer to the last mark is left, and another mark stands: the record has come back from before it, or an old process has
// written it late. The end that the answer waits for takes the place of that mark, and no other end does.
func TestTheEndThatAnAnswerWaitsForTakesThePlaceOfAMarkThatWasFound(t *testing.T) {
	t.Parallel()
	for name, prepares := range map[string]func(*rig){
		"the end of its own mark is written": func(r *rig) { r.passesOnce() },
		"that end is owed":                   func(*rig) {},
		"and nobody can read that answer": func(r *rig) {
			r.hub.mu.Lock()
			defer r.hub.mu.Unlock()
			r.silent = func(key native.MarkKeyName) bool { return key.Kind == native.MarkKindMail }
		},
	} {
		begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
			r.freezesByLooks()
			slept := r.mark().ID
			r.record.changes(startsAndReports)
			prepares(r)
			stands, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: older, At: time.Now(), Host: "h", Title: "t"})
			require.NoError(r, err)
			r.puts(keyOf(native.MarkKindMark, session), stands)
			require.NoError(r, r.loop.Look(r.Context(), session))
			require.Equal(r, []string{slept, older}, []string{r.record.get().MarkID, r.record.get().FoundID}, name)
			r.after(2 * markowner.PassEvery)
			require.Equal(r, []string{older, native.MarkStateStands}, []string{r.mark().ID, r.mark().State}, "%s: the agent can sleep under it", name)
			r.record.changes(reportsBack)
			require.NoError(r, r.loop.Look(r.Context(), session))
			require.Equal(r, []string{slept, native.MarkStateEnded}, []string{r.mark().ID, r.mark().State}, name)
			r.after(3 * markowner.PassEvery)
			require.Equal(r, []string{slept, native.MarkStateEnded}, []string{r.mark().ID, r.mark().State}, "%s: the answers are still there", name)
			r.removes(native.MarkKindMail)
			r.removes(native.MarkKindRoles)
			r.hub.mu.Lock()
			r.silent, r.failures = nil, nil
			r.hub.mu.Unlock()
			r.restsAfterALoss()
		})
	}
}

// A server that is behind shows an earlier end of the owner's, about to go, while the record waits for the answer to a later
// one that nobody can read.
func TestAnEarlierEndTakesNotThePlaceOfTheOneThatTheRecordOwes(t *testing.T) {
	t.Parallel()
	for name, isUnread := range map[string]bool{"that answer cannot be read": true, "both answers are there": false} {
		begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
			old, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: older, At: time.Now(), Reason: native.MarkEndResumed})
			require.NoError(r, err)
			r.after(native.MarkEndedTTL / 2)
			r.freezesByLooks()
			slept := r.mark().ID
			r.record.changes(startsAndReports)
			r.passesOnce()
			require.True(r, r.record.get().IsOver())
			r.puts(keyOf(native.MarkKindMail, session), []byte(`{"id":"`+older+`","state":"later"}`))
			r.hub.mu.Lock()
			r.silent = func(key native.MarkKeyName) bool { return isUnread && key.Kind == native.MarkKindRoles }
			r.hub.mu.Unlock()
			r.finds(keyOf(native.MarkKindMark, session), marks.Found{Data: old, Revision: 1})
			r.after(3 * markowner.PassEvery)
			require.Equal(r, []string{slept, slept}, []string{r.record.get().MarkID, r.mark().ID}, name)
		})
	}
}

// The record is from before the suspend, and the store of marks is lost as well.
func TestAnAgentThatSleepsAgainstItsRecordHasItsMarkBeforeComplete(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.losesTheStore()
		r.record.changes(func(marks.Agent) marks.Agent { return marks.Agent{}.FoundSuspended() })
		before := len(r.wrote())
		r.after(2 * markowner.PassEvery)
		require.Equal(r, []string{"mark of a1 in two", "complete in two"}, r.wrote()[before:])
		r.record.changes(reportsBack)
		r.after(markowner.PassEvery)
		require.Equal(r, native.MarkEndResumed, r.mark().Reason)
	})
	begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
		r.freezesByLooks()
		slept := r.mark().ID
		r.loses(native.MarkKindMark)
		r.record.changes(func(marks.Agent) marks.Agent { return reportsBack(marks.Agent{}.FoundSuspended()) })
		r.after(markowner.PassEvery + 2*marks.SecondLookAfter)
		require.Equal(r, slept, r.record.get().FoundID, "the record has never had that mark")
		r.record.changes(reportsBack)
		r.after(markowner.PassEvery)
		require.Equal(r, []string{slept, native.MarkStateEnded}, []string{r.mark().ID, r.mark().State}, "its answers wait for that end")
		require.False(r, r.record.get().IsAtRest())
		r.removes(native.MarkKindMail)
		r.removes(native.MarkKindRoles)
		r.rests()
	})
}

// The runtime shows an agent suspended whose record knows no mark, and the store does not take the mark that it needs. From
// complete on, a missing mark keeps no role, so complete has to wait until that mark stands.
func TestCompleteWaitsForTheMarkOfAnAgentThatWasFoundSuspended(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) {
		r.record.agents[session] = marks.Agent{}.FoundSuspended()
		r.forbidden = session
	}, func(r *rig) {
		r.after(3 * markowner.PassEvery)
		r.failures = nil
		require.Nil(r, r.values[keyOf(native.MarkKindMark, session)].Data, "the store has taken no mark")
		require.NotContains(r, r.wrote(), "complete in one", "the agent sleeps, and no mark keeps its role")
		r.hub.mu.Lock()
		r.forbidden = ""
		r.hub.mu.Unlock()
		r.after(2 * markowner.PassEvery)
		require.Equal(r, native.MarkStateStands, r.mark().State)
		require.Contains(r, r.wrote(), "complete in one")
	})
}

// The one send of a first mark is spent, and its suspend was given up. Then the runtime shows the agent suspended. Its mark
// goes up under a new id, since a process can still send the old one.
func TestTheMarkOfASuspendThatWasGivenUpIsNotSentAgain(t *testing.T) {
	t.Parallel()
	suspendedAt := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	for name, record := range map[string]marks.Agent{
		"found while it was suspending": marks.Agent{State: marks.AgentSuspending, OpenID: older, OpenStore: "one", SuspendedAt: suspendedAt}.FoundSuspended(),
		"found after it was given up":   marks.Agent{State: marks.AgentSuspending, OpenID: older, OpenStore: "one", SuspendedAt: suspendedAt}.Start().FoundSuspended(),
	} {
		t.Run(name, func(t *testing.T) {
			begins(t, func(r *rig) { r.record.agents[session] = record }, func(r *rig) {
				r.after(3 * markowner.PassEvery)
				require.Equal(r, native.MarkStateStands, r.mark().State)
				require.NotEqual(r, older, r.mark().ID, "its one send is spent")
			})
		})
	}
}

// The end of the agent's mark is stored, and fan-out's answer to it is left. The runtime shows the agent suspended, and it
// reports back while no server answers for its mark. The answer is still left, so the agent is not at rest.
func TestAnAgentThatWasFoundSuspendedStillWaitsForItsOldAnswer(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) {
		r.keepsAnswers = true
		r.values[keyOf(native.MarkKindMail, session)] = marks.Found{Data: r.encoded(native.Answer{ID: older, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)}), Revision: 2}
		r.record.agents[session] = marks.Agent{MarkID: older, MarkStore: "one", IsMarkOver: true}.FoundSuspended()
		r.silent = func(key native.MarkKeyName) bool { return key.Kind == native.MarkKindMark }
	}, func(r *rig) {
		r.after(markowner.PassEvery)
		r.record.changes(reportsBack)
		r.failures = nil
		require.False(r, r.record.get().IsAtRest(), "an answer is left that nobody has seen go")
	})
}

// The record is from before the agent was made, and the runtime still lists the agent.
func TestAMarkStandsWhileTheOwnerDoesNotKnowWhetherItHasTheAgent(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezes()
		stands := r.mark()
		r.record.mu.Lock()
		delete(r.record.agents, session)
		r.record.badRow, r.record.loadErr = session, errors.New("the runtime lists an agent that has no row")
		r.record.mu.Unlock()
		r.after(3 * markowner.PassEvery)
		require.Equal(r, stands, r.mark())
		r.record.mu.Lock()
		r.record.loadErr, r.record.agents[session] = nil, marks.Agent{}
		r.record.mu.Unlock()
		r.after(markowner.PassEvery)
		require.NotEmpty(r, r.record.get().ReportID, "the program has made a row for it")
		require.Equal(r, stands, r.mark())
		r.record.changes(reportsBack)
		r.after(markowner.PassEvery)
		require.Equal(r, []string{stands.ID, native.MarkEndResumed}, []string{r.mark().ID, r.mark().Reason})
	})
}

func TestAMissingAnswerStartsTheAgentOnlyAfterTheSecondLook(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
		begins(t, nil, func(r *rig) {
			r.freezes()
			r.finds(keyOf(kind, session), marks.Found{})
			r.after(markowner.PassEvery + 2*marks.SecondLookAfter)
			require.Equal(r, marks.AgentSuspended, r.record.get().State, "one server was behind")
			require.Empty(r, r.next[keyOf(kind, session)])

			r.loses(kind)
			r.after(markowner.PassEvery + 2*marks.SecondLookAfter)
			require.Equal(r, marks.AgentStarting, r.record.get().State)
			require.Equal(r, []string{kind + ": missing"}, r.record.whys)
		})
	}
}

func TestInAnotherStoreEachMarkIsWrittenAnewBeforeComplete(t *testing.T) {
	t.Parallel()
	for _, isEmpty := range []bool{true, false} {
		begins(t, nil, func(r *rig) {
			r.freezes()
			before := r.mark()
			r.after(time.Minute)
			r.hub.mu.Lock()
			r.store, r.writes, r.restarts = "two", nil, 10*time.Second
			if isEmpty {
				delete(r.values, keyOf(native.MarkKindMark, session))
				delete(r.values, keyOf(native.MarkKindComplete, ""))
			}
			r.hub.mu.Unlock()
			r.after(markowner.PassEvery)
			require.Equal(r, []string{"mark of a1 in two", "complete in two"}, r.wrote())
			require.NotEqual(r, before.ID, r.mark().ID)
			require.Equal(r, before.At, r.mark().At, "the time of the suspend")
			require.Equal(r, marks.AgentStarting, r.record.get().State)
			require.Equal(r, []string{"mark: lost, and written again"}, r.record.whys)
		})
	}
}

func TestAnOwnerThatIsBackTakesAwayTheWordThatItIsGone(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]func(*record){
		"every row can be read": func(*record) {},
		"a row cannot be read":  func(r *record) { r.badRow, r.loadErr = "b0", errors.New("the row cannot be decoded") },
		"the rows are not listed": func(r *record) {
			r.lateConflict, r.hangs = true, func(call, _ string) bool { return call == "sessions" }
		},
	} {
		begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
			r.freezesByLooks()
			r.record.mu.Lock()
			r.record.agents["b0"] = marks.Agent{State: marks.AgentSuspended, MarkID: older, MarkStore: "a store that was lost"}
			breaks(r.record)
			r.record.mu.Unlock()
			gone, err := native.EncodeComplete(native.Complete{Store: "one", IsOwnerGone: true})
			require.NoError(r, err)
			r.puts(keyOf(native.MarkKindComplete, ""), gone)
			r.after(markowner.PassEvery)
			complete, err := native.DecodeComplete(r.values[keyOf(native.MarkKindComplete, "")].Data)
			require.NoError(r, err)
			require.Equal(r, native.Complete{Store: "one"}, complete, name)
			require.Equal(r, native.MarkStateStands, r.mark().State)
		})
	}
}

func TestInAnotherStoreCompleteWaitsForAMarkWhoseRowIsBusy(t *testing.T) {
	t.Parallel()
	inOrder := []string{"mark of a1 in two", "complete in two"}
	for busy, passes := range map[int]time.Duration{1: 1, 5: 2} {
		begins(t, nil, func(r *rig) {
			r.freezes()
			r.hub.mu.Lock()
			r.store, r.isDeaf, r.writes = "two", true, nil
			delete(r.values, keyOf(native.MarkKindMark, session))
			delete(r.values, keyOf(native.MarkKindComplete, ""))
			r.hub.mu.Unlock()
			r.record.mu.Lock()
			r.record.busy = busy
			r.record.mu.Unlock()
			r.after(passes * markowner.PassEvery)
			require.Equal(r, inOrder, r.wrote())
			require.Equal(r, marks.AgentStarting, r.record.get().State)
			if passes == 1 {
				require.Empty(r, r.failures)
			} else {
				require.ErrorContains(r, errors.Join(r.failures...), "the mark of a1 was set in another store", "why complete is missing")
			}
		})
	}
}

func TestASuspendHasOneMarkAndIsGivenUpWithoutIt(t *testing.T) {
	t.Parallel()
	for name, loses := range map[string]func(*rig){
		"the mark is lost":           func(r *rig) { r.loses(native.MarkKindMark) },
		"the store of marks is lost": (*rig).losesTheStore,
		"an older value stands in its place": func(r *rig) {
			r.hub.mu.Lock()
			defer r.hub.mu.Unlock()
			data, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: older, At: time.Now(), Reason: native.MarkEndResumed})
			require.NoError(r, err)
			r.revision++
			r.values[keyOf(native.MarkKindMark, session)] = marks.Found{Data: data, Revision: r.revision}
		},
	} {
		begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
			r.suspends()
			id := r.mark().ID
			r.hub.mu.Lock()
			r.writes = nil
			r.hub.mu.Unlock()
			loses(r)
			r.after(3 * markowner.PassEvery)
			require.True(r, r.record.get().IsAtRest(), name)
			require.Equal(r, native.MarkStateEnded, r.mark().State, name)
			require.Equal(r, id, r.mark().ID, name)
			require.Equal(r, []string{"mark: lost, or never written"}, r.record.whys, name)
		})
	}
}

func TestAgentsSleepOnBesideARowThatCannotBeRead(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(2)
		r.losesTheStore()
		r.record.mu.Lock()
		r.record.badRow, r.record.loadErr = "b0", errors.New("the row cannot be decoded")
		r.record.mu.Unlock()
		r.after(markowner.PassEvery)
		require.ElementsMatch(r, []string{"mark of a1 in two", "mark of b1 in two"}, r.wrote())
		r.record.changes(reportsBack)
		r.restsAfterALoss()
		r.freezes()
		slept, count := r.record.get(), len(r.wrote())
		r.after(10 * markowner.PassEvery)
		require.Equal(r, slept, r.record.get())
		require.Len(r, r.wrote(), count)
		require.False(r, r.isComplete())
	})
}

func TestCompleteNamesNoStoreThatIsYoungerThanTheRecordsThatWereRead(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.losesTheStore()
		inside := &interrupted{hub: r.hub, record: r.record, interrupt: func() {
			r.record.mu.Lock()
			r.record.agents[session] = marks.Agent{State: marks.AgentSuspended, MarkID: older, MarkStore: "two"}
			r.record.mu.Unlock()
			r.hub.mu.Lock()
			r.store = "three"
			r.hub.mu.Unlock()
		}}
		r.beside(r.hub, inside, markowner.Options{}, func() {
			require.Equal(r, "three", r.store)
			require.False(r, r.isComplete(), "a1 sleeps without a mark in this store")
		})
	})
}

func TestTheNumberOfALostStoreHidesNoMissingMark(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.after(markowner.PassEvery - 8*time.Second)
		r.suspends()
		r.losesTheStore()
		r.hub.mu.Lock()
		r.revision = 0
		r.hub.mu.Unlock()
		r.after(3 * time.Second)
		require.Equal(r, []string{"complete in two"}, r.wrote())
		require.Equal(r, marks.AgentRunning, r.record.get().State, "the suspend is given up with its store")
	})
}

func TestAnOlderEndThatTheServersBringBackIsReplacedInTheNextPass(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezes()
		r.record.changes(startsAndReports)
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.Equal(r, native.MarkStateEnded, r.mark().State)
		ended := r.values[keyOf(native.MarkKindMark, session)]
		r.rests()
		r.freezes()
		r.hub.mu.Lock()
		require.Less(r, ended.Revision, r.values[keyOf(native.MarkKindMark, session)].Revision)
		r.values[keyOf(native.MarkKindMark, session)] = ended
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery)
		require.Equal(r, native.MarkStateStands, r.mark().State)
		require.Equal(r, r.mark().ID, r.record.get().MarkID)
	})
}

// stopsAfterTheWrite has a process write the mark of the present suspend and stop before it notes that the mark stands.
func (r *rig) stopsAfterTheWrite() (open string) {
	r.Helper()
	r.record.mu.Lock()
	saves := 0
	r.record.hangs = func(call, name string) bool {
		if call == "save" && name == session {
			saves++
		}
		return call == "save" && name == session && saves > 1
	}
	r.record.mu.Unlock()
	_ = r.loop.Look(r.Context(), session)
	r.after(3 * marks.SecondLookAfter)
	r.record.hang(nil)
	require.Equal(r, r.record.get().OpenID, r.mark().ID)
	require.Equal(r, native.MarkStateStands, r.mark().State)
	return r.record.get().OpenID
}

func (r *rig) operatorEnds(id string) { r.Helper(); r.somebodyEnds(id, native.MarkEndOperator) }

func (r *rig) somebodyEnds(id, reason string) {
	r.Helper()
	data, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: id, At: time.Now().UTC().Truncate(time.Millisecond), Host: "h", Title: "t", Reason: reason})
	require.NoError(r, err)
	r.puts(keyOf(native.MarkKindMark, session), data)
	synctest.Wait()
}

func TestAnEndOfEitherMarkEndsTheSuspend(t *testing.T) {
	t.Parallel()
	suspending := func(r *rig) { r.record.changes(marks.Agent.Suspend) }
	sleeping := func(r *rig) {
		r.freezesByLooks()
		r.loses(native.MarkKindMark)
	}
	starting := func(r *rig) {
		sleeping(r)
		r.record.changes(marks.Agent.Start)
	}
	for name, begin := range map[string]func(*rig){"suspending": suspending, "suspended": sleeping, "starting": starting} {
		begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
			begin(r)
			open := r.stopsAfterTheWrite()
			r.operatorEnds(open)
			r.after(markowner.PassEvery)
			r.endsOnceTheAgentRuns(open, name+", under the open mark")
			reason := native.MarkEndResumed
			if name == "suspending" {
				reason = native.MarkEndGaveUp
			}
			require.Equal(r, reason, r.mark().Reason, name)
		})
		begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
			begin(r)
			r.stopsAfterTheWrite()
			r.operatorEnds(native.UndecodableMarkID)
			id := r.record.get().EndID()
			r.after(markowner.PassEvery)
			r.endsOnceTheAgentRuns(id, name+", with the id of a mark that nobody can decode")
		})
	}
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		active := r.record.get().MarkID
		r.finds(keyOf(native.MarkKindMark, session), marks.Found{})
		_ = r.loop.Look(r.Context(), session)
		require.NotEmpty(r, r.record.get().OpenID, "a look at a server that is behind opens another mark")
		r.operatorEnds(active)
		r.after(markowner.PassEvery)
		r.endsOnceTheAgentRuns(active, "under the mark in force, beside an open one")
	})
}

// endsOnceTheAgentRuns asks that the owner's own end follows under id, and then one for each answer that names another mark.
func (r *rig) endsOnceTheAgentRuns(id, when string) {
	r.Helper()
	ids := []string{id}
	if answer, err := native.DecodeAnswer(r.record.get().Mail.Data); err == nil {
		ids = append(ids, answer.ID)
	}
	require.True(r, r.record.get().MarkEndedAs == native.MarkEndOperator || slices.Contains(r.record.whys, "mark: ended: operator"), when)
	r.record.changes(reportsBack)
	r.after(2 * markowner.PassEvery)
	r.restsAfterALoss()
	require.Equal(r, native.MarkStateEnded, r.mark().State, when)
	require.Equal(r, ids[len(ids)-1], r.mark().ID, when)
	require.NotEqual(r, native.MarkEndOperator, r.mark().Reason, when)
}

func TestAMarkOpenedByAStaleLookNeitherAllowsCompleteNorHoldsItBack(t *testing.T) {
	t.Parallel()
	for name, complete := range map[string][]byte{"missing": nil, "undecodable": []byte("later")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
				r.freezesByLooks()
				slept := r.record.get()
				r.hub.mu.Lock()
				r.next[keyOf(native.MarkKindMark, session)] = []marks.Found{{}}
				r.hub.mu.Unlock()
				_ = r.loop.Look(r.Context(), session)
				opened := r.record.get()
				require.NotEmpty(r, opened.OpenID, "a server that is behind shows no mark, and the store refuses another one")
				r.loses(native.MarkKindComplete)
				if complete != nil {
					r.puts(keyOf(native.MarkKindComplete, ""), complete)
				}
				r.after(markowner.PassEvery)
				require.True(r, r.isComplete())
				require.Equal(r, slept.MarkID, r.mark().ID)
				require.Equal(r, opened, r.record.get(), "the agent sleeps on under the mark in force")
			})
		})
	}
}

func TestAnAnswerToTheOpenMarkPutsItInForce(t *testing.T) {
	t.Parallel()
	for _, isAsleep := range []bool{false, true} {
		begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
			if isAsleep {
				r.freezesByLooks()
				r.loses(native.MarkKindMark)
			} else {
				r.record.changes(marks.Agent.Suspend)
			}
			open := r.stopsAfterTheWrite()
			r.hub.mu.Lock()
			r.isDeaf = false
			r.hub.mu.Unlock()
			r.answers(native.MarkKindMail, native.Answer{ID: open, State: native.AnswerStateNone})
			require.Equal(r, open, r.record.get().MarkID)
			require.Empty(r, r.record.get().OpenID)
			if isAsleep {
				require.Equal(r, marks.AgentStarting, r.record.get().State)
			} else {
				require.Equal(r, marks.AgentSuspending, r.record.get().State)
				require.NotNil(r, r.record.get().Mail.Data, "the same answer is kept")
			}
		})
	}
}

func TestTheReasonOfSomebodyElsesEndStaysWithItsMark(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{native.MarkEndSession, native.MarkEndMoved} {
		begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
			r.freezesByLooks()
			mark := r.mark()
			r.somebodyEnds(mark.ID, reason)
			r.hub.mu.Lock()
			r.forbidden = session
			r.hub.mu.Unlock()
			r.after(markowner.PassEvery)
			r.record.changes(reportsBack)
			require.Error(r, r.loop.Look(r.Context(), session))
			require.Equal(r, reason, r.record.get().MarkEndedAs, "the owner's own write has failed")
			r.loses(native.MarkKindMark)
			r.hub.mu.Lock()
			r.forbidden = ""
			r.hub.mu.Unlock()
			r.after(markowner.PassEvery + 2*marks.SecondLookAfter)
			require.Equal(r, []string{mark.ID, reason}, []string{r.mark().ID, r.mark().Reason}, "that end is gone, and the owner's own says the same")
			r.rests()
		})
	}
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.somebodyEnds(r.mark().ID, native.MarkEndSession)
		r.after(markowner.PassEvery)
		r.record.changes(reportsBack)
		data, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: older, At: time.Now()})
		require.NoError(r, err)
		slept := r.record.get().MarkID
		for _, end := range [][]string{{slept, native.MarkEndSession}, {older, native.MarkEndResumed}} {
			r.puts(keyOf(native.MarkKindMark, session), data)
			require.NoError(r, r.loop.Look(r.Context(), session))
			r.record.changes(reportsBack)
			require.NoError(r, r.loop.Look(r.Context(), session))
			require.Equal(r, end, []string{r.mark().ID, r.mark().Reason}, "somebody else has ended the first one alone")
			r.restsAfterALoss()
		}
	})
}

// anOperatorEnds is a suspend that an operator ends, whose agent runs again, and what the store held at each step.
func (r *rig) anOperatorEnds() (operators marks.Found) {
	r.Helper()
	r.freezes()
	r.operatorEnds(r.mark().ID)
	operators = r.hub.values[keyOf(native.MarkKindMark, session)]
	r.after(markowner.PassEvery)
	r.record.changes(reportsBack)
	require.NoError(r, r.loop.Look(r.Context(), session))
	r.rests()
	return operators
}

// The record has the time of the last operator's end alone. A server that still shows one from before it starts an agent
// that sleeps, for nothing. Its mark stands until it runs, so its mail and roles are kept, and it can be suspended again.
func TestAnOperatorsEndFromBeforeTheLastOneStartsAnAgentForNothing(t *testing.T) {
	t.Parallel()
	key := keyOf(native.MarkKindMark, session)
	begins(t, nil, func(r *rig) {
		first := r.anOperatorEnds()
		r.after(time.Minute)
		second := r.anOperatorEnds()
		require.NotEqual(r, first, second)
		for _, shows := range []marks.Found{first, second} {
			r.freezes()
			stands := r.mark()
			r.finds(key, shows)
			r.after(markowner.PassEvery)
			require.Equal(r, marks.AgentStarting, r.record.get().State)
			require.Equal(r, stands, r.mark(), "the mark stands until the agent runs")

			r.record.changes(reportsBack)
			r.after(markowner.PassEvery)
			require.Equal(r, []string{native.MarkStateEnded, stands.ID}, []string{r.mark().State, r.mark().ID})
			r.rests()
		}
		r.freezes()
		stands := r.mark()
		r.after(10 * markowner.PassEvery)
		require.Equal(r, marks.AgentSuspended, r.record.get().State)
		require.Equal(r, stands, r.mark())
	})
}

func TestAnOperatorsEndCountsOnceWhateverMarkItNames(t *testing.T) {
	t.Parallel()
	for name, id := range map[string]string{"an older mark that came back": older, "a mark that nobody can decode": native.UndecodableMarkID} {
		begins(t, nil, func(r *rig) {
			r.freezes()
			slept := r.record.get().MarkID
			r.operatorEnds(id)
			require.Equal(r, marks.AgentStarting, r.record.get().State, name)
			r.record.changes(reportsBack)
			require.NoError(r, r.loop.Look(r.Context(), session))
			r.after(marks.SecondLookAfter + time.Second)
			require.Equal(r, []string{slept, native.MarkEndResumed}, []string{r.mark().ID, r.mark().Reason}, name)
			r.rests()
		})
	}
	begins(t, nil, func(r *rig) {
		operators := r.anOperatorEnds()
		require.NotEqual(r, native.MarkEndOperator, r.mark().Reason)
		r.freezes()
		slept := r.record.get().MarkID
		r.hub.mu.Lock()
		r.values[keyOf(native.MarkKindMark, session)] = operators
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery)
		require.Equal(r, native.MarkStateStands, r.mark().State, "the servers have lost the owner's end and the mark after it")
		require.NotEqual(r, slept, r.mark().ID)
	})
	begins(t, nil, func(r *rig) {
		r.operatorEndsNothing()
		require.NotEqual(r, []string{native.UndecodableMarkID, native.MarkEndOperator}, []string{r.mark().ID, r.mark().Reason}, "an agent at rest: the owner has answered")
		r.rests()
		require.False(r, r.record.get().OperatorEndedAt.IsZero())
	})
	begins(t, func(r *rig) { r.record.agents = map[string]marks.Agent{} }, func(r *rig) {
		r.operatorEndsNothing()
		require.Equal(r, native.MarkEndDeleted, r.mark().Reason, "a session that the owner does not know")
	})
}

func (r *rig) operatorEndsNothing() {
	r.Helper()
	data, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: native.UndecodableMarkID, Reason: native.MarkEndOperator, At: time.Now().UTC().Truncate(time.Millisecond)})
	require.NoError(r, err)
	r.puts(keyOf(native.MarkKindMark, session), data)
	synctest.Wait()
}

func TestTheRecordHasAnOperatorsEndBeforeAnythingGoesOverIt(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]marks.Agent{
		"at rest": {}, "owed": {MarkID: older, MarkStore: "one"}, "over": {MarkID: older, MarkStore: "one", IsMarkOver: true}, "no mark yet": marks.Agent{}.Suspend(),
	} {
		begins(t, nil, func(r *rig) {
			r.record.changes(func(marks.Agent) marks.Agent { return before })
			at := time.Now().UTC().Truncate(time.Millisecond)
			var writes []string
			r.hub.mu.Lock()
			r.overtakes = func(_ string, over markstore.Look, mark native.Mark) {
				if over.Key.Session == session {
					writes = append(writes, mark.State)
					now := r.record.get()
					require.Equal(r, at, now.OperatorEndedAt, name)
					require.Equal(r, now.EndID(), mark.ID, name)
				}
			}
			r.hub.mu.Unlock()
			r.operatorEndsNothing()
			r.after(2 * markowner.PassEvery)
			require.Equal(r, []string{native.MarkStateEnded}, writes, name)
			r.rests()
		})
	}
}

func (r *rig) keeps(isIt bool) {
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	r.keepsAnswers = isIt
	if mark, err := native.DecodeMark(r.values[keyOf(native.MarkKindMark, session)].Data); err == nil && mark.State == native.MarkStateEnded && !isIt {
		r.hub.clears(keyOf(native.MarkKindMark, session), mark.ID)
	}
}

func TestAnAgentRestsOnceTheServicesHaveReadTheEndHoweverLateTheyAre(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezes()
		slept := r.record.get().MarkID
		r.keeps(true)
		r.record.changes(marks.Agent.Start)
		r.record.changes(reportsBack)
		r.after(markowner.PassEvery)
		require.True(r, r.record.get().IsOver())
		require.Equal(r, marks.AgentRunning, r.record.changes(marks.Agent.Suspend).State, "no suspend begins beside an answer")
		for range 3 {
			r.loses(native.MarkKindMark)
			r.after(2 * markowner.PassEvery)
			require.Equal(r, []string{slept, native.MarkStateEnded}, []string{r.mark().ID, r.mark().State}, "the end has gone by its age, and no service has read it")
			require.False(r, r.record.get().IsAtRest())
		}
		ends := r.mark()
		r.after(native.MarkEndedTTL/2 + 2*markowner.PassEvery)
		require.Equal(r, slept, r.mark().ID)
		require.True(r, r.mark().At.After(ends.At), "the end is written again long before it goes")
		renewed := r.mark()
		r.after(10 * markowner.PassEvery)
		require.Equal(r, renewed, r.mark())
		r.keeps(false)
		r.rests()
		r.freezes()
	})
}

func TestAnAgentRestsOnlyOnceNothingIsLeftForSure(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
		r.freezesByLooks()
		for _, change := range []func(marks.Agent) marks.Agent{marks.Agent.Start, reportsBack} {
			r.record.changes(change)
		}
		r.after(markowner.PassEvery)
		require.True(r, r.record.get().IsOver())
		r.hub.mu.Lock()
		for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
			r.next[keyOf(kind, session)] = []marks.Found{{}}
		}
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery + 2*marks.SecondLookAfter)
		require.False(r, r.record.get().IsAtRest(), "a server that cannot read an answer finds nothing")
		r.removes(native.MarkKindMail)
		r.removes(native.MarkKindRoles)
		r.after(markowner.PassEvery + 2*marks.SecondLookAfter)
		require.True(r, r.record.get().IsAtRest(), "two looks have found nothing")
	})
}

func TestWhatIsLeftUnderAnAnswersKeyKeepsTheAgentAwake(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		left     string
		isFrozen bool
	}{
		"nobody can decode it":                      {`{"state":"later"}`, false},
		"it names no mark":                          {`{"id":"` + native.UndecodableMarkID + `","state":"none"}`, true},
		"a later release has answered another mark": {`{"id":"` + older + `","state":"later"}`, true},
	} {
		begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
			r.freezesByLooks()
			id := r.record.get().MarkID
			r.puts(keyOf(native.MarkKindRoles, session), []byte(row.left))
			r.after(markowner.PassEvery + markowner.PassEvery)
			for range 2 {
				r.record.changes(reportsBack)
				r.after(2 * markowner.PassEvery)
			}
			require.Equal(r, row.isFrozen, r.record.get().IsAtRest(), name)
			r.record.changes(func(marks.Agent) marks.Agent { return marks.Agent{}.Suspend() })
			r.after(markowner.PassEvery)
			require.Equal(r, row.isFrozen, r.mark().State == native.MarkStateStands, name)
			require.Equal(r, !row.isFrozen, r.mark().ID == id, name)
		})
	}
}

func TestASuspendTakesNoMarkBeforeBothAnswersAreGoneForSure(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.record.changes(marks.Agent.Suspend)
		require.NoError(r, r.loop.Look(r.Context(), session))
		r.after(marks.SecondLookAfter - time.Second)
		require.Equal(r, []string{"complete in one"}, r.wrote(), "a server that cannot read an answer shows none either")
		r.after(2 * time.Second)
		require.Equal(r, native.MarkStateStands, r.mark().State)
	})
	begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
		answer := keyOf(native.MarkKindMail, session)
		r.puts(answer, []byte(`{"id":"`+older+`","state":"waits","since":"2026-12-28T03:00:00Z"}`))
		r.finds(answer, marks.Found{})
		r.suspends()
		require.Len(r, r.wrote(), 2, "a server that cannot read the answer has shown nothing")
		r.after(markowner.PassEvery)
		r.record.changes(reportsBack)
		r.after(2 * markowner.PassEvery)
		require.Equal(r, []string{older, native.MarkStateEnded}, []string{r.mark().ID, r.mark().State}, "the record is from before that suspend")
		require.True(r, r.record.get().IsOver())
	})
}

// An answer is left, and one look at its key is answered by a server that is behind. It shows the removal of the answer
// before it: nothing, with a number.
func TestAnOldRemovalDoesNotProveThatAnAnswerIsGone(t *testing.T) {
	t.Parallel()
	const long = markowner.PassEvery + 3*marks.SecondLookAfter
	mail := keyOf(native.MarkKindMail, session)
	stale := marks.Found{Revision: 1}
	runs := func(r *rig) {
		r.record.changes(startsAndReports)
		r.after(2 * long)
	}
	begins(t, func(r *rig) { r.keepsAnswers = true }, func(r *rig) {
		r.freezes()
		require.Greater(r, r.record.get().Mail.Revision, stale.Revision, "the record has the number of the answer")
		r.finds(mail, stale, stale)
		r.finds(keyOf(native.MarkKindRoles, session), stale, stale)
		runs(r)
		require.False(r, r.record.get().IsAtRest(), "both answers are left")
		r.keeps(false)
		r.after(2 * long)
		require.True(r, r.record.get().IsAtRest())
	})
	begins(t, nil, func(r *rig) {
		r.freezes()
		runs(r)
		require.True(r, r.record.get().IsAtRest())
		r.hub.mu.Lock()
		r.revision++
		r.values[mail] = marks.Found{Revision: r.revision, Data: r.encoded(native.Answer{ID: older, State: native.AnswerStateWaits, Since: time.Now().UTC().Truncate(time.Millisecond)})}
		r.hub.mu.Unlock()
		r.finds(mail, stale)
		r.keeps(true)
		r.record.changes(marks.Agent.Suspend)
		r.after(2 * long)
		require.NotEqual(r, native.MarkStateStands, r.mark().State, "no mark goes up beside an answer to another one")
	})
}

// A server that cannot read an answer shows none, and gives no error.
func TestTheOwnerGoesOnToAnotherAnswerOnlyAfterTwoLooksWithoutTheFirst(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
		r.freezesByLooks()
		slept := r.mark().ID
		r.record.changes(startsAndReports)
		r.passesOnce()
		require.True(r, r.record.get().IsOver())
		r.puts(keyOf(native.MarkKindMail, session), []byte(`{"id":"`+older+`","state":"later"}`))
		roles := keyOf(native.MarkKindRoles, session)
		for range 3 {
			r.finds(roles, marks.Found{})
			r.passesOnce()
			require.Equal(r, slept, r.mark().ID, "the role service can still wait for that end")
			r.after(markowner.PassEvery)
		}
		r.removes(native.MarkKindRoles)
		r.after(2 * markowner.PassEvery)
		require.Equal(r, []string{slept, older}, []string{r.mark().ID, r.record.get().FoundID}, "the agent can sleep under a mark that its record never had")
		r.record.changes(reportsBack)
		r.after(2 * markowner.PassEvery)
		require.Equal(r, older, r.mark().ID)
	})
}

func TestAnAnswerThatNamesNoMarkIsWaitedFor(t *testing.T) {
	t.Parallel()
	garbage := []byte(`{"state":"later"}`)
	for name, isDeaf := range map[string]bool{"the reader brings it": false, "a suspend finds it": true} {
		begins(t, func(r *rig) { r.isDeaf = isDeaf }, func(r *rig) {
			r.puts(keyOf(native.MarkKindMail, session), garbage)
			if r.after(marks.SecondLookAfter + time.Second); isDeaf {
				r.suspends()
			}
			require.False(r, r.record.get().IsAtRest(), name)
			require.Equal(r, marks.AgentRunning, r.record.get().State, name)
			r.after(10 * markowner.PassEvery)
			require.False(r, r.record.get().IsAtRest(), name)
			require.Empty(r, r.record.get().EndID(), name)
			require.Len(r, r.wrote(), 2, name)
			r.puts(keyOf(native.MarkKindMail, session), nil)
			r.rests()
			r.freezesByLooks()
		})
	}
}

func TestTheEndOfOneMarkStaysUntilItsAnswerIsGone(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
		r.freezesByLooks()
		slept := r.mark().ID
		r.record.changes(marks.Agent.Start)
		r.record.changes(reportsBack)
		r.after(markowner.PassEvery)
		r.puts(keyOf(native.MarkKindMail, session), []byte(`{"id":"`+older+`","state":"later"}`))
		r.loses(native.MarkKindMark)
		r.after(3 * markowner.PassEvery)
		require.Equal(r, slept, r.mark().ID, "the role service has not read that end")
	})
}

func TestTheOwnerGoesOnToNoOtherAnswerWhileItCannotReadOne(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf, r.keepsAnswers = true, true }, func(r *rig) {
		r.freezesByLooks()
		slept := r.mark().ID
		r.record.changes(startsAndReports)
		r.passesOnce()
		require.True(r, r.record.get().IsOver())
		r.puts(keyOf(native.MarkKindMail, session), []byte(`{"id":"`+older+`","state":"later"}`))
		r.hub.mu.Lock()
		r.silent = func(key native.MarkKeyName) bool { return key.Kind == native.MarkKindRoles }
		r.hub.mu.Unlock()
		r.after(3 * markowner.PassEvery)
		require.Equal(r, slept, r.mark().ID, "the role service can still wait for that end")
		require.Equal(r, slept, r.record.get().MarkID)
		require.ErrorIs(r, errors.Join(r.failures...), errDown)
		r.removes(native.MarkKindRoles)
		r.hub.mu.Lock()
		r.silent = nil
		r.hub.mu.Unlock()
		r.after(2 * markowner.PassEvery)
		r.record.changes(reportsBack)
		r.after(2 * markowner.PassEvery)
		require.Equal(r, older, r.mark().ID)
	})
}

// Its record is lost, and an operator has ended its mark.
func TestAnAnswerIsLeftNoLongerThanTheOwnersEndOfAnAgentWithoutARow(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.keepsAnswers = true }, func(r *rig) {
		r.freezes()
		slept := r.mark().ID
		r.record.mu.Lock()
		delete(r.record.agents, session)
		r.record.mu.Unlock()
		r.operatorEnds(slept)
		r.after(markowner.PassEvery)
		require.Equal(r, []string{slept, native.MarkEndDeleted}, []string{r.mark().ID, r.mark().Reason}, "a service still waits for the end of this one")
		r.keeps(false)
		r.after(markowner.PassEvery)
		require.Empty(r, r.values[keyOf(native.MarkKindMail, session)].Data)
	})
}

func TestAnOwnEndThatLandsWithoutAnAnswerPaysNoDebt(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		id := r.record.get().MarkID
		r.operatorEnds(id)
		r.after(markowner.PassEvery)
		r.record.changes(reportsBack)
		r.hub.mu.Lock()
		r.unheard = 1
		r.hub.mu.Unlock()
		require.Error(r, r.loop.Look(r.Context(), session))
		landed := r.hub.values[keyOf(native.MarkKindMark, session)]
		require.False(r, r.record.get().IsAtRest(), "the key holds that end, and the store has not said that it took it from us")
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.True(r, r.record.get().IsOver())
		require.Less(r, landed.Revision, r.hub.values[keyOf(native.MarkKindMark, session)].Revision)
	})
}

func TestTheOwnersOwnEndFollowsThatOfSomebodyElseOnceTheAgentRuns(t *testing.T) {
	t.Parallel()
	for _, isLost := range []bool{false, true} {
		begins(t, nil, func(r *rig) {
			r.freezesByLooks()
			mark := r.mark()
			mark.State, mark.Reason = native.MarkStateEnded, native.MarkEndOperator
			data, err := native.EncodeMark(mark)
			require.NoError(r, err)
			r.puts(keyOf(native.MarkKindMark, session), data)
			r.after(markowner.PassEvery)
			require.Equal(r, marks.AgentStarting, r.record.get().State)
			require.Equal(r, native.MarkEndOperator, r.record.get().MarkEndedAs)
			require.Equal(r, []string{"mark: ended: operator"}, r.record.whys)
			ended := r.hub.values[keyOf(native.MarkKindMark, session)]
			if isLost {
				r.losesTheStore()
				ended = marks.Found{}
			}
			r.after(2 * markowner.PassEvery)
			require.Equal(r, marks.AgentStarting, r.record.get().State)
			require.Equal(r, ended, r.hub.values[keyOf(native.MarkKindMark, session)], "no write while the agent starts")
			require.True(r, r.isComplete())
			r.record.changes(reportsBack)
			r.after(markowner.PassEvery + 2*marks.SecondLookAfter)
			require.True(r, r.record.get().IsAtRest())
			require.Less(r, ended.Revision, r.hub.values[keyOf(native.MarkKindMark, session)].Revision)
			require.Equal(r, native.MarkStateEnded, r.mark().State)
			require.Equal(r, native.MarkEndResumed, r.mark().Reason, "in the store the operator's word means an end that no owner has answered")
			require.Equal(r, mark.ID, r.mark().ID)
			require.Equal(r, mark.At, r.record.get().OperatorEndedAt)
		})
	}
}

func TestAMarkThatIsLostAfterARefusalStandsAgainBeforeItsAgentStarts(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezes()
		r.hub.mu.Lock()
		r.isDeaf, r.next[keyOf(native.MarkKindMark, session)] = true, []marks.Found{{}}
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery)
		require.Equal(r, marks.AgentSuspended, r.record.get().State, "the store refused a mark over one that stands")
		r.loses(native.MarkKindMark)
		r.after(markowner.PassEvery)
		require.Equal(r, marks.AgentStarting, r.record.get().State)
		require.Equal(r, []string{"mark: lost, and written again"}, r.record.whys)
		require.Zero(r, r.unreadable, "it was lost, and the store took the next one")
		require.Equal(r, native.MarkStateStands, r.mark().State)
		require.Equal(r, r.record.get().MarkID, r.mark().ID)
	})
}

func TestALookThatFoundSomethingProvesNoMarkMissing(t *testing.T) {
	t.Parallel()
	data, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: older, At: time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC), Reason: native.MarkEndResumed})
	require.NoError(t, err)
	older := marks.Found{Data: data, Revision: 1}
	for name, finds := range map[string][]marks.Found{
		"the first look finds an older value":  {older, {}},
		"an older value comes between the two": {{}, older, {}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
				r.freezesByLooks()
				stands := r.mark()
				for _, found := range finds {
					r.finds(keyOf(native.MarkKindMark, session), found)
					r.after(marks.SecondLookAfter + time.Second)
					require.NoError(r, r.loop.Look(r.Context(), session))
				}
				require.Equal(r, marks.AgentSuspended, r.record.get().State)
				require.Equal(r, stands, r.mark())
			})
		})
	}
}

func TestAnAnswerIsMissingOnceTwoLooksForTheSameMarkFindNone(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.removes(native.MarkKindMail)
		r.passesOnce()
		r.record.changes(func(a marks.Agent) marks.Agent { a.MarkID = older; return a })
		mark := r.mark()
		mark.ID = older
		data, err := native.EncodeMark(mark)
		require.NoError(r, err)
		r.puts(keyOf(native.MarkKindMark, session), data)
		r.after(marks.SecondLookAfter + time.Second)
		require.Equal(r, marks.AgentSuspended, r.record.get().State, "the first look was for another mark")
		r.after(marks.SecondLookAfter + time.Second)
		require.Equal(r, marks.AgentStarting, r.record.get().State)
	})
}

func TestAnAgentDoesNotSleepUnderAMarkThatNobodyCanRead(t *testing.T) {
	t.Parallel()
	for _, isLost := range []bool{false, true} {
		begins(t, nil, func(r *rig) {
			r.freezes()
			key := keyOf(native.MarkKindMark, session)
			r.hub.mu.Lock()
			r.isDeaf, r.next[key] = true, slices.Repeat([]marks.Found{{}}, 100)
			if isLost {
				r.store = "two"
			}
			r.hub.mu.Unlock()
			r.after(2 * markowner.PassEvery)
			require.Equal(r, marks.AgentStarting, r.record.get().State)
			require.Equal(r, []string{"mark: missing, and the store refuses it"}, r.record.whys)
			require.Positive(r, r.unreadable)
			require.True(r, r.isComplete(), "the other agents of the owner go on")
		})
	}
}

func TestAMarkThatNobodyCanReadHoldsNothingBackForGoodHoweverOftenItIsLookedAt(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.finds(keyOf(native.MarkKindMark, session), slices.Repeat([]marks.Found{{}}, 100)...)
		for range 3 {
			require.NoError(r, r.loop.Look(r.Context(), session))
			require.Equal(r, marks.AgentSuspended, r.record.get().State)
			r.after(marks.SecondLookAfter/2 - time.Second/2)
		}
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.Equal(r, marks.AgentStarting, r.record.get().State)
	})
}

func TestAStartingAgentWhoseMarkNobodyCanReadHoldsNoCompleteBack(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.record.changes(marks.Agent.Start)
		r.finds(keyOf(native.MarkKindMark, session), slices.Repeat([]marks.Found{{}}, 100)...)
		r.hub.mu.Lock()
		r.store = "two"
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery)
		require.False(r, r.isComplete(), "one refusal can come from a look at a server that is behind")
		require.ErrorContains(r, errors.Join(r.failures...), "complete cannot name the store two yet: the mark of a1 was set in another store")
		r.after(markowner.PassEvery)
		require.Equal(r, marks.AgentStarting, r.record.get().State)
		require.True(r, r.isComplete())
		require.Len(r, r.failures, 1)
	})
}

func TestCompleteWaitsForAMarkThatTheOwnerMayNotWrite(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(2)
		r.losesTheStore()
		r.hub.mu.Lock()
		r.forbidden = "b0"
		r.hub.mu.Unlock()
		r.after(3 * markowner.PassEvery)
		require.Equal(r, marks.AgentSuspended, r.stateOf("b0"))
		require.False(r, r.isComplete(), "a missing mark would count as absent, and b0 would lose its roles")
		require.ErrorIs(r, errors.Join(r.failures...), errRights)
		require.Equal(r, marks.AgentStarting, r.stateOf("b1"))
		r.wakes("b0")
		r.after(markowner.PassEvery)
		require.Equal(r, marks.AgentStarting, r.stateOf("b0"), "fan-out's answer to a missing mark wakes it")
		require.False(r, r.isComplete(), "it has not reported back")
		r.hub.mu.Lock()
		r.forbidden = ""
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery)
		require.Equal(r, []string{"mail", "mark of b0 in two", "complete in two"}, r.wrote()[2:])
		require.Equal(r, marks.AgentStarting, r.stateOf("b0"))
	})
}

func TestOneServerThatIsBehindStartsNoAgentHoweverOftenItIsAsked(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		slept := r.record.get()
		sleepsOn := func(why string) {
			require.Equal(r, []any{slept.State, slept.MarkID}, []any{r.record.get().State, r.record.get().MarkID}, why)
		}
		r.hub.mu.Lock()
		delete(r.values, keyOf(native.MarkKindComplete, ""))
		r.hub.mu.Unlock()
		r.finds(keyOf(native.MarkKindMark, session), slices.Repeat([]marks.Found{{}}, 3)...)
		r.after(markowner.PassEvery)
		sleepsOn("its mark stands, and nothing waits")
		require.Empty(r, r.next[keyOf(native.MarkKindMark, session)])
		require.True(r, r.isComplete())
		for range 3 {
			r.after(markowner.PassEvery)
			r.finds(keyOf(native.MarkKindMark, session), marks.Found{})
			r.after(markowner.PassEvery)
			sleepsOn("a pass that found the mark lies between")
		}
	})
}

func TestTwoLooksThatBeginTogetherAreOneHoweverFarApartTheirActsAre(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezesByLooks()
		slept := r.record.get()
		r.finds(keyOf(native.MarkKindMark, session), marks.Found{}, marks.Found{})
		r.record.mu.Lock()
		r.record.slow = 3 * time.Second
		r.record.mu.Unlock()
		looks := func(takes time.Duration) {
			r.hub.mu.Lock()
			r.slow = takes
			r.hub.mu.Unlock()
			go func() { _ = r.loop.Look(r.Context(), session) }()
			synctest.Wait()
		}
		looks(0)
		looks(bus.RequestTimeout - time.Second)
		r.after(bus.RequestTimeout + r.record.slow)
		require.Empty(r, r.next[keyOf(native.MarkKindMark, session)])
		require.Equal(r, []any{slept.State, slept.MarkID}, []any{r.record.get().State, r.record.get().MarkID}, "its mark stands: the store refused the first write 3 seconds after both looks began")
	})
}

func TestAMarkThatIsLostRightAfterItWasWrittenStandsAgainAfterTheNextPass(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.after(markowner.PassEvery - 8*time.Second)
		r.hub.mu.Lock()
		r.isDeaf = false
		r.hub.mu.Unlock()
		r.freezes()
		lost := r.mark()
		r.loses(native.MarkKindMark)
		r.after(3 * time.Second)
		require.Equal(r, 2, r.passes)
		require.NotEqual(r, lost.ID, r.mark().ID)
		require.Equal(r, []string{"mark: lost, and written again"}, r.record.whys)
	})
}

func TestARowThatNeverAnswersHoldsNoOtherWakeBack(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"load", "save"} {
		begins(t, nil, func(r *rig) {
			r.asleep(60)
			r.record.hang(func(which, name string) bool { return which == call && name == "b0" })
			passes := r.passes
			r.wakes("b0", "b1")
			r.after(time.Second)
			require.Equal(r, marks.AgentStarting, r.stateOf("b1"), call)
			r.wakes("b2")
			r.after(5 * time.Second)
			require.Equal(r, marks.AgentStarting, r.stateOf("b2"), "a wake that comes in a later batch, beside a "+call)
			r.after(5 * markowner.PassEvery / 2)
			require.Equal(r, passes+2, r.passes, call)
			require.LessOrEqual(r, r.took, markowner.PassEvery/2, call)
			require.ErrorIs(r, errors.Join(r.failures...), context.DeadlineExceeded, call)
			r.record.hang(nil)
			r.after(markowner.PassEvery)
			require.Equal(r, marks.AgentStarting, r.stateOf("b0"), call)
		})
	}
}

func TestAfterARecordThatWasSilentTheNextPassIsWhole(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"sessions", "load"} {
		for _, isLost := range []bool{false, true} {
			begins(t, nil, func(r *rig) {
				r.asleep(900)
				if isLost {
					r.losesTheStore()
				}
				r.hub.mu.Lock()
				r.isDeaf = true
				r.hub.mu.Unlock()
				r.record.hang(func(which, _ string) bool { return which == call })
				passes := r.passes
				for i := range 900 {
					r.wakes(fmt.Sprintf("b%d", i))
				}
				r.after(markowner.PassEvery + time.Minute)
				require.Greater(r, r.passes, passes, "a pass that nobody answers ends")
				require.ErrorIs(r, errors.Join(r.failures...), context.DeadlineExceeded)
				require.Equal(r, isLost, !r.isComplete())
				r.record.hang(nil)
				r.after(markowner.PassEvery)
				for i := range 900 {
					require.Equal(r, marks.AgentStarting, r.stateOf(fmt.Sprintf("b%d", i)))
				}
				require.True(r, r.isComplete())
			})
		}
	}
}

func TestAConflictThatComesAfterTheDeadlineIsNoAnswer(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.wakes(session)
		loads := 0
		r.record.hang(func(which, _ string) bool {
			if which == "load" {
				loads++
			}
			return which == "save"
		})
		r.record.mu.Lock()
		r.record.lateConflict = true
		r.record.mu.Unlock()
		r.after(markowner.PassEvery + 20*time.Second)
		r.record.mu.Lock()
		defer r.record.mu.Unlock()
		require.Equal(r, 3, loads, "one for each key, and none for a save that may have landed")
		require.ErrorIs(r, errors.Join(r.failures...), context.DeadlineExceeded)
	})
}

func TestASaveThatLandsWithoutAnAnswerIsFoundInTheRow(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		loses := func() {
			r.record.mu.Lock()
			defer r.record.mu.Unlock()
			r.record.unanswered = 1
		}
		r.hub.mu.Lock()
		r.writes = nil
		r.hub.mu.Unlock()
		r.record.changes(marks.Agent.Suspend)
		require.NoError(r, r.loop.Look(r.Context(), session))
		loses()
		r.after(markowner.PassEvery / 2)
		require.ErrorIs(r, errors.Join(r.failures...), context.DeadlineExceeded, "the loop has a deadline of its own")
		require.NotEmpty(r, r.record.get().OpenID)
		require.Empty(r, r.wrote(), "no mark is written on a save that may not stand")
		r.after(markowner.PassEvery + 2*marks.SecondLookAfter)
		require.Equal(r, native.MarkStateEnded, r.mark().State, "nobody else writes that mark, and the suspend is given up")
		r.rests()
		r.suspends()
		require.Equal(r, r.record.get().MarkID, r.mark().ID)

		r.answers(native.MarkKindMail, native.Answer{ID: r.mark().ID, State: native.AnswerStateNone})
		r.answers(native.MarkKindRoles, native.Answer{ID: r.mark().ID, State: native.AnswerStateNone})
		r.after(markowner.PassEvery)
		slept := r.record.get()
		require.Equal(r, marks.AgentSuspended, slept.State)

		loses()
		r.wakes(session)
		r.after(3 * markowner.PassEvery)
		require.Equal(r, marks.AgentStarting, r.record.get().State)
		require.Equal(r, slept.MarkID, r.mark().ID)
		require.Len(r, r.record.whys, 2, "it is started once")
	})
}

func TestASecondLookNeverTakesAFirstOneThatIsYoung(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(2*32 - 1)
		sessions, err := r.record.Sessions(r.Context())
		require.NoError(r, err)
		for _, name := range sessions {
			r.finds(keyOf(native.MarkKindMail, name), marks.Found{})
		}
		r.hub.mu.Lock()
		clear(r.looked)
		r.hub.mu.Unlock()
		r.passesOnce()
		r.hub.mu.Lock()
		r.slow = 4 * time.Second
		r.hub.mu.Unlock()
		r.after(marks.SecondLookAfter + time.Second)
		var waiting []string
		r.hub.mu.Lock()
		for _, name := range sessions {
			if key := keyOf(native.MarkKindMail, name); r.looked[key] == 1 {
				waiting = append(waiting, name)
				r.next[key] = []marks.Found{{}}
				r.news[native.MarkKindMail] <- markstore.Look{Key: key, Found: r.values[key]}
			}
		}
		r.hub.mu.Unlock()
		require.Len(r, waiting, 32, "the others are looked at again already")
		r.after(0)
		for _, name := range waiting {
			r.news[native.MarkKindMail] <- markstore.Look{Key: keyOf(native.MarkKindMail, name)}
		}
		r.after(2 * r.slow)
		for _, name := range waiting {
			require.Equal(r, marks.AgentSuspended, r.stateOf(name), "the second look began 3 seconds after the first")
			r.finds(keyOf(native.MarkKindMail, name))
		}
		r.after(markowner.PassEvery)
		for _, name := range sessions {
			require.Equal(r, marks.AgentSuspended, r.stateOf(name))
		}
	})
}

func TestAMarkOfNoAgentIsEndedUnlessTheRecordCannotBeRead(t *testing.T) {
	t.Parallel()
	stranger := func(r *rig) {
		data, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: older, At: time.Now(), Host: "h", Title: "t"})
		require.NoError(r, err)
		r.values[keyOf(native.MarkKindMark, session)] = marks.Found{Data: data, Revision: 1}
		r.record.agents = map[string]marks.Agent{}
	}
	begins(t, stranger, func(r *rig) { require.Equal(r, native.MarkEndDeleted, r.mark().Reason) })
	begins(t, func(r *rig) {
		stranger(r)
		r.record.loadErr = errDown
	}, func(r *rig) {
		require.Equal(r, native.MarkStateStands, r.mark().State)
		require.NotEmpty(r, r.failures)
	})
}

func TestTwoProcessesOfAnOwnerDoNotFailBecauseOfEachOther(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		others := markowner.Options{Passed: func(err error) { require.NoError(r, err) }, Failed: func(err error) { require.NoError(r, err) }}
		r.beside(r.hub, r.record, others, func() {
			for range 20 {
				r.freezes()
				agent := r.record.get()
				r.after(2 * markowner.PassEvery)
				require.Equal(r, agent, r.record.get())
				r.record.changes(marks.Agent.Start)
				r.record.changes(reportsBack)
				r.after(markowner.PassEvery + 2*marks.SecondLookAfter)
				require.True(r, r.record.get().IsAtRest())
			}
			r.freezes()
			r.losesTheStore()
			r.after(markowner.PassEvery)
			require.Equal(r, marks.AgentStarting, r.record.get().State)
			require.True(r, r.isComplete())
		})
		require.Empty(r, r.failures)
	})
}

func TestAPassThatAnotherProcessOvertakesHasNotFailed(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.losesTheStore()
		times := 0
		r.hub.mu.Lock()
		r.overtakes = func(store string, at markstore.Look, mark native.Mark) {
			times++
			mark.ID = fmt.Sprintf("%032d", times)
			data, err := native.EncodeMark(mark)
			require.NoError(r, err)
			_, err = r.put(at, data, "another mark")
			require.NoError(r, err)
			if times == 3 {
				r.record.changes(func(agent marks.Agent) marks.Agent {
					agent.MarkID, agent.MarkStore = mark.ID, store
					return agent.Start()
				})
			}
		}
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery)
		require.Equal(r, []string{"another mark", "another mark", "another mark", "complete in two"}, r.wrote())
		require.Empty(r, r.failures)
	})
}

func TestAnEndThatTheStoreHasNoRoomForIsReportedAndStaysOwed(t *testing.T) {
	t.Parallel()
	for _, isLost := range []bool{false, true} {
		begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
			r.freezesByLooks()
			r.hub.mu.Lock()
			stands := r.values[keyOf(native.MarkKindMark, session)]
			r.isFull = true
			r.hub.mu.Unlock()
			if isLost {
				r.losesTheStore()
				r.hub.mu.Lock()
				r.values[keyOf(native.MarkKindMark, session)] = stands
				r.hub.mu.Unlock()
			}
			r.record.changes(marks.Agent.Start)
			r.record.changes(reportsBack)
			r.after(markowner.PassEvery)
			require.ErrorIs(r, errors.Join(r.failures...), errFull)
			require.False(r, r.record.get().IsAtRest())
			r.hub.mu.Lock()
			r.isFull = false
			r.hub.mu.Unlock()
			r.after(markowner.PassEvery)
			require.True(r, r.record.get().IsAtRest())
		})
	}
}

func TestAPassSaysWhatFailedInIt(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezes()
		require.Equal(r, 1, r.passes)
		r.hub.mu.Lock()
		r.isDown = true
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery)
		require.Equal(r, 2, r.passes)
		require.ErrorIs(r, errors.Join(r.failures...), errDown)
		require.Equal(r, marks.AgentSuspended, r.record.get().State, "a look that nobody answers says nothing")
	})
}

// asleep gives the record count agents that sleep, named b0, b1 and so on, with their marks and answers.
func TestAStoreThatIsSilentHoldsNoWakeBack(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(100)
		r.hub.mu.Lock()
		r.silent = func(key native.MarkKeyName) bool { return key.Kind == native.MarkKindRoles }
		r.hub.mu.Unlock()
		passes := r.passes
		r.after(markowner.PassEvery)
		for i := range 100 {
			r.wakes(fmt.Sprintf("b%d", i))
		}
		r.after(2 * time.Second)
		for i := range 100 {
			require.Equal(r, marks.AgentStarting, r.stateOf(fmt.Sprintf("b%d", i)))
		}
		r.after(2*bus.RequestTimeout - time.Second)
		require.Equal(r, passes+1, r.passes, "the looks that nobody answers take 20 seconds of a pass at most")
	})
}

func TestAStoreThatAnswersLooksAloneHoldsNoWakeBack(t *testing.T) {
	t.Parallel()
	for _, isAnotherStore := range []bool{false, true} {
		begins(t, nil, func(r *rig) {
			r.asleep(300)
			if isAnotherStore {
				r.losesTheStore()
			}
			r.hub.mu.Lock()
			r.isDeaf, r.isMute = true, true
			maps.DeleteFunc(r.values, func(key native.MarkKeyName, _ marks.Found) bool { return key.Kind == native.MarkKindMark })
			r.hub.mu.Unlock()
			r.wakes("b200")
			r.after(markowner.PassEvery + 2*bus.RequestTimeout + time.Second)
			require.Equal(r, marks.AgentStarting, r.stateOf("b200"), "the writes that nobody answers take 20 seconds of a pass at most")
		})
	}
}

func TestTheEndOfASuspendThatWasGivenUpHoldsNoWakeBack(t *testing.T) {
	t.Parallel()
	for _, isMute := range []bool{false, true} {
		begins(t, nil, func(r *rig) {
			r.asleep(1)
			r.record.mu.Lock()
			r.record.agents["c0"] = marks.Agent{State: marks.AgentSuspending, MarkID: older, MarkStore: "one", SuspendedAt: time.Now(), MayHaveAnswers: true}
			r.record.mu.Unlock()
			mark, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: older, At: time.Now()})
			require.NoError(r, err)
			r.hub.mu.Lock()
			r.isMute = isMute
			r.silent = func(key native.MarkKeyName) bool { return !isMute && key.Kind == native.MarkKindMark }
			r.values[keyOf(native.MarkKindMark, "c0")] = marks.Found{Data: mark, Revision: 1}
			r.hub.mu.Unlock()
			r.puts(keyOf(native.MarkKindMail, "c0"), r.encoded(native.Answer{ID: older, State: native.AnswerStateRefused, Reason: "not_owner"}))
			r.after(0)
			require.Equal(r, marks.AgentRunning, r.stateOf("c0"))
			r.wakes("b0")
			r.after(2 * time.Second)
			require.Equal(r, marks.AgentStarting, r.stateOf("b0"))
		})
	}
}

func TestKeysThatAreSilentHereAndThereLeaveNoOtherOut(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(200)
		sessions, err := r.record.Sessions(r.Context())
		require.NoError(r, err)
		one, other := keyOf(native.MarkKindRoles, sessions[0]), keyOf(native.MarkKindRoles, sessions[40])
		r.hub.mu.Lock()
		r.delay = 4 * time.Second
		r.silent = func(key native.MarkKeyName) bool { return key == one || key == other }
		clear(r.looked)
		r.hub.mu.Unlock()
		passes := r.passes
		r.after(7 * markowner.PassEvery)
		require.Equal(r, passes+1, r.passes)
		r.hub.mu.Lock()
		defer r.hub.mu.Unlock()
		for _, name := range sessions {
			require.Positive(r, r.looked[keyOf(native.MarkKindRoles, name)], name)
		}
	})
}

func TestAPassOverManySessionsWorksOnThemSideBySide(t *testing.T) {
	t.Parallel()
	const count = 900
	begins(t, nil, func(r *rig) {
		r.asleep(count - 1)
		r.hub.mu.Lock()
		stands := r.values[keyOf(native.MarkKindMark, session)]
		r.values[keyOf(native.MarkKindMark, "gone")] = stands
		r.delay = 3 * time.Millisecond
		r.hub.mu.Unlock()
		oneAfterTheOther := 3 * count * 2 * r.delay
		r.after(markowner.PassEvery + oneAfterTheOther/20)
		require.Equal(r, 2, r.passes)
		require.Less(r, r.took, oneAfterTheOther/20)
		require.Empty(r, r.news[native.MarkKindMark], "all marks that the reader brings again")
		gone, err := native.DecodeMark(r.values[keyOf(native.MarkKindMark, "gone")].Data)
		require.NoError(r, err)
		require.Equal(r, native.MarkEndDeleted, gone.Reason)

		r.losesTheStore()
		r.after(markowner.PassEvery)
		require.Less(r, r.took, oneAfterTheOther/10)
		require.Len(r, r.wrote(), count+1)
		require.Equal(r, []string{"complete in two"}, r.wrote()[count:])
		require.Empty(r, r.failures)
	})
}

func TestTwoPartsOfAProcessNeverActOnOneSessionAtOnce(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(100)
		r.hub.mu.Lock()
		r.delay = 3 * time.Millisecond
		var names []string
		for key := range r.values {
			if key.Kind == native.MarkKindMail {
				names = append(names, key.Session)
				r.news[native.MarkKindMail] <- markstore.Look{Key: key, Found: r.values[key]}
				r.news[native.MarkKindRoles] <- markstore.Look{Key: keyOf(native.MarkKindRoles, key.Session), Found: r.values[keyOf(native.MarkKindRoles, key.Session)]}
			}
		}
		r.hub.mu.Unlock()
		for _, name := range names {
			go func() { _ = r.loop.Look(r.Context(), name) }()
		}
		r.after(time.Second)
		require.Len(r, names, 101)
		require.Zero(r, r.overlaps)
	})
}

func TestTheNextPassBeginsWhereTheLastOneStopped(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(100)
		r.hub.mu.Lock()
		r.isDeaf = true
		r.silent = func(key native.MarkKeyName) bool { return key.Kind == native.MarkKindRoles && key.Session != "b99" }
		r.hub.mu.Unlock()
		r.puts(keyOf(native.MarkKindRoles, "b99"), r.encoded(native.Answer{ID: r.record.get().MarkID, State: native.AnswerStateWaits, Since: time.Now()}))
		r.after(4*markowner.PassEvery + time.Second)
		require.Equal(r, marks.AgentStarting, r.stateOf("b99"))
	})
}

func TestARowThatCannotBeReadHoldsOnlyCompleteBack(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(100)
		r.losesTheStore()
		r.hub.mu.Lock()
		r.delay = 3 * time.Millisecond
		r.hub.mu.Unlock()
		r.record.mu.Lock()
		r.record.badRow, r.record.loadErr = "b0", errors.New("the row cannot be decoded")
		r.record.mu.Unlock()
		r.after(markowner.PassEvery + time.Second)
		require.Len(r, r.wrote(), 100, "a mark for each session but one")
		require.False(r, r.isComplete())
		require.ErrorContains(r, r.failures[0], "complete cannot name the store two yet: markowner: load the record of b0")
		require.Equal(r, marks.AgentSuspended, r.stateOf("b0"))
		for i := range 99 {
			require.Equal(r, marks.AgentStarting, r.stateOf(fmt.Sprintf("b%d", i+1)))
		}
		r.record.mu.Lock()
		r.record.loadErr = nil
		r.record.mu.Unlock()
		r.after(markowner.PassEvery)
		require.Equal(r, marks.AgentStarting, r.stateOf("b0"))
		require.Equal(r, []string{"mark of b0 in two", "complete in two"}, r.wrote()[100:])
	})
}

func TestASuspendThatBeginsDuringARepairGetsItsMarkBeforeTheNextPass(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.losesTheStore()
		r.hub.mu.Lock()
		r.delay = time.Second
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery + 500*time.Millisecond)
		r.record.mu.Lock()
		r.record.agents["b0"] = marks.Agent{}.Suspend()
		r.record.mu.Unlock()
		require.NoError(r, r.loop.Look(r.Context(), "b0"))
		r.after(3 * marks.SecondLookAfter)
		require.Contains(r, r.wrote(), "mark of b0 in two")
	})
}

func TestALateProcessUndoesNoRepair(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezes()
		r.losesTheStore()
		r.after(markowner.PassEvery)
		require.Len(r, r.wrote(), 2)
		for _, isAtRest := range []bool{false, true} {
			if isAtRest {
				r.record.changes(reportsBack)
				r.restsAfterALoss()
			}
			wrote := r.wrote()
			fromBefore := &late{hub: r.hub, record: r.record, store: "one"}
			r.beside(fromBefore, fromBefore, markowner.Options{}, func() {})
			require.Equal(r, wrote, r.wrote())
			require.True(r, r.isComplete())
		}
	})
}

func TestASuspendRightAfterALossGetsItsMarkBeforeTheNextPass(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.losesTheStore()
		r.suspends()
		require.Equal(r, []string{"mark of a1 in two"}, r.wrote())
		require.Equal(r, "two", r.record.get().MarkStore)
	})
}

func TestALateRepairStartsNoAgentThatSleepsInTheRightStore(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezes()
		r.losesTheStore()
		inside := &late{hub: r.hub, record: r.record, listed: make(chan struct{})}
		r.beside(inside, inside, markowner.Options{}, func() {
			r.after(markowner.PassEvery)
			r.record.changes(reportsBack)
			r.restsAfterALoss()
			r.freezes()
			agent := r.record.get()
			close(inside.listed)
			r.after(time.Second)
			require.Equal(r, agent, r.record.get())
		})
	})
}

func TestARefusalInTheLostStoreLeavesNoMarkOut(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.record.changes(marks.Agent.Start)
		r.hub.mu.Lock()
		r.next[keyOf(native.MarkKindMark, session)] = []marks.Found{{}}
		r.hub.mu.Unlock()
		require.NoError(r, r.loop.Look(r.Context(), session))
		r.losesTheStore()
		r.after(markowner.PassEvery)
		require.Equal(r, []string{"mark of a1 in two", "complete in two"}, r.wrote())
		require.Equal(r, marks.AgentStarting, r.record.get().State)
	})
}

func (r *rig) freezesByLooks() {
	r.Helper()
	r.suspends()
	for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
		r.answers(kind, native.Answer{ID: r.record.get().MarkID, State: native.AnswerStateNone})
	}
	r.after(markowner.PassEvery)
	require.Equal(r, marks.AgentSuspended, r.record.get().State)
}

func TestARefusalInTheLostStoreSaysNothingAboutTheNextOne(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.finds(keyOf(native.MarkKindMark, session), marks.Found{})
		_ = r.loop.Look(r.Context(), session)
		require.NotEmpty(r, r.record.get().OpenID, "the store has refused the mark")
		r.losesTheStore()
		r.after(markowner.PassEvery)
		require.Equal(r, []string{"mark of a1 in two", "complete in two"}, r.wrote())
		require.Equal(r, []string{"mark: lost, and written again"}, r.record.whys)
		require.Zero(r, r.unreadable)
	})
}

func TestLooksForTheEndOfOneMarkSettleNoOther(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.record.changes(startsAndReports)
		r.loses(native.MarkKindMark)
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.False(r, r.record.get().IsAtRest())
		r.hub.mu.Lock()
		r.delay = 200 * time.Millisecond
		r.hub.mu.Unlock()
		r.after(marks.SecondLookAfter + 100*time.Millisecond)
		r.record.changes(func(a marks.Agent) marks.Agent { a.MarkID = older; return a })
		mark, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: older, At: time.Now(), Host: "a machine", Title: "a title"})
		require.NoError(r, err)
		r.hub.mu.Lock()
		r.next[keyOf(native.MarkKindMark, session)] = []marks.Found{{}}
		r.hub.mu.Unlock()
		r.puts(keyOf(native.MarkKindMark, session), mark)
		r.after(2 * time.Second)
		require.False(r, r.record.get().IsAtRest(), "its mark stands")
		r.after(markowner.PassEvery + 2*marks.SecondLookAfter)
		r.rests()
		require.Equal(r, native.MarkStateEnded, r.mark().State)
	})
}

func TestAWakeIsNotLostToARowThatHasJustChanged(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezes()
		key := keyOf(native.MarkKindMail, session)
		r.hub.mu.Lock()
		r.next[key] = []marks.Found{r.values[key]}
		r.hub.mu.Unlock()
		r.record.mu.Lock()
		r.record.busy = 1
		r.record.mu.Unlock()
		r.wakes(session)
		synctest.Wait()
		require.Equal(r, marks.AgentStarting, r.record.get().State)
	})
}

func TestAnOldMarkThatTheReaderBringsLateStopsNoSuspend(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezes()
		r.record.changes(startsAndReports)
		require.NoError(r, r.loop.Look(r.Context(), session))
		old := markstore.Look{Key: keyOf(native.MarkKindMark, session), Found: r.values[keyOf(native.MarkKindMark, session)]}
		r.after(markowner.PassEvery)
		r.suspends()
		r.news[native.MarkKindMark] <- old
		synctest.Wait()
		require.Equal(r, r.mark().ID, r.record.get().MarkID)
		require.Equal(r, native.MarkStateStands, r.mark().State)
	})
}

// The rows are so slow that a pass begins before the loop has worked on what the reader has brought.
func TestAReaderIsToldOfAlsoBehindMoreThanAPassCanWorkOn(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		readable int
		behind   []*markstore.Behind
	}{
		"it stands still after them": {257, slices.Repeat([]*markstore.Behind{{Pending: 3, Delivered: 257}}, 100)},
		"it only has many to bring":  {1500, nil},
	} {
		begins(t, func(r *rig) {
			r.behind, r.record.slow = row.behind, 4*time.Second
			ended, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: older, At: time.Now(), Reason: native.MarkEndResumed})
			require.NoError(r, err)
			for number := range row.readable {
				r.values[keyOf(native.MarkKindMark, fmt.Sprintf("b%d", number))] = marks.Found{Data: ended, Revision: uint64(number) + 1}
			}
		}, func(r *rig) {
			r.after(10 * time.Minute)
			require.Equal(r, row.behind != nil, len(r.stalled) > 0, name)
		})
	}
}

// Another session's mark changes every three seconds, so no wait of the reader is empty.
func TestABusyReaderBringsAMarkAgainThatTheOwnerCouldNotWorkOn(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) {
		data, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: older, At: time.Now(), Host: "h", Title: "t"})
		require.NoError(r, err)
		r.values[keyOf(native.MarkKindMark, session)] = marks.Found{Data: data, Revision: 1}
		r.record.badRow, r.record.loadErr = session, errors.New("the database is away")
	}, func(r *rig) {
		ended, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: older, At: time.Now(), Reason: native.MarkEndResumed})
		require.NoError(r, err)
		busy := func(waits int) {
			for range waits {
				r.after(3 * time.Second)
				r.news[native.MarkKindMark] <- markstore.Look{Key: keyOf(native.MarkKindMark, "b0"), Found: marks.Found{Data: ended, Revision: 2}}
			}
		}
		busy(5)
		require.Equal(r, marks.Agent{}, r.record.get())
		r.record.mu.Lock()
		r.record.loadErr = nil
		r.record.mu.Unlock()
		busy(25)
		require.Equal(r, []string{"mark: stands, and the record does not name it"}, r.record.whys)
	})
}

func TestAReaderIsToldOfFromItsThirdStandstillUntilItHasBroughtEverything(t *testing.T) {
	t.Parallel()
	at := func(number uint64) *markstore.Behind { return &markstore.Behind{Pending: 3, Delivered: number} }
	const wait = markowner.PassEvery / 6
	begins(t, func(r *rig) {
		r.isDeaf = true
	}, func(r *rig) {
		r.freezesByLooks()
		r.hub.mu.Lock()
		r.behind = []*markstore.Behind{at(9), at(9), at(9), at(9), at(4), at(9), nil, at(9), at(9), nil}
		r.hub.mu.Unlock()
		r.after(5 * time.Minute)
		require.Equal(r, []uint64{9, 9, 4, 9, caughtUp}, r.stalled, "what the reader brings again after each pass ends no report")
		require.Empty(r, r.failures)
	})
	for name, waits := range map[string][]*markstore.Behind{
		"another process has set it back each time": {at(0), nil, at(0), nil, at(0), nil, at(0)},
		"it goes on for another process":            {at(9), at(9), at(12), at(12), at(15), at(15), nil},
		"it was set back, and goes on from there":   {at(1000), at(1), at(2), at(3), at(4), at(5), at(6), nil},
	} {
		begins(t, func(r *rig) { r.behind = waits }, func(r *rig) {
			r.after(5 * time.Minute)
			require.Empty(r, r.stalled, name)
		})
	}
	from := func(store string, made int64, numbers ...uint64) (waits []*markstore.Behind) {
		for _, number := range numbers {
			waits = append(waits, &markstore.Behind{Store: store, Pending: 3, Delivered: number, Created: time.Unix(made, 0)})
		}
		return waits
	}
	for name, row := range map[string]struct {
		waits []*markstore.Behind
		told  []uint64
	}{
		"it was made again in the same store":           {slices.Concat(from("one", 1, 9, 9), from("one", 2, 2, 9)), []uint64{9, caughtUp}},
		"it was made again, and names no store":         {slices.Concat(from("one", 1, 9, 9), from("", 2, 2, 9)), []uint64{9, caughtUp}},
		"its store was made again":                      {slices.Concat(from("one", 1, 9, 9), from("two", 2, 2, 9, 12)), nil},
		"its store was made again, and it stands still": {slices.Concat(from("one", 1, 9, 9), from("two", 2, 5, 5), from("two", 3, 2, 5)), []uint64{5, caughtUp}},
	} {
		begins(t, func(r *rig) { r.behind = row.waits }, func(r *rig) {
			r.after(5 * time.Minute)
			require.Equal(r, row.told, r.stalled, name)
		})
	}
	var advances []*markstore.Behind
	for number := range uint64(200) {
		advances = append(advances, at(number+1))
	}
	for name, stood := range map[string][]*markstore.Behind{"it has never stood still": nil, "it stood still further on before": slices.Repeat([]*markstore.Behind{at(1000)}, 12)} {
		begins(t, func(r *rig) { r.behind = slices.Concat(stood, advances) }, func(r *rig) {
			r.after(time.Duration(len(stood)+10) * wait)
			restarted := r.restarted
			r.after(180 * wait)
			require.Equal(r, restarted, r.restarted, "%s: it brings another process its values one after the other", name)
		})
	}
	stood := slices.Repeat([]*markstore.Behind{at(1000)}, 6)
	for name, row := range map[string]struct {
		before  []*markstore.Behind
		refuses int
	}{
		"another process has set it back since it stood still":               {stood[:3], 0},
		"nobody could set it back, and it has gone on by itself since":       {stood, 1},
		"another process has set it back since it brought all that there is": {make([]*markstore.Behind, 3), 0},
	} {
		begins(t, func(r *rig) { r.behind, r.refuses = slices.Concat(row.before, advances), row.refuses }, func(r *rig) {
			r.after(time.Duration(len(row.before))*wait + time.Second)
			restarted := r.restarted
			r.after(2 * markowner.PassEvery)
			require.Equal(r, restarted, r.restarted, name)
		})
	}
	begins(t, func(r *rig) { r.behind, r.refuses, r.restarts = advances, 1, markowner.PassEvery+time.Second }, func(r *rig) {
		r.after(3 * markowner.PassEvery)
		require.Equal(r, 1, r.restarted, "nobody could set it back, and it has gone on during that attempt")
	})
	for number, isTold := range map[uint64]bool{1: true, 9: true, 10: false} {
		begins(t, func(r *rig) { r.behind = []*markstore.Behind{at(9), at(9), at(9)} }, func(r *rig) {
			for range 2 {
				r.after(wait)
				r.news[native.MarkKindMark] <- markstore.Look{Key: keyOf(native.MarkKindMark, "b0"), Found: marks.Found{Revision: number}}
				synctest.Wait()
			}
			r.after(wait)
			require.Equal(r, isTold, len(r.stalled) > 0, "it stands before number 10, and brings number %d in between", number)
		})
	}
}

// The servers lose A, D takes its place, and the agent runs. D has ended, and then A, which the answers name. One look is
// answered by a server that is behind, and still shows D standing. The key holds an end, so no mark goes up again.
func TestAMarkFromAServerThatIsBehindBringsNoNewMark(t *testing.T) {
	t.Parallel()
	const long = markowner.PassEvery + 3*marks.SecondLookAfter
	mark := keyOf(native.MarkKindMark, session)
	for name, ends := range map[string]func(*rig){
		"the owner ends D":   func(*rig) {},
		"an operator ends D": func(r *rig) { r.operatorEnds(r.mark().ID) },
	} {
		t.Run(name, func(t *testing.T) {
			begins(t, func(r *rig) { r.keepsAnswers = true }, func(r *rig) {
				r.freezes()
				a := r.mark().ID
				r.hub.mu.Lock()
				delete(r.values, mark)
				r.hub.mu.Unlock()
				r.after(2 * long)
				repaired := r.values[mark]
				d := r.mark().ID
				require.NotEqual(r, a, d)
				ends(r)
				r.record.changes(reportsBack)
				r.after(3 * long)
				require.Equal(r, []string{a, native.MarkStateEnded}, []string{r.mark().ID, r.mark().State})
				r.finds(mark, repaired)
				for range 6 {
					r.after(marks.SecondLookAfter + marks.SecondLookAfter/2)
				}
				now := r.record.get()
				require.Equal(r, native.MarkStateEnded, r.mark().State, "a mark stands over an agent that works")
				require.Equal(r, marks.AgentRunning, now.State)
			})
		})
	}
}
