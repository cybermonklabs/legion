package marks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	rules "github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

func TestAMarkIsAnsweredWithTheNewestCopyAndTheStores(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.set(first)
		r.works()
		require.Equal(r, r.none(first, 7), r.answer())
	})
}

func TestAMarkThatFailsIsTriedAgainAndHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.fail("record "+session, errors.New("no leader"))
		r.set(first)
		r.failsWith(r.slice.fails["record "+session])
		require.Nil(r, r.answer())
		r.slice.heals()
		r.has("ses_b", 7)
		r.sets("ses_b", second)
		r.works()
		require.Equal(r, r.none(second, 7), r.answerOf("ses_b"))
		r.worksAgain()
		require.Equal(r, r.none(first, 7), r.answer())
	})
}

func TestMarksAreReadAndAnsweredSideBySide(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		sessions := []string{"ses_a", "ses_b", "ses_c"}
		r.slice.takes = time.Millisecond
		for i, session := range sessions {
			r.has(session, 7)
			r.sets(session, fmt.Sprintf("%032d", i))
		}
		r.passes(2 * time.Millisecond)
		r.works()
		for i, session := range sessions {
			require.Equal(r, r.none(fmt.Sprintf("%032d", i), 7), r.answerOf(session))
		}
		require.Equal(r, len(sessions), r.slice.mostOpen)
	})
}

func (r *rig) starts(n int, takes time.Duration) {
	for i := range n {
		other := fmt.Sprintf("ses_%d", i)
		r.has(other, 7)
		r.sets(other, first)
	}
	r.works()
	r.slice.then(func(call string) {
		if call == "read mail" {
			time.Sleep(takes)
		}
	})
	r.marks.Started()
}

func TestWhatHappensGoesBeforeTheStartOfASlice(t *testing.T) {
	t.Parallel()
	ends := marks.List{IsEnded: true, Log: "log-1"}
	for name, row := range map[string]struct {
		happens func(*rig)
		holds   func(*rig) bool
	}{
		"a copy comes":  {(*rig).arrives, func(r *rig) bool { return r.answer().State == native.AnswerStateWaits }},
		"the list ends": {func(r *rig) { r.lists(session, ends) }, func(r *rig) bool { return r.standing().State == native.MarkStateEnded }},
		"the mark ends": {(*rig).ends, func(r *rig) bool { return r.answer() == nil }},
		"the copy comes right before the next start": {func(r *rig) { r.arrives(); r.marks.Started() }, func(r *rig) bool { return r.answer().State == native.AnswerStateWaits }},
		"the wake cannot be written at first": {func(r *rig) {
			r.slice.fail("write mail "+session, errNoLeader)
			r.arrives()
			r.passes(100 * time.Millisecond)
			r.failsWith(errNoLeader)
			r.slice.heals()
			r.passes(time.Second)
		}, func(r *rig) bool { return r.answer().State == native.AnswerStateWaits }},
		"the answer cannot be read at first": {func(r *rig) {
			r.slice.fail("read mail "+session, errNoLeader)
			r.arrives()
			r.passes(100 * time.Millisecond)
			r.failsWith(errNoLeader)
			r.slice.heals()
			r.passes(time.Second)
		}, func(r *rig) bool { return r.answer().State == native.AnswerStateWaits }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				r.starts(5000, 10*time.Millisecond)
				r.passes(time.Second)
				row.happens(r)
				r.passes(100 * time.Millisecond)
				require.True(r, row.holds(r))
				r.passes(time.Minute)
			})
		})
	}
}

func TestAMarkThatIsDueForTwoReasonsIsWorkedOnOnce(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.starts(100, time.Second)
		r.passes(500 * time.Millisecond)
		r.forgets()
		r.arrives()
		r.marks.ListChanged(session)
		r.passes(30 * time.Second)
		require.Equal(r, r.waits(first), r.answer())
		require.Len(r, slices.DeleteFunc(r.slice.looked, func(other string) bool { return other != session }), 1)
	})
}

func TestAMarkIsWorkedOnByOneWorkerAtATime(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.then(func(call string) {
			if call == "read mail" {
				time.Sleep(time.Second)
			}
		})
		r.marks.ListChanged(session)
		r.passes(500 * time.Millisecond)
		r.arrives()
		r.passes(400 * time.Millisecond)
		require.Equal(r, 1, r.slice.count("read mail"))
		r.passes(time.Second)
		require.Equal(r, 2, r.slice.count("read mail"), "what came meanwhile is due after that")
		r.passes(time.Second)
		require.Equal(r, r.waits(first), r.answer())
	})
}

func TestACallThatHangsHoldsBackItsOwnMarkAlone(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"read mail", "log end", "record", "moves", "write mail"} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				r.has("ses_b", 7)
				r.slice.hang(call + " ses_b")
				r.sets("ses_b", second)
				r.works()
				r.arrives()
				r.works()
				require.Equal(r, r.waits(first), r.answer(), "no time has passed")

				r.passes(5 * time.Second)
				r.failsWith(context.DeadlineExceeded)
				r.slice.heals()
				r.passes(7 * time.Second)
				synctest.Wait()
				require.Equal(r, r.none(second, 7), r.answerOf("ses_b"), "a call without an answer is tried again")
			})
		})
	}
}

func TestACallThatNoOtherMarkMakesIsGivenUpAndTriedAgain(t *testing.T) {
	t.Parallel()
	ends := func(r *rig) {
		r.slice.list = marks.List{IsEnded: true, Log: "log-1"}
		r.slice.last = r.slice.list
		r.marks.ListChanged(session)
	}
	for call, row := range map[string]struct {
		comes  func(*rig)
		isDone func(*rig) bool
	}{
		"last of list": {ends, func(r *rig) bool { return r.standing().State == native.MarkStateEnded }},
		"end":          {ends, func(r *rig) bool { return r.standing().State == native.MarkStateEnded }},
	} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				r.slice.hang(call)
				r.store.hang(call)
				row.comes(r)
				r.passes(5 * time.Second)
				r.failsWith(context.DeadlineExceeded)
				require.False(r, row.isDone(r))
				r.slice.heals()
				r.store.heals()
				r.passes(7 * time.Second)
				synctest.Wait()
				require.True(r, row.isDone(r))
			})
		})
	}
}

func TestACopyThatNobodyCanCompareWakes(t *testing.T) {
	t.Parallel()
	for call, place := range map[string]uint64{"record": 7, "first held": 7, "moves": 8} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				r.slice.record.Place.Number = place
				r.slice.hang(call)
				r.arrives()
				r.passes(5 * time.Second)
				r.failsWith(context.DeadlineExceeded)
				require.Equal(r, r.waits(first), r.answer())
			})
		})
	}
}

func TestAStoreThatHangsHoldsBackNoMarkThatDoesNotNeedIt(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.next(second)
		r.has("ses_ended", 7)
		r.stores(mailOf("ses_ended"), r.encoded(r.none(first, 7)))
		r.store.put("ses_ended", r.ended(first))
		others := make([]string, 1000)
		for n := range others {
			others[n] = fmt.Sprintf("ses_%d", n)
			r.has(others[n], 7)
			r.store.put(others[n], r.mark(first))
		}
		r.takesOver()
		r.slice.hang("record")
		for _, session := range append(others, "ses_ended", session) {
			r.marks.MarkChanged(owner, session)
		}
		r.marks.Started()
		r.passes(6 * time.Second)
		require.Nil(r, r.answerOf("ses_ended"))
		r.arrives()
		r.passes(5 * time.Second)
		require.Equal(r, r.waits(second), r.answer())
		r.failsWith(context.DeadlineExceeded)

		r.slice.then(func(call string) {
			if call == "record" {
				time.Sleep(10 * time.Millisecond)
			}
		})
		r.slice.heals()
		r.passes(7 * time.Second)
		_ = r.takesFailures()
		r.passes(3 * time.Second)
		require.Empty(r, r.takesFailures(), "the records can be read again")
		for _, session := range others {
			require.NotNil(r, r.answerOf(session), session)
		}
	})
}

func TestNoNewCopyAndNoRecordWakesNobody(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.fail("record", errNoLeader)
		r.marks.ListChanged(session)
		r.failsWith(errNoLeader)
		require.Equal(r, r.none(first, 7), r.answer())
	})
}

func TestAnErrorThatComesAtOnceHoldsBackNoOtherMark(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.fail("record ses_bad", errNoLeader)
		r.has("ses_bad", 7)
		r.sets("ses_bad", first)
		r.failsWith(errNoLeader)
		r.slice.then(func(call string) {
			if call == "record" {
				time.Sleep(10 * time.Millisecond)
			}
		})
		for _, other := range []string{"ses_0", "ses_1", "ses_2", "ses_3", "ses_4", "ses_5", "ses_6", "ses_7", "ses_8", "ses_9"} {
			r.has(other, 7)
			r.sets(other, first)
		}
		r.passes(5 * time.Second)
		for _, failure := range r.takesFailures() {
			require.ErrorIs(r, failure, errNoLeader)
		}
	})
}

func TestOneFailedReadingOfANewMarkIsTriedAgainWithinASecond(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.store.fail("read", errNoLeader)
		r.set(first)
		r.failsWith(errNoLeader)
		r.store.heals()
		r.worksAgain()
		require.Equal(r, r.none(first, 7), r.answer())
	})
}

func TestAMarkOfWhichTheStoreSaysNothingHoldsBackNoOther(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.store.fail("read ses_b", context.DeadlineExceeded)
		r.sets("ses_b", second)
		r.failsWith(context.DeadlineExceeded)
		r.set(first)
		r.works()
		require.Equal(r, r.none(first, 7), r.answer(), "one reading that failed is no silent store")
	})
}

func TestAMarkThatWaitsReadsNothingBeforeItsTurn(t *testing.T) {
	t.Parallel()
	for name, waits := range map[string]func(*rig){
		"for the end of the log": func(r *rig) { r.slice.passed = 9 },
		"for the newest copy":    func(r *rig) { r.slice.unknown = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				waits(r)
				r.set(first)
				r.works()
				r.forgets()
				r.marks.Progressed()
				r.works()
				require.Zero(r, r.slice.total())
			})
		})
	}
}

func TestAnEndThatIsPassedWhileItsMarkIsWorkedOnIsNotMissed(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.passed = 9
		r.slice.then(func(call string) {
			if call == "passed" && r.slice.passed == 9 {
				r.slice.passed = 10
				r.marks.Progressed()
			}
		})
		r.set(first)
		r.works()
		require.Equal(r, r.none(first, 7), r.answer())
	})
}

func TestAMarkWhoseWaitIsOverIsNotDueAgainWithTheNextMessage(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.passed = 9
		r.set(first)
		r.works()
		r.slice.then(func(call string) {
			if call == "read mail" {
				time.Sleep(time.Second)
			}
		})
		r.forgets()
		r.slice.passed = 10
		r.marks.Progressed()
		r.passes(500 * time.Millisecond)
		r.marks.Progressed()
		r.passes(5 * time.Second)
		require.Equal(r, r.none(first, 7), r.answer())
		require.Equal(r, 1, r.slice.count("read mail"))
	})
}

