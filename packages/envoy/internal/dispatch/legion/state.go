package legion

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"time"
)

type State struct {
	Issues    map[string]Issue           `json:"issues"`
	Admission *Admission                 `json:"admission,omitempty"`
	Settings  map[string]json.RawMessage `json:"settings,omitempty"`
	Daemon    *Daemon                    `json:"daemon,omitempty"`
}

type Daemon struct {
	Project       string `json:"project"`
	SchemaVersion *int64 `json:"schemaVersion,omitempty"`
	StateSeq      *int64 `json:"stateSeq,omitempty"`
	StateID       string `json:"stateId,omitempty"`
	StateRun      string `json:"stateRun,omitempty"`
}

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

type AdmissionRank struct {
	Setting string      `json:"setting,omitempty" enum:"priority_first,board_rank_alone"`
	Order   []string    `json:"order" nullable:"false"`
	ReadAt  *time.Time  `json:"readAt"`
	Unread  *RankUnread `json:"unread"`
}

func (rank AdmissionRank) MarshalJSON() ([]byte, error) {
	type wire AdmissionRank
	if rank.Order == nil {
		rank.Order = []string{}
	}
	return json.Marshal(wire(rank))
}

type RankUnread struct {
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
}

type BlockedIssue struct {
	Issue     string   `json:"issue"`
	BlockedBy []string `json:"blockedBy,omitempty"`
}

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

type Slot struct {
	Index int `json:"index"`
}

type Claim struct {
	State string `json:"state"`
}

type Worker struct {
	Claim Claim `json:"claim"`
}

const (
	FieldPhase       = "phase"
	FieldSlot        = "slot"
	FieldWaitingOn   = "waiting_on"
	FieldStepRole    = "step_role"
	FieldTree        = "tree"
	FieldGeneration  = "generation"
	FieldAdmission   = "admission"
	FieldSettings    = "settings"
	ClaimFieldPrefix = "claim."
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

func JSONString(raw []byte) string {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return value
}

const AdmissionKey = ""

type Observation struct {
	IssueKey string
	Field    string
	Value    json.RawMessage
}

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
