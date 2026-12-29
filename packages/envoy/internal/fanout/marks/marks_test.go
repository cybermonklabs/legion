package marks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	rules "github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

func TestAMarkIsAnsweredWithTheNewestCopyTheStoresAndTheProjects(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.set(first)
		r.works()
		require.Equal(r, r.none(first, 7), r.answer())
		r.shows(first, "INFRA")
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

func TestAWakeGoesBeforeEveryOtherMarkThatIsDue(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.then(func(call string) {
			if call == "read mail" {
				time.Sleep(time.Second)
			}
		})
		for n := range 100 {
			r.marks.MarkChanged(owner, fmt.Sprintf("ses_%d", n))
		}
		r.passes(500 * time.Millisecond)
		r.arrives()
		r.passes(1600 * time.Millisecond)
		r.works()
		require.Equal(r, r.waits(first), r.answer())
		require.Less(r, len(r.slice.looked), 30)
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
	for _, call := range []string{"read mail", "read projects", "log end", "record", "moves", "write mail", "write projects"} {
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
		"first held":   {(*rig).arrives, func(r *rig) bool { return r.answer().State == native.AnswerStateWaits }},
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
	for _, call := range []string{"read mail", "log end", "record", "moves", "read projects", "write projects", "write mail"} {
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

func TestAnAnswerToAnEarlierMarkIsReplaced(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.goesOn(time.Hour)
		r.arrives()
		r.works()
		require.Equal(r, r.now, r.marks.Measure().WaitsSince)
		r.slice.record.Place.Number, r.slice.passed, r.slice.end.Number = 8, 10, 11
		r.set(second)
		r.works()
		require.Equal(r, r.waits(first), r.answer())
		require.Zero(r, r.marks.Measure().WaitsSince, "nothing is said of the new mark yet")
		r.slice.passed = 11
		r.marks.Progressed()
		r.works()
		require.Equal(r, r.none(second, 8), r.answer())
		r.shows(second, "INFRA")
	})
}

func TestTheProjectsFollowTheListForAsLongAsTheMarkStands(t *testing.T) {
	t.Parallel()
	for state, reaches := range map[string]func(*rig){
		"nothing waits": func(*rig) {},
		"mail waits":    func(r *rig) { r.arrives(); r.works() },
	} {
		for name, row := range map[string]struct {
			change   func(*fakeSlice)
			projects []string
			answer   func(*rig) *native.Answer
		}{
			"the session loses a project": {func(s *fakeSlice) { s.list.Projects = []string{"LAB"} }, []string{"LAB"}, (*rig).answer},
			"the session has none":        {func(s *fakeSlice) { s.list.Projects = []string{} }, []string{}, (*rig).answer},
			"another owner":               {func(s *fakeSlice) { s.list.Owner = "legion" }, nil, func(*rig) *native.Answer { return refused }},
			"a list from another log":     {func(s *fakeSlice) { s.list.Log = "log-0" }, nil, func(r *rig) *native.Answer { return r.waits(first) }},
			"a list that has left the log": {func(s *fakeSlice) { s.list = marks.List{} }, nil,
				func(r *rig) *native.Answer { return r.waits(first) }},
		} {
			t.Run(state+", "+name, func(t *testing.T) {
				t.Parallel()
				bubble(t, func(r *rig) {
					r.frozen()
					reaches(r)
					want := row.answer(r)
					row.change(r.slice)
					r.passes(marks.CompareEvery)
					r.works()
					require.Equal(r, want, r.answer())
					if row.projects == nil {
						require.Nil(r, r.projects())
					} else {
						r.shows(first, row.projects...)
					}
				})
			})
		}
	}
}

func TestAMarkUnderAWrongOwnerHasNoProjects(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.list.Owner = "legion"
		r.set(first)
		r.works()
		require.Equal(r, refused, r.answer())
		require.Nil(r, r.projects())

		late, err := native.EncodeProjects(native.Projects{ID: first, Projects: []string{"INFRA"}})
		require.NoError(r, err)
		r.stores(projectsOf(session), late)
		r.passes(marks.JudgedAnewAfter * marks.CompareEvery)
		r.works()
		require.Nil(r, r.projects(), "a former owner of the slice wrote them late")
		require.Equal(r, refused, r.answer())
	})
}

