package marks_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
)

const (
	own   = "11111111111111111111111111111111"
	older = "22222222222222222222222222222222"
	here  = "identity-a"
)

var (
	noon    = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	nothing = marks.Found{}
	later   = marks.Found{Data: []byte(`{"state":"later"}`), Revision: 9}
)

func markOf(t *testing.T, state, id string) marks.Found {
	t.Helper()
	mark := native.Mark{State: state, ID: id, At: noon, Host: "host", Title: "title"}
	if state == native.MarkStateEnded {
		mark.Reason = native.MarkEndSession
		if id == native.UndecodableMarkID {
			mark.Reason = native.MarkEndOperator
		}
	}
	data, err := native.EncodeMark(mark)
	require.NoError(t, err)
	return marks.Found{Data: data, Revision: 7}
}

func endedAs(t *testing.T, reason, id string) marks.Found {
	t.Helper()
	data, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: id, At: noon, Host: "host", Title: "title", Reason: reason})
	require.NoError(t, err)
	return marks.Found{Data: data, Revision: 7}
}

func reports(agent marks.Agent) marks.Agent { return agent.ReportBack(agent.ReportID) }

func asking(t *testing.T, agent, got marks.Agent) marks.Agent {
	t.Helper()
	require.NotEmpty(t, got.ReportID, "its start asks for a report")
	require.NotEqual(t, agent.ReportID, got.ReportID, "no report to an earlier question counts")
	agent.ReportID = got.ReportID
	return agent
}

func answerOf(t *testing.T, state, id string, revision uint64) marks.Found {
	t.Helper()
	answer := native.Answer{ID: id, State: state}
	switch state {
	case native.AnswerStateNone:
		answer.UpTo = &native.MailCopy{Copy: 7, Stores: own}
	case native.AnswerStateWaits:
		answer.Since = noon
	case native.AnswerStateRefused:
		answer.Reason = native.AnswerRefusalNotOwner
	}
	data, err := native.EncodeAnswer(answer)
	require.NoError(t, err)
	return marks.Found{Data: data, Revision: revision}
}

func TestTheOwnerJudgesItsMarkByItsRecord(t *testing.T) {
	t.Parallel()
	stands, ended := markOf(t, native.MarkStateStands, own), markOf(t, native.MarkStateEnded, own)
	otherStands, otherEnded, byAnother := markOf(t, native.MarkStateStands, older), endedAs(t, native.MarkEndResumed, older), markOf(t, native.MarkStateEnded, older)
	written := byAnother
	written.Expires = true
	type row struct {
		name  string
		found marks.Found
		want  marks.Act
	}
	expect := func(record marks.Agent, rows ...row) {
		for _, r := range rows {
			require.Equal(t, r.want, record.JudgeMark(here, r.found, nil), "%s agent, %s", record.State, r.name)
		}
	}
	atRest, over := marks.Agent{}, marks.Agent{MarkID: own, MarkStore: here, IsMarkOver: true, MayHaveAnswers: true}
	for act, working := range map[marks.Act]marks.Agent{marks.ActNone: atRest, marks.ActClear: over} {
		expect(working,
			row{"no mark", nothing, act},
			row{"a mark that it does not name", otherStands, marks.ActAdopt},
			row{"a mark that cannot be decoded", later, marks.ActAdopt},
			row{"an older end", otherEnded, act},
			row{"an end by somebody else of a mark that it does not name", byAnother, marks.ActAnswer},
			row{"such an end that the owner has written again", written, act})
	}
	expect(atRest, row{"somebody else has ended a mark that it has forgotten", ended, marks.ActAnswer})
	expect(over, row{"the owner has ended its last mark", endedAs(t, native.MarkEndResumed, own), marks.ActClear},
		row{"somebody else has", ended, marks.ActAnswer})
	expect(atRest, row{"its last mark stands", stands, marks.ActAdopt})
	expect(over, row{"its last mark stands", stands, marks.ActEnd})
	expect(over.Delete(), row{"its last mark stands", stands, marks.ActEnd})
	for _, deleted := range []marks.Agent{atRest.Delete(), over.Delete()} {
		for _, found := range []marks.Found{otherStands, later} {
			expect(deleted, row{"a mark that it does not name", found, marks.ActAdopt})
			adopts := deleted.Adopts(found)
			require.Empty(t, adopts.ReportID, "one that is deleted gives no report")
			require.False(t, adopts.IsAtRest())
			expect(adopts, row{"that mark, once it is noted", found, marks.ActEnd})
		}
	}
	for _, by := range []string{"", native.MarkEndOperator} {
		expect(marks.Agent{State: marks.AgentRunning, MarkID: own, MarkStore: here, MarkEndedAs: by},
			row{"no mark", nothing, marks.ActLookAgain},
			row{"its mark stands", stands, marks.ActEnd},
			row{"a mark that it does not name", otherStands, marks.ActAdopt},
			row{"a mark that cannot be decoded", later, marks.ActAdopt},
			row{"the owner has ended its mark", endedAs(t, native.MarkEndResumed, own), marks.ActEnd},
			row{"somebody else has", ended, marks.ActAnswer},
			row{"an older end", otherEnded, marks.ActEnd})
	}
	expect(marks.Agent{State: marks.AgentSuspending},
		row{"no mark yet", nothing, marks.ActMark},
		row{"an older mark that came back", otherStands, marks.ActMark},
		row{"a mark that cannot be decoded", later, marks.ActMark},
		row{"an older end", otherEnded, marks.ActMark},
		row{"an operator's end that nobody has answered", markOf(t, native.MarkStateEnded, native.UndecodableMarkID), marks.ActEnded})
	for _, state := range []marks.AgentState{marks.AgentSuspending, marks.AgentSuspended, marks.AgentStarting} {
		again, elsewhere := marks.ActMark, marks.ActMark
		if state == marks.AgentSuspending {
			again, elsewhere = marks.ActLookAgain, marks.ActStart
		}
		expect(marks.Agent{State: state, MarkID: own, MarkStore: here},
			row{"no mark", nothing, again},
			row{"its mark stands", stands, marks.ActNone},
			row{"an older mark that came back", otherStands, again},
			row{"a mark that cannot be decoded", later, again},
			row{"somebody ended its mark", ended, marks.ActEnded},
			row{"an older end", otherEnded, again})
		expect(marks.Agent{State: state, MarkID: own, MarkStore: "the store that was lost"},
			row{"no mark", nothing, elsewhere},
			row{"its mark on a server that is behind", stands, elsewhere},
			row{"somebody ended its mark", ended, marks.ActEnded})
		require.Equal(t, marks.ActNone, marks.Agent{State: state, MarkID: own, MarkStore: here}.JudgeMark("", stands, nil), "nobody could read the identity")
		expect(marks.Agent{State: state, MarkID: own, MarkStore: "the store that was lost", MarkEndedAs: native.MarkEndOperator},
			row{"no mark", nothing, marks.ActNone},
			row{"its mark on a server that is behind", stands, marks.ActNone})
		expect(marks.Agent{State: state, MarkID: own, MarkStore: here, MarkEndedAs: native.MarkEndOperator},
			row{"the end has expired", nothing, marks.ActNone},
			row{"its mark is ended", ended, marks.ActNone},
			row{"an older mark that came back", otherStands, marks.ActNone},
			row{"an older end", otherEnded, marks.ActNone},
			row{"a mark that cannot be decoded", later, marks.ActNone})
	}
}

