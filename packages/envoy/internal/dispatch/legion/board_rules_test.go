package legion

import (
	"strings"
	"testing"
	"time"
)

// TestSlotUseAnswersOneUsePerSlotState: the five uses a slot an issue holds of its own is put to,
// one case each, and the empty answer for an issue that holds no slot. A case names the phase of a
// child of the tree ("" for none), and childWorks is that phase's answer in ChildWork, as the
// rule's one reader, the board's cards, answers it over the tree's children, so a case here is the
// whole input. A child at a step of a role the deployment defines (PhaseStep) is a role at work, as
// a child in review is.
func TestSlotUseAnswersOneUsePerSlotState(t *testing.T) {
	slot := 3
	for _, want := range []struct {
		name  string
		phase string
		roles []string
		slot  *int
		child string
		use   string
	}{
		{"a worker is in a turn", PhaseImplementing, []string{"implementer"}, &slot, "", SlotUseWorking},
		{"an architect is in a turn", PhaseAccepting, []string{"architect"}, &slot, PhaseImplementing, SlotUseWorking},
		{"nobody is in a turn", PhaseImplementing, nil, &slot, "", SlotUseBetweenTurns},
		{"a person has not answered", PhaseAwaitingPerson, nil, &slot, "", SlotUseHeldPerson},
		{"a child of the tree works", PhaseAccepting, nil, &slot, PhaseReviewing, SlotUseHeldChildren},
		{"a child of the tree is at a step of a role the deployment defines", PhaseAccepting, nil, &slot, PhaseStep, SlotUseHeldChildren},
		{"no child of the tree works", PhaseAccepting, nil, &slot, PhaseAdmitted, SlotUseHeldIdle},
		{"the issue holds no slot of its own", PhaseImplementing, []string{"implementer"}, nil, "", ""},
	} {
		if use := SlotUse(want.phase, want.roles, want.slot, ChildWork[want.child]); use != want.use {
			t.Errorf("%s: SlotUse(%s) with a child in %q = %q, want %q", want.name, want.phase, want.child, use, want.use)
		}
	}
}

// TestCardWaitingAnswersOneReasonPerWait: the four reasons an issue waits for, one case each, the
// two waits of a parent in `awaiting_children`, and the nil answer for an issue that waits for
// nothing. Since is the phase entry, and the moment a person was asked where the issue waits for
// that person.
func TestCardWaitingAnswersOneReasonPerWait(t *testing.T) {
	entered := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	asked := time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC)
	answered := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	first, second := 1, 2
	for _, want := range []struct {
		name   string
		in     WaitingInput
		reason string
		since  time.Time
	}{
		{
			name:   "ready for the daemon to start it",
			in:     WaitingInput{Phase: PhaseAdmitted, Column: ColumnQueue, WaitingPlace: &first, PhaseSince: &entered},
			reason: WaitingReady, since: entered,
		},
		{
			name: "its wait on a person was answered, so it waits for a slot at the front",
			in: WaitingInput{
				Phase: PhaseAwaitingPerson, Column: ColumnQueue, WaitingPlace: &first, PhaseSince: &entered,
				WaitingOn: &Wait{Kind: "ask", Since: &asked, AnsweredAt: &answered},
			},
			reason: WaitingReady, since: entered,
		},
		{
			name:   "it started its work and waits for a slot to come back",
			in:     WaitingInput{Phase: PhaseImplementing, Column: ColumnImplementing, WaitingPlace: &second, PhaseSince: &entered},
			reason: WaitingSlot, since: entered,
		},
		{
			name: "a blocker link holds it",
			in: WaitingInput{
				Phase: PhaseAdmitted, Column: ColumnQueue, WaitingPlace: &second,
				BlockedBy: []string{"ACME-9"}, PhaseSince: &entered,
			},
			reason: WaitingBlocked, since: entered,
		},
		{
			name: "a person has not answered it",
			in: WaitingInput{
				Phase: PhaseAwaitingPerson, Column: ColumnAwaiting, PhaseSince: &entered,
				WaitingOn: &Wait{Kind: "gate", Since: &asked},
			},
			reason: WaitingPerson, since: asked,
		},
		{
			name: "its open children hold a parent waiting on them, which the daemon lists as blocked",
			in: WaitingInput{
				Phase: PhaseAwaitingChildren, Column: ColumnAwaitingChildren,
				BlockedBy: []string{"ACME-12"}, PhaseSince: &entered,
			},
			reason: WaitingBlocked, since: entered,
		},
		{
			name:   "a parent whose last child closed is ready for the pass that returns it",
			in:     WaitingInput{Phase: PhaseAwaitingChildren, Column: ColumnAwaitingChildren, PhaseSince: &entered},
			reason: WaitingReady, since: entered,
		},
	} {
		waiting := CardWaiting(want.in)
		if waiting == nil {
			t.Errorf("%s: CardWaiting = nil, want %s", want.name, want.reason)
			continue
		}
		if waiting.Reason != want.reason {
			t.Errorf("%s: CardWaiting = %s, want %s", want.name, waiting.Reason, want.reason)
		}
		if waiting.Since == nil || !waiting.Since.Equal(want.since) {
			t.Errorf("%s: the wait began at %v, want %v", want.name, waiting.Since, want.since)
		}
	}
	// An issue at work in its own slot, which neither the line nor the Queue column nor the
	// awaiting-a-person column holds, waits for nothing.
	atWork := WaitingInput{Phase: PhaseImplementing, Column: ColumnImplementing, PhaseSince: &entered}
	if waiting := CardWaiting(atWork); waiting != nil {
		t.Errorf("an issue at work in its slot waits for %+v, want nothing", *waiting)
	}
	// The issues a blocker link holds are on the wait, whatever the reason the rule answers.
	held := CardWaiting(WaitingInput{
		Phase: PhaseAdmitted, Column: ColumnQueue, BlockedBy: []string{"ACME-9", "ACME-10"}, PhaseSince: &entered,
	})
	if held == nil || len(held.BlockedBy) != 2 {
		t.Errorf("the blocked issue waits on %+v, want the two issues holding it", held)
	}
}

