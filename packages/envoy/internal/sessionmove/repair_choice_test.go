package sessionmove

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	stream     = "1767000000000000001"
	ownTopic   = "notifications.slack.C1"
	roleTopic  = "notifications.role.reviewer"
	newLink    = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	storedLink = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)

var (
	changedAt  = time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	repairedAt = changedAt.Add(5 * time.Hour)
	notKept    = []native.TransferLoss{{Since: changedAt.Add(-logKeeps), OpenStart: true}}
)

func changesOf(path string, sides ...native.Side) Path {
	stored := Path{Path: path, Link: storedLink}
	for i, side := range sides {
		stored.Changes = append(stored.Changes, Change{TransferID: idOf(string(rune('1' + i))), Place: uint64(i + 1), Side: side, Link: storedLink, At: changedAt, Ended: true})
	}
	return stored
}

func logWith(entries ...*ListEntry) reading {
	found := reading{log: LogState{ID: stream + ".7", First: 101}, entries: ListEntries{LogID: stream + ".7"}}
	for i, entry := range entries {
		entry.Seq = uint64(200 + i)
		if entry.List.LeftBy == nil {
			entry.List.Topics = []string{ownTopic}
			entry.List.From = &listentry.Position{LogID: stream + ".7", LogSeq: 150}
		}
		found.entries.Each = append(found.entries.Each, *entry)
	}
	return found
}

func oldPlace(stay uint64) OldState {
	return OldState{Log: stream, First: 101, Place: &Place{Seq: 170, Source: native.StartSourceServer, Stay: stay}, Topics: []string{ownTopic, roleTopic}, TopicsStay: stay}
}

var noOldPlace = OldState{Log: stream, First: 101, Lost: native.FloorUnknownConsumerMissing, Topics: []string{ownTopic, roleTopic}}

func damagedEntry() Entry { return Entry{Revision: 9, Damage: errors.New("it does not decode")} }

