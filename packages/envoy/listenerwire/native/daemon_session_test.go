package native_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestTheAddressesOfADaemonsCallsAboutASession(t *testing.T) {
	t.Parallel()
	for verb, want := range map[string]string{
		native.DaemonSessionReadVerb: "envoy.catchup.v1.session_state.daemon.acme",
		native.DaemonSessionStopVerb: "envoy.catchup.v1.session_stop.daemon.acme",
	} {
		subject, err := native.DaemonSessionSubject(verb, "acme")
		require.NoError(t, err)
		require.Equal(t, want, subject)
	}
	replies, err := native.DaemonSessionReplyPrefix("acme")
	require.NoError(t, err)
	require.Equal(t, "_INBOX_envoy.daemon.acme.catchup", replies)
	for _, token := range []string{"", "ACME", "a.b", "*", ">"} {
		_, err := native.DaemonSessionSubject(native.DaemonSessionReadVerb, token)
		require.Error(t, err, token)
		_, err = native.DaemonSessionReplyPrefix(token)
		require.Error(t, err, token)
	}
	_, err = native.DaemonSessionSubject(native.SessionCallVerbList, "acme")
	require.Error(t, err)
}

func TestADaemonsCallsAboutASessionComeThroughWhole(t *testing.T) {
	t.Parallel()
	read := native.DaemonSessionReadRequest{RequestID: moveEndID, Session: "ses_a"}
	text, err := native.EncodeDaemonSessionReadRequest(read)
	require.NoError(t, err)
	require.JSONEq(t, `{"request_id":"`+moveEndID+`","session":"ses_a"}`, string(text))
	decoded, err := native.DecodeDaemonSessionReadRequest(text)
	require.NoError(t, err)
	require.Equal(t, read, decoded)

	for text, want := range map[string]native.DaemonSessionStopRequest{
		`"session":"ses_a","client_instance_id":"a1","revision":7,"ended_at":1798387190000`: {Session: "ses_a", ClientInstanceID: "a1", Revision: 7, EndedAt: time.UnixMilli(1798387190000)},
		`"session":"ses_a","client_instance_id":"","revision":8,"ended_at":1798387190001`:   {Session: "ses_a", Revision: 8, EndedAt: time.UnixMilli(1798387190001)},
	} {
		want.RequestID = moveEndID
		text = `{"request_id":"` + moveEndID + `",` + text + `}`
		encoded, err := native.EncodeDaemonSessionStopRequest(want)
		require.NoError(t, err)
		require.JSONEq(t, text, string(encoded))
		got, err := native.DecodeDaemonSessionStopRequest([]byte(text))
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}

func TestADaemonsRequestWithAFaultKeepsItsID(t *testing.T) {
	t.Parallel()
	for _, fields := range []string{``, `,"session":"ses.a"`, `,"session":7`} {
		refused, err := native.DecodeDaemonSessionReadRequest([]byte(`{"request_id":"` + moveEndID + `"` + fields + `}`))
		require.Error(t, err, fields)
		require.Equal(t, native.DaemonSessionReadRequest{RequestID: moveEndID}, refused)
	}
	for _, fields := range []string{
		``,
		`,"session":"ses_a","revision":7,"ended_at":1`,
		`,"session":"ses_a","client_instance_id":"` + strings.Repeat("a", native.PresenceClientInstanceIDMaxBytes+1) + `","revision":7,"ended_at":1`,
		`,"session":"ses_a","client_instance_id":"a1","revision":0,"ended_at":1`,
		`,"session":"ses_a","client_instance_id":"a1","revision":7`,
		`,"session":"ses_a","client_instance_id":"a1","revision":7,"ended_at":0`,
	} {
		refused, err := native.DecodeDaemonSessionStopRequest([]byte(`{"request_id":"` + moveEndID + `"` + fields + `}`))
		require.Error(t, err, fields)
		require.Equal(t, native.DaemonSessionStopRequest{RequestID: moveEndID}, refused)
	}
	_, err := native.EncodeDaemonSessionStopRequest(native.DaemonSessionStopRequest{RequestID: moveEndID, Session: "ses_a", ClientInstanceID: "a1", Revision: 7})
	require.Error(t, err, "a stop without the moment at which the process ended")
}

func TestADaemonReadsEachAnswerAboutASession(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]native.DaemonSessionState{
		`{"status":"not_here"}`:                               {Status: native.DaemonSessionNotHere},
		`{"status":"here","absence_known":true,"entries":[]}`: {Status: native.DaemonSessionHere, AbsenceKnown: true, Entries: []native.DaemonSessionEntry{}},
		`{"status":"here","absence_known":false,"entries":[
			{"client_instance_id":"a1","revision":7,"stored_at":1798387190000,"gone":false},
			{"client_instance_id":"","revision":8,"stored_at":1798387190001,"gone":true}]}`: {Status: native.DaemonSessionHere, Entries: []native.DaemonSessionEntry{
			{ClientInstanceID: "a1", Revision: 7, StoredAt: time.UnixMilli(1798387190000)},
			{Revision: 8, StoredAt: time.UnixMilli(1798387190001), Gone: true},
		}},
	} {
		encoded, err := native.EncodeDaemonSessionReadAnswer(native.SessionCallAnswer[native.DaemonSessionState]{RequestID: moveEndID, Result: &want})
		require.NoError(t, err)
		require.JSONEq(t, `{"request_id":"`+moveEndID+`","result":`+text+`}`, string(encoded))
		got, err := native.DecodeDaemonSessionReadAnswer(encoded)
		require.NoError(t, err)
		require.Equal(t, &want, got.Result)
	}
	for text, want := range map[string]native.DaemonSessionStop{
		`{"status":"stopped"}`:                        {Status: native.DaemonStopStopped},
		`{"status":"absent"}`:                         {Status: native.DaemonStopAbsent},
		`{"status":"not_here"}`:                       {Status: native.DaemonSessionNotHere},
		`{"status":"kept","reason":"newer_write"}`:    {Status: native.DaemonStopKept, Reason: native.DaemonStopNewerWrite},
		`{"status":"kept","reason":"other_instance"}`: {Status: native.DaemonStopKept, Reason: native.DaemonStopOtherInstance},
	} {
		encoded, err := native.EncodeDaemonSessionStopAnswer(native.SessionCallAnswer[native.DaemonSessionStop]{RequestID: moveEndID, Result: &want})
		require.NoError(t, err)
		require.JSONEq(t, `{"request_id":"`+moveEndID+`","result":`+text+`}`, string(encoded))
		got, err := native.DecodeDaemonSessionStopAnswer(encoded)
		require.NoError(t, err)
		require.Equal(t, &want, got.Result)
	}
	refusal := native.SessionCallAnswer[native.DaemonSessionState]{RequestID: moveEndID, Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 5000}}
	encoded, err := native.EncodeDaemonSessionReadAnswer(refusal)
	require.NoError(t, err)
	got, err := native.DecodeDaemonSessionReadAnswer(encoded)
	require.NoError(t, err)
	require.Equal(t, refusal, got)
}

func TestNoAnswerAboutASessionSaysTwoThings(t *testing.T) {
	t.Parallel()
	for _, state := range []native.DaemonSessionState{
		{Status: native.DaemonSessionNotHere, AbsenceKnown: true},
		{Status: native.DaemonSessionNotHere, Entries: []native.DaemonSessionEntry{{ClientInstanceID: "a1", Revision: 7, StoredAt: time.UnixMilli(1)}}},
		{Status: "elsewhere"},
	} {
		_, err := native.EncodeDaemonSessionReadAnswer(native.SessionCallAnswer[native.DaemonSessionState]{RequestID: moveEndID, Result: &state})
		require.Error(t, err, "%+v", state)
	}
	for _, stop := range []native.DaemonSessionStop{
		{Status: native.DaemonStopKept}, {Status: native.DaemonStopStopped, Reason: native.DaemonStopNewerWrite}, {Status: native.DaemonStopKept, Reason: "a_wish"}, {Status: "gone"},
	} {
		_, err := native.EncodeDaemonSessionStopAnswer(native.SessionCallAnswer[native.DaemonSessionStop]{RequestID: moveEndID, Result: &stop})
		require.Error(t, err, "%+v", stop)
	}
}