// TestColumnOfAnswersTheQueueForEachStateOfTheWaitingLine: the column rule over the three things a
// reader can know of the daemon's waiting line. A read that recorded no admission block knows
// no line at all (QueuedUnread), and the Queue is then the issues that are still `admitted` and
// hold no slot, which is the fallback both the board and the stored facts read here.
func TestColumnOfAnswersTheQueueForEachStateOfTheWaitingLine(t *testing.T) {
	slot := 2
	for _, want := range []struct {
		name   string
		phase  string
		slot   *int
		queued Queued
		column string
	}{
		{"the line names an unstarted issue", PhaseAdmitted, nil, QueuedYes, ColumnQueue},
		{"the line names a slot holder", PhaseAdmitted, &slot, QueuedYes, ColumnDesign},
		{"the line names an issue at work", PhaseImplementing, nil, QueuedYes, ColumnImplementing},
		{"the line names nobody of this issue", PhaseAdmitted, nil, QueuedNo, ColumnDesign},
		{"no block was read of an unstarted issue", PhaseAdmitted, nil, QueuedUnread, ColumnQueue},
		{"no block was read of a slot holder", PhaseAdmitted, &slot, QueuedUnread, ColumnDesign},
		{"no block was read of an issue at work", PhaseImplementing, nil, QueuedUnread, ColumnImplementing},
		{"no block was read of an issue waiting on a person", PhaseAwaitingPerson, nil, QueuedUnread, ColumnAwaiting},
		{"a blocker link holds a parent waiting on its children", PhaseAwaitingChildren, nil, QueuedYes, ColumnAwaitingChildren},
		{"no block was read of a parent waiting on its children", PhaseAwaitingChildren, nil, QueuedUnread, ColumnAwaitingChildren},
		{"the phase is on no column", PhaseDone, nil, QueuedUnread, ""},
	} {
		if column := ColumnOf(want.phase, want.slot, want.queued); column != want.column {
			t.Errorf("%s: ColumnOf(%s) = %q, want %q", want.name, want.phase, column, want.column)
		}
	}
}

// TestEachPhaseIsInOneColumn: PhaseColumns gives every phase of Columns the one column that lists
// it, and phaseColumns panics on a table that lists one phase in two columns, naming the phase
// and both columns, so such a table stops the package at start (PhaseColumns is read off Columns
// then) rather than put a card in one column and its hours under another.
func TestEachPhaseIsInOneColumn(t *testing.T) {
	listed := 0
	for _, column := range Columns {
		for _, phase := range column.Phases {
			listed++
			if got := PhaseColumns[phase]; got != column.ID {
				t.Errorf("PhaseColumns[%q] = %q, want %q, the column that lists it", phase, got, column.ID)
			}
		}
	}
	if len(PhaseColumns) != listed {
		t.Errorf("PhaseColumns holds %d phases, want the %d Columns lists", len(PhaseColumns), listed)
	}

	recovered := func() (value any) {
		defer func() { value = recover() }()
		phaseColumns([]Column{
			{"first", []string{PhaseMerging}},
			{"second", []string{PhaseAwaitingMerge, PhaseMerging}},
		})
		return nil
	}()
	message, ok := recovered.(string)
	if !ok {
		t.Fatalf("phaseColumns over a phase in two columns recovered %#v, want a panic with a message", recovered)
	}
	for _, named := range []string{PhaseMerging, "first", "second"} {
		if !strings.Contains(message, `"`+named+`"`) {
			t.Errorf("the panic %q does not name %q", message, named)
		}
	}
}
