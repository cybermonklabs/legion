package legion

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"time"
)

// State is a daemon's state as Dispatch records it: its issues, its admission block, the settings
// it reports, the members of its daemon block a whole read checks (Daemon), and nothing else of the
// document.
type State struct {
	Issues    map[string]Issue           `json:"issues"`
	Admission *Admission                 `json:"admission,omitempty"`
	Settings  map[string]json.RawMessage `json:"settings,omitempty"`
	Daemon    *Daemon                    `json:"daemon,omitempty"`
}

// Daemon is the state's daemon block in the members a whole read checks.
type Daemon struct {
	Project       string `json:"project"`
	SchemaVersion *int64 `json:"schemaVersion,omitempty"`
	StateSeq      *int64 `json:"stateSeq,omitempty"`
	StateID       string `json:"stateId,omitempty"`
	StateRun      string `json:"stateRun,omitempty"`
}

// Admission is the admission block in the members Dispatch records. Every member is optional and
// every other field of the block is ignored, so a daemon that grows one (dispatch://INFRA-980's
// `trees`, which is read here the day a daemon sends it) is recorded, not refused.
type Admission struct {
	Cap       *int           `json:"cap,omitempty"`
	P0Holders *int           `json:"p0Holders,omitempty"`
	Active    []string       `json:"active,omitempty"`
	Waiting   []string       `json:"waiting,omitempty"`
	Trees     []string       `json:"trees,omitempty"`
	Blocked   []BlockedIssue `json:"blocked,omitempty"`
	Rank      *AdmissionRank `json:"rank,omitempty"`
	Held      []HeldIssue    `json:"-"`
}

// AdmissionRank records the daemon's delivery rank for the waiting line.
type AdmissionRank struct {
	Setting string      `json:"setting,omitempty" enum:"priority_first,board_rank_alone"`
	Order   []string    `json:"order" nullable:"false"`
	ReadAt  *time.Time  `json:"readAt"`
	Unread  *RankUnread `json:"unread"`
}

// MarshalJSON writes an empty order as an array even when no order was recorded.
func (rank AdmissionRank) MarshalJSON() ([]byte, error) {
	type wire AdmissionRank
	if rank.Order == nil {
		rank.Order = []string{}
	}
	return json.Marshal(wire(rank))
}

// RankUnread is why the waiting line lacks a current rank and when it stopped having one.
type RankUnread struct {
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
}

// BlockedIssue is one entry of `admission.blocked`: the issue, and the issues nobody has finished
// that hold it (record.BlockedIssue on the daemon's side).
type BlockedIssue struct {
	Issue     string   `json:"issue"`
	BlockedBy []string `json:"blockedBy,omitempty"`
}

// HeldIssue is one entry of `admission.held`: the issue, and the daemon's word for why it is held.
type HeldIssue struct {
	Issue  string `json:"issue"`
	Reason string `json:"reason"`
}

const HoldDesignGate = "design_gate"

type admissionFields Admission

type admissionObservation struct {
	*admissionFields
	Held []HeldIssue `json:"held,omitempty"`
}

func (admission *Admission) UnmarshalJSON(value []byte) error {
	wire := admissionObservation{admissionFields: (*admissionFields)(admission)}
	if err := json.Unmarshal(value, &wire); err != nil {
		return err
	}
	admission.Held = wire.Held
	return nil
}

// Issue is one issue of the daemon's record, in the fields Dispatch observes.
type Issue struct {
	Key        string            `json:"key"`
	Phase      string            `json:"phase"`
	Generation int64             `json:"generation,omitempty"`
	StepRole   string            `json:"stepRole,omitempty"`
	Tree       *string           `json:"tree,omitempty"`
	Slot       *Slot             `json:"slot,omitempty"`
	WaitingOn  json.RawMessage   `json:"waitingOn,omitempty"`
	Architect  *Claim            `json:"architect,omitempty"`
	Workers    map[string]Worker `json:"workers,omitempty"`
}

// Slot is the admission slot an issue holds.
type Slot struct {
	Index int `json:"index"`
}

// Claim is one role's claim, in the one field Dispatch observes: where it is in its life
// (supervise.ClaimState).
type Claim struct {
	State string `json:"state"`
}

