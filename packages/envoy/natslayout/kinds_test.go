package natslayout

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A setting is refused where one of its words is no kind, names a kind twice or gives a moment in another
// form, and where at any time a kind has changed over before one that has to change first: for the time
// before the first moment and from each moment on, whatever the clock says.
func TestASettingOfTheKindsIsReadOrRefusedByItsWordsAndTheirOrder(t *testing.T) {
	t.Parallel()
	senders := []string{"listener", "webhook-listener", "edge-listener", "dispatch-listener", "dispatch"}
	starts := []string{"daemon", "session daemon", "session " + strings.Join(senders, " "), "session daemon " + strings.Join(senders, " "), "jsread", "jsread topology", "topology daemon jsread",
		"daemon@2027-01-20T12:00:00Z", "daemon@until:2027-01-20T12:00:00Z", "daemon@2020-01-20T12:00:00Z session",
		"session dispatch@2027-01-20T12:00:00Z listener@until:2027-01-20T12:00:05Z",
		"topology@2027-01-20T12:00:00Z jsread@2027-01-20T12:00:00Z", "topology@2027-01-20T12:00:05Z jsread@2027-01-20T12:00:00Z",
		"jsread@until:2027-01-20T12:00:05Z topology@until:2027-01-20T12:00:00Z", "jsread topology@until:2027-01-20T12:00:00Z"}
	refused := map[string]struct{ value, names string }{
		"a word that is no kind":    {"session sessions", `"sessions"`},
		"a comma between two words": {"session,daemon", `"session,daemon"`},
		"topology alone":            {"topology", "topology without jsread"},
		"topology and the sessions": {"session topology", "topology without jsread"},

		"a moment with a part of a second":         {"session daemon@2027-01-20T12:00:00.5Z", `"daemon@2027-01-20T12:00:00.5Z"`},
		"a moment with a part that is zero":        {"daemon@2027-01-20T12:00:00.000Z", `"daemon@2027-01-20T12:00:00.000Z"`},
		"a moment in another zone":                 {"daemon@2027-01-20T13:00:00+01:00", `"daemon@2027-01-20T13:00:00+01:00"`},
		"a moment that names UTC as an offset":     {"daemon@2027-01-20T12:00:00+00:00", `"daemon@2027-01-20T12:00:00+00:00"`},
		"a moment without a zone":                  {"daemon@2027-01-20T12:00:00", `"daemon@2027-01-20T12:00:00"`},
		"a moment that is a day":                   {"daemon@2027-01-20", `"daemon@2027-01-20"`},
		"a day that no month has":                  {"daemon@2027-02-30T12:00:00Z", `"daemon@2027-02-30T12:00:00Z"`},
		"an empty moment":                          {"daemon@", `"daemon@"`},
		"an empty moment of the way back":          {"daemon@until:", `"daemon@until:"`},
		"another word before a moment":             {"daemon@from:2027-01-20T12:00:00Z", `"daemon@from:2027-01-20T12:00:00Z"`},
		"a moment of the sessions":                 {"session@2027-01-20T12:00:00Z", `"session@2027-01-20T12:00:00Z", and session takes no moment`},
		"a moment of the way back of the sessions": {"session@until:2027-01-20T12:00:00Z", `"session@until:2027-01-20T12:00:00Z", and session takes no moment`},
		"a moment of a word that is no kind":       {"sessions@2027-01-20T12:00:00Z", `"sessions@2027-01-20T12:00:00Z", which is no kind`},
		"a kind twice":                             {"daemon session daemon", "daemon twice"},
		"a kind with a moment and without":         {"daemon daemon@2027-01-20T12:00:00Z", "daemon twice"},
		"a kind with a moment there and one back":  {"daemon@2027-01-20T12:00:00Z daemon@until:2027-01-21T12:00:00Z", "daemon twice"},

		"topology five seconds before the readers": {"jsread@2027-01-20T12:00:05Z topology@2027-01-20T12:00:00Z",
			"from 2027-01-20T12:00:00Z on, BROKER_NATS_OWN_ACCOUNT_KINDS names topology without jsread"},
		"topology before the moment of the readers": {"jsread@2027-01-20T12:00:05Z topology",
			"before 2027-01-20T12:00:05Z, BROKER_NATS_OWN_ACCOUNT_KINDS names topology without jsread"},
		"the readers back five seconds before topology": {"jsread@until:2027-01-20T12:00:00Z topology@until:2027-01-20T12:00:05Z",
			"from 2027-01-20T12:00:00Z on, BROKER_NATS_OWN_ACCOUNT_KINDS names topology without jsread"},
		"the readers back and topology not": {"topology jsread@until:2027-01-20T12:00:00Z",
			"from 2027-01-20T12:00:00Z on, BROKER_NATS_OWN_ACCOUNT_KINDS names topology without jsread"},
		"topology after a passed moment of the readers": {"jsread@2020-01-20T12:00:00Z topology",
			"before 2020-01-20T12:00:00Z, BROKER_NATS_OWN_ACCOUNT_KINDS names topology without jsread"},
	}
	for _, sender := range senders {
		starts = append(starts, "session "+sender, sender+" daemon session")
		refused[sender+" alone"] = struct{ value, names string }{sender, sender + " without session"}
		refused[sender+" and the daemons"] = struct{ value, names string }{"daemon " + sender, sender + " without session"}
		refused[sender+" alone from a moment on"] = struct{ value, names string }{sender + "@2027-01-20T12:00:00Z",
			"from 2027-01-20T12:00:00Z on, BROKER_NATS_OWN_ACCOUNT_KINDS names " + sender + " without session"}
		refused[sender+" alone until a moment"] = struct{ value, names string }{sender + "@until:2027-01-20T12:00:00Z",
			"before 2027-01-20T12:00:00Z, BROKER_NATS_OWN_ACCOUNT_KINDS names " + sender + " without session"}
	}
	for _, value := range append(starts, "") {
		t.Run("changed kinds "+value, func(t *testing.T) {
			t.Parallel()
			kinds, err := ParseKinds("  " + strings.ReplaceAll(value, " ", "   ") + " ")
			require.NoError(t, err)
			require.Equal(t, value, kinds.String())
		})
	}
	for name, row := range refused {
		t.Run("changed kinds with "+name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseKinds(row.value)
			require.ErrorContains(t, err, KindsVariable)
			require.ErrorContains(t, err, row.names)
		})
	}
}