func TestAMarkIsAnsweredOnceTheSliceHasPassedTheEndOfTheLog(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.passed = 9
		r.set(first)
		r.works()
		require.Nil(r, r.answer(), "message 10 was sent before the mark and is not copied yet")

		r.slice.end.Number = 20
		r.arrives()
		r.works()
		require.Nil(r, r.answer())
		r.slice.passed = 10
		r.marks.Progressed()
		r.works()
		require.Equal(r, r.waits(first), r.answer(), "what was sent after the mark holds up no answer")
		require.Equal(r, 1, r.slice.count("log end"))
	})
}

func TestAMarkThatWaitsWhileTheLogIsLostWaitsForTheEndOfTheNewOne(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.passed = 9
		r.set(first)
		r.works()
		r.slice.stores.Log, r.slice.list.Log = "log-2", "log-2"
		r.slice.end, r.slice.passed = marks.Position{Log: "log-2", Number: 3}, 3
		r.marks.Started()
		r.works()
		require.Equal(r, r.none(first, 7), r.answer())
	})
}

func TestASliceThatComesFurtherWhileAMarkIsStillWaitingForALostLogIsHeard(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.passed = 9
		r.set(first)
		r.works()
		r.slice.stores.Log, r.slice.list.Log = "log-2", "log-2"
		r.slice.end, r.slice.passed = marks.Position{Log: "log-2", Number: 3}, 2
		isFirst := true
		r.slice.then(func(call string) {
			if call == "passed" && isFirst {
				isFirst = false
				r.slice.passed = 3
				r.marks.Progressed()
				time.Sleep(10 * time.Millisecond)
			}
		})
		r.marks.Started()
		r.worksAgain()
		require.Equal(r, r.none(first, 7), r.answer())
	})
}

func TestAMarkThatFailsAfterItsWaitIsNotTriedWithEachMessageOfTheLog(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.passed = 9
		r.set(first)
		r.works()
		r.slice.fail("record", errNoLeader)
		r.slice.passed = 10
		for range 20 {
			r.marks.Progressed()
			r.passes(10 * time.Millisecond)
		}
		r.failsWith(errNoLeader)
		require.LessOrEqual(r, r.slice.count("record"), 2)
	})
}

func TestAListIsJudgedOnceTheSliceHasPassedTheEndOfTheLog(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		stated := r.slice.list
		r.slice.list, r.slice.passed = marks.List{}, 9
		r.slice.then(func(call string) {
			if call == "log end" {
				r.slice.list, r.slice.passed = stated, 10
			}
		})
		r.set(first)
		r.works()
		require.Equal(r, r.none(first, 7), r.answer(), "the list was in the log, and not read yet")
	})
}

func TestAMarkIsAnsweredOnceTheNewestCopyIsKnown(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.unknown = true
		r.set(first)
		r.works()
		require.Nil(r, r.answer())
		r.slice.unknown = false
		r.marks.Progressed()
		r.works()
		require.Equal(r, r.none(first, 7), r.answer())
	})
}

func TestMailThatComesWhileAMarkGetsItsFirstAnswerWakes(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"read mail", "log end", "record", "moves", "write mail"} {
		t.Run("after "+call, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.slice.then(func(made string) {
					if made == call && r.copies() == 7 {
						r.arrives()
					}
				})
				r.set(first)
				r.works()
				require.EqualValues(r, 8, r.copies())
				require.Equal(r, r.waits(first), r.answer())
			})
		})
	}
}

func TestWhatANewMarkIsAnswered(t *testing.T) {
	t.Parallel()
	waits := func(r *rig) *native.Answer { return r.waits(first) }
	for name, row := range map[string]struct {
		change func(*rig)
		want   func(*rig) *native.Answer
	}{
		"a copy above the place":                  {func(r *rig) { r.slice.newest[session] = 8 }, waits},
		"a copy above the place that has gone":    {func(r *rig) { r.slice.newest[session], r.slice.firstHeld.Number = 8, 9 }, func(r *rig) *native.Answer { return r.none(first, 8) }},
		"no copy and no place":                    {func(r *rig) { r.slice.record.Place, r.slice.newest[session] = rules.Copy{}, 0 }, func(r *rig) *native.Answer { return r.none(first, 0) }},
		"a missing record":                        {func(r *rig) { r.slice.record.IsMissing = true }, waits},
		"a record that cannot be read":            {func(r *rig) { r.slice.fail("record", unreadable) }, waits},
		"a session that the listener serves":      {func(r *rig) { r.slice.served = true }, waits},
		"a record of moves that cannot be read":   {func(r *rig) { r.slice.fail("moves", unreadable) }, waits},
		"a place in a lost mailbox":               {func(r *rig) { r.slice.record.Place.Mailbox = "mailbox-0" }, waits},
		"a replaced session that is not finished": {func(r *rig) { r.slice.record.IsUnfinished = true }, waits},
		"a record from before a restore":          {func(r *rig) { r.slice.record.Store = "records-0" }, waits},
		"no list":                                 {func(r *rig) { r.slice.list = marks.List{} }, waits},
		"a list from before a loss of the log":    {func(r *rig) { r.slice.list.Log = "log-0" }, waits},
		"an end from before a loss of the log": {func(r *rig) {
			r.slice.list = marks.List{IsEnded: true, Log: "log-0"}
			r.slice.last = r.slice.list
		}, waits},
		"another owner than that of the session": {func(r *rig) { r.slice.list.Owner = "legion" }, func(*rig) *native.Answer { return refused }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				row.change(r)
				r.set(first)
				r.works()
				require.Equal(r, row.want(r), r.answer())
				require.Equal(r, native.MarkStateStands, r.standing().State)
			})
		})
	}
}

func TestAnAnswerStaysUntilTheEndOfItsOwnMarkWhateverStands(t *testing.T) {
	t.Parallel()
	for name, changes := range map[string]func(*rig){
		"nothing":                       func(r *rig) { r.store.loses() },
		"a mark that is written again":  func(r *rig) { r.set(second) },
		"the end of another mark":       func(r *rig) { r.store.put(session, r.ended(second)) },
		"the end that an operator puts": func(r *rig) { r.store.put(session, r.ended(native.UndecodableMarkID)) },
	} {
		bubble(t, func(r *rig) {
			r.frozen()
			changes(r)
			r.store.isRecovering = false
			r.passes(marks.ReadAnewAfter * marks.CompareEvery)
			require.Equal(r, r.none(first, 7), r.answer(), name)
			r.goesOn(time.Hour)
			r.arrives()
			r.works()
			require.Equal(r, r.waits(first), r.answer(), name)
			waited := r.now
			r.goesOn(time.Hour)
			r.takesOver()
			r.marks.MarkChanged(owner, session)
			r.marks.Started()
			r.works()
			require.Equal(r, waited, r.marks.Measure().WaitsSince, "%s: the next owner of the slice takes it from the answer", name)
			r.store.put(session, r.ended(first))
			r.marks.MarkChanged(owner, session)
			r.works()
			require.Nil(r, r.answer(), name)
			require.Zero(r, r.marks.Measure(), name)
		})
	}
}

func TestAnAnswerGoesWithItsOwnerUnlessAMarkStandsOrCannotBeRead(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		holds  func(*rig)
		isKept bool
	}{
		"nothing":                 {func(r *rig) { delete(r.store.values, name{Owner: owner, Session: session}) }, false},
		"the end of another mark": {func(r *rig) { r.store.put(session, r.ended(second)) }, false},
		"a mark that stands":      {func(r *rig) { r.store.put(session, r.mark(second)) }, true},
		"a mark that is damaged":  {func(r *rig) { r.store.unreadable = true }, true},
	} {
		bubble(t, func(r *rig) {
			r.frozen()
			row.holds(r)
			r.store.isOwnerGone = true
			r.passes(marks.ReadAnewAfter * marks.CompareEvery)
			_ = r.takesFailures()
			require.Equal(r, row.isKept, r.answer() != nil, name)
		})
	}
}

func (s *fakeStore) saysOwnerGone(isGone bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.isOwnerGone = isGone
}

func TestNothingIsSaidToWaitNotWhileTheOwnerIsGoneOrCanBe(t *testing.T) {
	t.Parallel()
	damages := func(value markstore.Value) func(*fakeStore, bool) {
		return func(s *fakeStore, isIt bool) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.damaged = nil; isIt {
				s.damaged = &value
			}
		}
	}
	for name, says := range map[string]func(s *fakeStore, isIt bool){
		"an operator says so":                  (*fakeStore).saysOwnerGone,
		"the server does not return the key":   damages(markstore.Value{IsUnreadable: true}),
		"nobody can decode what is in the key": damages(markstore.Value{Data: []byte(`{"stream":"ORDERS","seq":7}`), Revision: 2}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				watch := watched(r.T, storeNews{r.store}, r.slice)
				says(r.store, true)
				r.store.put(session, r.mark(first))
				watch.Attach(r.marks, ownsAll)
				r.passes(marks.CompareEvery)
				require.Nil(r, r.answer(), "the agent stays awake")
				says(r.store, false)
				r.passes(marks.AskEvery)
				require.Equal(r, r.none(first, 7), r.answer(), "the key says again that its owner is there")
				says(r.store, true)
				stored := r.slice.values[mailOf(session)]
				r.passes(marks.ReadAnewAfter * marks.CompareEvery)
				require.Equal(r, stored, r.slice.values[mailOf(session)], "an answer that is there starts no agent")
				r.loses(mailOf(session), nil)
				r.passes(marks.ReadAnewAfter * marks.CompareEvery)
				require.Nil(r, r.answer(), "one that was lost is not written again")
				r.arrives()
				r.works()
				require.Equal(r, r.waits(first), r.answer())
			})
		})
	}
}

func TestAnAnswerThatCouldNotGoWithItsOwnerStaysOnceTheOwnerIsBack(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		stored := r.slice.values[mailOf(session)]
		delete(r.store.values, name{Owner: owner, Session: session})
		r.store.saysOwnerGone(true)
		r.slice.fail("write mail", errNoLeader)
		r.marks.MarkChanged(owner, session)
		r.failsWith(errNoLeader)
		r.store.saysOwnerGone(false)
		r.store.loses()
		r.store.put(session, r.mark(second))
		r.slice.heals()
		r.passes(2 * time.Second)
		require.Equal(r, stored, r.slice.values[mailOf(session)], "the mark that it names has not ended in this store")
	})
}

func TestAnEndThatWasReadCountsHoweverLongItsAnswerCannotGo(t *testing.T) {
	t.Parallel()
	fails := func(r *rig) {
		r.frozen()
		r.slice.fail("write mail", errNoLeader)
		r.ends()
		r.failsWith(errNoLeader)
		r.slice.fail("read mail", errNoLeader)
		r.passes(2 * time.Second)
		r.failsWith(errNoLeader)
		require.NotNil(r, r.answer())
	}
	bubble(t, func(r *rig) {
		fails(r)
		delete(r.store.values, name{Owner: owner, Session: session})
		r.marks.MarkChanged(owner, session)
		r.slice.heals()
		r.passes(2 * time.Second)
		require.Nil(r, r.answer(), "the end has gone by its age meanwhile")
	})
	bubble(t, func(r *rig) {
		fails(r)
		r.store.loses()
		r.marks.MarkChanged(owner, session)
		r.slice.heals()
		r.passes(2 * time.Second)
		require.Nil(r, r.answer(), "the store has gone meanwhile, and its owner has not said yet that its marks are right")
	})
	bubble(t, func(r *rig) {
		r.frozen()
		r.arrives()
		r.works()
		waits := r.answer()
		r.goesOn(time.Hour)
		r.slice.fail("write mail", errNoLeader)
		r.ends()
		r.failsWith(errNoLeader)
		require.Zero(r, r.marks.Measure().WaitsSince)
		r.set(first)
		r.slice.heals()
		r.passes(2 * time.Second)
		require.Equal(r, waits, r.answer(), "the servers have lost the end, and the mark stands again under its answer")
		require.Equal(r, waits.Since, r.marks.Measure().WaitsSince)
	})
}

