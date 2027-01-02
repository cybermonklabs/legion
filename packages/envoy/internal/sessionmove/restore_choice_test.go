package sessionmove

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const repaired = "ses_repaired"

func idOf(char string) string { return strings.Repeat(char, 32) }

func recordedAt(place uint64, side native.Side, id string) Entry {
	return Entry{Revision: 1, Record: native.Transfer{State: native.TransferClosed, Change: &native.TransferChange{TransferID: id, Place: place, Side: side}}}
}

func storedAt(path string, place uint64, side native.Side, id string) Path {
	return Path{Path: path, Changes: []Change{{TransferID: id, Place: place, Side: side}}}
}

func listed(cameBy uint64) *ListEntry {
	list := listentry.List{Topics: []string{}}
	if cameBy > 0 {
		list.CameBy = &cameBy
	}
	return &ListEntry{Entry: listentry.Entry{List: list}}
}

func handed(cameBy uint64) *ListEntry {
	entry := listed(cameBy)
	entry.List.Handover = &listentry.HandoverTo{To: "ses_next"}
	return entry
}

func endedBySession(cameBy uint64) *ListEntry {
	entry := listed(cameBy)
	entry.List.Ended = "session"
	return entry
}

func endedByMove(leftBy uint64) *ListEntry {
	entry := listed(0)
	entry.List.Ended, entry.List.LeftBy = "move", &leftBy
	return entry
}