func TestAnOpenMarkIsOneOfItsOwnersMarksOnceItWasSent(t *testing.T) {
	t.Parallel()
	stands, ended := markOf(t, native.MarkStateStands, own), markOf(t, native.MarkStateEnded, own)
	activeStands, activeEnded := markOf(t, native.MarkStateStands, older), markOf(t, native.MarkStateEnded, older)
	undecodable := markOf(t, native.MarkStateEnded, native.UndecodableMarkID)
	for _, state := range []marks.AgentState{marks.AgentSuspended, marks.AgentStarting} {
		agent := marks.Agent{State: state, MarkID: older, MarkStore: "the store that was lost", OpenID: own, OpenStore: here}
		require.False(t, agent.AllowsComplete(here), "nobody knows that the open mark stands")
		require.True(t, agent.HasOpenMark(here))
		require.False(t, agent.HasOpenMark("another store"))
		require.Equal(t, marks.ActMarked, agent.JudgeMark(here, stands, nil))
		require.Equal(t, marks.ActNone, agent.JudgeMark("", stands, nil), "nobody could read the identity")
		require.Equal(t, marks.ActMark, agent.JudgeMark("another store", stands, nil))
		require.Equal(t, marks.ActMark, agent.JudgeMark(here, nothing, nil))
		for _, end := range []marks.Found{ended, activeEnded, undecodable} {
			require.Equal(t, marks.ActEnded, agent.JudgeMark(here, end, nil))
		}
		beside := agent
		beside.MarkStore = here
		require.Equal(t, marks.ActNone, beside.JudgeMark(here, activeStands, nil), "a look at a server that was behind has opened another one")
		marked, want := agent.Marked(), marks.Agent{State: marks.AgentStarting, MarkID: own, MarkStore: here}
		if state == marks.AgentSuspended {
			want = asking(t, want, marked)
		}
		require.Equal(t, want, marked, "an agent that sleeps is started in the same change")
		require.True(t, beside.AllowsComplete(here))
		require.True(t, marked.AllowsComplete(here))
	}
	first := marks.Agent{State: marks.AgentSuspending, OpenID: own, OpenStore: here, MayHaveAnswers: true}
	none, err := native.EncodeAnswer(native.Answer{ID: own, State: native.AnswerStateNone, UpTo: &native.MailCopy{Copy: 7, Stores: own}})
	require.NoError(t, err)
	for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
		require.Equal(t, marks.ActMarked, first.JudgeAnswer(kind, marks.Found{Data: none, Revision: 3}, nil), "no answer freezes an agent before its mark is in force")
		require.Equal(t, marks.ActKeep, first.Marked().JudgeAnswer(kind, marks.Found{Data: none, Revision: 3}, nil))
	}
	require.Equal(t, marks.ActMarked, first.JudgeMark(here, stands, nil))
	require.Equal(t, marks.ActLookAgain, first.JudgeMark(here, nothing, nil))
	require.Equal(t, marks.ActStart, first.JudgeMark(here, nothing, &nothing), "its mark is written once")
	require.Equal(t, marks.ActStart, first.JudgeMark("another store", nothing, nil))
	require.Equal(t, marks.ActEnded, first.JudgeMark(here, undecodable, nil))
	gaveUp := first.Start()
	require.False(t, gaveUp.IsAtRest(), "its mark can still land")
	require.Equal(t, own, gaveUp.EndID())
	require.False(t, gaveUp.HasOpenMark(here), "nobody writes it again")
	require.Equal(t, marks.ActEnd, gaveUp.JudgeMark(here, nothing, &nothing))
	require.Equal(t, marks.ActAnswer, marks.Agent{}.JudgeMark(here, undecodable, nil), "an agent at rest has no mark that it could end")
	require.Equal(t, marks.ActNone, marks.Agent{OperatorEndedAt: noon}.JudgeMark(here, undecodable, nil), "its owner has answered it")
}

func TestTheOwnersEndGoesUnderTheMarkThatSomebodyElseEnded(t *testing.T) {
	t.Parallel()
	agent := marks.Agent{State: marks.AgentStarting, MarkID: older, MarkStore: here, OpenID: own, OpenStore: here}
	end := native.Mark{State: native.MarkStateEnded, ID: own, Reason: native.MarkEndSession}
	owed := []marks.OwedEnd{{ID: own, As: native.MarkEndSession}}
	require.Equal(t, marks.Agent{State: marks.AgentStarting, MarkID: own, MarkStore: here, MarkEndedAs: native.MarkEndSession, OwedEnds: owed, MayHaveAnswers: true}, agent.Ended(end, "another"))
	end.ID, end.Reason = native.UndecodableMarkID, native.MarkEndOperator
	require.Equal(t, marks.Agent{State: marks.AgentStarting, MarkID: older, MarkStore: here, MarkEndedAs: native.MarkEndOperator, MayHaveAnswers: true}, agent.Ended(end, "another"))
}

func TestAnOperatorsEndCountsBeforeTheAgentHasAMarkAndLeavesADebt(t *testing.T) {
	t.Parallel()
	found := markOf(t, native.MarkStateEnded, native.UndecodableMarkID)
	end, err := native.DecodeMark(found.Data)
	require.NoError(t, err)
	unmarked := marks.Agent{}.Suspend()
	require.Equal(t, marks.ActEnded, unmarked.JudgeMark(here, found, nil), "no first mark goes over it")
	require.Equal(t, marks.Agent{State: marks.AgentSuspending, MarkID: own, MarkEndedAs: native.MarkEndOperator, OperatorEndedAt: noon, MayHaveAnswers: true}, unmarked.Ended(end, own))
	require.Equal(t, marks.ActMark, marks.Agent{State: marks.AgentSuspending, OperatorEndedAt: noon}.JudgeMark(here, found, nil), "one that is answered")
	for name, running := range map[string]marks.Agent{
		"at rest": {}, "owed": {MarkID: own, MarkStore: here}, "over": {MarkID: own, MarkStore: here, IsMarkOver: true, MayHaveAnswers: true},
	} {
		require.Equal(t, marks.ActAnswer, running.JudgeMark(here, found, nil), name)
		answers := running.Ended(end, own)
		require.Equal(t, marks.Agent{MarkID: own, MarkStore: running.MarkStore, MarkEndedAs: native.MarkEndOperator, OperatorEndedAt: noon, MayHaveAnswers: true}, answers, name)
		require.Equal(t, marks.ActEnd, answers.JudgeMark(here, found, nil), name)
	}
}

func TestCompleteMayNameAStoreOnceNoAgentSleepsWithoutAMarkInIt(t *testing.T) {
	t.Parallel()
	for _, state := range []marks.AgentState{marks.AgentSuspending, marks.AgentSuspended, marks.AgentStarting} {
		require.True(t, marks.Agent{State: state, MarkID: own, MarkStore: here}.AllowsComplete(here))
		require.False(t, marks.Agent{State: state, MarkID: own, MarkStore: "the store that was lost"}.AllowsComplete(here))
		require.True(t, marks.Agent{State: state, MarkID: own, MarkStore: "the store that was lost", MarkEndedAs: native.MarkEndOperator}.AllowsComplete(here))
	}
	require.True(t, marks.Agent{}.AllowsComplete(here))
	require.True(t, marks.Agent{}.Suspend().AllowsComplete(here), "a suspend that has no mark yet")
	for store, isAllowed := range map[string]bool{here: true, "the store that was lost": false} {
		require.Equal(t, isAllowed, marks.Agent{State: marks.AgentSuspending, OpenID: own, OpenStore: store}.AllowsComplete(here), "an answer can freeze it on its first mark")
	}
	for _, state := range []marks.AgentState{marks.AgentSuspended, marks.AgentStarting} {
		unmarked := marks.Agent{State: state, MarkID: own, MarkStore: "the store that was lost", UnmarkedIn: here}
		require.True(t, unmarked.AllowsComplete(here))
		require.False(t, unmarked.AllowsComplete("the next store"))
	}
	require.True(t, marks.Agent{MarkID: own, MarkStore: "the store that was lost"}.AllowsComplete(here), "an end that is owed")
}