// Worker is one phase worker of an issue, keyed by its role in Issue.Workers.
type Worker struct {
	Claim Claim `json:"claim"`
}

// The fields a read observes, one row of legion_observations each where the value moved.
const (
	FieldPhase     = "phase"
	FieldSlot      = "slot"
	FieldWaitingOn = "waiting_on"
	// FieldStepRole is the role of the step an issue at PhaseStep runs (Issue.StepRole), which
	// metric 2 puts that step's hours on. It is observed on every issue, `null` where the issue
	// runs no such step, so the role a step left is a change like a phase.
	FieldStepRole = "step_role"
	// FieldTree is the issue's tree root as the daemon named it (dispatch://INFRA-980). It is
	// observed only for an issue carrying one: a daemon that sends none leaves the reader to the
	// parent chain rather than to a guess.
	FieldTree = "tree"
	// FieldGeneration records the issue's workflow generation even before it starts a step.
	FieldGeneration = "generation"
	// FieldAdmission is the daemon's whole admission block, observed once per read under
	// AdmissionKey rather than on any issue: the waiting line's order, the blockers and the cap
	// belong to the project, not to one issue.
	FieldAdmission = "admission"
	// FieldSettings is the settings the daemon reports, observed under AdmissionKey beside the
	// admission block: they belong to the project's daemon, not to an issue, and the board
	// carries them (api/legion_board.go).
	FieldSettings = "settings"
	// ClaimFieldPrefix starts the field of one role's claim state: `claim.architect`,
	// `claim.implementer`.
	ClaimFieldPrefix = "claim."
)

// The phases the daemon reports, which is what a FieldPhase observation holds
// (packages/daemon/internal/phase). A reader of the board or of the metrics names them from here,
// so the two never spell one of them differently. A daemon below API contract 86 serves
// `awaiting_merge` and one at 86 or later never does (packages/daemon/internal/api/version.go, 86),
// so the board and the metrics read PhaseAwaitingMerge in what the sampler observed of such an
// earlier daemon. PhaseStep is the phase of a step whose role the issue's plan defines, of any type
// its settings name, whose role the daemon reports as the issue's `stepRole`. PhaseAwaitingChildren
// is a parent that an open Dispatch child of it holds (dispatch://INFRA-3320, R11): no worker of it
// works, and it keeps no slot. PhaseVerifying is a merged issue whose close waits for the checks of
// its Verification document: no worker of it works and it keeps no slot either, and unlike `done`
// it is still in the workflow, so its hours are inside the work time.
const (
	PhaseAdmitted         = "admitted"
	PhaseAwaitingPerson   = "awaiting_person"
	PhaseAwaitingChildren = "awaiting_children"
	PhasePlanning         = "planning"
	PhaseImplementing     = "implementing"
	PhaseTesting          = "testing"
	PhaseReviewing        = "reviewing"
	PhaseStep             = "step"
	PhaseAccepting        = "accepting"
	PhaseRetro            = "retro"
	PhaseMerging          = "merging"
	PhaseAwaitingMerge    = "awaiting_merge"
	PhaseVerifying        = "verifying"
	PhaseDone             = "done"
	PhaseHeld             = "held"
	PhaseUnrecorded       = "unrecorded"
)

// JSONString is a JSON text's string value, or "" for a null, a number, or anything else: an
// observation's value is whatever the daemon sent, so a reader of one names what it expects
// rather than trusting the shape.
func JSONString(raw []byte) string {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return value
}

// AdmissionKey is the issue key every project-level observation is written under — the admission
// block and the settings: the empty string, which no issue key can be
// (legion_observations.issue_key is free text with no foreign key, so the rows cost no issue).
const AdmissionKey = ""

// Observation is one field of one issue as a read found it, the value JSON-encoded as
// legion_observations holds it.
type Observation struct {
	IssueKey string
	Field    string
	Value    json.RawMessage
}

