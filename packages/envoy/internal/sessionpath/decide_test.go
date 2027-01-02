package sessionpath_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/sessionpath"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func path(name string) *sessionpath.Told { return &sessionpath.Told{Path: name} }

func moved(name string, times int64) *sessionpath.Told {
	return &sessionpath.Told{Path: name, Moved: &times}
}

func tryAgain(told *sessionpath.Told) *sessionpath.Told {
	told.TryAgain = true
	return told
}

var (
	noRequest *sessionpath.Told
	noToken   = path("")
	unknown   = tryAgain(path("unknown"))
	oldOnly   = &sessionpath.Told{Path: "unknown", TryAgain: true, OldOnly: true}
)

var sideNames = map[sessionpath.Side]string{sessionpath.NotKnown: "not known", sessionpath.Old: "old", sessionpath.NotOld: "not old"}

type asked struct {
	name string
	told *sessionpath.Told
}

func everyRequest() []asked {
	return []asked{
		{"no request at hand", noRequest},
		{"no token, or a sign-in without paths", noToken},
		{"legacy, never moved", moved("legacy", 0)},
		{"legacy, moved twice", moved("legacy", 2)},
		{"legacy from an older sign-in", path("legacy")},
		{"none, never moved", moved("none", 0)},
		{"none from an older sign-in", path("none")},
		{"none, try again", tryAgain(moved("none", 0))},
		{"legacy, try again", tryAgain(moved("legacy", 0))},
		{"native, moved once", moved("native", 1)},
		{"native, never moved", moved("native", 0)},
		{"native from an older sign-in", path("native")},
		{"ended", moved("ended", 3)},
		{"unknown", unknown},
		{"unknown, no session can be on the new path", oldOnly},
		{"a path of a later release", moved("sideways", 0)},
	}
}

func decided(t *testing.T, read sessionpath.Read, seen sessionpath.Seen, want map[string]sessionpath.Side, otherwise sessionpath.Side) {
	t.Helper()
	named := map[string]bool{}
	for _, request := range everyRequest() {
		named[request.name] = true
		side, listed := want[request.name]
		switch {
		case request.name == "ended":
			side = sessionpath.NotOld
		case !listed:
			side = otherwise
		}
		got, _ := sessionpath.Decide(read, request.told, seen)
		require.Equal(t, sideNames[side], sideNames[got], "%s, %+v, %+v", request.name, read, seen)
	}
	for name := range want {
		require.True(t, named[name], "no request is named %q", name)
	}
}

var (
	answered = sessionpath.Seen{Answered: true, Whole: true}
	recorded = sessionpath.Seen{Answered: true, Whole: true, Record: true}
)

func TestTheRecordComesBeforeTheStoredPath(t *testing.T) {
	for _, row := range []struct {
		name string
		read sessionpath.Read
		side sessionpath.Side
		told map[string]sessionpath.Side
	}{
		{"a record that says unknown", sessionpath.Read{Found: sessionpath.SaysUnknown}, sessionpath.NotKnown, nil},
		{"an open record of a first move", sessionpath.Read{Found: sessionpath.Recorded, Open: true}, sessionpath.NotOld, nil},
		{"an open record after the change", sessionpath.Read{Found: sessionpath.Recorded, Open: true, Change: native.SideNative}, sessionpath.NotOld, nil},
		{"an open record whose way back has made its first step", sessionpath.Read{Found: sessionpath.Recorded, Open: true, Change: native.SideLegacy}, sessionpath.NotOld, nil},
		{"an open record that permits the delete", sessionpath.Read{Found: sessionpath.Recorded, Open: true, Delete: true, Change: native.SideNative}, sessionpath.NotOld, nil},
		{"a closed record on the new side", sessionpath.Read{Found: sessionpath.Recorded, Change: native.SideNative}, sessionpath.NotOld, nil},
		{"a closed record that went back", sessionpath.Read{Found: sessionpath.Recorded, Change: native.SideLegacy, Place: 3, Kept: true}, sessionpath.Old, nil},
	} {
		t.Run(row.name, func(t *testing.T) { decided(t, row.read, recorded, row.told, row.side) })
	}
}

func TestWithoutARecordedChangeTheStoredPathDecides(t *testing.T) {
	served := map[string]sessionpath.Side{
		"no request at hand":                         sessionpath.Old,
		"no token, or a sign-in without paths":       sessionpath.Old,
		"legacy, never moved":                        sessionpath.Old,
		"legacy from an older sign-in":               sessionpath.Old,
		"none, never moved":                          sessionpath.Old,
		"none from an older sign-in":                 sessionpath.Old,
		"native, moved once":                         sessionpath.NotOld,
		"native, never moved":                        sessionpath.NotOld,
		"native from an older sign-in":               sessionpath.NotOld,
		"unknown, no session can be on the new path": sessionpath.Old,
	}
	for _, row := range []struct {
		name string
		read sessionpath.Read
		seen sessionpath.Seen
	}{
		{"no record", sessionpath.Read{Found: sessionpath.NoRecord}, answered},
		{"a move that was given up", sessionpath.Read{Found: sessionpath.Recorded, Kept: true}, recorded},
		{"the right or the bucket is missing from the start", sessionpath.Read{Found: sessionpath.NoStore}, sessionpath.Seen{}},
	} {
		t.Run(row.name, func(t *testing.T) { decided(t, row.read, row.seen, served, sessionpath.NotKnown) })
	}
	t.Run("the session's program named another path since", func(t *testing.T) {
		elsewhere := answered
		elsewhere.Elsewhere = true
		side, _ := sessionpath.Decide(sessionpath.Read{Found: sessionpath.NoRecord}, nil, elsewhere)
		require.Equal(t, sessionpath.NotOld, side)
		side, _ = sessionpath.Decide(sessionpath.Read{Found: sessionpath.NoRecord}, moved("legacy", 0), elsewhere)
		require.Equal(t, sessionpath.Old, side)
	})
}