func TestAnOwedEndIsOverOnceTwoLooksFindNoMarkThatStands(t *testing.T) {
	t.Parallel()
	stands, otherEnded := markOf(t, native.MarkStateStands, own), endedAs(t, native.MarkEndResumed, older)
	owed := marks.Agent{State: marks.AgentRunning, MarkID: own, MarkStore: here}
	require.Equal(t, marks.ActEnd, owed.JudgeMark(here, nothing, &nothing))
	require.Equal(t, marks.ActEnd, owed.JudgeMark(here, endedAs(t, native.MarkEndResumed, own), &nothing))
	require.Equal(t, marks.ActLookAgain, owed.JudgeMark(here, nothing, &otherEnded))
	require.Equal(t, marks.ActEnd, owed.JudgeMark(here, otherEnded, nil), "OwnEnd asks for the answers first")
	require.Equal(t, marks.ActEnd, owed.JudgeMark(here, stands, &nothing))
}

func TestAnAgentIsAtRestOnceItRunsAndIsOwedNoEnd(t *testing.T) {
	t.Parallel()
	working := marks.Agent{}
	require.True(t, working.IsAtRest())
	suspending := working.Suspend()
	require.Equal(t, marks.Agent{State: marks.AgentSuspending}, suspending)
	suspending.MarkID, suspending.MarkStore = own, here

	gaveUp := suspending.Start()
	require.Equal(t, marks.Agent{State: marks.AgentRunning, MarkID: own, MarkStore: here}, gaveUp)
	require.False(t, gaveUp.IsAtRest())

	suspended := suspending
	suspended.State = marks.AgentSuspended
	require.Equal(t, suspended, suspended.Suspend(), "one suspend goes on")
	require.Equal(t, suspended, reports(suspended), "a call from before the freeze is no start")
	starting := suspended.Start()
	require.Equal(t, asking(t, marks.Agent{State: marks.AgentStarting, MarkID: own, MarkStore: here}, starting), starting)
	require.Equal(t, starting, starting.Start())
	require.Equal(t, starting, starting.Suspend(), "an agent that has not reported back cannot be frozen")
	require.Equal(t, starting, starting.ReportBack(""), "a report to no question")
	require.Equal(t, starting, starting.ReportBack(suspended.Start().ReportID), "one to another start")
	back := reports(starting)
	require.Equal(t, marks.Agent{MarkID: own, MarkStore: here, MayHaveAnswers: true}, back)
	require.False(t, back.IsAtRest())
	require.Equal(t, back, back.Suspend().Start(), "the end of the last mark stays owed")
	require.Equal(t, back, back.Suspend(), "no suspend begins while an end is owed")

	back.MarkEndedAs = native.MarkEndOperator
	require.False(t, back.IsAtRest(), "the end of another is not the owner's own")
	require.Equal(t, back, back.Suspend())
	require.Equal(t, back, back.Rest(), "the owner's own end is not stored yet")
	back.IsMarkOver = true
	require.False(t, back.IsAtRest(), "an answer can be left")
	require.Equal(t, back, back.Suspend())
	require.Equal(t, back, back.Rest(), "nobody has asked whether one is")
	asks := back.AsksRest()
	require.NotEmpty(t, asks.RestID)
	require.Equal(t, asks, asks.AsksRest(), "it is asked once")
	require.Equal(t, back, asks.Hears(), "an answer was found")
	require.NotEqual(t, asks.RestID, asks.Hears().AsksRest().RestID)
	require.Equal(t, marks.Agent{}, asks.Rest())
	require.Equal(t, marks.Agent{State: marks.AgentSuspending}, asks.Rest().Suspend(), "the next suspend has no mark yet")
	require.Equal(t, marks.Agent{IsDeleted: true}, asks.Delete().Rest())
	for _, agent := range []marks.Agent{suspending, suspended, starting} {
		agent.IsMarkOver = true
		require.False(t, agent.IsAtRest(), "%s", agent.State)
	}
}

func TestAnAnswerThatNamesNoMarkKeepsAnAgentFromRest(t *testing.T) {
	t.Parallel()
	left := marks.Agent{}.Suspend().Start().Owes("", false)
	require.False(t, left.IsAtRest())
	require.Equal(t, left, left.Suspend())
	require.True(t, left.AllowsComplete(here))
	require.Empty(t, left.EndID(), "no end takes such an answer away")
	for _, found := range []marks.Found{nothing, endedAs(t, native.MarkEndResumed, older)} {
		require.Equal(t, marks.ActClear, left.JudgeMark(here, found, nil))
	}
	require.Equal(t, marks.ActAdopt, left.JudgeMark(here, markOf(t, native.MarkStateStands, older), nil))
	require.Equal(t, marks.Agent{MarkID: older, MayHaveAnswers: true}, left.Owes(older, true), "the end of that mark is in the store")
	unknown := left.Owes(older, false)
	require.Equal(t, asking(t, marks.Agent{FoundID: older, MayHaveAnswers: true}, unknown), unknown, "the agent can sleep under it")
	deleted := left.Delete().Owes(older, false)
	require.Equal(t, marks.Agent{MarkID: older, MayHaveAnswers: true, IsDeleted: true}, deleted, "one that is deleted gives no report")
	require.Equal(t, marks.Agent{MarkID: older, MarkEndedAs: native.MarkEndOperator, OperatorEndedAt: noon, MayHaveAnswers: true},
		left.Ended(native.Mark{ID: older, Reason: native.MarkEndOperator, At: noon}, own))
	require.Equal(t, marks.Agent{IsDeleted: true}, left.Delete().AsksRest().Rest())
}