func TestAnEndThatTheSliceHasWrittenStaysKnownWhereItsAnswerCannotBeRemoved(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.arrives()
		r.works()
		require.False(r, r.marks.Measure().WaitsSince.IsZero())
		r.slice.fail("write mail", errNoLeader)
		r.lists(session, marks.List{IsEnded: true, Log: "log-1"})
		r.failsWith(errNoLeader)
		require.Equal(r, native.MarkStateEnded, r.standing().State)
		r.marks.StoreIsSilent()
		r.passes(10 * time.Minute)
		_ = r.takesFailures()
		require.Zero(r, r.marks.Measure(), "no agent waits under a mark that has ended")
		r.slice.heals()
		r.marks.StoreAnswers()
		r.passes(time.Minute)
		require.Nil(r, r.answer())
	})
	for _, ends := range []func(*rig){
		func(r *rig) { r.lists(session, marks.List{IsEnded: true, Log: "log-1"}) },
		func(r *rig) {
			r.store.put(session, r.ended(second))
			r.marks.MarkChanged(owner, session)
		},
	} {
		bubble(t, func(r *rig) {
			r.frozen()
			r.arrives()
			r.works()
			r.slice.fail("write mail", errNoLeader)
			r.store.put(session, r.ended(first))
			r.marks.MarkChanged(owner, session)
			r.failsWith(errNoLeader)
			r.set(second)
			r.passes(5 * time.Second)
			require.Zero(r, r.marks.Measure().WaitsSince, "that answer is one to the mark before")
			r.marks.MarkChanged(owner, session)
			r.passes(5 * time.Second)
			ends(r)
			r.passes(5 * time.Second)
			require.Equal(r, []string{second, native.MarkStateEnded}, []string{r.standing().ID, r.standing().State})
			r.marks.StoreIsSilent()
			r.passes(10 * time.Minute)
			_ = r.takesFailures()
			require.Zero(r, r.marks.Measure().WaitsSince, "the end of the next mark takes the one before it not back")
			r.slice.heals()
			r.marks.StoreAnswers()
			r.passes(time.Minute)
			require.Nil(r, r.answer())
		})
	}
	bubble(t, func(r *rig) {
		r.frozen()
		r.arrives()
		r.works()
		r.slice.fail("write mail", errNoLeader)
		r.store.put(session, r.ended(first))
		r.marks.MarkChanged(owner, session)
		r.failsWith(errNoLeader)
		r.set(second)
		r.passes(5 * time.Second)
		r.slice.fail("read mail", errNoLeader)
		r.lists(session, marks.List{IsEnded: true, Log: "log-1"})
		r.passes(5 * time.Second)
		require.Equal(r, []string{second, native.MarkStateEnded}, []string{r.standing().ID, r.standing().State})
		r.marks.StoreIsSilent()
		r.slice.mu.Lock()
		delete(r.slice.fails, "read mail")
		r.slice.mu.Unlock()
		r.passes(10 * time.Minute)
		_ = r.takesFailures()
		require.Zero(r, r.marks.Measure().WaitsSince, "nobody could read which answer is left when the next mark ended")
	})
}

func TestAnAnswerAboutMailUnderTheRoleServicesPlaceholderCountsAsDamage(t *testing.T) {
	t.Parallel()
	for name, stored := range map[string]string{
		"one that decodes": `{"id":"` + native.UndecodableMarkID + `","state":"none","up_to":{"copy":7,"stores":"` + first + `"}}`,
		"a later form":     `{"id":"` + native.UndecodableMarkID + `","state":"later"}`,
	} {
		bubble(t, func(r *rig) {
			r.frozen()
			r.stores(mailOf(session), []byte(stored))
			r.marks.MarkChanged(owner, session)
			r.failsWith(marks.ErrUndecodable)
			require.Equal(r, r.waits(first), r.answer(), name)
		})
	}
}

func TestAnAnswerThatNobodyCanDecode(t *testing.T) {
	t.Parallel()
	garbage, later := []byte(`{"state":"later"}`), []byte(`{"id":"`+first+`","state":"later","more":1}`)
	gone := func(*rig) []byte { return nil }
	waits := func(id string) func(*rig) []byte { return func(r *rig) []byte { return r.encoded(r.waits(id)) } }
	as := func(stored []byte) func(*rig) []byte { return func(*rig) []byte { return stored } }
	none := func(*rig) {}
	ends := func(id string) func(*rig) { return func(r *rig) { r.store.put(session, r.ended(id)) } }
	stands := func(id string) func(*rig) { return func(r *rig) { r.store.put(session, r.mark(id)) } }
	for name, row := range map[string]struct {
		stored []byte
		holds  func(*rig)
		want   func(*rig) []byte
	}{
		"no id, no mark":                       {garbage, none, gone},
		"no id, a mark that ended":             {garbage, ends(first), gone},
		"no id, a mark that stands":            {garbage, stands(first), waits(first)},
		"no id, a lost store":                  {garbage, func(r *rig) { r.store.loses() }, as(garbage)},
		"no id, a mark that is damaged":        {garbage, func(r *rig) { r.store.unreadable = true }, as(garbage)},
		"a later form, no mark":                {later, none, as(later)},
		"a later form, the end of its mark":    {later, ends(first), gone},
		"a later form, the end of another":     {later, ends(second), as(later)},
		"a later form, its mark":               {later, stands(first), as(later)},
		"a later form, another mark":           {later, stands(second), as(later)},
		"a later form, its mark, and new mail": {later, func(r *rig) { stands(first)(r); r.has(session, 8) }, waits(first)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.has(session, 7)
				r.slice.record.Place.Number = 7
				r.stores(mailOf(session), row.stored)
				row.holds(r)
				r.hearsWhatIsAnswered()
				synctest.Wait()
				require.Equal(r, string(row.want(r)), string(r.slice.values[mailOf(session)].Data))
				require.ErrorIs(r, errors.Join(r.takesFailures()...), marks.ErrUndecodable)
				asked := r.slice.count("read mail")
				r.passes(10 * time.Second)
				require.Equal(r, asked, r.slice.count("read mail"), "it is not tried again for that")
			})
		})
	}
	bubble(t, func(r *rig) {
		r.frozen()
		r.arrives()
		r.works()
		waits := r.answer()
		r.goesOn(time.Hour)
		r.stores(mailOf(session), garbage)
		r.marks.MarkChanged(owner, session)
		r.failsWith(marks.ErrUndecodable)
		require.Equal(r, waits, r.answer(), "the slice puts back the wait that it knows")
	})
	bubble(t, func(r *rig) {
		r.frozen()
		r.stores(mailOf(session), garbage)
		r.marks.MarkChanged(owner, session)
		r.failsWith(marks.ErrUndecodable)
		require.Equal(r, r.waits(first), r.answer(), "another owner of the slice can have said meanwhile that mail waits")
	})
	bubble(t, func(r *rig) {
		r.frozen()
		r.stores(mailOf(session), later)
		r.marks.MarkChanged(owner, session)
		r.failsWith(bus.ErrUnreadableSubject)
		r.loses(mailOf(session), nil)
		r.marks.MarkChanged(owner, session)
		r.works()
		require.Equal(r, r.waits(first), r.answer(), "nobody knows what a later release had said")
	})
	bubble(t, func(r *rig) {
		r.frozen()
		r.arrives()
		r.works()
		waits := r.answer()
		r.goesOn(59 * time.Minute)
		r.stores(mailOf(session), later)
		r.marks.MarkChanged(owner, session)
		r.arrives()
		r.failsWith(marks.ErrUndecodable)
		require.Equal(r, waits, r.answer(), "mail has waited since before a later release wrote over it")
	})
	bubble(t, func(r *rig) {
		r.frozen()
		r.stores(mailOf(session), later)
		r.marks.MarkChanged(owner, session)
		r.failsWith(bus.ErrUnreadableSubject)
		r.slice.list.Owner = "legion"
		r.loses(mailOf(session), nil)
		r.marks.ListChanged(session)
		r.works()
		require.Equal(r, refused, r.answer(), "the session is another owner's, whatever a later release had said")
	})
	for name, happens := range map[string]func(*rig){
		"the mailbox is lost": func(r *rig) {
			r.slice.stores.Mailbox, r.slice.record.Place = "mailbox-2", rules.Copy{}
			r.marks.Started()
		},
		"its list is missing": func(r *rig) { r.slice.list = marks.List{}; r.marks.ListChanged(session) },
	} {
		bubble(t, func(r *rig) {
			r.frozen()
			r.stores(mailOf(session), later)
			r.marks.MarkChanged(owner, session)
			r.failsWith(bus.ErrUnreadableSubject)
			require.Equal(r, string(later), string(r.slice.values[mailOf(session)].Data))
			r.slice.mu.Lock()
			happens(r)
			r.slice.mu.Unlock()
			r.failsWith(marks.ErrUndecodable)
			require.Equal(r, r.waits(first), r.answer(), name)
		})
	}
}