func TestARefusedMarkHasNoProjectsAlsoOnceItsOwnerHasTheSession(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.list.Owner = "legion"
		r.set(first)
		r.works()
		r.slice.list.Owner = owner
		r.marks.ListChanged(session)
		r.works()
		require.Equal(r, refused, r.answer())
		require.Nil(r, r.projects())
	})
}

func TestProjectsThatAreNotThoseOfTheListAreFound(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		within time.Duration
		comes  func(*rig)
	}{
		"a write whose answer is lost": {time.Second, func(r *rig) {
			r.slice.landsUnheard = true
			r.slice.states(marks.List{IsStated: true, Owner: owner, Projects: []string{"ALPHA", "INFRA"}, Log: "log-1"})
			r.marks.ListChanged(session)
			r.failsWith(context.DeadlineExceeded)
			r.slice.landsUnheard = false
			r.slice.states(marks.List{IsStated: true, Owner: owner, Projects: []string{"INFRA"}, Log: "log-1"})
			r.marks.ListChanged(session)
		}},
		"a late write of a former owner": {marks.JudgedAnewAfter * marks.CompareEvery, func(r *rig) {
			late, err := native.EncodeProjects(native.Projects{ID: first, Projects: []string{"ALPHA", "INFRA"}})
			require.NoError(r, err)
			r.stores(projectsOf(session), late)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				row.comes(r)
				r.passes(row.within)
				r.works()
				r.shows(first, "INFRA")
			})
		})
	}
}

func TestNoFailureOfTheProjectsHoldsBackAWake(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"read projects", "write projects"} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				r.slice.fail(call, errNoLeader)
				r.slice.list.Projects = []string{"LAB"}
				r.marks.ListChanged(session)
				r.failsWith(errNoLeader)
				r.arrives()
				r.failsWith(errNoLeader)
				require.Equal(r, r.waits(first), r.answer())
				r.slice.heals()
				r.worksAgain()
				r.shows(first, "LAB")
			})
		})
	}
}

func TestInSilenceOnlyTheProjectsOfTheSlicesOwnAnswerFollowTheList(t *testing.T) {
	t.Parallel()
	for id, want := range map[string][]string{first: {"LAB"}, second: {"INFRA"}} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				r.silent()
				shown, err := native.EncodeProjects(native.Projects{ID: id, Projects: []string{"INFRA"}})
				require.NoError(r, err)
				r.stores(projectsOf(session), shown)
				r.slice.list.Projects = []string{"LAB"}
				r.marks.ListChanged(session)
				r.works()
				r.shows(id, want...)
			})
		})
	}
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
		require.Equal(r, map[key]int{mailOf(session): 1, projectsOf(session): 1}, r.slice.written)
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

func TestInSilenceAnAnswerToAnEarlierMarkSaysNothingOfHowLongMailWaits(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.arrives()
		r.works()
		r.goesOn(3 * time.Hour)
		r.slice.record.Place.Number, r.slice.passed = 8, 9
		r.set(second)
		r.works()
		require.Zero(r, r.marks.Measure().WaitsSince)
		r.silent()
		r.slice.passed = 10
		r.marks.Progressed()
		r.works()
		require.Zero(r, r.marks.Measure().WaitsSince)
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
		r.passes(time.Second)
		r.failsWith(context.DeadlineExceeded)
		r.worksAgain()
		require.Equal(r, r.none(first, 7), r.answer())
		r.shows(first, "INFRA")
		r.goesOn(time.Minute)
		r.arrives()
		r.failsWith(context.DeadlineExceeded)
		since := r.now
		r.goesOn(time.Minute)
		r.worksAgain()
		require.Equal(r, since, r.answer().Since)
		require.Equal(r, map[key]int{mailOf(session): 2, projectsOf(session): 1}, r.slice.written, "one message for each change")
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

func TestEachMarkIsJudgedAnewEveryTenMinutesAndReadNoOtherTime(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		for range marks.JudgedAnewAfter {
			r.hearsWhatIsAnswered()
			r.compares()
		}
		for _, call := range []string{"read mail", "read projects", "record", "moves"} {
			require.Equal(r, 1, r.slice.count(call), call)
		}
		require.Equal(r, 1, r.store.count("read"))
		require.Empty(r, r.slice.written)
		r.slice.record.IsUnfinished = true
		r.passes(marks.JudgedAnewAfter * marks.CompareEvery)
		r.works()
		require.Equal(r, r.waits(first), r.answer(), "of a mailbox that is unfinished again no event tells")
	})
}