func TestAMarkThatTheRecordDoesNotNameEndsOnceItsAgentHasReportedBack(t *testing.T) {
	t.Parallel()
	stands, ownEnded := markOf(t, native.MarkStateStands, older), endedAs(t, native.MarkEndResumed, own)
	over := marks.Agent{MarkID: own, MarkStore: here, IsMarkOver: true, MayHaveAnswers: true, OperatorEndedAt: noon}
	for name, row := range map[string]struct {
		record marks.Agent
		endID  string
	}{
		"at rest":                       {marks.Agent{OperatorEndedAt: noon}, older},
		"its last mark is over":         {over, own},
		"the end of its mark is owed":   {marks.Agent{MarkID: own, MarkStore: here, MayHaveAnswers: true}, own},
		"an answer without a name left": {marks.Agent{}.Owes("", false), older},
	} {
		adopts := row.record.Adopts(stands)
		want := row.record
		want.FoundID, want.MayHaveAnswers = older, true
		require.Equal(t, asking(t, want, adopts), adopts, name)
		require.False(t, adopts.IsAtRest(), name)
		require.Equal(t, adopts, adopts.Suspend(), name)
		require.Equal(t, row.endID, adopts.EndID(), "%s: the end that an answer waits for goes first", name)
		for _, found := range []marks.Found{stands, nothing, ownEnded, markOf(t, native.MarkStateStands, own)} {
			if act := adopts.JudgeMark(here, found, &found); act != marks.ActAdopt {
				require.Equal(t, marks.ActNone, act, "%s: the agent can sleep under it, whatever a look finds", name)
			}
		}
		require.Contains(t, []marks.Act{marks.ActNone, marks.ActAdopt}, adopts.JudgeMark(here, later, nil), name)
		require.Equal(t, []marks.Agent{adopts, adopts}, []marks.Agent{adopts.Owes(older, true), adopts.Rest()}, "%s: nor what an answer says", name)

		back := reports(adopts)
		require.Equal(t, marks.ActEnd, back.JudgeMark(here, stands, nil), name)
		require.Equal(t, row.endID, back.OwnEnd(stands, nil, nil, false).ID, "%s: under the id that an answer can wait for", name)
		require.Equal(t, marks.ActLookAgain, back.JudgeMark(here, nothing, nil), "%s: one look proves no end", name)
		require.Equal(t, marks.ActEnd, back.JudgeMark(here, ownEnded, nil), "%s: the server that showed it was behind", name)
		require.Equal(t, back, back.Rest(), name)
		ended := back.Over(row.endID, native.MarkEndResumed)
		require.Empty(t, ended.FoundID, name)
		require.Equal(t, row.endID, ended.EndID(), name)
		require.True(t, ended.IsMarkOver, name)
		require.False(t, ended.IsAtRest(), "%s: an answer to it can be left", name)

		asleep := adopts.FoundSuspended()
		require.Equal(t, marks.AgentStarting, asleep.State, name)
		require.Equal(t, marks.ActMark, asleep.JudgeMark(here, nothing, nil), "%s: it sleeps after all, and its mark is lost", name)
		require.Equal(t, asleep, asleep.ReportBack(adopts.ReportID), "%s: a report from before that start", name)
		require.Equal(t, marks.ActEnd, adopts.Delete().JudgeMark(here, stands, nil), name)
	}
	beside := marks.Agent{MarkID: own, OpenID: older, OpenStore: here, MayHaveAnswers: true}
	require.Equal(t, marks.ActEnd, beside.JudgeMark(here, stands, nil), "the open one stands, and an answer can wait for the end of the other")
	require.Equal(t, marks.Agent{MarkID: older, OpenID: own, IsMarkOver: true, MayHaveAnswers: true}, beside.Owes(older, true).Over(older, native.MarkEndResumed), "an answer to the other can be left")
	require.Equal(t, marks.Agent{MarkID: own, OpenID: older, IsMarkOver: true, MayHaveAnswers: true}, beside.Over(own, native.MarkEndResumed))
	require.Equal(t, marks.Agent{MarkID: older, OpenID: own, MayHaveAnswers: true}, beside.Over(own, native.MarkEndResumed).Owes(older, false), "its end needs no report")
	unknown := marks.Agent{}.Adopts(later)
	require.Equal(t, marks.ActNone, unknown.JudgeMark(here, later, nil))
	require.Equal(t, marks.ActEnd, reports(unknown).JudgeMark(here, later, nil), "a mark that nobody can decode")
	another := later
	another.Revision++
	require.Equal(t, marks.ActAdopt, reports(unknown).JudgeMark(here, another, nil), "another one, which has no name either")
	require.Empty(t, unknown.EndID(), "its end gets an id of its own")
	require.Equal(t, marks.ActAdopt, reports(unknown).JudgeMark(here, stands, nil), "another mark waits for a report of its own")
	require.Equal(t, marks.ActAdopt, reports(over.Adopts(markOf(t, native.MarkStateStands, "33333333333333333333333333333333"))).JudgeMark(here, stands, nil))
}

// No writer of this module makes such a mark. Each of them has the same id, so only its number tells it from another one.
func TestAMarkUnderTheReservedIDIsAdoptedOnce(t *testing.T) {
	t.Parallel()
	stands := markOf(t, native.MarkStateStands, native.UndecodableMarkID)
	another := stands
	another.Revision++
	for name, row := range map[string]struct {
		record  marks.Agent
		adopted marks.Act
		ending  marks.Ending
	}{
		"it runs":                             {marks.Agent{}, marks.ActNone, marks.Ending{Step: marks.EndGoes, ID: native.UndecodableMarkID, Reason: native.MarkEndResumed}},
		"it runs, and owes the end of a mark": {marks.Agent{MarkID: own, MarkStore: here, MayHaveAnswers: true}, marks.ActNone, marks.Ending{Step: marks.EndGoes, ID: own, Reason: native.MarkEndResumed}},
		"it is deleted":                       {marks.Agent{}.Delete(), marks.ActEnd, marks.Ending{Step: marks.EndGoes, ID: native.UndecodableMarkID, Reason: native.MarkEndDeleted}},
	} {
		require.Equal(t, marks.ActAdopt, row.record.JudgeMark(here, stands, nil), name)
		adopts := row.record.Adopts(stands)
		require.Equal(t, row.adopted, adopts.JudgeMark(here, stands, nil), "%s: the record has it now", name)
		back := reports(adopts)
		require.Equal(t, marks.ActEnd, back.JudgeMark(here, stands, nil), name)
		require.Equal(t, marks.ActAdopt, back.JudgeMark(here, another, nil), "%s: another one under that id", name)
		require.Equal(t, row.ending, back.OwnEnd(stands, nil, nil, false), name)
		require.True(t, back.Over(row.ending.ID, row.ending.Reason).IsOver(), name)
	}
}

func TestAnAgentThatSleepsAgainstItsRecordIsStarted(t *testing.T) {
	t.Parallel()
	const free = marks.ActNone
	stands, ended, older := markOf(t, native.MarkStateStands, own), markOf(t, native.MarkStateEnded, own), markOf(t, native.MarkStateEnded, older)
	resumed := endedAs(t, native.MarkEndResumed, own)
	given := marks.Agent{State: marks.AgentSuspending, MarkID: own, MarkStore: here, SuspendedAt: noon}
	opened := marks.Agent{State: marks.AgentSuspending, OpenID: own, OpenStore: here, SuspendedAt: noon}
	closed := given.Ended(native.Mark{ID: own, Reason: native.MarkEndSession}, "").Start()
	starts := marks.Agent{State: marks.AgentStarting, MayHaveAnswers: true}
	with := func(agent marks.Agent) marks.Agent {
		agent.State, agent.MayHaveAnswers = marks.AgentStarting, true
		return agent
	}
	for name, row := range map[string]struct {
		record, want                  marks.Agent
		missing, stands, ended, older marks.Act
	}{
		"its record is from before the suspend":  {marks.Agent{OperatorEndedAt: noon}, with(marks.Agent{OperatorEndedAt: noon}), marks.ActMark, marks.ActMark, marks.ActAnswer, marks.ActAnswer},
		"it is about to get its mark":            {marks.Agent{State: marks.AgentSuspending}, starts, marks.ActMark, marks.ActMark, marks.ActAnswer, marks.ActAnswer},
		"the only mark can still be written":     {opened, with(marks.Agent{MarkID: own, SuspendedAt: noon}), marks.ActMark, marks.ActMark, marks.ActEnded, marks.ActAnswer},
		"it has its mark and no answers":         {given, with(given), marks.ActMark, free, marks.ActEnded, marks.ActAnswer},
		"that suspend was given up":              {given.Start(), with(given), marks.ActMark, free, marks.ActEnded, marks.ActAnswer},
		"it was given up before that":            {opened.Start(), with(marks.Agent{MarkID: own, SuspendedAt: noon}), marks.ActMark, marks.ActMark, marks.ActEnded, marks.ActAnswer},
		"and its end is written":                 {given.Start().Over(own, native.MarkEndResumed), starts, marks.ActMark, marks.ActMark, marks.ActAnswer, marks.ActAnswer},
		"somebody else has ended that mark":      {closed, with(closed), free, free, free, free},
		"and the owner has written its own end":  {closed.Over(own, native.MarkEndResumed), with(closed.Over(own, native.MarkEndResumed)), free, free, free, free},
		"an answer that names no mark is left":   {marks.Agent{}.Owes("", false), starts, marks.ActMark, marks.ActMark, marks.ActAnswer, marks.ActAnswer},
		"it is starting already, without a mark": {starts, with(starts), marks.ActMark, marks.ActMark, marks.ActAnswer, marks.ActAnswer},
	} {
		found := row.record.FoundSuspended()
		require.Equal(t, asking(t, row.want, found), found, name)
		require.Equal(t, []marks.Act{row.missing, row.stands, row.ended, row.older}, []marks.Act{
			found.JudgeMark(here, nothing, nil), found.JudgeMark(here, stands, nil), found.JudgeMark(here, ended, nil), found.JudgeMark(here, older, nil),
		}, name)
		if row.older == marks.ActAnswer {
			row.older = marks.ActMark
		}
		require.Equal(t, row.older, found.JudgeMark(here, resumed, nil), "%s: an end of the owner's own is from before that", name)
		require.False(t, found.HasOpenMark(here), "%s: no process writes the only mark of a suspend again", name)
	}
	require.False(t, starts.AllowsComplete(here), "its mark can be lost, and then complete would let its roles go")
	require.False(t, opened.FoundSuspended().AllowsComplete(here), "nobody knows that this mark stands")
	require.False(t, starts.Opens(own, here, noon).AllowsComplete(here), "nobody has written this mark yet")
	require.True(t, starts.Opens(own, here, noon).Marked().AllowsComplete(here))
	reported := reports(marks.Agent{}.FoundSuspended())
	require.Equal(t, marks.Agent{MayHaveAnswers: true}, reported, "answers to a mark that its record had forgotten can be left")
	require.Equal(t, marks.ActClear, reported.JudgeMark(here, nothing, nil))
	require.True(t, reported.AsksRest().Rest().IsAtRest())
	require.True(t, closed.Over(own, native.MarkEndResumed).FoundSuspended().AllowsComplete(here))
	require.False(t, marks.Agent{}.FoundSuspended().Delete().IsAtRest(), "an answer to a mark that its record had forgotten can be left")
	for _, explained := range []marks.Agent{{State: marks.AgentSuspended, MarkID: own, MarkStore: here}, marks.Agent{}.Delete(), given.Start().Delete()} {
		require.Equal(t, explained, explained.FoundSuspended())
	}
}