// Each kind of client that a layout places in an account is a word of the setting, each once, but for the
// static users of the hub's file and what sits in the system account.
func TestEachKindThatALayoutPlacesCanChangeOver(t *testing.T) {
	t.Parallel()
	kinds := changingKinds()
	require.Subset(t, kinds, append([]string{"topology", "jsread", "daemon", "operator", "clickhouse"}, nativeKinds...))
	require.NotContains(t, kinds, KindStatic)
	require.NotContains(t, kinds, "connection-cut")
	seen := map[string]bool{}
	for _, kind := range kinds {
		require.False(t, seen[kind], kind)
		seen[kind] = true
	}
}

// A word's moment moves its own kind at that second and no other: there from it on, or back from it on. A
// login of the kind ends with it, and one of a kind without a moment to come has no such end.
func TestAMomentOfTheSettingMovesItsKindAndNoOther(t *testing.T) {
	t.Parallel()
	moment := time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC)
	kinds, err := ParseKinds("session listener dispatch@2027-01-20T12:00:00Z daemon@until:2027-01-20T12:00:00Z")
	require.NoError(t, err)
	before, then := kinds.At(moment.Add(-time.Second)), kinds.At(moment)
	for _, row := range []struct {
		kind         string
		before, then bool
		until        time.Time
	}{
		{"dispatch", false, true, moment}, {"daemon", true, false, moment},
		{"session", true, true, time.Time{}}, {"listener", true, true, time.Time{}}, {"jsread", false, false, time.Time{}},
	} {
		require.Equal(t, row.before, before.Has(row.kind), row.kind)
		require.Equal(t, row.then, then.Has(row.kind), row.kind)
		require.Equal(t, row.until, before.Until(row.kind), row.kind)
		require.Zero(t, then.Until(row.kind), row.kind)
	}
}

// A session on the native path waits until the sessions, each kind of listener and Dispatch have changed
// over, and finds the path closed as soon as one of them is to go back.
func TestTheNativePathWaitsForEachKindThatItReaches(t *testing.T) {
	t.Parallel()
	every := strings.Join(nativeKinds, " ")
	moment := time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC)
	ready := func(setting string, at time.Time) (bool, string) {
		t.Helper()
		kinds, err := ParseKinds(setting)
		require.NoError(t, err)
		return kinds.At(at).NativeReady(), kinds.NativeEnds()
	}
	is, ends := ready(every, moment)
	require.True(t, is)
	require.Empty(t, ends)
	for _, kind := range senderKinds {
		without := strings.Join(strings.Fields(strings.ReplaceAll(" "+every+" ", " "+kind+" ", " ")), " ")
		is, _ = ready(without, moment)
		require.False(t, is, "without %s", kind)
		there := without + " " + kind + "@2027-01-20T12:00:00Z"
		is, ends = ready(there, moment.Add(-time.Second))
		require.False(t, is, there)
		require.Empty(t, ends)
		is, _ = ready(there, moment)
		require.True(t, is, there)
		back := kind + "@until:2027-01-20T12:00:00Z"
		is, ends = ready(without+" "+back, moment.Add(-time.Second))
		require.False(t, is, back)
		require.Equal(t, back, ends)
	}
	_, ends = ready(every+" daemon@until:2027-01-20T12:00:00Z", moment)
	require.Empty(t, ends, "no session on the native path needs the daemons")
}
