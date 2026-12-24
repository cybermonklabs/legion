package legion

import (
	"encoding/json"
	"fmt"
	"time"
)

const (
	ColumnQueue            = "queue"
	ColumnDesign           = "design"
	ColumnPlanning         = "planning"
	ColumnImplementing     = "implementing"
	ColumnTesting          = "testing"
	ColumnReviewing        = "reviewing"
	ColumnStep             = "step"
	ColumnAccepting        = "accepting"
	ColumnRetro            = "retro"
	ColumnMerging          = "merging"
	ColumnVerifying        = "verifying"
	ColumnAwaitingChildren = "awaiting_children"
	ColumnAwaiting         = "awaiting_person"
	ColumnHeld             = "held"
)

type Column struct {
	ID     string
	Phases []string
}

var Columns = []Column{
	{ColumnQueue, nil},
	{ColumnDesign, []string{PhaseAdmitted}},
	{ColumnPlanning, []string{PhasePlanning}},
	{ColumnImplementing, []string{PhaseImplementing}},
	{ColumnTesting, []string{PhaseTesting}},
	{ColumnReviewing, []string{PhaseReviewing}},
	{ColumnStep, []string{PhaseStep}},
	{ColumnAccepting, []string{PhaseAccepting}},
	{ColumnRetro, []string{PhaseRetro}},
	{ColumnMerging, []string{PhaseMerging, PhaseAwaitingMerge}},
	{ColumnVerifying, []string{PhaseVerifying}},
	{ColumnAwaitingChildren, []string{PhaseAwaitingChildren}},
	{ColumnAwaiting, []string{PhaseAwaitingPerson}},
	{ColumnHeld, []string{PhaseHeld}},
}

var PhaseColumns = phaseColumns(Columns)

func phaseColumns(columns []Column) map[string]string {
	byPhase := map[string]string{}
	for _, column := range columns {
		for _, phase := range column.Phases {
			if placed, held := byPhase[phase]; held {
				panic(fmt.Sprintf("legion: phase %q is in column %q and in column %q; a phase is in one column", phase, placed, column.ID))
			}
			byPhase[phase] = column.ID
		}
	}
	return byPhase
}

var WorkingColumns = columnSpan(Columns, ColumnPlanning, ColumnMerging)

func columnSpan(columns []Column, first, last string) map[string]bool {
	span := map[string]bool{}
	in := false
	for _, column := range columns {
		if column.ID == first {
			in = true
		}
		if in {
			span[column.ID] = true
		}
		if column.ID == last {
			if !in {
				break
			}
			return span
		}
	}
	panic(fmt.Sprintf("legion: the columns hold no span from %q to %q", first, last))
}

type Queued int

const (
	QueuedUnread Queued = iota
	QueuedNo
	QueuedYes
)

func ColumnOf(phase string, slot *int, queued Queued) string {
	column, named := PhaseColumns[phase]
	switch queued {
	case QueuedYes:
		if !named || (slot == nil && !WorkingColumns[column] && column != ColumnAwaitingChildren) {
			return ColumnQueue
		}
	case QueuedUnread:
		if waitingForASlot(phase, slot) {
			return ColumnQueue
		}
	}
	return column
}

func waitingForASlot(phase string, slot *int) bool {
	return phase == PhaseAdmitted && slot == nil
}

const (
	SlotUseWorking      = "working"
	SlotUseBetweenTurns = "between_turns"
	SlotUseHeldChildren = "held_children"
	SlotUseHeldPerson   = "held_person"
	SlotUseHeldIdle     = "held_idle"
)

var heldForChildren = map[string]bool{
	PhaseAccepting:     true,
	PhaseAwaitingMerge: true,
}

var ChildWork = map[string]bool{
	PhaseImplementing: true,
	PhaseTesting:      true,
	PhaseReviewing:    true,
	PhaseStep:         true,
}

func SlotUse(phase string, roles []string, slot *int, childWorks bool) string {
	if slot == nil {
		return ""
	}
	switch {
	case len(roles) > 0:
		return SlotUseWorking
	case phase == PhaseAwaitingPerson:
		return SlotUseHeldPerson
	case !heldForChildren[phase]:
		return SlotUseBetweenTurns
	case childWorks:
		return SlotUseHeldChildren
	default:
		return SlotUseHeldIdle
	}
}

const (
	WaitingReady   = "ready"
	WaitingSlot    = "slot"
	WaitingBlocked = "blocked"
	WaitingPerson  = "person"
)

type Wait struct {
	Kind       string
	Since      *time.Time
	AnsweredAt *time.Time
}

func ParseWait(value []byte) (*Wait, bool) {
	var wait struct {
		Kind       string     `json:"kind"`
		Since      *time.Time `json:"since"`
		AnsweredAt *time.Time `json:"answeredAt"`
	}
	if err := json.Unmarshal(value, &wait); err != nil || wait.Kind == "" {
		return nil, false
	}
	return &Wait{Kind: wait.Kind, Since: wait.Since, AnsweredAt: wait.AnsweredAt}, true
}

func ParseSlot(value []byte) (*int, bool) {
	var slot *int
	if err := json.Unmarshal(value, &slot); err != nil {
		return nil, false
	}
	return slot, true
}

type Waiting struct {
	Reason    string
	Since     *time.Time
	BlockedBy []string
}

type WaitingInput struct {
	Phase        string
	Column       string
	WaitingPlace *int
	BlockedBy    []string
	PhaseSince   *time.Time
	WaitingOn    *Wait
}

func CardWaiting(in WaitingInput) *Waiting {
	if in.Column == ColumnAwaitingChildren {
		return &Waiting{Reason: WaitingBlocked, Since: in.PhaseSince, BlockedBy: in.BlockedBy}
	}
	placed := in.WaitingPlace != nil || in.Column == ColumnQueue
	if !placed && in.Column != ColumnAwaiting {
		return nil
	}
	onPerson := !placed || (in.WaitingOn != nil && in.WaitingOn.AnsweredAt == nil)
	waiting := Waiting{Reason: WaitingReady, BlockedBy: in.BlockedBy}
	switch {
	case placed && len(in.BlockedBy) > 0:
		waiting.Reason = WaitingBlocked
	case placed && in.Column != ColumnQueue && in.Phase != PhaseAwaitingPerson:
		waiting.Reason = WaitingSlot
	case onPerson:
		waiting.Reason = WaitingPerson
	}
	waiting.Since = in.PhaseSince
	if onPerson && in.WaitingOn != nil && in.WaitingOn.Since != nil {
		waiting.Since = in.WaitingOn.Since
	}
	return &waiting
}