// The key of the mark holds one value, and an answer goes only with the end that names its mark.
func TestAnEndOfTheOwnersGoesOutOnlyWhereNoOtherOneIsNeeded(t *testing.T) {
	t.Parallel()
	const third = "33333333333333333333333333333333"
	owes := marks.Agent{MarkID: own, MarkStore: here, MayHaveAnswers: true}
	goes := marks.Ending{Step: marks.EndGoes, ID: own, Reason: native.MarkEndResumed}
	stands, ends := markOf(t, native.MarkStateStands, older), endedAs(t, native.MarkEndResumed, older)
	mail, roles := answerOf(t, native.AnswerStateWaits, older, 4), answerOf(t, native.AnswerStateWaits, own, 5)
	for name, row := range map[string]struct {
		record       marks.Agent
		found        marks.Found
		left, before *marks.Left
		want         marks.Ending
	}{
		"no mark":                                {owes, nothing, nil, nil, goes},
		"its own mark stands":                    {owes, markOf(t, native.MarkStateStands, own), nil, nil, goes},
		"another one stands":                     {owes, stands, nil, nil, goes},
		"nobody can decode it":                   {owes, later, nil, nil, goes},
		"somebody else's end is there":           {owes, markOf(t, native.MarkStateEnded, own), nil, nil, marks.Ending{Step: marks.EndGoes, ID: own, Reason: native.MarkEndSession}},
		"somebody else's end of another one":     {owes, markOf(t, native.MarkStateEnded, older), nil, nil, marks.Ending{Step: marks.EndGoes, ID: older, Reason: native.MarkEndSession}},
		"another end is there":                   {owes, ends, nil, nil, marks.Ending{Step: marks.EndNeedsAnswers, ID: older}},
		"an answer waits for that one":           {owes, ends, &marks.Left{Mail: mail, Roles: roles}, nil, marks.Ending{Step: marks.EndOwes, ID: older}},
		"one look finds none that does":          {owes, ends, &marks.Left{Roles: roles}, nil, marks.Ending{Step: marks.EndLooksAgain, ID: older}},
		"the look before has found another":      {owes, ends, &marks.Left{Roles: roles}, &marks.Left{}, marks.Ending{Step: marks.EndLooksAgain, ID: older}},
		"two looks find none that does":          {owes, ends, &marks.Left{Roles: roles}, &marks.Left{Roles: roles}, goes},
		"an operator's end that names no mark":   {owes, markOf(t, native.MarkStateEnded, native.UndecodableMarkID), nil, nil, goes},
		"a report is awaited":                    {owes.Adopts(markOf(t, native.MarkStateStands, third)), markOf(t, native.MarkStateStands, own), nil, nil, marks.Ending{}},
		"it sleeps":                              {marks.Agent{State: marks.AgentSuspended, MarkID: own}, markOf(t, native.MarkStateStands, own), nil, nil, marks.Ending{}},
		"it is deleted, and never had this mark": {marks.Agent{IsDeleted: true}, stands, nil, nil, marks.Ending{Step: marks.EndGoes, ID: older, Reason: native.MarkEndDeleted}},
		"it was never frozen": {marks.Agent{MarkID: own, SuspendedAt: noon}, nothing, nil, nil,
			marks.Ending{Step: marks.EndGoes, ID: own, Reason: native.MarkEndGaveUp}},
		"its session has ended": {marks.Agent{MarkID: own, MarkEndedAs: native.MarkEndSession}, nothing, nil, nil,
			marks.Ending{Step: marks.EndGoes, ID: own, Reason: native.MarkEndSession}},
		"an operator has ended it": {marks.Agent{MarkID: own, MarkEndedAs: native.MarkEndOperator}, nothing, nil, nil, goes},
	} {
		require.Equal(t, row.want, row.record.OwnEnd(row.found, row.left, row.before, false), name)
	}
	over := marks.Agent{MarkID: own, MarkStore: here, IsMarkOver: true, MayHaveAnswers: true, OwedEnds: []marks.OwedEnd{{ID: third, As: native.MarkEndSession}}}
	for goesSoon, step := range map[bool]marks.EndStep{false: marks.EndStays, true: marks.EndOwes} {
		require.Equal(t, marks.Ending{Step: step, ID: own}, over.OwnEnd(endedAs(t, native.MarkEndResumed, own), &marks.Left{Roles: roles}, nil, goesSoon),
			"an answer waits for the last end that the owner has written, which goes soon: %t", goesSoon)
	}
}

func TestTheFirstMarkOfASuspendWaitsForTwoLooksWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	none, waits := marks.Left{}, marks.Left{Mail: answerOf(t, native.AnswerStateWaits, older, 4)}
	removed := marks.Left{Mail: marks.Found{Revision: 5}}
	atRest := marks.Agent{}.Suspend()
	asks := atRest.Hears().AsksRest()
	for name, row := range map[string]struct {
		record marks.Agent
		left   marks.Left
		before *marks.Left
		want   marks.FirstStep
	}{
		"one look finds none":                       {atRest, none, nil, marks.FirstWaits},
		"the look before has found another":         {atRest, removed, &none, marks.FirstWaits},
		"two looks find none":                       {atRest, none, &none, marks.FirstGoes},
		"one look finds one":                        {atRest, waits, nil, marks.FirstWaits},
		"two looks find one":                        {atRest, waits, &waits, marks.FirstGivenUp},
		"one can be left, and none was asked about": {atRest.Hears(), none, &none, marks.FirstAsks},
		"one look since then finds none":            {asks, none, nil, marks.FirstWaits},
		"two looks since then find none":            {asks, none, &none, marks.FirstGoes},
	} {
		next, step := row.record.FirstMark(nothing, row.left, row.before, false)
		require.Equal(t, row.want, step, name)
		switch step {
		case marks.FirstAsks:
			require.Equal(t, []any{marks.AgentSuspending, true}, []any{next.State, next.RestID != ""}, name)
		case marks.FirstGivenUp:
			require.Equal(t, []any{marks.AgentRunning, older}, []any{next.State, next.FoundID}, "%s: the agent can sleep under the mark that it is about", name)
		default:
			require.Equal(t, row.record, next, name)
		}
	}
}

