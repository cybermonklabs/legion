package marks_test

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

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

func TestViewersAreThoseOfTheMarksOwnProjects(t *testing.T) {
	mark := native.Mark{ID: "1"}
	for _, row := range []struct {
		name     string
		projects *native.Projects
		want     []string
		known    bool
	}{
		{"the mark's projects", &native.Projects{ID: "1", Projects: []string{"DSP"}}, []string{"DSP"}, true},
		{"a session of no project", &native.Projects{ID: "1", Projects: []string{}}, nil, true},
		{"no value", nil, nil, false},
		{"another mark's projects", &native.Projects{ID: "0", Projects: []string{"DSP"}}, nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, known := marks.Viewers(mark, row.projects); known != row.known || !slices.Equal(got, row.want) {
				t.Errorf("Viewers = %v, %t; want %v, %t", got, known, row.want, row.known)
			}
		})
	}
}

func TestWhichReadingEndsAnAnswer(t *testing.T) {
	const own, other = "11111111111111111111111111111111", "22222222222222222222222222222222"
	at := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	mark := func(state, id, reason string) []byte {
		t.Helper()
		value, err := native.EncodeMark(native.Mark{State: state, ID: id, At: at, Host: "host", Title: "agent", Reason: reason})
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	complete := func(store string, gone bool) []byte {
		t.Helper()
		value, err := native.EncodeComplete(native.Complete{Store: store, IsOwnerGone: gone})
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	values := []struct {
		what       string
		mark       []byte
		ends, gone bool
	}{
		{"its own mark", mark(native.MarkStateStands, own, ""), false, false},
		{"the end of its own mark", mark(native.MarkStateEnded, own, native.MarkEndResumed), true, true},
		{"another mark", mark(native.MarkStateStands, other, ""), false, false},
		{"the end of another mark", mark(native.MarkStateEnded, other, native.MarkEndOperator), false, true},
		{"nothing", nil, false, true},
		{"what is no mark", []byte("{"), false, false},
	}
	for _, owner := range []struct {
		what     string
		store    string
		complete []byte
		gone     bool
	}{
		{"whose marks are complete", "store-1", complete("store-1", false), false},
		{"whose marks are not complete", "store-1", nil, false},
		{"that is gone", "store-1", complete("store-1", true), true},
		{"that was gone in another store", "store-2", complete("store-1", true), false},
		{"that is gone, in a store without an identity", "", complete("store-1", true), false},
		{"with a complete that nobody can decode", "store-1", []byte("{"), false},
	} {
		if got := marks.IsOwnerGoneIn(owner.store, owner.complete); got != owner.gone {
			t.Errorf("an owner %s is gone: %v, want %v", owner.what, got, owner.gone)
		}
		for _, value := range values {
			want := value.ends || owner.gone && value.gone
			if got := marks.Ends(own, owner.store, owner.complete, value.mark); got != want {
				t.Errorf("under an owner %s the key holds %s, which ends the mark of the answer: %v, want %v", owner.what, value.what, got, want)
			}
		}
	}
}

func TestAStoredAnswerCarriesItsIDWhateverElseItHolds(t *testing.T) {
	const id, noMark = "0123456789abcdef0123456789abcdef", "00000000000000000000000000000000"
	for stored, want := range map[string]string{
		`{"id":"` + id + `","state":"none"}`:                          id,
		`{"id":"` + id + `","state":{"later":1},"id_of_more":[true]}`: id,
		`{"id":"` + noMark + `","state":"none"}`:                      noMark,
		`{"ID":"` + id + `","state":"none"}`:                          "",
		`{"id":"` + strings.ToUpper(id) + `"}`:                        "",
		`{"id":"` + id[1:] + `"}`:                                     "",
		`{"id":7}`:                                                    "",
		`{"id":"` + id + `","state":"` + "\xff" + `"}`:                id,
		`{"id":"` + id + `","state":"\ud800"}`:                        id,
		`{"state":"none"}`:                                            "",
		`["` + id + `"]`:                                              "",
		`null`:                                                        "",
		"":                                                            "",
	} {
		if got := marks.AnswerID([]byte(stored)); got != want {
			t.Errorf("%s carries the id %q, want %q", stored, got, want)
		}
	}
	if got := marks.AnswerID(nil); got != "" {
		t.Errorf("no value carries the id %q", got)
	}
	repeated := []byte(`{"id":"` + noMark + `","state":"none","id":"` + id + `"}`)
	if answer, err := native.DecodeAnswer(repeated); err != nil || answer.ID != id || marks.AnswerID(repeated) != answer.ID {
		t.Errorf("of two ids the decoder takes %q (%v) and the rule %q", answer.ID, err, marks.AnswerID(repeated))
	}
	later := []byte(`{"id":"` + id + `","state":{"text":"` + strings.Repeat("x", 2*native.AnswerMaxBytes) + `"}}`)
	if got := marks.AnswerID(later); got != id {
		t.Errorf("a later form of %d bytes carries the id %q", len(later), got)
	}
}
