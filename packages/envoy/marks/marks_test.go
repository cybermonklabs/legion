package marks_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
)

func TestJudgeConcludesFromOneReadingOfTheStore(t *testing.T) {
	const (
		now     = `{"store":"now"}`
		before  = `{"store":"before"}`
		stands  = `{"state":"stands","id":"0123456789abcdef0123456789abcdef","at":"2026-12-27T22:00:00Z","host":"h","title":"T"}`
		ended   = `{"state":"ended","id":"0123456789abcdef0123456789abcdef","at":"2026-12-27T22:00:00Z","host":"h","title":"T","reason":"resumed"}`
		later   = `{"state":"ended","id":"0123456789abcdef0123456789abcdef","at":"2026-12-27T22:00:00Z","host":"h","title":"T","reason":"a_later_reason"}`
		missing = ""
	)
	listed := marks.Owners{"theorem-session": {}}
	stored := func(value string) []byte {
		if value == missing {
			return nil
		}
		return []byte(value)
	}
	for _, row := range []struct {
		name           string
		owners         marks.Owners
		owner          string
		complete, mark string
		want           marks.Standing
	}{
		{"a mark that stands", listed, "theorem-session", now, stands, marks.Stands},
		{"an end", listed, "theorem-session", now, ended, marks.Ended},
		{"no mark in a store that is right", listed, "theorem-session", now, missing, marks.Absent},
		{"no mark after a loss, before the owner is back", listed, "theorem-session", missing, missing, marks.Unknown},
		{"no mark while complete names the store before", listed, "theorem-session", before, missing, marks.Unknown},
		{"no mark beside a complete that cannot be decoded", listed, "theorem-session", `{"store":"now","at":1}`, missing, marks.Unknown},
		{"a mark written again before complete", listed, "theorem-session", missing, stands, marks.Stands},
		{"an end written before complete", listed, "theorem-session", missing, ended, marks.Ended},
		{"a mark that cannot be decoded", listed, "theorem-session", now, later, marks.Unknown},
		{"a mark that cannot be decoded, of an owner that the stack does not list", listed, "legion", missing, later, marks.Unknown},
		{"an empty value", listed, "legion", missing, " ", marks.Unknown},
		{"no mark of an owner that the stack does not list", listed, "legion", missing, missing, marks.Absent},
		{"a standing mark of an owner that the stack does not list", listed, "legion", missing, stands, marks.Stands},
		{"no owner in the session's token", listed, "", missing, stands, marks.Absent},
		{"no owner on the stack", nil, "theorem-session", missing, missing, marks.Absent},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, mark := marks.Judge(row.owners, row.owner, "now", stored(row.complete), stored(row.mark))
			if got != row.want {
				t.Errorf("Judge = %v, want %v", got, row.want)
			}
			if counts := row.want == marks.Stands || row.want == marks.Unknown; got.Counts() != counts {
				t.Errorf("%v.Counts() = %t, want %t", got, got.Counts(), counts)
			}
			if known := row.want == marks.Stands || row.want == marks.Ended; (mark.Title == "T") != known {
				t.Errorf("Judge gives the mark %+v beside %v", mark, got)
			}
		})
	}
}

func TestAnOwnerIsGoneInTheStoreThatTheOperatorNamedAlone(t *testing.T) {
	t.Parallel()
	is := func(complete []byte) []bool {
		return []bool{marks.IsOwnerGoneIn("identity-a", complete), marks.MayOwnerBeGoneIn("identity-a", complete)}
	}
	for name, want := range map[string]bool{"identity-a": true, "identity-b": false} {
		complete, err := native.EncodeComplete(native.Complete{Store: name, IsOwnerGone: true})
		require.NoError(t, err)
		require.Equal(t, []bool{want, want}, is(complete), name)
	}
	require.Equal(t, []bool{false, false}, is(nil), "no key")
	require.Equal(t, []bool{false, true}, is([]byte(`{"store":7}`)), "nobody can decode it")
}