// A later release can compare its own answer only with the stores under which it was written, and nobody else can read
// those there. So a change of them wakes, and what the slice sees first is none.
func TestAChangeOfTheStoresUnderALaterFormWakesWhateverElseFailed(t *testing.T) {
	t.Parallel()
	later := []byte(`{"id":"` + first + `","state":"later","more":1}`)
	changes := func(r *rig) {
		r.slice.mu.Lock()
		r.slice.stores.Mailbox, r.slice.record.Place = "mailbox-2", rules.Copy{Number: 7, Mailbox: "mailbox-2"}
		r.slice.mu.Unlock()
		r.marks.Started()
	}
	begins := func(r *rig) {
		r.has(session, 7)
		r.slice.record.Place.Number = 7
		r.stores(mailOf(session), later)
		r.store.put(session, r.mark(first))
	}
	bubble(t, func(r *rig) {
		begins(r)
		knows := func(isKnown bool) {
			r.slice.mu.Lock()
			defer r.slice.mu.Unlock()
			r.slice.unknown = !isKnown
		}
		knows(false)
		r.marks.MarkChanged(owner, session)
		r.passes(time.Second)
		knows(true)
		r.marks.Progressed()
		r.passes(5 * time.Second)
		_ = r.takesFailures()
		require.Equal(r, string(later), string(r.slice.values[mailOf(session)].Data), "nothing has changed since the slice saw it")
		changes(r)
		r.failsWith(marks.ErrUndecodable)
		require.Equal(r, r.waits(first), r.answer())
	})
	bubble(t, func(r *rig) {
		begins(r)
		r.slice.fail("read mail", errNoLeader)
		r.marks.MarkChanged(owner, session)
		r.failsWith(errNoLeader)
		changes(r)
		r.passes(time.Second)
		_ = r.takesFailures()
		require.Equal(r, string(later), string(r.slice.values[mailOf(session)].Data), "nobody can read it yet")
		r.slice.heals()
		r.passes(5 * time.Second)
		_ = r.takesFailures()
		require.Equal(r, native.AnswerStateWaits, r.answer().State, "they changed while its answer could not be read")
	})
	bubble(t, func(r *rig) {
		begins(r)
		r.marks.MarkChanged(owner, session)
		r.failsWith(bus.ErrUnreadableSubject)
		r.slice.fail("write mail", errNoLeader)
		r.store.put(session, r.ended(first))
		r.marks.MarkChanged(owner, session)
		r.failsWith(errNoLeader)
		changes(r)
		r.passes(time.Second)
		_ = r.takesFailures()
		r.store.put(session, r.mark(first))
		r.slice.heals()
		r.marks.MarkChanged(owner, session)
		r.passes(5 * time.Second)
		_ = r.takesFailures()
		require.Equal(r, native.AnswerStateWaits, r.answer().State, "they changed while its answer could not be removed, and the servers have lost that end")
	})
	bubble(t, func(r *rig) {
		begins(r)
		r.marks.MarkChanged(owner, session)
		r.failsWith(bus.ErrUnreadableSubject)
		r.slice.fail("write mail", errNoLeader)
		r.store.put(session, r.ended(first))
		r.marks.MarkChanged(owner, session)
		r.failsWith(errNoLeader)
		r.marks.StoreIsSilent()
		changes(r)
		r.passes(5 * time.Second)
		_ = r.takesFailures()
		r.store.put(session, r.mark(first))
		r.slice.heals()
		r.marks.StoreAnswers()
		r.marks.MarkChanged(owner, session)
		r.passes(5 * time.Second)
		_ = r.takesFailures()
		require.Equal(r, native.AnswerStateWaits, r.answer().State, "they changed while the store of marks was silent, and nobody judged that answer then")
	})
	bubble(t, func(r *rig) {
		begins(r)
		r.marks.MarkChanged(owner, session)
		r.failsWith(bus.ErrUnreadableSubject)
		r.slice.fail("write mail", errNoLeader)
		r.store.put(session, r.ended(first))
		r.marks.MarkChanged(owner, session)
		r.failsWith(errNoLeader)
		r.slice.fail("read mail", errNoLeader)
		changes(r)
		r.set(second)
		r.passes(5 * time.Second)
		_ = r.takesFailures()
		r.store.put(session, r.mark(first))
		r.slice.heals()
		r.marks.MarkChanged(owner, session)
		r.passes(5 * time.Second)
		_ = r.takesFailures()
		require.Equal(r, native.AnswerStateWaits, r.answer().State, "they changed under the next mark, while nobody could read that answer")
	})
	bubble(t, func(r *rig) {
		begins(r)
		r.stores(mailOf(session), r.encoded(r.none(second, 7)))
		r.store.put(session, r.mark(second))
		r.marks.MarkChanged(owner, session)
		r.works()
		r.slice.fail("read mail", errNoLeader)
		changes(r)
		r.passes(time.Second)
		_ = r.takesFailures()
		r.stores(mailOf(session), later)
		r.store.put(session, r.mark(first))
		r.slice.heals()
		r.passes(5 * time.Second)
		_ = r.takesFailures()
		require.Equal(r, string(later), string(r.slice.values[mailOf(session)].Data), "that was before this mark")
	})
}

// The removal of the answer to the first mark has landed or not when the next mark stands and mail waits for it. Nobody can read
// or remove that answer when its own mark ends. The slice still knows that this wait is over.
func TestAnEndIsKnownBesideTheEndOfAnEarlierMark(t *testing.T) {
	t.Parallel()
	for name, isUnheard := range map[string]bool{"the removal was heard": false, "nobody heard of the removal": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				lands := func(isUnheard bool) {
					r.slice.mu.Lock()
					defer r.slice.mu.Unlock()
					r.slice.landsUnheard = isUnheard
				}
				lands(isUnheard)
				r.ends()
				r.passes(100 * time.Millisecond)
				lands(false)
				r.set(second)
				r.passes(3 * time.Second)
				r.arrives()
				r.passes(3 * time.Second)
				require.Equal(r, []string{second, native.AnswerStateWaits}, []string{r.answer().ID, r.answer().State})
				r.goesOn(50 * time.Minute)
				r.slice.fail("read mail", errNoLeader)
				r.slice.fail("write mail", errNoLeader)
				r.ends()
				r.passes(3 * time.Second)
				r.silent()
				r.slice.mu.Lock()
				delete(r.slice.fails, "read mail")
				r.slice.mu.Unlock()
				r.passes((marks.ReadAnewAfter + 2) * marks.CompareEvery)
				_ = r.takesFailures()
				require.Zero(r, r.marks.Measure().WaitsSince)
			})
		})
	}
}

// A slice starts while nobody can read its answers, and reads the end of a mark. The store of marks gives no answer after that.
// Once the wait for that mark can be read, it is known to be over.
func TestAnEndIsKnownBeforeItsAnswerCanBeRead(t *testing.T) {
	t.Parallel()
	const untilReadAnew = (marks.ReadAnewAfter + 2) * marks.CompareEvery
	for name, isAfterAnother := range map[string]bool{"it is the first mark that is read": false, "another mark stood before it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.stores(mailOf(session), r.encoded(r.waits(first)))
				ended := r.mark(first)
				ended.State, ended.Reason = native.MarkStateEnded, native.MarkEndResumed
				if isAfterAnother {
					r.store.put(session, r.mark(second))
					r.hearsWhatIsAnswered()
					r.passes(3 * time.Second)
				}
				r.slice.fail("read mail", errNoLeader)
				r.slice.fail("write mail", errNoLeader)
				if isAfterAnother {
					r.passes(untilReadAnew)
				}
				r.store.put(session, ended)
				r.hearsWhatIsAnswered()
				r.passes(untilReadAnew)
				r.silent()
				r.slice.mu.Lock()
				delete(r.slice.fails, "read mail")
				r.slice.mu.Unlock()
				r.passes(untilReadAnew)
				_ = r.takesFailures()
				require.Zero(r, r.marks.Measure().WaitsSince)
				r.slice.heals()
				r.speaks()
				r.passes(2 * marks.CompareEvery)
				_ = r.takesFailures()
				require.Nil(r, r.answer())
			})
		})
	}
}

// A value that names no mark lies under the key of the answer. Nobody could read it while its session's mark stood, nor when that
// mark ended. Then the store of marks is lost, or gives no answer. What was read of a mark says nothing about that value.
func TestDamageThatNamesNoMarkIsNoAnswerToARememberedOne(t *testing.T) {
	t.Parallel()
	garbage := []byte(`{"state":"later"}`)
	for name, follows := range map[string]func(*rig){
		"the mark has ended, and the store is lost": func(r *rig) {
			r.ends()
			r.passes(3 * time.Second)
			r.store.loses()
			r.marks.MarkChanged(owner, session)
		},
		"the store gives no answer, and the list has gone": func(r *rig) {
			r.silent()
			r.slice.mu.Lock()
			r.slice.list = marks.List{}
			r.slice.mu.Unlock()
			r.marks.ListChanged(session)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.stores(mailOf(session), garbage)
				r.slice.fail("read mail", errNoLeader)
				r.set(first)
				r.passes(3 * time.Second)
				follows(r)
				r.passes(3 * time.Second)
				r.slice.heals()
				r.passes(3 * marks.CompareEvery)
				_ = r.takesFailures()
				require.Equal(r, garbage, r.slice.values[mailOf(session)].Data)
			})
		})
	}
}

// The end of a mark is known and its answer cannot be removed. The servers lose both: the mark stands again, and under its answer's
// key lies the one from before the mail came.
func TestAWaitKeepsItsTimeThroughTheLossOfAnEndAndItsAnswer(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.arrives()
		r.works()
		waits := r.answer()
		require.Equal(r, native.AnswerStateWaits, waits.State)
		r.goesOn(50 * time.Minute)
		r.slice.fail("write mail", errNoLeader)
		stood := r.standing()
		r.ends()
		r.passes(3 * time.Second)
		r.store.put(session, stood)
		r.loses(mailOf(session), r.encoded(r.none(first, 7)))
		r.slice.heals()
		r.marks.MarkChanged(owner, session)
		r.passes(3 * time.Second)
		_ = r.takesFailures()
		require.Equal(r, waits, r.answer())
	})
}

// An answer of a later release was judged under the first log, and cannot be removed when its mark ends. The log changes, the
// mark comes back and another one takes its place. Whether anybody could read the answer meanwhile, it was not judged under the
// new log, so it becomes a wait.
func TestAnAnswerKeepsItsStoresWhileNobodyCanReadIt(t *testing.T) {
	t.Parallel()
	for name, isUnread := range map[string]bool{"each read answers": false, "no read answers": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				r.stores(mailOf(session), []byte(`{"id":"`+first+`","state":"later"}`))
				r.marks.MarkChanged(owner, session)
				r.passes(time.Second)
				r.slice.fail("write mail", errNoLeader)
				r.ends()
				r.passes(3 * time.Second)
				if isUnread {
					r.slice.fail("read mail", errNoLeader)
				}
				r.slice.mu.Lock()
				r.slice.stores.Log, r.slice.end.Log, r.slice.list.Log, r.slice.last.Log = "log-2", "log-2", "log-2", "log-2"
				r.slice.mu.Unlock()
				for _, id := range []string{first, second} {
					r.set(id)
					r.passes(3 * time.Second)
				}
				r.slice.heals()
				r.marks.MarkChanged(owner, session)
				r.passes((marks.ReadAnewAfter + 2) * marks.CompareEvery)
				_ = r.takesFailures()
				require.Equal(r, native.AnswerStateWaits, r.answer().State)
			})
		})
	}
}

// The slice goes to another process right after it has read a value that nobody can decode.
func TestADamagedAnswerIsToldAlsoWhereTheSliceLeavesAtOnce(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.stores(mailOf(session), []byte(`{"state":"later"}`))
		r.store.put(session, r.mark(first))
		stops := r.stops
		r.stops = func() {}
		r.slice.then(func(call string) {
			if call == "read mail" {
				go stops()
				time.Sleep(time.Millisecond)
			}
		})
		r.hearsWhatIsAnswered()
		r.passes(time.Second)
		require.ErrorIs(r, errors.Join(r.takesFailures()...), marks.ErrUndecodable)
	})
}

// The slice has read the end of a mark and could not remove its answer. The servers then bring an older answer back, while the store
// of marks is silent. There is nothing to put in place again.
func TestAnOlderAnswerUnderAnEndThatIsKnownIsNotRepaired(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.arrives()
		r.works()
		r.slice.fail("write mail", errNoLeader)
		r.ends()
		r.passes(3 * time.Second)
		r.silent()
		older := r.encoded(r.none(first, 7))
		r.loses(mailOf(session), older)
		r.slice.heals()
		_ = r.takesFailures()
		r.passes(2 * marks.CompareEvery)
		require.Empty(r, r.takesFailures())
		require.Equal(r, r.none(first, 7), r.answer())
		r.speaks()
		r.passes(2 * marks.CompareEvery)
		_ = r.takesFailures()
		require.Nil(r, r.answer())
	})
}