func TestAHoldExplainsAnAgentThatNoEndOfItsOwnersCanConcern(t *testing.T) {
	t.Parallel()
	found := reports(marks.Agent{}.Adopts(markOf(t, native.MarkStateStands, older)))
	for name, row := range map[string]struct {
		record      marks.Agent
		isExplained bool
	}{
		"its record is at rest":                    {marks.Agent{}, true},
		"an answer can be left":                    {marks.Agent{MayHaveAnswers: true}, true},
		"a mark was found, and it has to report":   {marks.Agent{}.Adopts(markOf(t, native.MarkStateStands, older)), true},
		"it has its place in a suspend":            {marks.Agent{State: marks.AgentSuspended, MarkID: own}, true},
		"it is deleted":                            {marks.Agent{MarkID: own}.Delete(), true},
		"it is about to get its mark":              {marks.Agent{State: marks.AgentSuspending}, false},
		"its mark can stand":                       {marks.Agent{State: marks.AgentSuspending, OpenID: own, OpenStore: here}, false},
		"it has its mark":                          {marks.Agent{State: marks.AgentSuspending, MarkID: own, MarkStore: here}, false},
		"that suspend was given up":                {marks.Agent{State: marks.AgentSuspending, MarkID: own, MarkStore: here}.Start(), false},
		"a mark was found, and it reported before": {found, false},
		"a start had no effect":                    {marks.Agent{State: marks.AgentSuspended, MarkID: own}.Start(), false},
		"its mark is over, an answer can be left":  {marks.Agent{MarkID: own, MarkStore: here, MayHaveAnswers: true}.Over(own, native.MarkEndResumed), false},
	} {
		held := row.record.FoundHeld()
		if row.isExplained {
			require.Equal(t, row.record, held, name)
			continue
		}
		require.Equal(t, marks.AgentStarting, held.State, "%s: it counts as found suspended", name)
		require.Equal(t, asking(t, row.record.FoundSuspended(), held), held, name)
		require.Equal(t, marks.EndWaits, held.OwnEnd(markOf(t, native.MarkStateStands, own), nil, nil, false).Step, "%s: its mark stands until it has reported", name)
	}
}

// Somebody else ends a mark. The owner writes that end again, whatever other end it owes meanwhile and whatever becomes of the key.
func TestTheEndOfSomebodyElseIsOwedUntilItsOwnWriteIsTaken(t *testing.T) {
	t.Parallel()
	const third = "33333333333333333333333333333333"
	end := func(id, reason string) native.Mark {
		return native.Mark{State: native.MarkStateEnded, ID: id, Reason: reason, At: noon}
	}
	goes := func(id, reason string) marks.Ending { return marks.Ending{Step: marks.EndGoes, ID: id, Reason: reason} }
	owes := func(id, reason string) marks.OwedEnd { return marks.OwedEnd{ID: id, As: reason} }
	noted := marks.Agent{MarkID: own, MarkStore: here, MayHaveAnswers: true}.Ended(end(own, native.MarkEndMoved), third)
	require.Equal(t, []marks.OwedEnd{owes(own, native.MarkEndMoved)}, noted.OwedEnds)
	other := noted.Owes(older, true)
	require.Equal(t, []any{older, noted.OwedEnds}, []any{other.EndID(), other.OwedEnds}, "an older end that a server brought back goes first")
	require.Equal(t, goes(own, native.MarkEndMoved), other.OwnEnd(endedAs(t, native.MarkEndMoved, own), nil, nil, false), "in its place, whatever else is owed")
	require.Equal(t, goes(older, native.MarkEndResumed), other.OwnEnd(nothing, nil, nil, false))
	over := other.Over(older, native.MarkEndResumed)
	require.False(t, over.IsOver())
	require.Equal(t, over, over.AsksRest().Hears().Rest())
	require.Equal(t, goes(own, native.MarkEndMoved), over.OwnEnd(nothing, nil, nil, false), "with its reason, also where nothing is left of it")
	require.Equal(t, over.OwedEnds, over.Over(own, native.MarkEndResumed).OwedEnds, "another end of that mark is not that one")
	require.True(t, over.Over(own, native.MarkEndMoved).IsOver())

	both := over.Ended(end(third, native.MarkEndSession), "").Ended(end(third, native.MarkEndSession), "")
	require.Equal(t, []marks.OwedEnd{owes(own, native.MarkEndMoved), owes(third, native.MarkEndSession)}, both.OwedEnds, "one more takes the place of none")
	require.Equal(t, older, both.MarkID, "the record's own mark stays")
	require.Equal(t, both.OwedEnds[:1], both.Over(third, native.MarkEndSession).OwedEnds)
	for name, kept := range map[string]marks.Agent{"it is deleted": both.Delete(), "it sleeps after all": both.FoundSuspended(), "a mark was found": both.Adopts(markOf(t, native.MarkStateStands, own))} {
		require.Equal(t, both.OwedEnds, kept.OwedEnds, name)
	}

	nameless := marks.Agent{}.Ended(end(native.UndecodableMarkID, native.MarkEndSession), third)
	require.False(t, nameless.IsAtRest())
	written := nameless.Over(native.UndecodableMarkID, native.MarkEndSession)
	require.Equal(t, []any{true, ""}, []any{written.IsOver(), written.EndID()}, "fan-out has ended a mark that nobody can decode")
}

// Somebody else ends the mark that was written again beside the one in force, and the agent runs.
func TestAnEndOfTheOpenMarkIsNotedBeforeTheOwnersOwn(t *testing.T) {
	t.Parallel()
	both := marks.Agent{MarkID: own, MarkStore: here, OpenID: older, OpenStore: here, MayHaveAnswers: true}
	found := endedAs(t, native.MarkEndSession, older)
	require.Equal(t, marks.ActAnswer, both.JudgeMark(here, found, nil))
	end, err := native.DecodeMark(found.Data)
	require.NoError(t, err)
	noted := both.Ended(end, "")
	require.Equal(t, marks.ActEnd, noted.JudgeMark(here, found, nil), "it is noted once")
	require.Equal(t, marks.Ending{Step: marks.EndGoes, ID: older, Reason: native.MarkEndSession}, noted.OwnEnd(found, nil, nil, false))
	require.True(t, noted.Over(older, native.MarkEndSession).HasMark(own), "an answer to the mark in force can be left")
}

func TestTheOwnersEndTakesTheIDThatAnAnswerCanWaitFor(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		agent marks.Agent
		ended string
		want  string
	}{
		"the record has a mark":        {marks.Agent{MarkID: own}, older, own},
		"the end names one":            {marks.Agent{}, older, older},
		"nobody knows the mark's name": {marks.Agent{}, native.UndecodableMarkID, own},
	} {
		end := native.Mark{ID: row.ended, State: native.MarkStateEnded, Reason: native.MarkEndOperator, At: noon}
		require.Equal(t, row.want, row.agent.Ended(end, own).EndID(), name)
		row.agent.State = marks.AgentSuspending
		require.Equal(t, row.want, row.agent.Ended(end, own).EndID(), name)
	}
}

func TestNoAgentFreezesOnAnAnswerOfFanOutThatNamesNoCopy(t *testing.T) {
	t.Parallel()
	bare := marks.Found{Data: []byte(`{"id":"` + own + `","state":"none"}`), Revision: 9}
	suspending := marks.Agent{State: marks.AgentSuspending, MarkID: own, MayHaveAnswers: true}
	require.Equal(t, marks.ActNone, suspending.JudgeAnswer(native.MarkKindMail, bare, nil))
	require.Equal(t, marks.ActKeep, suspending.JudgeAnswer(native.MarkKindRoles, bare, nil), "the role service names none")
}