func TestMailWaitsWhereTheMailboxHoldsACopyAboveThePlace(t *testing.T) {
	at := func(number uint64) marks.Copy { return marks.Copy{Number: number, Mailbox: "now"} }
	lost := func(number uint64) marks.Copy { return marks.Copy{Number: number, Mailbox: "before"} }
	for _, row := range []struct {
		name                     string
		newest, place, firstHeld marks.Copy
		want                     bool
	}{
		{"the newest copy is above the place", at(813), at(812), at(5), true},
		{"all is handled", at(812), at(812), at(5), false},
		{"the place is above the newest copy", at(812), at(900), at(5), false},
		{"no place, and a copy", at(7), marks.Copy{}, at(5), true},
		{"no place, and no copy", marks.Copy{}, marks.Copy{}, at(5), false},
		{"the copy above the place has ended by age", at(813), at(812), at(900), false},
		{"the newest copy is the oldest that is held", at(813), at(812), at(813), true},
		{"a place of a lost mailbox, and no copy in the new one", marks.Copy{}, lost(812), at(1), true},
		{"a place of a lost mailbox above the new one's copies", at(3), lost(812), at(1), true},
		{"a newest copy of a lost mailbox", lost(812), at(0), at(1), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := marks.Waits(row.newest, row.place, row.firstHeld); got != row.want {
				t.Errorf("Waits(%+v, %+v, %+v) = %t, want %t", row.newest, row.place, row.firstHeld, got, row.want)
			}
		})
	}
}

func TestTheOwnersComeInOneOrder(t *testing.T) {
	t.Parallel()
	owners, err := marks.ParseOwners("theorem-session,legion,alpha")
	require.NoError(t, err)
	require.Equal(t, []string{"alpha", "legion", "theorem-session"}, owners.Sorted())
	none, err := marks.ParseOwners("")
	require.NoError(t, err)
	require.Empty(t, none.Sorted())
}

func TestParseOwnersReadsTheStacksSetting(t *testing.T) {
	for value, want := range map[string][]string{
		"":                       nil,
		"theorem-session":        {"theorem-session"},
		"legion,theorem-session": {"legion", "theorem-session"},
	} {
		owners, err := marks.ParseOwners(value)
		if got := slices.Sorted(maps.Keys(owners)); err != nil || !slices.Equal(got, want) {
			t.Errorf("ParseOwners(%q) = %v, %v; want %v", value, got, err, want)
		}
	}
	for _, value := range []string{",", "legion,", "legion,,x", "Legion", "a.b", "legion, x", "legion,legion"} {
		if owners, err := marks.ParseOwners(value); err == nil {
			t.Errorf("ParseOwners(%q) = %v, want a refusal", value, owners)
		}
	}
}

func TestAStoredAnswerCarriesItsIDWhateverElseItHolds(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	for stored, row := range map[string]struct {
		id     string
		isLeft bool
	}{
		`{"id":"` + id + `","state":"none"}`:                          {id, true},
		`{"id":"` + id + `","state":{"later":1},"id_of_more":[true]}`: {id, true},
		`{"id":"` + native.UndecodableMarkID + `","state":"none"}`:    {native.UndecodableMarkID, false},
		`{"ID":"` + id + `","state":"none"}`:                          {"", true},
		`{"id":"` + strings.ToUpper(id) + `"}`:                        {"", true},
		`{"id":"` + id[1:] + `"}`:                                     {"", true},
		`{"id":7}`:                                                    {"", true},
		`{"id":"` + id + `","state":"` + "\xff" + `"}`:                {id, true},
		`{"id":"` + id + `","state":"\ud800"}`:                        {id, true},
		`{"state":"none"}`:                                            {"", true},
		`["` + id + `"]`:                                              {"", true},
		`null`:                                                        {"", true},
		"":                                                            {"", true},
	} {
		require.Equal(t, row.id, marks.AnswerID([]byte(stored)), stored)
		of, isLeft := marks.AnsweredMark(native.MarkKindRoles, []byte(stored))
		require.Equal(t, row.isLeft, isLeft, stored)
		if isLeft {
			require.Equal(t, row.id, of, stored)
		} else {
			require.Empty(t, of, stored)
		}
	}
	of, isLeft := marks.AnsweredMark(native.MarkKindRoles, nil)
	require.False(t, isLeft || of != "" || marks.AnswerID(nil) != "")
	twice := []byte(`{"id":"` + native.UndecodableMarkID + `","id":"` + id + `","state":"none"}`)
	answer, err := native.DecodeAnswer(twice)
	require.NoError(t, err)
	require.Equal(t, answer.ID, marks.AnswerID(twice), "a decoder and AnswerID name the same mark")
}