// The slice goes to another process right after it has written over a value that nobody can decode.
func TestADamagedAnswerIsToldBeforeItIsReplaced(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.stores(mailOf(session), []byte(`{"state":"later"}`))
		r.store.put(session, r.mark(first))
		stops := r.stops
		r.stops = func() {}
		r.slice.then(func(call string) {
			if call == "write mail" {
				go stops()
				time.Sleep(time.Millisecond)
			}
		})
		r.hearsWhatIsAnswered()
		r.passes(time.Second)
		require.Equal(r, native.AnswerStateWaits, r.answer().State)
		require.ErrorIs(r, errors.Join(r.takesFailures()...), marks.ErrUndecodable)
	})
}

func TestAWaitStaysKnownWhereTheEndOfAListIsLostBeforeItsAnswerGoes(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.arrives()
		r.works()
		waits := r.answer()
		r.goesOn(time.Hour)
		delete(r.store.values, name{Owner: owner, Session: session})
		listed := r.slice.list
		r.slice.fail("write mail", errNoLeader)
		r.slice.list, r.slice.last = marks.List{IsEnded: true, Log: "log-1"}, marks.List{IsEnded: true, Log: "log-1"}
		r.marks.ListChanged(session)
		r.failsWith(errNoLeader)
		r.loses(mailOf(session), r.encoded(r.none(first, 7)))
		r.slice.list, r.slice.last = listed, listed
		r.marks.ListChanged(session)
		r.slice.heals()
		r.passes(2 * time.Second)
		require.Equal(r, waits, r.answer())
	})
}

func TestARefusalIsWrittenOnce(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.list.Owner = "legion"
		r.marks.ListChanged(session)
		r.works()
		require.Equal(r, refused, r.answer())
		r.compares()
		require.Equal(r, map[key]int{mailOf(session): 1}, r.slice.written)
	})
}

func TestARecordThatGetsNoAnswerIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"record", "moves"} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.slice.fail(call, context.DeadlineExceeded)
				r.set(first)
				r.failsWith(context.DeadlineExceeded)
				require.Nil(r, r.answer())
				r.slice.heals()
				r.worksAgain()
				require.Equal(r, r.none(first, 7), r.answer())
			})
		})
	}
}

func TestNoMarkIsJudgedBeforeTheSliceKnowsItsStores(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		present := r.slice.stores
		r.slice.stores = marks.Stores{}
		r.takesOver()
		r.marks.MarkChanged(owner, session)
		r.works()
		require.Zero(r, r.slice.total())
		r.slice.stores = present
		require.Equal(r, r.none(first, 7), r.answer())
		r.marks.Started()
		r.works()
		require.NotZero(r, r.slice.total())
	})
}

func TestWhileTheStoreOfMarksIsSilentTheSlicesOwnAnswersWake(t *testing.T) {
	t.Parallel()
	for name, comes := range map[string]func(*rig){
		"a copy": (*rig).arrives,
		"a copy whose number is known later": func(r *rig) {
			r.slice.unknown = true
			r.slice.newest[session]++
			r.marks.Started()
			r.works()
			r.slice.unknown = false
			r.marks.Progressed()
		},
		"another mailbox": func(r *rig) {
			r.slice.stores.Mailbox = "mailbox-2"
			r.marks.Started()
		},
		"a handover": func(r *rig) {
			r.slice.record.IsUnfinished = true
			r.marks.ListChanged(session)
		},
		"a list from another log": func(r *rig) {
			r.slice.list.Log = "log-0"
			r.marks.ListChanged(session)
		},
		"a list that has left the log": func(r *rig) {
			r.slice.list = marks.List{}
			r.passes(marks.CompareEvery)
		},
		"the end of the list": func(r *rig) {
			r.slice.list = marks.List{IsEnded: true, Log: "log-1"}
			r.slice.last = r.slice.list
			r.marks.ListChanged(session)
		},
		"another owner": func(r *rig) {
			r.slice.list.Owner = "legion"
			r.marks.ListChanged(session)
		},
	} {
		for since, begins := range map[string]func(*rig){
			"in the slice of before": func(r *rig) { r.silent() },
			"after a takeover": func(r *rig) {
				r.takesOver()
				r.silent()
				r.hearsWhatIsAnswered()
				r.marks.Started()
				r.works()
			},
		} {
			t.Run(name+" "+since, func(t *testing.T) {
				t.Parallel()
				bubble(t, func(r *rig) {
					r.frozen()
					begins(r)
					require.Equal(r, r.none(first, 7), r.answer())
					comes(r)
					r.works()
					require.Equal(r, r.waits(first), r.answer(), "no time has passed")
					require.Zero(r, r.store.count("read"), "nobody asks a silent store")
					require.Equal(r, r.now, r.marks.Measure().WaitsSince)
				})
			})
		}
	}
}

func TestAMarkIsEndedOrRefusedOnceTheStoreSpeaksAgain(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.silent()
		r.slice.list.Owner = "legion"
		r.marks.ListChanged(session)
		r.works()
		r.speaks()
		r.works()
		require.Equal(r, refused, r.answer())
		r.silent()
		r.slice.list = marks.List{IsEnded: true, Log: "log-1"}
		r.slice.last = r.slice.list
		r.marks.ListChanged(session)
		r.works()
		require.Equal(r, native.MarkStateStands, r.standing().State)
		r.speaks()
		r.works()
		require.Equal(r, native.MarkEndSession, r.standing().Reason)
		require.Nil(r, r.answer())
	})
}

func TestTheFirstMarkOfASilentStoreWakesOnceItsReadingFails(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.store.hang("read")
		r.arrives()
		r.passes(5 * time.Second)
		r.failsWith(context.DeadlineExceeded)
		require.Equal(r, r.waits(first), r.answer())
	})
}

func TestAMarkThatIsReadyWhileTheStoreIsSilentWaitsForIt(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		goes  func(*rig)
		tries int
	}{
		"known to be silent": {(*rig).silent, 2},
		"not known yet":      {func(r *rig) { r.store.fail("read", errors.New("no such stream")) }, 61},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.slice.passed = 9
				r.set(first)
				r.works()
				r.forgets()
				row.goes(r)
				r.slice.passed = 10
				r.marks.Progressed()
				r.passes(time.Minute)
				synctest.Wait()
				require.LessOrEqual(r, r.slice.count("read mail"), row.tries)
				require.Nil(r, r.answer(), "no new mark is answered in silence")

				r.takesFailures()
				r.speaks()
				r.worksAgain()
				require.Equal(r, r.none(first, 7), r.answer())
				require.Zero(r, r.slice.count("log end"), "it waits for the end that was the last when it was found")
			})
		})
	}
}

func TestACopyWritesThatMailWaitsOnce(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.refuses = 1
		r.arrives()
		r.failsWith(markstore.ErrChanged)
		r.worksAgain()
		require.Equal(r, r.waits(first), r.answer())

		since := r.now
		r.goesOn(time.Minute)
		r.arrives()
		r.compares()
		require.Equal(r, since, r.answer().Since)
		require.Equal(r, 1, r.slice.written[mailOf(session)])
	})
}

func TestAWriteThatLandsWithoutAnAnswerCountsAsWritten(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.landsUnheard = true
		r.set(first)
		r.failsWith(context.DeadlineExceeded)
		r.worksAgain()
		require.Equal(r, r.none(first, 7), r.answer())
		r.goesOn(time.Minute)
		r.arrives()
		r.failsWith(context.DeadlineExceeded)
		since := r.now
		r.goesOn(time.Minute)
		r.worksAgain()
		require.Equal(r, since, r.answer().Since)
		require.Equal(r, map[key]int{mailOf(session): 2}, r.slice.written, "one message for each change")
	})
}

func TestAWakeThatTheServersLostIsWrittenAgainWithinAMinute(t *testing.T) {
	t.Parallel()
	for name, comes := range map[string]func(*rig){
		"for a copy": (*rig).arrives,
		"for a replaced session": func(r *rig) {
			r.slice.record.IsUnfinished = true
			r.marks.ListChanged(session)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				before := r.slice.values[mailOf(session)]
				comes(r)
				r.works()
				require.Equal(r, r.waits(first), r.answer())
				r.slice.values[mailOf(session)] = before
				r.compares()
				require.Equal(r, r.waits(first), r.answer())
			})
		})
	}
}

func TestEachMarkIsReadAnewEveryTenMinutesAndAtNoOtherTime(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		for range marks.ReadAnewAfter {
			r.hearsWhatIsAnswered()
			r.compares()
		}
		require.Equal(r, 1, r.slice.count("read mail"))
		require.Equal(r, 1, r.store.count("read"))
		require.Zero(r, r.slice.count("record"), "what is compared already is not read again")
		require.Empty(r, r.slice.written)

		r.store.unreadable = true
		r.passes(marks.ReadAnewAfter * marks.CompareEvery)
		r.failsWith(bus.ErrUnreadableSubject)
		require.Equal(r, r.waits(first), r.answer(), "a new leader of the store cannot read the mark")
	})
}

func TestTheMarksAreReadAnewSpreadOverTheMinutes(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		for n := range 1000 {
			r.sets(fmt.Sprintf("ses_%d", n), first)
		}
		r.works()
		for range marks.ReadAnewAfter {
			r.forgets()
			r.compares()
			require.InDelta(r, 1000/marks.ReadAnewAfter, r.store.count("read"), 40)
		}
	})
}

func TestACopyThatIsComparedAlreadyReadsTheMarkAndItsAnswerAlone(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.marks.NewestRose(session)
		r.works()
		require.Equal(r, 1, r.slice.count("read mail"))
		require.Equal(r, 1, r.slice.total())
		require.Equal(r, 1, r.store.count("read"))
	})
}

func TestTheNextOwnerOfTheSliceComparesAnAnswerOnceAndLeavesIt(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		stands := r.slice.values[mailOf(session)]
		r.slice.newest[session], r.slice.record.Place.Number = 8, 8
		r.takesOver()
		r.hearsWhatIsAnswered()
		r.marks.Started()
		r.works()
		require.Equal(r, 1, r.slice.count("record"))
		r.forgets()
		r.compares()
		require.Zero(r, r.slice.total(), "copy 8 is compared")
		require.Equal(r, stands, r.slice.values[mailOf(session)], "the agent is frozen on this answer")
		r.arrives()
		r.works()
		require.Equal(r, r.waits(first), r.answer())
	})
}

func TestAnAnswerThatAFormerOwnerOfTheSliceWritesLateIsFound(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.silent()
		r.stores(mailOf(session), r.encoded(r.none(first, 7)))
		r.arrives()
		r.works()
		require.Equal(r, r.none(first, 7), r.answer(), "nobody has told the slice of it")
		r.hearsWhatIsAnswered()
		r.works()
		require.Equal(r, r.waits(first), r.answer())
	})
}