func TestTheNewRecordSaysWhatTheEvidenceShows(t *testing.T) {
	t.Parallel()
	const legacy, toNative = native.SideLegacy, native.SideNative
	bothTopics := []string{ownTopic, roleTopic}
	fromList := native.TransferStart{Seq: 150, Source: native.StartSourceNewSide, Log: stream, Topics: []string{ownTopic}}
	unknown := func(reason native.FloorUnknownReason, topics ...string) native.TransferStart {
		return native.TransferStart{Seq: 100, Source: native.StartSourceNone, Reason: reason, Log: stream, Topics: topics}
	}
	with := func(start native.TransferStart, change func(*native.TransferStart)) *native.TransferStart {
		change(&start)
		return &start
	}
	untouched := func(*native.TransferStart) {}
	dated := func(start *native.TransferStart) { start.At = changedAt }
	lost := func(start *native.TransferStart) { start.Lost = notKept }
	datedAndLost := func(start *native.TransferStart) { start.At, start.Lost = changedAt, notKept }
	withSession := func(found reading, session SessionRecord) reading { found.session = &session; return found }
	withMark := func(found reading, stay uint64) reading { found.mark = &Mark{Stay: stay}; return found }
	recordOf := func(record native.Transfer) Entry {
		record.State, record.OpenedAt = native.TransferClosed, changedAt.Add(-time.Hour)
		return Entry{Revision: 9, Record: record}
	}
	noPlaceTopics := noOldPlace
	noPlaceTopics.Topics, noPlaceTopics.ListErr = nil, ErrBadRow
	changing := OldState{Log: stream, First: 101, PlaceErr: ErrChanging, Topics: bothTopics}
	recordedStart := native.TransferStart{Seq: 130, At: changedAt, Source: native.StartSourceNewSide, Log: stream, Topics: bothTopics, Back: &native.TransferBack{EndOwed: &native.TransferEndOwed{Stay: 1}}}

	for name, tc := range map[string]struct {
		path   Path
		entry  Entry
		found  reading
		old    OldState
		isOpen bool
		kept   bool
		change *native.TransferStart
		stay   uint64
		before uint64
		start  *native.TransferStart
	}{
		"no change, and the old side has the place":    {path: changesOf("legacy"), old: oldPlace(0), found: logWith(), kept: true},
		"no change, and the old side is at work":       {path: changesOf("legacy"), old: changing, found: logWith(), kept: true},
		"no change, and no place anywhere":             {path: changesOf("legacy"), old: noOldPlace, found: logWith()},
		"no change on the new side":                    {path: changesOf("native"), old: noOldPlace, found: logWith(listed(0))},
		"to native, and the list names it":             {path: changesOf("native", toNative), old: noOldPlace, found: logWith(listed(1)), change: with(fromList, untouched)},
		"to native, and a later consumer still stands": {path: changesOf("native", toNative), old: oldPlace(2), found: logWith(listed(1)), change: with(fromList, untouched)},
		"to native, and its loss is not told yet": {path: changesOf("native", toNative), old: noOldPlace, found: withSession(logWith(listed(1)), SessionRecord{LostOf: 1, SetFor: 1}),
			change: with(fromList, lost)},
		"to native, and only the session record names it": {path: changesOf("native", toNative), old: noOldPlace, found: withSession(logWith(), SessionRecord{SetFor: 1}),
			change: with(unknown(native.FloorUnknownNoList, ownTopic), untouched)},
		"to native, and only a mark names it": {path: changesOf("native", toNative), old: noOldPlace, found: withMark(logWith(), 1),
			change: with(unknown(native.FloorUnknownNoList, ownTopic), untouched)},
		"to native, and the new side names a later one": {path: changesOf("native", toNative), old: noOldPlace, found: withSession(logWith(), SessionRecord{SetFor: 3}),
			change: with(unknown(native.FloorUnknownNoList, ownTopic), untouched)},
		"to native, not begun, and the consumer of the start stands": {path: changesOf("native", toNative), old: oldPlace(0), found: logWith(), isOpen: true, kept: true},
		"to native, not begun, and nothing of the old side stands":   {path: changesOf("native", toNative), old: noOldPlace, found: logWith(), isOpen: true},
		"to native again, not begun, with a place": {path: changesOf("native", toNative, legacy, toNative), old: oldPlace(2), found: logWith(endedByMove(2)), isOpen: true,
			before: 2, start: with(unknown(native.FloorUnknownConsumerMissing, bothTopics...), dated)},
		"to native again, not begun, without a place": {path: changesOf("native", toNative, legacy, toNative), old: noOldPlace, found: logWith(endedByMove(2)), isOpen: true,
			before: 2, start: with(unknown(native.FloorUnknownConsumerMissing, bothTopics...), dated)},
		"to native again, not begun, without topics": {path: changesOf("native", toNative, legacy, toNative), old: noPlaceTopics, found: logWith(endedByMove(2)), isOpen: true,
			before: 2, start: with(unknown(native.FloorUnknownConsumerMissing), datedAndLost)},
		"to native again, not begun, by the record": {path: changesOf("native", toNative, legacy, toNative), old: noOldPlace, found: logWith(endedByMove(2)), isOpen: true,
			entry:  recordOf(native.Transfer{TransferID: idOf("2"), To: legacy, Change: &native.TransferChange{TransferID: idOf("2"), Place: 2, Side: legacy, At: changedAt, Link: storedLink, Start: &recordedStart}}),
			before: 2, start: &recordedStart},
		"to legacy, and its consumer stands": {path: changesOf("legacy", toNative, legacy), old: oldPlace(2), found: logWith(endedByMove(2)), stay: 2,
			change: with(native.TransferStart{Seq: 170, Source: native.StartSourceServer, Log: stream, Topics: bothTopics}, lost)},
		"to legacy, and a later consumer stands": {path: changesOf("legacy", toNative, legacy), old: oldPlace(4), found: logWith(endedByMove(2)), stay: 2,
			change: with(native.TransferStart{Seq: 170, Source: native.StartSourceServer, Log: stream, Topics: bothTopics}, lost)},
		"to legacy by a move that turned round": {path: changesOf("legacy", toNative, legacy, toNative, legacy), old: oldPlace(2), found: logWith(endedByMove(2)), stay: 2,
			change: with(native.TransferStart{Seq: 170, Source: native.StartSourceServer, Log: stream, Topics: bothTopics}, lost)},
		"to legacy by the first move, which turned round": {path: changesOf("legacy", toNative, legacy), old: oldPlace(0), found: logWith(), kept: true, stay: 2},
		"to legacy, and the old side is at work":          {path: changesOf("legacy", toNative, legacy), old: changing, found: logWith(), kept: true, stay: 2},
		"to legacy, and the record knows what it owes": {path: changesOf("legacy", toNative, legacy, toNative, legacy), old: oldPlace(2), found: logWith(listed(1)), stay: 2, change: &recordedStart,
			entry: recordOf(native.Transfer{TransferID: idOf("2"), To: legacy, Change: &native.TransferChange{TransferID: idOf("2"), Place: 2, Side: legacy, At: changedAt, Link: storedLink, Start: &recordedStart}})},
		"to legacy, and the list has not ended": {path: changesOf("legacy", toNative, legacy), old: oldPlace(2), found: logWith(listed(1)), isOpen: true,
			before: 1, start: with(fromList, dated)},
		"to legacy, and no consumer stands": {path: changesOf("legacy", toNative, legacy), old: noOldPlace, found: logWith(listed(1)), isOpen: true,
			before: 1, start: with(fromList, dated)},
		"to legacy, and the consumer is from before the move": {path: changesOf("legacy", toNative, legacy), old: oldPlace(0), found: logWith(listed(1)), isOpen: true,
			before: 1, start: with(fromList, dated)},
		"to legacy, and the list has expired": {path: changesOf("legacy", toNative, legacy), old: noOldPlace, found: withSession(logWith(), SessionRecord{SetFor: 1}), isOpen: true,
			before: 1, start: with(unknown(native.FloorUnknownNoList, bothTopics...), dated)},
		"to legacy, and nothing stands anywhere": {path: changesOf("legacy", toNative, legacy), old: noOldPlace, found: logWith(), isOpen: true,
			before: 1, start: with(unknown(native.FloorUnknownNoList, bothTopics...), dated)},
		"to legacy from a session that began on native": {path: changesOf("legacy", legacy), old: noOldPlace, found: logWith(listed(0)), isOpen: true},
	} {
		if tc.entry.Revision == 0 {
			tc.entry = damagedEntry()
		}
		e := evidence{session: repaired, path: tc.path, entry: tc.entry, found: tc.found, old: tc.old}
		got := e.newRecord(idOf("f"), newLink, repairedAt)
		got.Run = idOf("c")
		if _, err := native.EncodeTransfer(got); err != nil {
			t.Errorf("%s: the record is refused: %v\n%+v", name, err, got)
			continue
		}
		newest := tc.path.newest()
		if isOpen := got.State == native.TransferOpen; isOpen != tc.isOpen || got.Kept != tc.kept || isOpen && (got.Step != native.TransferStepLogins || got.PathLink != newLink || got.Request != nil) {
			t.Errorf("%s: the record is %+v", name, got)
		}
		if !isSame(newest, got.Change) || newest != nil && (got.Change.Link != newest.Link || !tc.isOpen && newest.Side == legacy && got.Change.Start != nil && got.Change.Stay() != tc.stay) {
			t.Errorf("%s: the record names %+v, and the sign-in service %+v", name, got.Change, newest)
			continue
		}
		if newest != nil {
			sameStart(t, name, got.Change.Start, tc.change)
		}
		if (got.Before != nil) != (tc.before > 0) || got.Before != nil && got.Before.Stay() != tc.before {
			t.Errorf("%s: the stay before is %+v, and not %d", name, got.Before, tc.before)
			continue
		}
		if got.Before != nil {
			sameStart(t, name, got.Before.Start, tc.start)
		}
	}
}

