package legion

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"

	wire "github.com/sjawhar/envoy/dispatchwire/legion"
)

const HoldDesignGate = "design_gate"

type admissionFields Admission

// Served is the admission block as a reader of Dispatch's own API sees it: without the issues the
// daemon keeps out of its waiting line, which Dispatch decodes and stores but does not serve.
func (admission *Admission) Served() *wire.Admission {
	if admission == nil {
		return nil
	}
	served := &wire.Admission{
		Active: admission.Active, Cap: admission.Cap, P0Holders: admission.P0Holders,
		Trees: admission.Trees, Waiting: admission.Waiting,
	}
	for _, blocked := range admission.Blocked {
		served.Blocked = append(served.Blocked, wire.BlockedIssue(blocked))
	}
	if rank := admission.Rank; rank != nil {
		served.Rank = &wire.AdmissionRank{Order: rank.Order, ReadAt: rank.ReadAt, Setting: rank.Setting, Unread: (*wire.RankUnread)(rank.Unread)}
		if rank.Order == nil {
			served.Rank.Order = []string{}
		}
	}
	return served
}

// MarshalJSON writes the admission block as Served gives it. The block a caller holds keeps Held.
func (admission Admission) MarshalJSON() ([]byte, error) {
	return json.Marshal(admission.Served())
}

type rankFields AdmissionRank

// MarshalJSON writes an empty order as an array even when no order was recorded.
func (rank AdmissionRank) MarshalJSON() ([]byte, error) {
	if rank.Order == nil {
		rank.Order = []string{}
	}
	return json.Marshal(rankFields(rank))
}

const (
	FieldPhase     = "phase"
	FieldSlot      = "slot"
	FieldWaitingOn = "waiting_on"
	// FieldStepRole is the role of the step an issue at PhaseStep runs (Issue.StepRole), which
	// metric 2 puts that step's hours on. It is observed on every issue, `null` where the issue
	// runs no such step, so the role a step left is a change like a phase.
	FieldStepRole = "step_role"
	// FieldTree is the issue's tree root as the daemon named it. It is observed only for an issue
	// carrying one: a daemon that sends none leaves the reader to the parent chain rather than to
	// a guess.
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
	ClaimFieldPrefix  = "claim."
	InTurnFieldPrefix = "in_turn."
)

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

func InTurnObserved(value []byte) bool {
	var inTurn bool
	return json.Unmarshal(value, &inTurn) == nil && inTurn
}

func WorkingObserved(value []byte) bool { return JSONString(value) == claimWorking }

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
// other; a first `null` writes no row (store.go's insert). A claim is observed for each role the
// read names — the architect and each worker — and a tree only for an issue the daemon named one
// for. A field this list does not carry is one the read no longer holds — an issue gone from the
// daemon's state, a role's claim gone from an issue, a tree the daemon stopped naming — and the
// store writes it `null` where its newest row holds a value (recordObservations), so the newest
// rows are this read's and nothing older. The issue's status and its pull request are not
// observed, since neither the board nor the metrics reads either: the metrics read an issue's
// status from Dispatch's own events (metrics' readStatusMarks).
//
// Each value is its field's one conversion (phaseValue and the rest below), which a state event
// passes through too (state_message.go), so a read and an event never encode one value differently.
func (s State) Observations() []Observation {
	keys := slices.Sorted(maps.Keys(s.Issues))
	observations := make([]Observation, 0, len(keys)*5+2)
	observations = append(observations,
		Observation{IssueKey: AdmissionKey, Field: FieldAdmission, Value: AdmissionValue(s.Admission)},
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
		addClaim := func(role string, claim Claim) {
			add(ClaimFieldPrefix+role, claimValue(claim.State))
			if claim.InTurn != nil {
				add(InTurnFieldPrefix+role, inTurnValue(claim.InTurn))
			}
		}
		if issue.Architect != nil {
			addClaim("architect", *issue.Architect)
		}
		for _, role := range slices.Sorted(maps.Keys(issue.Workers)) {
			addClaim(role, issue.Workers[role].Claim)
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

func inTurnValue(inTurn *bool) json.RawMessage { return encodeValue(inTurn) }

// AdmissionValue is the admission block in the members Dispatch records, `null` for none.
func AdmissionValue(admission *Admission) json.RawMessage {
	if admission == nil {
		return encodeValue(nil)
	}
	return encodeValue(admissionFields(*admission))
}

func settingsValue(settings map[string]json.RawMessage) json.RawMessage {
	return encodeValue(settings)
}

// encodeValue is value as the jsonb column holds it: its JSON, or `null` for a value that does not
// encode, since a column that takes no half-written value is better left saying the read found
// nothing than refusing every other field of the issue. A NUL in any of its strings is written as
// U+FFFD (withoutNUL), which jsonb takes.
func encodeValue(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage("null")
	}
	return withoutNUL(encoded)
}

// nulEscape is how a JSON text writes the NUL character: valid JSON, and the one escape of a
// string the daemon's Go encoder can write that Postgres's jsonb refuses ("unsupported Unicode
// escape sequence", SQLSTATE 22P05). A read's observations go in one statement, so a wait whose
// detail carries one would fail every observation of the project at every read.
var nulEscape = []byte(`\u0000`)

var replacementEscape = []byte(`\ufffd`)

// withoutNUL rewrites every NUL escape of encoded, in a key or a value, as U+FFFD, in place:
// encoded is json.Marshal's own fresh buffer. A backslash in valid JSON only ever starts an escape
// inside a string, so stepping over each escape whole tells the NUL escape from an escaped
// backslash followed by `u0000`, which is six characters of text and no NUL.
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
