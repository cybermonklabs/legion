package docs

import (
	"testing"
	"time"
)

func TestTheCloseMarginAdmitsAnUpdateAtItsEdgeAndRefusesOneAMicrosecondPastIt(t *testing.T) {
	t.Parallel()
	observed := time.Unix(1, 0)
	closedFor := time.Hour
	edge := closedFor - closeMargin
	if !observedBeforeClose(observed, edge, closedFor, closeMargin) {
		t.Errorf("the room took an update %s ago, of an issue closed %s ago: the gate refused it, want it admitted at the close margin's edge %s", edge, closedFor, closeMargin)
	}
	if past := edge - time.Microsecond; observedBeforeClose(observed, past, closedFor, closeMargin) {
		t.Errorf("the room took an update %s ago, of an issue closed %s ago: the gate admitted it, want it refused a microsecond past the close margin %s", past, closedFor, closeMargin)
	}
}

func TestAppendGateReadAfterAQueuedRebuildHoldsNothingOfTheRoom(t *testing.T) {
	t.Parallel()
	stored := appendGateRead{latest: 9, oldest: 3}
	for _, row := range []struct {
		name     string
		read     appendGateRead
		through  int64
		latest   int64
		intact   bool
		replaced bool
	}{
		{name: "no queued write", read: stored.after(nil), through: 5, latest: 9, intact: true},
		{
			name: "appends queued", read: stored.after(&pendingRoom{head: 12, appended: 3}),
			through: 5, latest: 12, intact: true,
		},
		{
			name:    "a rebuild queued",
			read:    stored.after(&pendingRoom{head: 10, appended: 1, rebuilt: true}),
			through: 5, latest: 10, intact: false, replaced: true,
		},
		{
			name:    "a rebuild queued, a room at the head it leaves",
			read:    stored.after(&pendingRoom{head: 10, appended: 1, rebuilt: true}),
			through: 10, latest: 10, intact: false, replaced: true,
		},
		{
			name:    "a rebuild queued, a room holding nothing",
			read:    stored.after(&pendingRoom{head: 10, appended: 1, rebuilt: true}),
			through: 0, latest: 10, intact: false, replaced: false,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.read.latest != row.latest {
				t.Errorf("the read's head after the queue is %d, want %d", row.read.latest, row.latest)
			}
			if intact := row.read.historyIntact(row.through); intact != row.intact {
				t.Errorf("a room holding every version through %d reads the history as intact=%t, want %t",
					row.through, intact, row.intact)
			}
			if replaced := historyReplaced(row.through, row.read.latest, row.read.historyIntact(row.through)); replaced != row.replaced {
				t.Errorf("a room holding every version through %d reads the history as replaced=%t, want %t",
					row.through, replaced, row.replaced)
			}
		})
	}
}