func TestAnUnreadRecordServesOnlyASessionThatNeverMoved(t *testing.T) {
	byNumber := map[string]sessionpath.Side{
		"legacy, never moved": sessionpath.Old,
		"none, never moved":   sessionpath.Old,
	}
	byTheScan := map[string]sessionpath.Side{
		"legacy, never moved":                        sessionpath.Old,
		"none, never moved":                          sessionpath.Old,
		"no token, or a sign-in without paths":       sessionpath.Old,
		"legacy from an older sign-in":               sessionpath.Old,
		"none from an older sign-in":                 sessionpath.Old,
		"unknown, no session can be on the new path": sessionpath.Old,
	}
	for _, row := range []struct {
		name string
		seen sessionpath.Seen
		want map[string]sessionpath.Side
	}{
		{"before the first good read", sessionpath.Seen{}, byNumber},
		{"without a whole scan", sessionpath.Seen{Answered: true}, byNumber},
		{"after a whole scan", answered, byTheScan},
		{"without a whole scan, a record seen", sessionpath.Seen{Answered: true, Record: true}, nil},
		{"after a whole scan, a record seen", recorded, nil},
	} {
		for _, read := range []sessionpath.Read{{Found: sessionpath.Unread}, {Found: sessionpath.NoStore}} {
			if read.Found == sessionpath.NoStore && !row.seen.Answered {
				continue
			}
			t.Run(fmt.Sprintf("%s, found %d", row.name, read.Found), func(t *testing.T) {
				decided(t, read, row.seen, row.want, sessionpath.NotKnown)
			})
		}
	}
}

func TestNotTheOldSideStaysWhileNothingElseIsKnown(t *testing.T) {
	for _, read := range []sessionpath.Read{{Found: sessionpath.Unread}, {Found: sessionpath.SaysUnknown}, {Found: sessionpath.NoStore}} {
		stopped := recorded
		stopped.Last = sessionpath.NotOld
		decided(t, read, stopped, nil, sessionpath.NotOld)
		served := recorded
		served.Last = sessionpath.Old
		decided(t, read, served, nil, sessionpath.NotKnown)
	}
	gaveUp := sessionpath.Read{Found: sessionpath.Recorded, Kept: true}
	side, _ := sessionpath.Decide(gaveUp, nil, sessionpath.Seen{Last: sessionpath.NotOld, Record: true})
	require.Equal(t, sessionpath.Old, side)
}

func TestAnAnswerThatIsNotKnownNamesWhatIsMissing(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.putRecord("ses_given_up", closed, kept)
	h.putRecord("ses_back", closed, went(native.SideLegacy, morning), startsOnTheOldSide)
	require.Equal(t, sessionpath.Old, h.Ask(h.ctx, "ses_back", moved("legacy", 1)).Side)
	for _, c := range []struct {
		session string
		told    *sessionpath.Told
		lacks   sessionpath.Lack
	}{
		{"ses_none", path("unknown"), sessionpath.LacksPath},
		{"ses_none", tryAgain(moved("none", 0)), sessionpath.LacksPath},
		{"ses_none", moved("unknown", 2), sessionpath.LacksPath},
		{"ses_none", moved("legacy", 2), sessionpath.LacksMove},
		{"ses_given_up", moved("legacy", 2), sessionpath.LacksMove},
		{"ses_back", moved("legacy", 2), sessionpath.LacksMove},
	} {
		answer := h.Ask(h.ctx, c.session, c.told)
		answer.Back = sessionpath.Return{}
		require.Equal(t, sessionpath.Answer{Lack: c.lacks, Moved: c.session == "ses_back", CameBack: c.session == "ses_back"}, answer, "%s told %+v", c.session, *c.told)
	}
	h.fails(down)
	require.Equal(t, sessionpath.Answer{Lack: sessionpath.LacksRead, Unanswered: true}, h.Ask(h.ctx, "ses_none", tryAgain(path("none"))))
}