func TestWhatIsLeftOfAMarkThatHasGoneIsCleared(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		left := maps.Clone(r.slice.values)
		r.ends()
		r.works()
		require.Nil(r, r.answer())
		for at, value := range left {
			r.stores(at, value.Data)
		}
		r.hearsWhatIsAnswered()
		r.works()
		require.Nil(r, r.answer(), "a former owner of the slice wrote it late")
	})
}

func TestAnAnswerUnderOtherStoresBecomesThatMailWaits(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(*fakeSlice){
		"the mailbox": func(s *fakeSlice) { s.stores.Mailbox = "mailbox-2" },
		"the log":     func(s *fakeSlice) { s.stores.Log, s.list.Log = "log-2", "log-2" },
		"the records": func(s *fakeSlice) { s.stores.Records = "records-2" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				lose(r.slice)
				r.marks.Started()
				r.works()
				require.Equal(r, r.waits(first), r.answer())
			})
		})
	}
}

func TestANewListOfAMarkedSessionReadsItsRecordAgain(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.record.IsUnfinished = true
		r.marks.ListChanged(session)
		r.works()
		require.Equal(r, r.waits(first), r.answer())
	})
}

func TestAnEndedMarkTakesItsAnswerAlong(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.ends()
		r.works()
		require.Nil(r, r.answer())
		require.Zero(r, r.marks.Measure())
	})
}

func TestAnEndThatTheStoreHasNoRoomForHidesNoWake(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		errFull := errors.New("maximum bytes exceeded")
		r.frozen()
		r.store.fail("end", errFull)
		r.slice.list = marks.List{IsEnded: true, Log: "log-1"}
		r.slice.last = r.slice.list
		r.marks.ListChanged(session)
		r.failsWith(errFull)
		require.Equal(r, r.waits(first), r.answer())
		require.Equal(r, native.MarkStateStands, r.standing().State)
		r.store.heals()
		r.worksAgain()
		require.Equal(r, native.MarkEndSession, r.standing().Reason)
		require.Nil(r, r.answer())
	})
}

func TestAWakeThatIsWrittenAgainKeepsItsTime(t *testing.T) {
	t.Parallel()
	for name, changes := range map[string]func(*rig){
		"under its mark":                func(r *rig) { r.loses(mailOf(session), r.encoded(r.none(first, 7))); r.set(first) },
		"beside a mark written again":   func(r *rig) { r.loses(mailOf(session), r.encoded(r.none(first, 7))); r.set(second) },
		"under a mark written again":    func(r *rig) { r.loses(mailOf(session), nil); r.set(second) },
		"after a refusal that was over": func(r *rig) { r.loses(mailOf(session), r.encoded(refused)); r.marks.ListChanged(session) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				r.arrives()
				r.works()
				since := r.now
				r.goesOn(59 * time.Minute)
				r.slice.fail("write mail", errNoLeader)
				changes(r)
				synctest.Wait()
				require.Equal(r, since, r.marks.Measure().WaitsSince, "while it cannot be written")
				r.slice.heals()
				r.passes(2 * time.Second)
				_ = r.takesFailures()
				require.Equal(r, native.AnswerStateWaits, r.answer().State)
				require.Equal(r, since, r.answer().Since)
			})
		})
	}
	bubble(t, func(r *rig) {
		r.frozen()
		r.arrives()
		r.works()
		r.goesOn(time.Hour)
		r.slice.fail("write mail", errNoLeader)
		r.ends()
		synctest.Wait()
		require.Zero(r, r.marks.Measure().WaitsSince, "the end was seen, though the answer could not be removed")
		r.slice.heals()
		r.passes(2 * time.Second)
		_ = r.takesFailures()
		require.Nil(r, r.answer())
	})
}

func TestAWakeIsWrittenAgainWhateverElseCannotBeRead(t *testing.T) {
	t.Parallel()
	for name, left := range map[string]func(*rig) []byte{
		"nothing is left":                    func(*rig) []byte { return nil },
		"what stood before the wake is back": func(r *rig) []byte { return r.encoded(r.none(first, 7)) },
		"the log was lost too": func(r *rig) []byte {
			r.slice.mu.Lock()
			defer r.slice.mu.Unlock()
			r.slice.stores.Log = "log-2"
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				r.slice.record.IsUnfinished = true
				r.marks.ListChanged(session)
				r.works()
				require.Equal(r, r.waits(first), r.answer())
				for _, call := range []string{"record", "moves", "log end", "first held"} {
					r.slice.fail(call, errNoLeader)
				}
				r.loses(mailOf(session), left(r))
				r.compares()
				require.Equal(r, r.waits(first), r.answer())
			})
		})
	}
}

func TestAMarkThatWasLostWithItsStoreKeepsItsAnswerUntilItsEnd(t *testing.T) {
	t.Parallel()
	for name, comes := range map[string]func(r *rig){
		"the owner marks it again":         func(r *rig) { r.store.put(session, r.mark(second)) },
		"the owner is complete without it": func(*rig) {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				watch := watched(r.T, storeNews{r.store}, r.slice)
				watch.Attach(r.marks, ownsAll)
				r.frozen()
				r.store.loses()
				r.marks.MarkChanged(owner, session)
				r.passes(marks.ReadAnewAfter * marks.CompareEvery)
				require.Equal(r, r.none(first, 7), r.answer(), "its agent may sleep")
				require.Equal(r, marks.Measure{}, r.marks.Measure(), "no mark stands")
				r.arrives()
				r.works()
				waits := r.waits(first)
				require.Equal(r, waits, r.answer())
				r.goesOn(time.Minute)
				comes(r)
				r.store.mu.Lock()
				r.store.isRecovering = false
				r.store.mu.Unlock()
				r.passes(marks.AskEvery + time.Second)
				require.Equal(r, waits, r.answer())
				require.Equal(r, waits.Since, r.marks.Measure().WaitsSince)
				r.store.put(session, r.ended(first))
				r.passes(marks.AskEvery + time.Second)
				require.Nil(r, r.answer())
			})
		})
	}
}

var unreadMarks = map[string]func(*rig){
	"the store is silent": (*rig).silent,
	"the store was lost":  func(r *rig) { r.store.loses() },
	"the mark is damaged": func(r *rig) { r.store.unreadable = true },
}

func TestAFailedReadingOfTheLogsEndCountsForNothing(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.passed, r.slice.end = 9, marks.Position{Log: "log-1"}
		r.slice.fail("log end", errNoLeader)
		r.set(first)
		r.failsWith(errNoLeader)
		r.slice.mu.Lock()
		r.slice.end.Number = 10
		r.slice.mu.Unlock()
		r.slice.heals()
		r.worksAgain()
		require.Nil(r, r.answer(), "a message from before the mark is not copied yet")
		r.slice.mu.Lock()
		r.slice.passed = 10
		r.slice.mu.Unlock()
		r.marks.Progressed()
		r.works()
		require.Equal(r, r.none(first, 7), r.answer())
	})
}

func TestAnAnswerRestsOnOneGenerationOfTheStores(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		var isLost atomic.Bool
		r.slice.then(func(call string) {
			if call == "read mail" && !isLost.Swap(true) {
				r.slice.mu.Lock()
				r.slice.stores.Log, r.slice.end.Log = "log-2", "log-2"
				r.slice.list = marks.List{IsStated: true, Owner: "legion", Log: "log-1"}
				r.slice.mu.Unlock()
				r.marks.Started()
			}
		})
		r.set(first)
		r.passes(2 * time.Second)
		require.Equal(r, native.AnswerStateWaits, r.answer().State, "the list of the log before says nothing of its owner")
		require.Equal(r, map[key]int{mailOf(session): 1}, r.slice.written)
	})
	bubble(t, func(r *rig) {
		r.stores(mailOf(session), r.encoded(refused))
		r.set(first)
		r.works()
		require.Equal(r, r.waits(first), r.answer(), "the list of the present log names the mark's owner")
	})
}

func TestWhatNeedsNoNewestCopyWakesWhileItIsNotKnown(t *testing.T) {
	t.Parallel()
	for name, says := range map[string]func(*rig){
		"the listener serves":            func(r *rig) { r.slice.served = true },
		"the record is missing":          func(r *rig) { r.slice.record.IsMissing = true },
		"the place is in a lost mailbox": func(r *rig) { r.slice.record.Place.Mailbox = "mailbox-0" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				r.slice.unknown = true
				says(r)
				r.takesOver()
				r.marks.MarkChanged(owner, session)
				r.marks.Started()
				r.works()
				require.Equal(r, r.waits(first), r.answer())
			})
			bubble(t, func(r *rig) {
				r.has(session, 9)
				says(r)
				r.slice.fail("first held", errNoLeader)
				r.set(first)
				synctest.Wait()
				require.Equal(r, r.waits(first), r.answer(), "nobody has to ask what the mailbox holds")
			})
		})
	}
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.unknown = true
		r.takesOver()
		r.marks.MarkChanged(owner, session)
		r.marks.Started()
		r.works()
		require.Equal(r, r.none(first, 7), r.answer())
	})
}

func TestAnAnswerStaysUntilTheEndOfItsMarkWhateverTheBucketShows(t *testing.T) {
	t.Parallel()
	shown := map[string]func(*rig){
		"nothing": func(r *rig) { r.loses(mailOf(session), nil) },
		"a wait of the mark before": func(r *rig) {
			r.loses(mailOf(session), r.encoded(&native.Answer{ID: first, State: native.AnswerStateWaits, Since: r.now}))
		},
		"no mail of the mark before":   func(r *rig) { r.loses(mailOf(session), r.encoded(r.none(first, 7))) },
		"a refusal of the mark before": func(r *rig) { r.loses(mailOf(session), r.encoded(refused)) },
		"no mail of the same mark":     func(r *rig) { r.loses(mailOf(session), r.encoded(r.none(second, 7))) },
		"no mail, by a former owner":   func(r *rig) { r.stores(mailOf(session), r.encoded(r.none(second, 7))) },
		"a later wait, by a former owner": func(r *rig) {
			r.stores(mailOf(session), r.encoded(&native.Answer{ID: second, State: native.AnswerStateWaits, Since: r.now}))
		},
	}
	unread := maps.Clone(unreadMarks)
	unread["the mark is read"] = func(*rig) {}
	unread["the mark is lost"] = func(r *rig) { delete(r.store.values, name{Owner: owner, Session: session}) }
	unread["another mark stands"] = func(r *rig) { r.store.put(session, r.mark(first)) }
	for name, unread := range unread {
		for what, shows := range shown {
			t.Run(name+"/"+what, func(t *testing.T) {
				t.Parallel()
				bubble(t, func(r *rig) {
					r.frozen()
					r.next(second)
					r.arrives()
					r.works()
					waits := r.answer()
					require.Equal(r, r.waits(second), waits)
					r.goesOn(59 * time.Minute)
					unread(r)
					shows(r)
					r.slice.fail("write mail", errNoLeader)
					r.marks.ListChanged(session)
					synctest.Wait()
					require.Equal(r, waits.Since, r.marks.Measure().WaitsSince, "while it cannot be written again")
					r.slice.heals()
					r.passes(time.Second)
					require.Equal(r, waits.Since, r.marks.Measure().WaitsSince)
					require.Equal(r, waits, r.answer())
				})
			})
		}
	}
}