func TestADeletedAgentIsOwedTheEndOfItsMarkAndNoSuspend(t *testing.T) {
	t.Parallel()
	for _, state := range []marks.AgentState{marks.AgentSuspending, marks.AgentSuspended, marks.AgentStarting, marks.AgentRunning} {
		deleted := marks.Agent{State: state, MarkID: own, MarkStore: here}.Delete()
		require.Equal(t, marks.AgentRunning, deleted.State, "nobody starts or freezes it")
		require.False(t, deleted.IsAtRest())
		require.Equal(t, marks.ActEnd, deleted.JudgeMark(here, markOf(t, native.MarkStateStands, own), nil))
	}
	never := marks.Agent{}.Delete()
	require.True(t, never.IsAtRest())
	require.Equal(t, never, never.Suspend())
}

func TestAnAnswerAboutAnAgentAtRestLeadsToItsMark(t *testing.T) {
	t.Parallel()
	waits := marks.Found{Data: []byte(`{"state":"waits"}`), Revision: 9}
	for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
		over := marks.Agent{State: marks.AgentRunning, MarkID: own, IsMarkOver: true, MayHaveAnswers: true}
		require.Equal(t, marks.ActHear, marks.Agent{}.JudgeAnswer(kind, waits, nil))
		require.Equal(t, marks.ActHear, marks.Agent{State: marks.AgentSuspending}.JudgeAnswer(kind, waits, nil), "the suspend can be given up")
		require.Equal(t, marks.ActHear, over.AsksRest().JudgeAnswer(kind, waits, nil), "another process can be about to save that none is left")
		require.Equal(t, marks.ActNone, marks.Agent{}.JudgeAnswer(kind, nothing, nil), "an answer that is gone")
		require.Equal(t, marks.ActClear, over.JudgeAnswer(kind, nothing, nil), "the last one may be gone")
		require.Equal(t, marks.ActNone, over.JudgeAnswer(kind, waits, nil), "each pass looks at both")
		require.Equal(t, marks.ActNone, marks.Agent{State: marks.AgentRunning, MarkID: own, MayHaveAnswers: true}.JudgeAnswer(kind, waits, nil), "each pass looks at the mark")
		require.Equal(t, marks.ActNone, marks.Agent{State: marks.AgentStarting, MarkID: own, MayHaveAnswers: true}.JudgeAnswer(kind, waits, nil))
	}
}

func TestTheSecondAnswerThatIsKeptFreezesTheAgent(t *testing.T) {
	t.Parallel()
	mail, roles := answerOf(t, native.AnswerStateNone, own, 10), answerOf(t, native.AnswerStateNone, own, 20)
	suspending := marks.Agent{State: marks.AgentSuspending, MarkID: own, MarkStore: here}
	frozen := marks.Agent{State: marks.AgentSuspended, MarkID: own, MarkStore: here, Mail: mail, Roles: roles}
	afterMail, afterRoles := suspending.Keep(native.MarkKindMail, mail), suspending.Keep(native.MarkKindRoles, roles)
	require.Equal(t, marks.Agent{State: marks.AgentSuspending, MarkID: own, MarkStore: here, Mail: mail}, afterMail)
	require.Equal(t, marks.Agent{State: marks.AgentSuspending, MarkID: own, MarkStore: here, Roles: roles}, afterRoles)
	require.Equal(t, frozen, afterMail.Keep(native.MarkKindRoles, roles))
	require.Equal(t, frozen, afterRoles.Keep(native.MarkKindMail, mail))
	starting := frozen.Start()
	require.Equal(t, marks.AgentStarting, starting.Keep(native.MarkKindMail, mail).State)
}

func TestTheOwnerStartsAnAgentWhoseMissingMarkTheStoreRefusesAgain(t *testing.T) {
	t.Parallel()
	deleted := marks.Found{Revision: 8}
	stands := markOf(t, native.MarkStateStands, own)
	otherStands := markOf(t, native.MarkStateStands, older)
	record := marks.Agent{State: marks.AgentSuspended, MarkID: own, MarkStore: here}
	require.Equal(t, marks.ActStart, record.JudgeMark(here, nothing, &nothing))
	require.Equal(t, marks.ActStart, record.JudgeMark(here, nothing, &deleted))
	require.Equal(t, marks.ActMark, record.JudgeMark(here, nothing, &otherStands), "the first look found a value")
	require.Equal(t, marks.ActMark, record.JudgeMark(here, otherStands, &nothing), "this look finds a value")
	require.Equal(t, marks.ActNone, record.JudgeMark(here, stands, &nothing))
}

func TestTheOwnerJudgesAnAnswerByItsRecord(t *testing.T) {
	t.Parallel()
	none := answerOf(t, native.AnswerStateNone, own, 20)
	kept := answerOf(t, native.AnswerStateNone, own, 10)
	waits := answerOf(t, native.AnswerStateWaits, own, 11)
	refused := answerOf(t, native.AnswerStateRefused, own, 11)
	olderNone := answerOf(t, native.AnswerStateNone, older, 9)
	numbered := func(found marks.Found, revision uint64) marks.Found {
		found.Revision = revision
		return found
	}
	for _, name := range []string{native.MarkKindMail, native.MarkKindRoles} {
		judge := func(a marks.Agent, found marks.Found, before *marks.Found) marks.Act {
			return a.JudgeAnswer(name, found, before)
		}
		t.Run(name, func(t *testing.T) {
			for _, state := range []marks.AgentState{marks.AgentRunning, marks.AgentStarting} {
				for _, found := range []marks.Found{nothing, none, waits, later} {
					require.Equal(t, marks.ActNone, judge(marks.Agent{State: state, MarkID: own, MarkStore: here, MayHaveAnswers: true}, found, nil))
				}
			}

			suspending := marks.Agent{State: marks.AgentSuspending, MarkID: own, MayHaveAnswers: true}
			require.Equal(t, marks.ActNone, judge(suspending, nothing, nil))
			require.Equal(t, marks.ActNone, judge(suspending, nothing, &nothing))
			require.Equal(t, marks.ActNone, judge(suspending, olderNone, nil))
			require.Equal(t, marks.ActNone, judge(suspending, later, nil))
			require.Equal(t, marks.ActKeep, judge(suspending, none, nil))
			require.Equal(t, marks.ActStart, judge(suspending, waits, nil))
			require.Equal(t, marks.ActStart, judge(suspending, refused, nil))

			suspended := marks.Agent{State: marks.AgentSuspended, MarkID: own, MarkStore: here, MayHaveAnswers: true}
			if name == native.MarkKindMail {
				suspended.Mail, suspended.Roles = kept, none
			} else {
				suspended.Mail, suspended.Roles = none, kept
			}
			require.Equal(t, marks.ActNone, judge(suspended, kept, nil))
			require.Equal(t, marks.ActStart, judge(suspended, waits, nil))
			require.Equal(t, marks.ActStart, judge(suspended, numbered(kept, 11), nil), "the same words under a new number")
			require.Equal(t, marks.ActStart, judge(suspended, numbered(waits, 10), nil), "other words under the same number")
			require.Equal(t, marks.ActStart, judge(suspended, numbered(later, 11), nil))

			old := numbered(olderNone, 9)
			for _, found := range []marks.Found{nothing, {Revision: 12}, old} {
				require.Equal(t, marks.ActLookAgain, judge(suspended, found, nil))
				require.Equal(t, marks.ActStart, judge(suspended, found, &found))
			}
			require.Equal(t, marks.ActLookAgain, judge(suspended, nothing, &old), "the second look brought another value")
			require.Equal(t, marks.ActLookAgain, judge(suspended, old, &nothing))
			require.Equal(t, marks.ActNone, judge(suspended, kept, &nothing), "the first server was behind")
		})
	}
}

func TestACompleteKeyNamesItsStore(t *testing.T) {
	t.Parallel()
	complete, err := native.EncodeComplete(native.Complete{Store: "identity-a"})
	require.NoError(t, err)
	require.True(t, marks.IsCompleteIn("identity-a", complete))
	require.False(t, marks.IsCompleteIn("identity-b", complete))
	require.False(t, marks.IsCompleteIn("identity-a", nil))
	require.False(t, marks.IsCompleteIn("identity-a", []byte(`{"store":7}`)))
}

