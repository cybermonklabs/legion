package native_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const moveEndID = "0123456789abcdef0123456789abcdef"

func TestTheCallOfTheMoveToolComesThroughWhole(t *testing.T) {
	t.Parallel()
	subject, err := native.CatchupMoveEndSubject("ses_a")
	require.NoError(t, err)
	require.Equal(t, "envoy.catchup.v1.move_end.tool.ses_a", subject)
	_, err = native.CatchupMoveEndSubject("ses.a")
	require.Error(t, err)

	entry, old := &native.LogPlace{LogID: "log-a", LogSeq: 90100}, &native.LogPlace{LogID: "log-a", LogSeq: 90050}
	for text, request := range map[string]native.MoveEndRequest{
		`{"request_id":"` + moveEndID + `","entry":{"log_id":"log-a","log_seq":90100},"move":7,"old_side_from":{"log_id":"log-a","log_seq":90050}}`: {RequestID: moveEndID, Entry: entry, Move: 7, OldSideFrom: old},
		`{"request_id":"` + moveEndID + `","count_only":true}`: {RequestID: moveEndID, CountOnly: true},
	} {
		encoded, err := native.EncodeMoveEndRequest(request)
		require.NoError(t, err)
		require.JSONEq(t, text, string(encoded))
		decoded, err := native.DecodeMoveEndRequest([]byte(text))
		require.NoError(t, err)
		require.Equal(t, request, decoded)
	}
	for _, fields := range []string{
		``, `,"move":0`, `,"move":9007199254740992`, `,"move":7,"count_only":false`, `,"count_only":null`, `,"move":7,"entry":null`,
		`,"move":7,"entry":{"log_id":"log-a"}`, `,"move":7,"old_side_from":{"log_id":"log a","log_seq":1}`,
	} {
		refused, err := native.DecodeMoveEndRequest([]byte(`{"request_id":"` + moveEndID + `"` + fields + `}`))
		require.Error(t, err, fields)
		require.Equal(t, native.MoveEndRequest{RequestID: moveEndID}, refused, "the service answers by the id")
	}
}

func TestTheMoveToolReadsEachAnswer(t *testing.T) {
	t.Parallel()
	place := &native.LogPlace{LogID: "log-a", LogSeq: 90200}
	long := make([]string, native.MoveEndMaxNames)
	for i := range long {
		long[i] = strings.Repeat(string(rune('a'+i)), 256)
	}
	none := native.MoveEndLeft{Known: true, Sessions: []string{}, Senders: []string{}}
	for text, result := range map[string]native.MoveEndResult{
		`{"status":"ended","end":{"log_id":"log-a","log_seq":90200},
			"left":{"known":true,"messages":12,"oldest_at":1798387190000,"sessions":["ses_b"],"more_sessions":3,"senders":["ses_c"],"more_senders":true},
			"went_to":{"session":"ses_d","since":1798387190001},"lost":{"since":1798387190002,"open_start":true}}`: {
			Status: native.MoveEndStatusEnded, End: place,
			Left:   &native.MoveEndLeft{Known: true, Messages: 12, OldestAt: 1798387190000, Sessions: []string{"ses_b"}, MoreSessions: 3, Senders: []string{"ses_c"}, MoreSenders: true},
			WentTo: &native.MoveEndWentTo{Session: "ses_d", Since: 1798387190001}, Lost: &native.MoveEndLost{Since: 1798387190002, OpenStart: true},
		},
		`{"status":"ended","left":{"known":false}}`:                                                            {Status: native.MoveEndStatusEnded, Left: &native.MoveEndLeft{}},
		`{"status":"counted","left":{"known":true,"messages":0,"sessions":[],"more_sessions":0,"senders":[]}}`: {Status: native.MoveEndStatusCounted, Left: &none},
		`{"status":"counted","left":{"known":true,"messages":1,"oldest_at":1,"sessions":["` + strings.Join(long, `","`) + `"],"more_sessions":0,"senders":["` + strings.Join(long, `","`) + `"]}}`: {
			Status: native.MoveEndStatusCounted, Left: &native.MoveEndLeft{Known: true, Messages: 1, OldestAt: 1, Sessions: long, Senders: long},
		},
		`{"status":"changed","newer":{"log_id":"log-a","log_seq":90200}}`: {Status: native.MoveEndStatusChanged, Newer: place},
		`{"status":"later_stay"}`: {Status: native.MoveEndStatusLaterStay},
	} {
		answer := native.SessionCallAnswer[native.MoveEndResult]{RequestID: moveEndID, Result: &result}
		encoded, err := native.EncodeMoveEndAnswer(answer)
		require.NoError(t, err)
		require.JSONEq(t, `{"request_id":"`+moveEndID+`","result":`+text+`}`, string(encoded))
		decoded, err := native.DecodeMoveEndAnswer(encoded)
		require.NoError(t, err)
		require.Equal(t, answer, decoded)
	}
	for _, name := range []string{"", strings.Repeat("a", 257), "ses\n"} {
		require.False(t, native.MoveEndNames(name), "%q", name)
	}
	for _, mixed := range []native.MoveEndResult{
		{Status: native.MoveEndStatusEnded}, {Status: native.MoveEndStatusChanged}, {Status: native.MoveEndStatusCounted, Left: &none, End: place},
		{Status: native.MoveEndStatusLaterStay, WentTo: &native.MoveEndWentTo{Session: "ses_d", Since: 1}}, {Status: "later_word"},
	} {
		_, err := native.EncodeMoveEndAnswer(native.SessionCallAnswer[native.MoveEndResult]{RequestID: moveEndID, Result: &mixed})
		require.Error(t, err, "%+v", mixed)
	}
}