func TestTheWordThatAnotherListenerHeardCountsHere(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	old, elsewhere := sessionpath.Answer{Side: sessionpath.Old}, sessionpath.Answer{Side: sessionpath.NotOld, Word: true}
	says := func(want sessionpath.Answer, news, heard bool) {
		t.Helper()
		require.Equal(t, news, heard, "whether it is news")
		require.Equal(t, want, h.Ask(h.ctx, session, nil))
		require.Equal(t, want.Side == sessionpath.NotOld, h.Last(session, nil).Side == sessionpath.NotOld, "from memory")
	}
	says(old, false, h.Hear(session, false))
	says(elsewhere, true, h.Hear(session, true))
	says(elsewhere, false, h.Hear(session, true))
	says(old, true, h.Hear(session, false))

	require.Equal(t, elsewhere, h.Ask(h.ctx, session, moved("native", 1)), "its own program says so")
	says(elsewhere, false, h.Hear(session, true))
	says(old, true, h.Hear(session, false))

	h.putRecord("ses_back", closed, went(native.SideLegacy, morning), startsOnTheOldSide)
	back := h.Ask(h.ctx, "ses_back", nil)
	require.Equal(t, sessionpath.Old, back.Side)
	over := back
	over.Side, over.Word = sessionpath.NotOld, true
	require.Equal(t, over, h.Ask(h.ctx, "ses_back", moved("ended", 1)), "no move records the end of its path")
	require.Equal(t, over, h.Ask(h.ctx, "ses_back", nil), "a repair and a relay go by the word")
	require.Equal(t, over.Side, h.Last("ses_back", nil).Side)
	require.Equal(t, back, h.Ask(h.ctx, "ses_back", moved("legacy", 1)), "the end was taken back")

	h.putRecord(session)
	open := sessionpath.Answer{Side: sessionpath.NotOld, Moved: true}
	require.Equal(t, open, h.Ask(h.ctx, session, nil), "the record alone")
	open.Word = true
	says(open, true, h.Hear(session, true))
	open.Word = false
	says(open, true, h.Hear(session, false))
}

func TestARequestWithoutAPathGoesByWhatTheNewPathShows(t *testing.T) {
	old, notOld, notKnown := sessionpath.Old, sessionpath.NotOld, sessionpath.NotKnown
	for _, row := range []struct {
		name                     string
		read                     sessionpath.Read
		seen                     sessionpath.Seen
		nothing, unread, serving sessionpath.Side
	}{
		{"no record", sessionpath.Read{Found: sessionpath.NoRecord}, answered, old, notKnown, notOld},
		{"a move that was given up", sessionpath.Read{Found: sessionpath.Recorded, Kept: true}, recorded, old, notKnown, notOld},
		{"the right or the bucket is missing from the start", sessionpath.Read{Found: sessionpath.NoStore}, sessionpath.Seen{}, old, notKnown, notOld},
		{"a closed record that went back", sessionpath.Read{Found: sessionpath.Recorded, Change: native.SideLegacy, Place: 2, Kept: true}, recorded, old, old, old},
		{"a closed record on the new side", sessionpath.Read{Found: sessionpath.Recorded, Change: native.SideNative}, recorded, notOld, notOld, notOld},
		{"an open record", sessionpath.Read{Found: sessionpath.Recorded, Open: true}, recorded, notOld, notOld, notOld},
		{"a record that says unknown", sessionpath.Read{Found: sessionpath.SaysUnknown}, recorded, notKnown, notKnown, notKnown},
		{"no answer after a whole scan", sessionpath.Read{Found: sessionpath.Unread}, answered, old, notKnown, notKnown},
		{"no answer without a whole scan", sessionpath.Read{Found: sessionpath.Unread}, sessionpath.Seen{Answered: true}, notKnown, notKnown, notKnown},
	} {
		for there, want := range map[sessionpath.There]sessionpath.Side{sessionpath.NothingThere: row.nothing, sessionpath.ThereUnread: row.unread, sessionpath.ServedThere: row.serving} {
			side, _ := sessionpath.Decide(row.read, &sessionpath.Told{There: there}, row.seen)
			require.Equal(t, sideNames[want], sideNames[side], "%s, there %d", row.name, there)
		}
	}
	never := moved("legacy", 0)
	never.There = sessionpath.ServedThere
	side, _ := sessionpath.Decide(sessionpath.Read{Found: sessionpath.NoRecord}, never, answered)
	require.Equal(t, sessionpath.Old, side, "the session's own word comes before what the new path shows")
}

func TestWhatTheNewPathShowsHoldsUntilALookFindsNothing(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	there := func(shown sessionpath.There) *sessionpath.Told { return &sessionpath.Told{There: shown} }
	elsewhere := sessionpath.Answer{Side: sessionpath.NotOld, Word: true}
	require.Equal(t, sessionpath.Answer{Lack: sessionpath.LacksList}, h.Ask(h.ctx, session, there(sessionpath.ThereUnread)))
	require.Equal(t, elsewhere, h.Ask(h.ctx, session, there(sessionpath.ServedThere)))
	require.Equal(t, elsewhere, h.Ask(h.ctx, session, nil), "a repair and a relay")
	stands := elsewhere
	stands.Lack = sessionpath.LacksList
	require.Equal(t, stands, h.Ask(h.ctx, session, there(sessionpath.ThereUnread)))
	require.Equal(t, sessionpath.Answer{Side: sessionpath.Old}, h.Ask(h.ctx, session, there(sessionpath.NothingThere)))
}