func TestTheMarksAreJudgedAnewSpreadOverTheMinutes(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		for n := range 1000 {
			r.sets(fmt.Sprintf("ses_%d", n), first)
		}
		r.works()
		for range marks.JudgedAnewAfter {
			r.forgets()
			r.compares()
			require.InDelta(r, 1000/marks.JudgedAnewAfter, r.slice.count("record"), 40)
		}
	})
}

func TestACopyThatIsComparedAlreadyReadsTheMarkAndItsOwnKeysAlone(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.marks.NewestRose(session)
		r.works()
		require.Equal(r, 1, r.slice.count("read mail"))
		require.Equal(r, 1, r.slice.count("read projects"))
		require.Equal(r, 2, r.slice.total())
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
		require.Nil(r, r.projects())
		for at, value := range left {
			r.stores(at, value.Data)
		}
		r.hearsWhatIsAnswered()
		r.works()
		require.Nil(r, r.answer(), "a former owner of the slice wrote it late")
		require.Nil(r, r.projects())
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

func TestAnEndedOrMissingMarkTakesItsAnswerAndProjectsAlong(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*rig){
		"ended": (*rig).ends,
		"missing": func(r *rig) {
			delete(r.store.values, marks.Name{Owner: owner, Session: session})
			r.marks.MarkChanged(owner, session)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				end(r)
				r.works()
				require.Nil(r, r.answer())
				require.Nil(r, r.projects())
				require.Zero(r, r.marks.Measure())
			})
		})
	}
}

func TestProjectsAreWrittenBeforeTheAnswerAndRemovedBeforeIt(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.fail("write projects", context.DeadlineExceeded)
		r.set(first)
		r.failsWith(context.DeadlineExceeded)
		require.Nil(r, r.answer(), "no agent is frozen before its projects are shown")
		r.slice.heals()
		r.worksAgain()
		require.Equal(r, r.none(first, 7), r.answer())

		r.slice.fail("write projects", context.DeadlineExceeded)
		r.ends()
		r.failsWith(context.DeadlineExceeded)
		require.NotNil(r, r.answer())
		r.slice.heals()
		r.worksAgain()
		require.Nil(r, r.answer())
		require.Nil(r, r.projects())
	})
}

func TestTheNextOwnerOfTheSliceRemovesProjectsThatNeverGotTheirAnswer(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.fail("write mail", context.DeadlineExceeded)
		r.set(first)
		r.failsWith(context.DeadlineExceeded)
		require.NotNil(r, r.projects())

		r.slice.heals()
		delete(r.store.values, name{Owner: owner, Session: session})
		r.takesOver()
		r.hearsWhatIsAnswered()
		r.marks.Started()
		r.works()
		require.Nil(r, r.projects())
	})
}

func TestAFormerOwnerOfTheSliceLeavesTheProjectsOfANewerMark(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ before, judges func(*rig) }{
		"judging a mark that ended": {(*rig).frozen, (*rig).ends},
		"judging a mark that stood": {func(*rig) {}, func(r *rig) { r.set(first) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				row.before(r)
				newer, err := native.EncodeProjects(native.Projects{ID: second, Projects: []string{"INFRA", "LAB"}})
				require.NoError(r, err)
				isWritten := false
				r.store.then(func(call string) {
					if call == "read" && !isWritten {
						isWritten = true
						r.store.put(session, r.mark(second))
						r.stores(projectsOf(session), newer)
					}
				})
				row.judges(r)
				r.failsWith(markstore.ErrChanged)
				r.shows(second, "INFRA", "LAB")
			})
		})
	}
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
				r.works()
				require.Equal(r, r.waits(first), r.answer())
				require.Equal(r, marks.Measure{WaitsSince: r.now}, r.marks.Measure(), "its agent may be frozen")

				r.store.unreadable = false
				r.set(second)
				r.works()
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
		delete(r.store.values, name{Owner: owner, Session: session})
		r.marks.MarkChanged(owner, session)
		r.works()
		require.Equal(r, r.none(second, 7), r.answer())
	})
}

// lockedSlice asks the marks for something in each method that answers from memory, as a slice does that holds its own
// lock while it calls them.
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
	under = marks.New(slice, slice, r.store, time.Now)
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