func TestEachReasonToWakeIsHeardThoughAnotherCallHangs(t *testing.T) {
	t.Parallel()
	for call, happens := range map[string]func(*rig){
		"moves":      (*rig).arrives,
		"first held": func(r *rig) { r.slice.served = true; r.arrives() },
	} {
		bubble(t, func(r *rig) {
			r.frozen()
			for range 5 {
				r.slice.hang(call)
				happens(r)
				r.passes(100 * time.Millisecond)
				require.Equal(r, native.AnswerStateWaits, r.answer().State, call)
				require.Empty(r, r.takesFailures(), "nothing has failed")
				r.slice.heals()
				r.slice.mu.Lock()
				r.slice.record.Place.Number, r.slice.served = r.slice.newest[session], false
				r.slice.mu.Unlock()
				r.next(first)
			}
		})
	}
}

func TestAnAnswerThatNobodyCouldReadIsNotForgotten(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.next(second)
		r.arrives()
		r.works()
		waits := r.answer()
		r.slice.fail("read mail", errNoLeader)
		r.set(first)
		r.failsWith(errNoLeader)
		ended := r.mark(first)
		ended.State, ended.Reason = native.MarkStateEnded, native.MarkEndResumed
		r.store.put(session, ended)
		r.marks.MarkChanged(owner, session)
		r.passes(2 * time.Second)
		r.failsWith(errNoLeader)
		require.Equal(r, waits.Since, r.marks.Measure().WaitsSince, "the end of another mark")
		r.loses(mailOf(session), nil)
		r.slice.heals()
		r.passes(2 * time.Second)
		require.Equal(r, waits, r.answer())
	})
}

func TestMailWakesAfterBothTheMarkAndItsAnswerWereLost(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		delete(r.store.values, name{Owner: owner, Session: session})
		r.marks.MarkChanged(owner, session)
		r.works()
		r.loses(mailOf(session), nil)
		r.marks.MarkChanged(owner, session)
		r.works()
		require.Equal(r, r.none(first, r.copies()), r.answer())
		r.loses(mailOf(session), nil)
		r.arrives()
		r.works()
		require.Equal(r, r.waits(first), r.answer())
	})
}

func TestAnAnswerThatAFormerOwnerRemovedIsForgotten(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.stores(mailOf(session), nil)
		r.set(second)
		r.works()
		require.Equal(r, r.none(second, r.copies()), r.answer(), "a removal has a higher number than the answer")
	})
	bubble(t, func(r *rig) {
		r.frozen()
		r.silent()
		r.stores(mailOf(session), nil)
		r.arrives()
		r.passes(5 * time.Second)
		require.Nil(r, r.answer(), "nobody can read the mark, and its answer went with its end")
	})
}

func TestCallsThatHangForOneClassHoldBackNoOther(t *testing.T) {
	t.Parallel()
	hang := func(r *rig, n int) (names []string) {
		for i := range n {
			names = append(names, fmt.Sprintf("ses_hangs_%d", i))
			r.has(names[i], 7)
			r.store.put(names[i], r.mark(first))
			r.slice.hang("read mail " + names[i])
		}
		return names
	}
	wakes := func(r *rig, when string) {
		r.Helper()
		r.slice.mu.Lock()
		r.slice.record.Place.Number = r.slice.newest[session]
		r.slice.mu.Unlock()
		r.stores(mailOf(session), r.encoded(r.none(first, r.copies())))
		r.arrives()
		r.passes(100 * time.Millisecond)
		require.Equal(r, native.AnswerStateWaits, r.answer().State, when)
	}
	bubble(t, func(r *rig) {
		r.has("ses_ends", 7)
		r.sets("ses_ends", first)
		r.frozen()
		for _, name := range hang(r, 40) {
			r.marks.MarkChanged(owner, name)
		}
		r.passes(5 * time.Minute)
		_ = r.takesFailures()
		r.passes(time.Second)
		wakes(r, "beside a background that hangs")
		ended := r.mark(first)
		ended.State, ended.Reason = native.MarkStateEnded, native.MarkEndResumed
		r.store.put("ses_ends", ended)
		r.marks.MarkChanged(owner, "ses_ends")
		r.passes(100 * time.Millisecond)
		require.Nil(r, r.answerOf("ses_ends"))
	})
	bubble(t, func(r *rig) {
		r.frozen()
		names := hang(r, 40)
		for _, name := range names[:20] {
			r.marks.MarkChanged(owner, name)
		}
		r.passes(time.Second)
		wakes(r, "beside more changes that hang than there are workers for them")
	})
	bubble(t, func(r *rig) {
		r.frozen()
		r.marks.StoreIsSilent()
		for i := range 40 {
			name := fmt.Sprintf("ses_handled_%d", i)
			r.has(name, 7)
			r.store.put(name, r.mark(first))
			r.stores(mailOf(name), r.encoded(r.none(first, 7)))
			r.marks.MarkChanged(owner, name)
			r.marks.NewestRose(name)
			r.store.hang("read " + name)
		}
		r.works()
		r.marks.StoreAnswers()
		r.passes(100 * time.Millisecond)
		wakes(r, "beside copies that were compared while the store was silent")
	})
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.fail("record", errNoLeader)
		names := make([]string, 40)
		for i := range names {
			names[i] = fmt.Sprintf("ses_wakes_%d", i)
			r.has(names[i], 7)
			r.sets(names[i], first)
			r.stores(mailOf(names[i]), r.encoded(r.none(first, 7)))
			r.has(names[i], 8)
			r.marks.NewestRose(names[i])
		}
		r.passes(500 * time.Millisecond)
		for _, name := range names {
			require.Equal(r, native.AnswerStateWaits, r.answerOf(name).State)
			r.slice.hang("read mail " + name)
		}
		r.passes(2 * time.Second)
		_ = r.takesFailures()
		wakes(r, "beside agents that have heard already, and whose records cannot be read")
	})
	bubble(t, func(r *rig) {
		r.frozen()
		names := make([]string, 40)
		for i := range names {
			names[i] = fmt.Sprintf("ses_unread_%d", i)
			r.has(names[i], 7)
			r.stores(mailOf(names[i]), r.encoded(r.none(first, 7)))
			r.sets(names[i], first)
		}
		r.works()
		r.marks.StoreIsSilent()
		r.slice.mu.Lock()
		r.slice.unknown = true
		r.slice.mu.Unlock()
		for _, name := range names {
			r.marks.NewestRose(name)
		}
		r.passes(300 * time.Millisecond)
		r.slice.fail("record", errNoLeader)
		r.slice.mu.Lock()
		r.slice.unknown = false
		r.slice.mu.Unlock()
		for _, name := range names {
			r.has(name, 8)
			r.marks.NewestRose(name)
		}
		r.passes(300 * time.Millisecond)
		for _, name := range names {
			require.Equal(r, native.AnswerStateWaits, r.answerOf(name).State)
			r.slice.hang("read mail " + name)
		}
		r.passes(time.Second)
		_ = r.takesFailures()
		wakes(r, "beside agents that have heard already, and whose marks nobody has read since")
		r.slice.heals()
		r.passes(time.Minute)
		_ = r.takesFailures()
		read := r.store.count("read")
		r.marks.StoreAnswers()
		r.passes(time.Second)
		require.GreaterOrEqual(r, r.store.count("read")-read, len(names), "each of those marks is still read")
	})
	bubble(t, func(r *rig) {
		r.frozen()
		knows := func(isKnown bool) {
			r.slice.mu.Lock()
			defer r.slice.mu.Unlock()
			r.slice.unknown = !isKnown
		}
		knows(false)
		r.marks.NewestRose(session)
		r.passes(500 * time.Millisecond)
		knows(true)
		r.has(session, 8)
		r.slice.then(func(call string) {
			if call == "read mail" {
				time.Sleep(20 * time.Millisecond)
			}
		})
		read := r.slice.count("read mail")
		r.marks.NewestRose(session)
		r.passes(10 * time.Millisecond)
		r.marks.Progressed()
		r.passes(100 * time.Millisecond)
		require.Equal(r, native.AnswerStateWaits, r.answer().State)
		require.Equal(r, read+1, r.slice.count("read mail"), "it was worked on when its wait was over")
	})
	bubble(t, func(r *rig) {
		r.frozen()
		for _, name := range hang(r, 6) {
			r.marks.MarkChanged(owner, name)
			r.passes(time.Second)
		}
		wakes(r, "one call has timed out, and later ones still hang")
		for range 20 {
			r.passes(300 * time.Millisecond)
			wakes(r, "while the changes are tried again and again")
		}
	})
}

func TestOnlyAWakeIsTriedAgainBeforeTheOthers(t *testing.T) {
	t.Parallel()
	for name, fails := range map[string]func(*rig){
		"its answer could not be read":    func(r *rig) { r.slice.fail("read mail", errNoLeader); r.arrives() },
		"its answer could not be written": func(r *rig) { r.slice.fail("write mail", errNoLeader); r.arrives() },
		"the wait of a new mark could not be written": func(r *rig) {
			r.stores(mailOf(session), nil)
			r.has(session, 9)
			r.slice.fail("write mail", errNoLeader)
			r.set(second)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				for n := range 5000 {
					r.has(fmt.Sprintf("ses_%d", n), 7)
					r.sets(fmt.Sprintf("ses_%d", n), first)
				}
				r.works()
				fails(r)
				synctest.Wait()
				r.slice.fail("read mail", errNoLeader)
				r.marks.Started()
				r.passes(100 * time.Millisecond)
				require.NotEmpty(r, r.takesFailures())
				r.slice.heals()
				r.slice.then(func(call string) {
					if call == "read mail" {
						time.Sleep(20 * time.Millisecond)
					}
				})
				r.passes(1200 * time.Millisecond)
				require.Equal(r, native.AnswerStateWaits, r.answer().State)
				require.Equal(r, r.standing().ID, r.answer().ID)
			})
		})
	}
}

// A second copy comes for a session whose wake is written, and nobody can read that answer. The owner has heard already.
// Each worker but the one that takes wakes alone is busy with changes that hang.
func TestAWakeIsTriedFirstForAsLongAsTheOwnerHasToHearIt(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ isTold, isLost, readFails, isFirst bool }{
		"it was never written":                                {isFirst: true},
		"it was never written, and then the read fails":       {readFails: true, isFirst: true},
		"the servers have lost it":                            {isTold: true, isLost: true, isFirst: true},
		"the servers have lost it, and then the read fails":   {isTold: true, isLost: true, readFails: true, isFirst: true},
		"it is there, and what fails is the read of a change": {isTold: true, readFails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				others := make([]string, 60)
				for i := range others {
					others[i] = fmt.Sprintf("ses_%d", i)
					r.has(others[i], 7)
					r.sets(others[i], first)
				}
				r.frozen()
				before := r.encoded(r.none(first, r.copies()))
				if row.isTold {
					r.arrives()
					r.works()
					require.Equal(r, native.AnswerStateWaits, r.answer().State)
				}
				if row.isLost {
					r.loses(mailOf(session), before)
				}
				r.slice.fail("write mail "+session, errNoLeader)
				if row.isTold && !row.isLost {
					r.slice.fail("read mail "+session, errNoLeader)
				}
				if row.isLost {
					r.marks.MarkChanged(owner, session)
				} else {
					r.arrives()
				}
				r.passes(100 * time.Millisecond)
				require.NotEmpty(r, r.takesFailures())
				if row.readFails {
					r.slice.fail("read mail "+session, errNoLeader)
					r.passes(1100 * time.Millisecond)
				}
				for _, other := range others {
					r.slice.hang("read mail " + other)
					r.marks.MarkChanged(owner, other)
				}
				r.passes(100 * time.Millisecond)
				r.slice.fail("write mail "+session, nil)
				r.slice.fail("read mail "+session, nil)
				r.slice.mu.Lock()
				r.slice.looked = nil
				r.slice.mu.Unlock()
				isRead := func() bool {
					r.slice.mu.Lock()
					defer r.slice.mu.Unlock()
					return slices.Contains(r.slice.looked, session)
				}
				began := time.Now()
				for time.Since(began) < time.Minute && !isRead() {
					r.passes(100 * time.Millisecond)
				}
				if took := time.Since(began); row.isFirst {
					require.Less(r, took, 1500*time.Millisecond)
					require.Equal(r, native.AnswerStateWaits, r.answer().State)
				} else {
					require.Greater(r, took, 2*time.Second)
				}
				r.slice.heals()
				r.passes(20 * time.Second)
				r.takesFailures()
			})
		})
	}
}

