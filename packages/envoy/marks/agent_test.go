package marks_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
)

const (
	own   = "11111111111111111111111111111111"
	older = "22222222222222222222222222222222"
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
		mark.Reason = native.MarkEndOperator
	}
	data, err := native.EncodeMark(mark)
	require.NoError(t, err)
	return marks.Found{Data: data, Revision: 7}
}

func answerOf(t *testing.T, state, id string, revision uint64) marks.Found {
	t.Helper()
	answer := native.Answer{ID: id, State: state}
	switch state {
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
	stands, ended := markOf(t, native.MarkStateStands, own), markOf(t, native.MarkStateEnded, own)
	otherStands, otherEnded := markOf(t, native.MarkStateStands, older), markOf(t, native.MarkStateEnded, older)
	type row struct {
		name  string
		found marks.Found
		want  marks.Act
	}
	expect := func(record marks.Agent, rows ...row) {
		for _, r := range rows {
			require.Equal(t, r.want, record.JudgeMark(r.found, nil), "%s agent, %s", record.State, r.name)
		}
	}
	expect(marks.Agent{State: marks.AgentRunning, MarkID: own},
		row{"no mark", nothing, marks.ActNone},
		row{"its last mark stands", stands, marks.ActEnd},
		row{"a mark that an old process wrote late", otherStands, marks.ActEnd},
		row{"a mark that cannot be decoded", later, marks.ActEnd},
		row{"its last mark is ended", ended, marks.ActNone},
		row{"an older end", otherEnded, marks.ActNone})
	for _, state := range []marks.AgentState{marks.AgentSuspending, marks.AgentSuspended, marks.AgentStarting} {
		expect(marks.Agent{State: state, MarkID: own},
			row{"no mark", nothing, marks.ActMark},
			row{"its mark stands", stands, marks.ActNone},
			row{"an older mark that came back", otherStands, marks.ActMark},
			row{"a mark that cannot be decoded", later, marks.ActMark},
			row{"somebody ended its mark", ended, marks.ActOver},
			row{"an older end", otherEnded, marks.ActMark})
		expect(marks.Agent{State: state, MarkID: own, IsMarkOver: true},
			row{"the end has expired", nothing, marks.ActNone},
			row{"its mark is ended", ended, marks.ActNone},
			row{"an older mark that came back", otherStands, marks.ActNone},
			row{"an older end", otherEnded, marks.ActNone},
			row{"a mark that cannot be decoded", later, marks.ActNone})
	}
}

func TestTheOwnerStartsAnAgentWhoseMissingMarkTheStoreRefusesAgain(t *testing.T) {
	deleted := marks.Found{Revision: 8}
	stands := markOf(t, native.MarkStateStands, own)
	otherStands := markOf(t, native.MarkStateStands, older)
	record := marks.Agent{State: marks.AgentSuspended, MarkID: own}
	require.Equal(t, marks.ActStart, record.JudgeMark(nothing, &nothing))
	require.Equal(t, marks.ActStart, record.JudgeMark(nothing, &deleted))
	require.Equal(t, marks.ActMark, record.JudgeMark(nothing, &otherStands), "the first look found a value")
	require.Equal(t, marks.ActMark, record.JudgeMark(otherStands, &nothing), "this look finds a value")
	require.Equal(t, marks.ActNone, record.JudgeMark(stands, &nothing))
}

func TestTheOwnerJudgesAnAnswerByItsRecord(t *testing.T) {
	none := answerOf(t, native.AnswerStateNone, own, 20)
	kept := answerOf(t, native.AnswerStateNone, own, 10)
	waits := answerOf(t, native.AnswerStateWaits, own, 11)
	refused := answerOf(t, native.AnswerStateRefused, own, 11)
	olderNone := answerOf(t, native.AnswerStateNone, older, 9)
	numbered := func(found marks.Found, revision uint64) marks.Found {
		found.Revision = revision
		return found
	}
	services := map[string]func(marks.Agent, marks.Found, *marks.Found) marks.Act{
		"mail":  marks.Agent.JudgeMail,
		"roles": marks.Agent.JudgeRoles,
	}
	for name, judge := range services {
		t.Run(name, func(t *testing.T) {
			for _, state := range []marks.AgentState{marks.AgentRunning, marks.AgentStarting} {
				for _, found := range []marks.Found{nothing, none, waits, later} {
					require.Equal(t, marks.ActNone, judge(marks.Agent{State: state, MarkID: own}, found, nil))
				}
			}

			suspending := marks.Agent{State: marks.AgentSuspending, MarkID: own}
			require.Equal(t, marks.ActNone, judge(suspending, nothing, nil))
			require.Equal(t, marks.ActNone, judge(suspending, nothing, &nothing))
			require.Equal(t, marks.ActNone, judge(suspending, olderNone, nil))
			require.Equal(t, marks.ActNone, judge(suspending, later, nil))
			require.Equal(t, marks.ActKeep, judge(suspending, none, nil))
			require.Equal(t, marks.ActStart, judge(suspending, waits, nil))
			require.Equal(t, marks.ActStart, judge(suspending, refused, nil))

			suspended := marks.Agent{State: marks.AgentSuspended, MarkID: own}
			if name == "mail" {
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
	complete, err := native.EncodeComplete(native.Complete{Store: "identity-a"})
	require.NoError(t, err)
	require.True(t, marks.IsCompleteIn("identity-a", complete))
	require.False(t, marks.IsCompleteIn("identity-b", complete))
	require.False(t, marks.IsCompleteIn("identity-a", nil))
	require.False(t, marks.IsCompleteIn("identity-a", []byte(`{"store":7}`)))
}