// Observations is every observed field of every issue the read carries, by issue key and then by
// field, so two reads of one state produce one list. The project's own two come first, under
// AdmissionKey: the admission block and the settings the daemon reports, neither of which belongs
// to an issue.
//
// Phase, the step role, slot and the wait are observed on every issue, `null` where the issue
// carries none, so a slot released, a wait answered or a step's role left is a change like any
// other; a first `null` writes no row (store.go's insert). A claim is observed for each role the read names — the architect and each
// worker — and a tree only for an issue the daemon named one for. A field this list does not
// carry is one the read no longer holds — an issue gone from the daemon's state, a role's claim
// gone from an issue, a tree the daemon stopped naming — and the store writes it `null` where its
// newest row holds a value (recordObservations), so the newest rows are this read's and nothing
// older. The issue's status and its pull request are not observed, since neither the board nor
// the metrics reads either: the metrics read an issue's status from Dispatch's own events
// (metrics' readStatusMarks).
//
// Each value is its field's one conversion (phaseValue and the rest below), which a state event
// passes through too (state_message.go), so a read and an event never encode one value differently.
func (s State) Observations() []Observation {
	keys := slices.Sorted(maps.Keys(s.Issues))
	observations := make([]Observation, 0, len(keys)*5+2)
	observations = append(observations,
		Observation{IssueKey: AdmissionKey, Field: FieldAdmission, Value: admissionValue(s.Admission)},
		Observation{IssueKey: AdmissionKey, Field: FieldSettings, Value: settingsValue(s.Settings)},
	)
	for _, key := range keys {
		issue := s.Issues[key]
		add := func(field string, value json.RawMessage) {
			observations = append(observations, Observation{IssueKey: key, Field: field, Value: value})
		}
		add(FieldPhase, phaseValue(issue.Phase))
		add(FieldStepRole, stepRoleValue(issue.StepRole))
		if issue.Generation > 0 {
			add(FieldGeneration, generationValue(issue.Generation))
		}
		if issue.Tree != nil {
			add(FieldTree, treeValue(issue.Tree))
		}
		add(FieldSlot, slotValue(issue.Slot))
		add(FieldWaitingOn, waitingOnValue(issue.WaitingOn))
		if issue.Architect != nil {
			add(ClaimFieldPrefix+"architect", claimValue(issue.Architect.State))
		}
		for _, role := range slices.Sorted(maps.Keys(issue.Workers)) {
			add(ClaimFieldPrefix+role, claimValue(issue.Workers[role].Claim.State))
		}
	}
	return observations
}

func phaseValue(phase string) json.RawMessage { return encodeValue(phase) }

func generationValue(generation int64) json.RawMessage {
	if generation <= 0 {
		return encodeValue(nil)
	}
	return encodeValue(generation)
}

func stepRoleValue(role string) json.RawMessage { return encodeValue(optional(role)) }

func treeValue(tree *string) json.RawMessage {
	if tree == nil {
		return encodeValue(nil)
	}
	return encodeValue(optional(*tree))
}

func slotValue(slot *Slot) json.RawMessage {
	if slot == nil {
		return encodeValue(nil)
	}
	return encodeValue(slot.Index)
}

func waitingOnValue(waitingOn json.RawMessage) json.RawMessage {
	return encodeValue(rawOrNil(waitingOn))
}

func claimValue(state string) json.RawMessage { return encodeValue(optional(state)) }

func admissionValue(admission *Admission) json.RawMessage {
	if admission == nil {
		return encodeValue(nil)
	}
	return encodeValue(admissionObservation{admissionFields: (*admissionFields)(admission), Held: admission.Held})
}

func settingsValue(settings map[string]json.RawMessage) json.RawMessage {
	return encodeValue(settings)
}

func encodeValue(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage("null")
	}
	return withoutNUL(encoded)
}

var nulEscape = []byte(`\u0000`)

var replacementEscape = []byte(`\ufffd`)

func withoutNUL(encoded []byte) []byte {
	if !bytes.Contains(encoded, nulEscape) {
		return encoded
	}
	for index := 0; index < len(encoded); index++ {
		if encoded[index] != '\\' {
			continue
		}
		if bytes.HasPrefix(encoded[index:], nulEscape) {
			copy(encoded[index:], replacementEscape)
			index += len(nulEscape) - 1
			continue
		}
		index++
	}
	return encoded
}

func optional(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func rawOrNil(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	return raw
}