func TestAWaitIsMeasuredOnceItIsWrittenAndAlsoWhileItCannotBeRead(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.fail("write mail", errNoLeader)
		r.arrives()
		r.failsWith(errNoLeader)
		require.Zero(r, r.marks.Measure().WaitsSince)
		r.slice.heals()
		r.worksAgain()
		require.Equal(r, r.now, r.marks.Measure().WaitsSince)
		r.slice.fail("read mail", errNoLeader)
		r.marks.ListChanged(session)
		r.failsWith(errNoLeader)
		require.Equal(r, r.now, r.marks.Measure().WaitsSince)
	})
}

func TestNoWaitIsMeasuredUnderARefusedMark(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.arrives()
		r.works()
		require.Equal(r, r.now, r.marks.Measure().WaitsSince)
		r.lists(session, marks.List{IsStated: true, Owner: "legion", Log: "log-1"})
		r.works()
		require.Equal(r, refused, r.answer())
		require.Equal(r, marks.Measure{Standing: 1, Oldest: now}, r.marks.Measure())
	})
}

func TestAMarkIsRefusedForAListOfThePresentLogAlone(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.list.Owner, r.slice.list.Log = "legion", "log-0"
		r.marks.ListChanged(session)
		r.works()
		require.Equal(r, r.waits(first), r.answer())
	})
}

func TestMarksThatWakeAgainAndAgainLeaveNoOtherOut(t *testing.T) {
	t.Parallel()
	for name, comes := range map[string]func(r *rig){
		"a change":        func(r *rig) { r.marks.MarkChanged(owner, session) },
		"a slice's start": func(r *rig) { r.marks.Started() },
		"a change, while the background hangs": func(r *rig) {
			r.slice.hang("read mail ses_hangs")
			r.marks.Started()
			r.passes(100 * time.Millisecond)
			r.stores(mailOf(session), nil)
			r.marks.MarkChanged(owner, session)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.has("ses_hangs", 7)
				r.sets("ses_hangs", first)
				stop := r.keepsWaking(40, time.Millisecond)
				r.set(first)
				r.passes(100 * time.Millisecond)
				require.Equal(r, r.none(first, 7), r.answer())
				r.stores(mailOf(session), nil)
				comes(r)
				r.passes(100 * time.Millisecond)
				require.NotNil(r, r.answer())
				r.slice.heals()
				stop()
				r.passes(6 * time.Second)
			})
		})
	}
}

// TestOneMarkThroughAllThatCanHappenToIt runs the marks and their watch as fan-out does, beside marks that a busy topic
// wakes without end. All of it ends before the first comparison, which could hide a step that nothing else did.
func TestOneMarkThroughAllThatCanHappenToIt(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		began, errFull := time.Now(), errors.New("maximum bytes exceeded")
		watch := watched(r.T, storeNews{r.store}, r.slice)
		watch.Attach(r.marks, ownsAll)
		stop := r.keepsWaking(40, 50*time.Millisecond)
		r.store.put(session, r.mark(first))
		r.passes(marks.AskEvery + time.Second)
		require.Equal(r, r.none(first, 7), r.answer())

		r.store.fail("end", errFull)
		r.lists(session, marks.List{IsEnded: true, Log: "log-1"})
		r.passes(time.Second)
		since := r.now
		require.Equal(r, r.waits(first), r.answer(), "the end that finds no room hides no wake")
		r.failsWith(errFull)
		require.Equal(r, marks.Measure{Standing: 41, Oldest: now, WaitsSince: since}, r.marks.Measure())

		r.goesOn(time.Hour)
		r.stores(mailOf(session), r.encoded(r.none(first, 7)))
		r.passes(2 * time.Second)
		require.Equal(r, native.AnswerStateWaits, r.answer().State, "the servers had lost it")
		require.Equal(r, since, r.answer().Since)
		require.Equal(r, since, r.marks.Measure().WaitsSince)
		r.failsWith(errFull)

		r.store.heals()
		r.passes(2 * time.Second)
		require.Equal(r, native.MarkEndSession, r.standing().Reason)
		require.Nil(r, r.answer())
		require.Equal(r, marks.Measure{Standing: 40, Oldest: now}, r.marks.Measure())
		_ = r.takesFailures()

		r.lists(session, marks.List{IsStated: true, Owner: owner, Log: "log-1"})
		r.store.put(session, r.mark(second))
		r.passes(marks.AskEvery + time.Second)
		require.Equal(r, r.none(second, 7), r.answer())
		require.Equal(r, marks.Measure{Standing: 41, Oldest: now}, r.marks.Measure(), "it inherits no wait")

		stop()
		watch.Detach(r.marks)
		r.takesOver()
		r.has(session, 8)
		watch.Attach(r.marks, ownsAll)
		r.marks.Started()
		r.passes(time.Second)
		require.Equal(r, r.waits(second), r.answer(), "the next owner of the slice finds the copy")
		require.Empty(r, r.takesFailures())
		require.Less(r, time.Since(began), marks.CompareEvery)
	})
}

func TestTheEndOfTheListEndsTheMark(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		isMove bool
		reason string
	}{
		"the session's own": {false, native.MarkEndSession},
		"a move back":       {true, native.MarkEndMoved},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				r.slice.list = marks.List{IsEnded: true, Owner: owner, Log: "log-1", IsMove: row.isMove}
				r.slice.last = r.slice.list
				r.store.fail("end", errors.New("the store is full"))
				r.marks.ListChanged(session)
				r.failsWith(r.store.fails["end"])
				r.store.heals()
				r.worksAgain()
				require.Equal(r, native.MarkStateEnded, r.standing().State)
				require.Equal(r, row.reason, r.standing().Reason)
				require.Nil(r, r.answer())
			})
		})
	}
}

func TestAnEndThatIsNoLongerTheLastEntryEndsNothing(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.list = marks.List{IsEnded: true, Owner: owner, Log: "log-1"}
		r.marks.ListChanged(session)
		r.works()
		require.Equal(r, native.MarkStateStands, r.standing().State)
	})
}

func TestTheEndOfAnEarlierAgentThatARestoredLogBringsBackEndsNothing(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.list = marks.List{IsEnded: true, Owner: owner, Log: "log-1"}
		r.slice.last, r.slice.end.Log = r.slice.list, "log-2"
		r.marks.ListChanged(session)
		r.works()
		require.Equal(r, native.MarkStateStands, r.standing().State, "the slice still knows the log from before the restore")
	})
}

func TestAMarkThatCannotBeReadWakesUnderTheIDOfItsAnswer(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(*rig){
		"by the server": func(r *rig) { r.store.unreadable = true },
		"by this release": func(r *rig) {
			r.store.values[marks.Name{Owner: owner, Session: session}] = markstore.Value{Data: json.RawMessage(`{"state":"later"}`), Revision: 99}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				spoil(r)
				r.marks.MarkChanged(owner, session)
				synctest.Wait()
				told := r.takesFailures()
				require.Len(r, told, 1)
				require.ErrorIs(r, told[0], bus.ErrUnreadableSubject)
				require.ErrorContains(r, told[0], "the mark of "+session+" under "+owner)
				require.Equal(r, r.waits(first), r.answer())
				require.Equal(r, marks.Measure{WaitsSince: r.now}, r.marks.Measure(), "its agent may be frozen")

				r.store.unreadable = false
				r.store.put(session, r.mark(first))
				r.next(second)
				require.Equal(r, r.none(second, 7), r.answer())
				require.Equal(r, marks.Measure{Standing: 1, Oldest: now}, r.marks.Measure())
			})
		})
	}
}

func TestAListThatChangesWhileItsRecordIsReadIsReadAgain(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.then(func(call string) {
			if call == "record" && !r.slice.record.IsUnfinished {
				r.slice.record.IsUnfinished = true
				r.marks.ListChanged(session)
			}
		})
		r.marks.ListChanged(session)
		r.works()
		require.Equal(r, r.waits(first), r.answer())
	})
}

func TestAMarkThatIsSetWhileTheLastOneIsClearedAwayIsAnswered(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		isSet := false
		r.slice.then(func(call string) {
			if call == "write mail" && !isSet {
				isSet = true
				r.set(second)
			}
		})
		r.ends()
		r.works()
		require.Equal(r, r.none(second, 7), r.answer())
	})
}

type lockedSlice struct {
	*fakeSlice
	asks func()
}

func (s *lockedSlice) Stores() marks.Stores { s.asks(); return s.fakeSlice.Stores() }
func (s *lockedSlice) Newest(session string) (uint64, bool) {
	s.asks()
	return s.fakeSlice.Newest(session)
}
func (s *lockedSlice) List(session string) marks.List { s.asks(); return s.fakeSlice.List(session) }
func (s *lockedSlice) Passed(session string, end marks.Position) bool {
	s.asks()
	return s.fakeSlice.Passed(session, end)
}

func TestTheSliceIsAskedUnderNoLock(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.stops()
	var under *marks.Marks
	var asked atomic.Int64
	slice := &lockedSlice{fakeSlice: r.slice, asks: func() {
		isFree := make(chan struct{})
		go func() { under.Measure(); close(isFree) }()
		select {
		case <-isFree:
		case <-time.After(5 * time.Second):
			t.Error("the marks ask the slice under their own lock")
		}
		asked.Add(1)
	}}
	under = marks.New(slice, slice, r.store, nil, time.Now)
	under.CompareEvery = 10 * time.Millisecond
	go under.Run(t.Context(), func(err error) { t.Error(err) })
	r.slice.passed = 9
	under.Started()
	r.store.put(session, r.mark(first))
	under.MarkChanged(owner, session)
	testwait.Eventually(t, "the mark waits for the slice", func() bool { return under.Measure().Standing == 1 })
	testwait.Eventually(t, "a slice that has read further is asked again", func() bool {
		before := asked.Load()
		under.Progressed()
		time.Sleep(10 * time.Millisecond)
		return asked.Load() > before
	})
}