func TestEachSessionGetsThePathOfItsLineAfterARestore(t *testing.T) {
	t.Parallel()
	const legacy, toNative = native.SideLegacy, native.SideNative
	stored, ofRecord := idOf("a"), idOf("b")
	fromLog := func(place uint64, to native.Side) *Restore {
		return &Restore{To: to, TransferID: changeOfLog(repaired, place, to), Place: place}
	}
	for name, tc := range map[string]struct {
		path  Path
		entry Entry
		last  *ListEntry
		ended bool
		by    choiceBy
		want  *Restore
	}{
		"the stored change is the record's": {path: storedAt("native", 3, toNative, stored), entry: recordedAt(3, toNative, stored), last: listed(3), by: bySignIn},
		"the stored change is higher":       {path: storedAt("legacy", 4, legacy, stored), entry: recordedAt(3, toNative, ofRecord), last: listed(3), by: bySignIn},
		"the same number in another source": {path: storedAt("native", 3, toNative, stored), entry: recordedAt(3, legacy, ofRecord), last: endedByMove(3), by: bySignIn},
		"the stored path is unknown":        {path: storedAt(PathUnknown, 3, toNative, stored), entry: recordedAt(3, toNative, ofRecord), by: bySignIn, want: &Restore{To: toNative, TransferID: stored, Place: 3}},
		"the stored change is unknown too":  {path: storedAt(PathUnknown, 5, PathUnknown, stored), entry: recordedAt(3, toNative, ofRecord), by: byRecord, want: &Restore{To: toNative, TransferID: ofRecord, Place: 3}},
		"an older stored change":            {path: storedAt("native", 1, toNative, stored), entry: recordedAt(2, legacy, ofRecord), by: byRecord, want: &Restore{To: legacy, TransferID: ofRecord, Place: 2}},
		"a later list":                      {path: storedAt("legacy", 2, legacy, stored), entry: recordedAt(2, legacy, stored), last: listed(3), by: byLog, want: fromLog(3, toNative)},
		"a later list without a record":     {last: listed(3), by: byLog, want: fromLog(3, toNative)},
		"a later list that is handed over":  {entry: recordedAt(2, legacy, ofRecord), last: handed(3), by: byLog, want: fromLog(3, toNative)},
		"a later end by the session":        {entry: recordedAt(2, legacy, ofRecord), last: endedBySession(3), by: byLog, want: fromLog(3, toNative)},
		"a later end by a move back":        {entry: recordedAt(3, toNative, ofRecord), last: endedByMove(4), by: byLog, want: fromLog(4, legacy)},
		"the record and a list of it":       {entry: recordedAt(3, toNative, ofRecord), last: listed(3), by: byRecord, want: &Restore{To: toNative, TransferID: ofRecord, Place: 3}},
		"the record and an earlier list":    {entry: recordedAt(4, legacy, ofRecord), last: listed(3), by: byRecord, want: &Restore{To: legacy, TransferID: ofRecord, Place: 4}},
		"a damaged record and its list":     {entry: Entry{Revision: 1, Damage: errOtherSession}, last: listed(3), by: byLog, want: fromLog(3, toNative)},
		"a list that has not ended":         {last: listed(0), by: byList, want: &Restore{To: toNative}},
		"a list that is handed over":        {last: handed(0), by: byList, want: &Restore{To: toNative}},
		"a list that the session ended":     {last: endedBySession(0), by: byList, want: &Restore{To: toNative}},
		"a record without a change":         {entry: Entry{Revision: 1, Record: native.Transfer{State: native.TransferClosed}}, by: byNobody},
		"an open record without a change":   {entry: Entry{Revision: 1, Record: native.Transfer{State: native.TransferOpen}}, by: byNobody},
		"a damaged record alone":            {entry: Entry{Revision: 1, Damage: errOtherSession}, by: byNobody},

		"the old path has ended: the record leads there":            {entry: recordedAt(4, legacy, ofRecord), ended: true, by: byOperator},
		"the old path has ended: an unknown path led there":         {path: storedAt(PathUnknown, 4, legacy, stored), entry: recordedAt(3, toNative, ofRecord), ended: true, by: byOperator},
		"the old path has ended: the log leads there":               {entry: recordedAt(3, toNative, ofRecord), last: endedByMove(4), ended: true, by: byOperator},
		"the old path has ended: the stored change leads there too": {path: storedAt("legacy", 4, legacy, stored), entry: recordedAt(4, legacy, stored), ended: true, by: byOperator},
		"the old path has ended: a later change is stored":          {path: storedAt("native", 5, toNative, stored), entry: recordedAt(4, legacy, ofRecord), ended: true, by: bySignIn},
		"the old path has ended: the record leads to the new one":   {entry: recordedAt(3, toNative, ofRecord), ended: true, by: byRecord, want: &Restore{To: toNative, TransferID: ofRecord, Place: 3}},
		"the old path has ended: no change at all":                  {entry: Entry{Revision: 1, Record: native.Transfer{State: native.TransferClosed}}, ended: true, by: byNobody},
		"the old path has ended: an unknown path that led there":    {path: storedAt(PathUnknown, 4, legacy, stored), ended: true, by: byOperator},
	} {
		got := choosePath(repaired, tc.path, tc.entry, tc.last, tc.ended)
		if got.by != tc.by || (got.ask == nil) != (tc.want == nil) || got.ask != nil && *got.ask != *tc.want {
			t.Errorf("%s: it is by %v with the request %+v, and not by %v with %+v", name, got.by, got.ask, tc.by, tc.want)
		}
	}
}

func TestTheIDOfAChangeFromTheLogNamesItsSessionNumberAndPath(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, id := range []string{
		changeOfLog("ses_1", 2, native.SideNative), changeOfLog("ses_1", 2, native.SideLegacy), changeOfLog("ses_1", 3, native.SideNative),
		changeOfLog("ses_12", 2, native.SideNative), changeOfLog("ses_", 12, native.SideNative),
	} {
		if !native.ValidTransferID(id) || seen[id] {
			t.Errorf("%q is no id of a move, or the id of another change", id)
		}
		seen[id] = true
	}
	if got, want := changeOfLog("ses_1", 2, native.SideNative), "50117f8fbe25ba5010a555c7d614fecd"; got != want {
		t.Errorf("the change has the id %s, and every version of the command has to give it %s", got, want)
	}
}
