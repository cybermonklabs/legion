package rolelease_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

var (
	voidOne = strings.Repeat("1", 64)
	voidTwo = strings.Repeat("2", 64)
)

func TestWhichMessagesAreDoneByThePlace(t *testing.T) {
	t.Parallel()
	place := rolelease.Place{Number: 100, At: ago(time.Hour), Void: []string{voidOne, voidTwo}}
	early, late := place.At.Add(-time.Hour), place.At.Add(time.Hour)
	for _, row := range []struct {
		what   string
		place  rolelease.Place
		number uint64
		at     time.Time
		id     string
		done   bool
	}{
		{"before the place", place, 99, early, "m1", true},
		{"at the place", place, 100, place.At, "m1", true},
		{"behind the place", place, 101, place.At, "m1", false},
		{"behind the place, by an earlier clock", place, 101, early, "m1", false},
		{"one minute after it, under a lower number", place, 99, place.At.Add(time.Minute), "m1", true},
		{"later than one minute after it, under a lower number", place, 99, place.At.Add(time.Minute + 1), "m1", false},
		{"in a log that was made again", place, 1, late, "m1", false},
		{"a void copy", place, 150, late, voidTwo, true},
		{"another copy of the mover", place, 150, late, strings.Repeat("3", 64), false},
		{"no place", rolelease.Place{}, 1, early, "m1", false},
		{"no place, and void copies", rolelease.Place{Void: []string{voidOne}}, 1, early, voidOne, true},
		{"nobody knows its number", place, 0, early, "m1", false},
		{"nobody knows its time", place, 99, time.Time{}, "m1", false},
		{"nobody knows anything", rolelease.Place{}, 0, time.Time{}, "", false},
	} {
		if done := row.place.Done(row.number, row.at, row.id); done != row.done {
			t.Errorf("%s: done %t, want %t", row.what, done, row.done)
		}
	}
}

func TestTheLowerOfTwoPlacesCounts(t *testing.T) {
	t.Parallel()
	at := func(number uint64, age time.Duration, void ...string) rolelease.Place {
		return rolelease.Place{Number: number, At: ago(age), Void: void}
	}
	for _, row := range []struct {
		what       string
		one, other rolelease.Place
		want       rolelease.Place
	}{
		{"two numbers", at(100, time.Hour), at(90, 2*time.Hour), at(90, 2*time.Hour)},
		{"a lower number with a later time", at(100, 2*time.Hour), at(90, time.Hour), at(90, time.Hour)},
		{"one number at two times", at(100, time.Hour), at(100, 2*time.Hour), at(100, 2*time.Hour)},
		{"void copies in both", at(100, time.Hour, voidTwo), at(90, 2*time.Hour, voidOne, voidTwo), at(90, 2*time.Hour, voidOne, voidTwo)},
		{"void copies at the higher one", at(100, time.Hour, voidOne), at(90, 2*time.Hour), at(90, 2*time.Hour, voidOne)},
		{"one of them is none", at(100, time.Hour, voidOne), rolelease.Place{}, rolelease.Place{Void: []string{voidOne}}},
		{"two of none", rolelease.Place{}, rolelease.Place{}, rolelease.Place{}},
	} {
		for _, got := range []rolelease.Place{row.one.Lower(row.other), row.other.Lower(row.one)} {
			if !got.Equal(row.want) {
				t.Errorf("%s: %+v, want %+v", row.what, got, row.want)
			}
		}
	}
}

func TestARecordNamesTheSideThatServesOrTheOneThatAMoveLeaves(t *testing.T) {
	began := time.UnixMilli(1_800_000_000_000)
	for what, row := range map[string]struct {
		side, from rolelease.Side
		startedAt  time.Time
		want       rolelease.GroupNote
	}{
		"a listener serves":                   {rolelease.SideListener, "", time.Time{}, rolelease.GroupNote{Side: rolelease.SideListener, Number: 5}},
		"the service serves, still in a move": {rolelease.SideService, "", began, rolelease.GroupNote{Side: rolelease.SideService, Unfinished: true, Number: 5}},
		"a move leaves the service":           {rolelease.SideMoving, rolelease.SideService, began, rolelease.GroupNote{Side: rolelease.SideService, Stopped: true, Unfinished: true, Number: 5}},
		"a move that leaves no side":          {rolelease.SideMoving, "", time.Time{}, rolelease.GroupNote{Stopped: true, Number: 5}},
		"no record":                           {"", "", time.Time{}, rolelease.GroupNote{Number: 5}},
	} {
		if got := rolelease.NoteOf(row.side, row.from, row.startedAt, 5); !reflect.DeepEqual(got, row.want) {
			t.Errorf("%s: %+v, want %+v", what, got, row.want)
		}
	}
}