func sameStart(t *testing.T, name string, got, want *native.TransferStart) {
	t.Helper()
	if (got == nil) != (want == nil) || got != nil && !(len(got.Topics) == 0 && len(want.Topics) == 0 || reflect.DeepEqual(got.Topics, want.Topics)) {
		t.Errorf("%s: the start is %+v, and not %+v", name, got, want)
		return
	}
	if got == nil {
		return
	}
	a, b := *got, *want
	a.Topics, b.Topics = nil, nil
	if !reflect.DeepEqual(a, b) {
		t.Errorf("%s: the start is %+v, and not %+v", name, a, b)
	}
}

func TestARecordIsJudgedByTheChangesOfTheSignInService(t *testing.T) {
	t.Parallel()
	const legacy, toNative = native.SideLegacy, native.SideNative
	recordAt := func(state native.TransferState, id string, to native.Side, place uint64, side native.Side, change string) Entry {
		record := native.Transfer{State: state, TransferID: id, To: to}
		if place > 0 {
			record.Change = &native.TransferChange{TransferID: change, Place: place, Side: side}
		}
		return Entry{Revision: 9, Record: record}
	}
	const open, closed = native.TransferOpen, native.TransferClosed
	later := damagedEntry()
	later.later = true
	for name, tc := range map[string]struct {
		path    Path
		entry   Entry
		last    *ListEntry
		want    verdict
		refusal string
	}{
		"no record and no change":                     {path: changesOf("legacy"), want: isInOrder},
		"no path and no record":                       {path: changesOf(PathNone), want: isInOrder},
		"no record, and it began on the new side":     {path: changesOf("native"), last: listed(0), want: isInOrder},
		"the record names the newest change":          {path: changesOf("native", toNative), entry: recordAt(closed, idOf("1"), toNative, 1, toNative, idOf("1")), last: listed(1), want: isInOrder},
		"no record, and a change":                     {path: changesOf("native", toNative), last: listed(1), want: needsRecord},
		"a damaged record":                            {path: changesOf("legacy"), entry: damagedEntry(), want: needsRecord},
		"a record that says unknown":                  {path: changesOf("legacy"), entry: recordAt(native.TransferUnknown, "", "", 0, "", ""), want: needsRecord},
		"a closed record behind":                      {path: changesOf("legacy", toNative, legacy), entry: recordAt(closed, idOf("1"), toNative, 1, toNative, idOf("1")), want: needsRecord},
		"a closed record of another change":           {path: changesOf("native", toNative), entry: recordAt(closed, idOf("a"), toNative, 1, toNative, idOf("a")), want: needsRecord},
		"an open move before its change":              {path: changesOf("legacy"), entry: recordAt(open, idOf("a"), toNative, 0, "", ""), want: goesOn},
		"an open move whose change is stored":         {path: changesOf("native", toNative), entry: recordAt(open, idOf("1"), toNative, 0, "", ""), want: goesOn},
		"an open move with its change":                {path: changesOf("native", toNative), entry: recordAt(open, idOf("1"), toNative, 1, toNative, idOf("1")), want: goesOn},
		"an open way back before its change":          {path: changesOf("native", toNative), entry: recordAt(open, idOf("a"), legacy, 1, toNative, idOf("1")), want: goesOn},
		"an open way back that another one went":      {path: changesOf("legacy", toNative, legacy), entry: recordAt(open, idOf("a"), legacy, 1, toNative, idOf("1")), want: goesOn},
		"an open move, and the operator turned it":    {path: changesOf("legacy", toNative, legacy), entry: recordAt(open, idOf("1"), toNative, 1, toNative, idOf("1")), want: needsRecord},
		"an open move to another one's same side":     {path: changesOf("native", toNative, legacy, toNative), entry: recordAt(open, idOf("1"), toNative, 1, toNative, idOf("1")), want: goesOn},
		"an open move before it, and another one won": {path: changesOf("native", toNative), entry: recordAt(open, idOf("a"), toNative, 0, "", ""), want: needsRecord},

		"a later version":                               {path: changesOf("legacy"), entry: later, refusal: "later_version"},
		"the path is unknown":                           {path: changesOf(PathUnknown, toNative), refusal: "path_unknown"},
		"the newest side is unknown":                    {path: changesOf("native", "sideways"), refusal: "path_unknown"},
		"the path and the newest change disagree":       {path: changesOf("legacy", toNative), refusal: "path_disagrees"},
		"the record names a later change":               {path: changesOf("native", toNative), entry: recordAt(closed, idOf("2"), legacy, 2, legacy, idOf("2")), refusal: "sign_in_is_behind"},
		"the record names a change, and the service no": {path: changesOf("legacy"), entry: recordAt(closed, idOf("1"), toNative, 1, toNative, idOf("1")), refusal: "sign_in_is_behind"},
		"the log names a later change":                  {path: changesOf("native", toNative), last: endedByMove(2), refusal: "sign_in_is_behind"},
		"the log names a change, and the service no":    {path: changesOf("legacy"), entry: damagedEntry(), last: listed(1), refusal: "sign_in_is_behind"},
	} {
		got, refusal := judge(repaired, tc.path, tc.entry, tc.last)
		switch {
		case tc.refusal == "" && (refusal != nil || got != tc.want):
			t.Errorf("%s: the verdict is %d (%v), and not %d", name, got, refusal, tc.want)
		case tc.refusal != "" && (refusal == nil || refusal.Code != tc.refusal):
			t.Errorf("%s: it is refused with %v, and not for %s", name, refusal, tc.refusal)
		case refusal != nil && strings.Contains(refusal.Text, "%!"):
			t.Errorf("%s: the refusal says %q", name, refusal.Text)
		}
	}
}

func TestALetterCanBeOwedOnlyForAWayBackThatNothingElseNames(t *testing.T) {
	t.Parallel()
	told := oldPlace(2)
	told.Told.Stay = 2
	for name, tc := range map[string]struct {
		path Path
		old  OldState
		want bool
	}{
		"it never came back":                  {changesOf("legacy"), oldPlace(0), false},
		"its letter is out":                   {changesOf("legacy"), told, false},
		"nobody noted its letter":             {changesOf("legacy"), oldPlace(2), true},
		"the new side serves it":              {changesOf("native"), oldPlace(2), false},
		"the sign-in service names a change":  {changesOf("legacy", native.SideNative, native.SideLegacy), oldPlace(2), false},
		"neither a consumer nor a note stand": {changesOf("legacy"), noOldPlace, false},
		"nobody can read which stay it is":    {changesOf("legacy"), OldState{PlaceErr: ErrChanging}, true},
		"and the new side serves it":          {changesOf("native"), OldState{PlaceErr: ErrChanging}, false},
	} {
		if got := (evidence{path: tc.path, old: tc.old}).letterMayBeOwed(); got != tc.want {
			t.Errorf("%s: %t", name, got)
		}
	}
}