func TestBothAnswersAreGoneOnceTwoLooksShowTheSame(t *testing.T) {
	t.Parallel()
	const one, two = "11111111111111111111111111111111", "22222222222222222222222222222222"
	never, removed := marks.Found{}, marks.Found{Revision: 8}
	is := func(id string) marks.Found {
		return marks.Found{Data: []byte(`{"id":"` + id + `","state":"later"}`), Revision: 9}
	}
	garbage := marks.Found{Data: []byte(`{}`), Revision: 9}
	held := marks.Found{Data: []byte(`{"id":"` + native.UndecodableMarkID + `","state":"none"}`), Revision: 9}
	heldUpTo := marks.Found{Data: []byte(`{"id":"` + native.UndecodableMarkID + `","state":"none","up_to":{"copy":7,"stores":"0123456789abcdef0123456789abcdef"}}`), Revision: 9}
	for name, row := range map[string]struct {
		left           marks.Left
		second         marks.Drain
		id, idOfTheTwo string
	}{
		"both were removed":          {marks.Left{Mail: removed, Roles: removed}, marks.DrainDone, "", ""},
		"neither held an answer":     {marks.Left{Mail: never, Roles: never}, marks.DrainDone, "", ""},
		"one is left":                {marks.Left{Mail: never, Roles: is(two)}, marks.DrainLeft, two, two},
		"two are left":               {marks.Left{Mail: is(one), Roles: is(two)}, marks.DrainLeft, one, two},
		"one names no mark":          {marks.Left{Mail: garbage, Roles: removed}, marks.DrainLeft, "", ""},
		"the role service holds one": {marks.Left{Mail: removed, Roles: held}, marks.DrainDone, "", ""},
		"the same under fan-out's":   {marks.Left{Mail: held, Roles: removed}, marks.DrainLeft, "", ""},
		"another form of that":       {marks.Left{Mail: removed, Roles: is(native.UndecodableMarkID)}, marks.DrainLeft, "", ""},
		"fan-out's form of that":     {marks.Left{Mail: removed, Roles: heldUpTo}, marks.DrainLeft, "", ""},
	} {
		require.Equal(t, marks.DrainAgain, row.left.Judge(nil, ""), "%s: one look can have missed an answer to the mark whose end is there", name)
		require.Equal(t, row.second, row.left.Judge(&row.left, ""), name)
		require.Equal(t, row.id, row.left.MarkID(), name)
		require.Equal(t, row.idOfTheTwo, row.left.MarkID("", two, one), name)
	}
	now := marks.Left{Mail: removed, Roles: removed}
	for name, before := range map[string]marks.Left{
		"a server that is behind has shown an earlier removal": {Mail: marks.Found{Revision: 5}, Roles: removed},
		"one that cannot read the answer has shown none":       {Mail: removed, Roles: never},
	} {
		require.Equal(t, marks.DrainAgain, now.Judge(&before, ""), name)
	}
	other := marks.Left{Mail: never, Roles: is(two)}
	require.Equal(t, marks.DrainLeft, other.Judge(nil, two))
	require.Equal(t, marks.DrainAgain, other.Judge(nil, one), "one look can have missed the answer to the mark that has ended")
	require.Equal(t, marks.DrainAgain, other.Judge(&marks.Left{Mail: removed, Roles: is(two)}, one))
	require.Equal(t, marks.DrainLeft, other.Judge(&other, one))
}