func TestARecordKeepsAnAgentAsWords(t *testing.T) {
	t.Parallel()
	const suspended = `{"state":"suspended","mark_id":"11111111111111111111111111111111","mark_store":"identity-a",` +
		`"suspended_at":"2026-12-28T12:00:00Z","mail":{"data":"bWFpbA==","revision":7},"roles":{"data":"cm9sZXM=","revision":9}}`
	records := map[string]marks.Agent{
		`{"state":"running"}`: {},
		`{"state":"running","mark_id":"11111111111111111111111111111111","mark_ended_as":"operator","is_mark_over":true,"may_have_answers":true}`: {
			MarkID: own, MarkEndedAs: native.MarkEndOperator, IsMarkOver: true, MayHaveAnswers: true},
		`{"state":"running","may_have_answers":true,"found_id":"11111111111111111111111111111111","report_id":"22222222222222222222222222222222"}`: {
			MayHaveAnswers: true, FoundID: own, ReportID: older},
		suspended: {State: marks.AgentSuspended, MarkID: own, MarkStore: here, SuspendedAt: noon,
			Mail: marks.Found{Data: []byte("mail"), Revision: 7}, Roles: marks.Found{Data: []byte("roles"), Revision: 9}},
	}
	for text, agent := range records {
		written, err := json.Marshal(agent)
		require.NoError(t, err)
		require.Equal(t, text, string(written))
		var read marks.Agent
		require.NoError(t, json.Unmarshal([]byte(text), &read))
		require.Equal(t, agent, read)
	}
	var read marks.Agent
	require.ErrorContains(t, json.Unmarshal([]byte(`{"state":"asleep"}`), &read), `"asleep" is no state`)
	_, err := json.Marshal(marks.Agent{State: 9})
	require.ErrorContains(t, err, "AgentState(9) is no state")
}

// Fan-out has ended the mark, and its owner's write of that end was refused, since an operator has ended the mark as well. The owner writes
// both: the end of fan-out with its reason, and one with a reason of its own, which answers the operator.
func TestAnEndOfFanoutAnswersNoOperator(t *testing.T) {
	t.Parallel()
	moved := native.Mark{ID: own, State: native.MarkStateEnded, Reason: native.MarkEndMoved, At: noon}
	record := marks.Agent{State: marks.AgentStarting, MarkID: own, MarkStore: here, SuspendedAt: noon}.Ended(moved, "")
	operators := native.Mark{ID: own, State: native.MarkStateEnded, Reason: native.MarkEndOperator, At: noon.Add(time.Minute)}
	record = reports(record.FoundSuspended()).Ended(operators, "")
	data, err := native.EncodeMark(native.Mark{ID: own, State: native.MarkStateEnded, Reason: native.MarkEndOperator, At: operators.At, Host: "h", Title: "t"})
	require.NoError(t, err)
	found := marks.Found{Data: data, Revision: 7}
	for _, reason := range []string{native.MarkEndMoved, native.MarkEndResumed} {
		require.False(t, record.IsOver() || record.IsAtRest(), "before the end as %s", reason)
		require.Equal(t, marks.Ending{Step: marks.EndGoes, ID: own, Reason: reason}, record.OwnEnd(found, nil, nil, false))
		record = record.Over(own, reason)
		found = endedAs(t, reason, own)
		found.Expires = true
	}
	require.True(t, record.IsOver())
	require.Empty(t, record.OwedEnds)
}

func TestAnOperatorIsAnsweredAlsoWhereAnEndOfFanoutIsFoundLater(t *testing.T) {
	t.Parallel()
	operators := native.Mark{ID: own, State: native.MarkStateEnded, Reason: native.MarkEndOperator, At: noon}
	record := reports(marks.Agent{State: marks.AgentStarting, MarkID: own, MarkStore: here, SuspendedAt: noon, ReportID: "a question"}.Ended(operators, ""))
	moved := endedAs(t, native.MarkEndMoved, own)
	record, isNew := record.Notes(moved, "")
	require.True(t, isNew)
	found := moved
	for _, reason := range []string{native.MarkEndMoved, native.MarkEndResumed} {
		require.False(t, record.IsOver() || record.IsAtRest(), "before the end as %s", reason)
		require.Equal(t, marks.Ending{Step: marks.EndGoes, ID: own, Reason: reason}, record.OwnEnd(found, nil, nil, false))
		record = record.Over(own, reason)
		found = endedAs(t, reason, own)
		found.Expires = true
	}
	require.True(t, record.IsOver())
	require.Empty(t, record.OwedEnds)
}

func TestAnOperatorIsOwedNothingMoreWhereAnEndOfFanoutIsFoundAfterTheAnswer(t *testing.T) {
	t.Parallel()
	for _, state := range []marks.AgentState{marks.AgentStarting, marks.AgentRunning} {
		answered := marks.Agent{State: state, MarkID: own, MarkStore: here, SuspendedAt: noon, OperatorEndedAt: noon, MarkEndedAs: native.MarkEndOperator, IsMarkOver: true}
		record, isNew := answered.Notes(endedAs(t, native.MarkEndMoved, own), "")
		require.True(t, isNew)
		require.Equal(t, native.MarkEndMoved, record.MarkEndedAs, "%s", state)
		require.Equal(t, []marks.OwedEnd{{ID: own, As: native.MarkEndMoved}}, record.OwedEnds)
		record.State = marks.AgentRunning
		require.True(t, record.Over(own, native.MarkEndMoved).IsOver(), "one end answers fan-out, and no other is owed")
	}
}

func TestAnEndThatIsReadIsNoted(t *testing.T) {
	t.Parallel()
	moved := func(id string) marks.Found { return endedAs(t, native.MarkEndMoved, id) }
	owes := func(id string) []marks.OwedEnd { return []marks.OwedEnd{{ID: id, As: native.MarkEndMoved}} }
	writtenAgain := moved(own)
	writtenAgain.Expires = true
	for name, row := range map[string]struct {
		record marks.Agent
		found  marks.Found
		want   marks.AgentState
		owed   []marks.OwedEnd
	}{
		"it ends the present suspend":                        {marks.Agent{State: marks.AgentSuspended, MarkID: own, MarkStore: here}, moved(own), marks.AgentStarting, owes(own)},
		"it is that of an earlier mark, and the agent rests": {marks.Agent{State: marks.AgentSuspended, MarkID: own, MarkStore: here}, moved(older), marks.AgentSuspended, owes(older)},
		"it is that of an earlier mark of a suspend that has its own": {
			marks.Agent{State: marks.AgentSuspending, MarkID: own, MarkStore: here}, moved(older), marks.AgentSuspending, owes(older)},
		"it ends the present suspend, and the owner has written it again": {
			marks.Agent{State: marks.AgentSuspending, OpenID: own, OpenStore: here}, writtenAgain, marks.AgentRunning, owes(own)},
		"that suspend has yet to get its mark": {marks.Agent{State: marks.AgentSuspending}, moved(older), marks.AgentRunning, owes(older)},
	} {
		noted, isNew := row.record.Notes(row.found, own)
		require.True(t, isNew, name)
		require.Equal(t, row.want, noted.State, name)
		require.Equal(t, row.owed, noted.OwedEnds, name)
		_, isNew = noted.Notes(row.found, own)
		require.False(t, isNew, "%s: the record has it now", name)
	}
	_, isNew := marks.Agent{}.Notes(markOf(t, native.MarkStateStands, own), own)
	require.False(t, isNew, "a mark that stands")
	_, isNew = marks.Agent{}.Notes(writtenAgain, own)
	require.False(t, isNew, "the owner has written that end")
}
