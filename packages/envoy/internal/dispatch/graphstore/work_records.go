package graphstore

import (
	"encoding/json/jsontext"
	"time"
)

// The kinds of the work records: the priorities of a deployment, and for an issue the runs of its
// steps, the plans that it ran from, its milestones and the attestations of its tasks. The type of
// each has the name of its kind.
const (
	KindPriority               = "priority"
	KindStep                   = "step"
	KindPlan                   = "plan"
	KindMilestone              = "milestone"
	KindAttestation            = "attestation"
	KindAttestationRun         = "attestation_run"
	KindPullRequestAttestation = "pull_request_attestation"
)

var workRecordTypes = [...]NodeType{
	TypePriority, TypeStep, TypePlan, TypeMilestone, TypeAttestation, TypeAttestationRun, TypePullRequestAttestation,
}

// PriorityAttributes is what a priority's row carries.
type PriorityAttributes struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Owner       string `json:"owner"`
	Rank        string `json:"rank"`
}

func (PriorityAttributes) HasSupertag(name string) bool { return name == KindPriority }

// StepAnswer is one model that answered the agent of a run, and how many calls it answered.
type StepAnswer struct {
	Model string `json:"model"`
	Calls int64  `json:"calls"`
}

// StepAttributes is what the row of one run of a step carries. Each write of a run sets the fields
// that it knows, so a field can be absent, and an absent one reads as its zero value. Answers is nil
// where the row holds none, and points to an empty list where it holds [].
type StepAttributes struct {
	Issue        string        `json:"issue"`
	Project      string        `json:"project"`
	Generation   int64         `json:"generation"`
	Task         string        `json:"task"`
	Step         int           `json:"step"`
	Kind         string        `json:"kind"`
	Role         string        `json:"role"`
	Type         string        `json:"type"`
	Agent        string        `json:"agent"`
	Session      string        `json:"session"`
	Model        string        `json:"model"`
	SetModel     string        `json:"set_model"`
	Profile      string        `json:"profile"`
	Answers      *[]StepAnswer `json:"answers"`
	StartedAt    *time.Time    `json:"started_at"`
	StartOrdinal *int64        `json:"start_ordinal"`
	EndedAt      *time.Time    `json:"ended_at"`
	Result       string        `json:"result"`
	ReturnedTo   *int          `json:"returned_to"`
	Report       string        `json:"report"`
	Rating       int           `json:"rating"`
	RatingReason string        `json:"rating_reason"`
	Experiment   string        `json:"experiment"`
	Variant      string        `json:"variant"`
	StartCommit  string        `json:"start_commit"`
	EndCommit    string        `json:"end_commit"`
	FixCheck     string        `json:"fix_check"`
	Repo         string        `json:"repo"`
	PullRequest  int           `json:"pull_request"`
}

func (StepAttributes) HasSupertag(name string) bool { return name == KindStep }

// PlanAttributes is what a plan's row carries. Tasks and TextEditReceipt are JSON as the store of the
// plans writes them: that package alone knows their members.
//
// This build writes no ProductionCheckRole. Older builds do, and a stored field that the type does not
// name makes its row unreadable.
type PlanAttributes struct {
	Issue                string                       `json:"issue"`
	Project              string                       `json:"project"`
	Generation           int64                        `json:"generation"`
	Source               string                       `json:"source"`
	Group                string                       `json:"plan_group"`
	MergeMode            string                       `json:"merge_mode"`
	ExplicitMergeVersion int                          `json:"explicit_merge_version"`
	LegacyMergeSlots     map[string]string            `json:"legacy_merge_slots"`
	LegacyMergeWaits     map[string]map[string]string `json:"legacy_merge_waits"`
	ProductionCheckRole  string                       `json:"production_check_role"`
	ArtifactID           string                       `json:"artifact_id"`
	Version              int                          `json:"version"`
	TextEditReceipt      jsontext.Value               `json:"text_edit_receipt"`
	Tasks                jsontext.Value               `json:"tasks"`
}

func (PlanAttributes) HasSupertag(name string) bool { return name == KindPlan }

// MilestoneAttributes is what a milestone's row carries. A removed milestone keeps its row and its
// other fields, and one that is made again under its id takes the same row.
type MilestoneAttributes struct {
	Issue   string     `json:"issue"`
	Name    string     `json:"name"`
	Order   int64      `json:"order"`
	Tasks   []string   `json:"tasks"`
	DoneAt  *time.Time `json:"done_at"`
	DueDate *string    `json:"due_date"`
	Removed bool       `json:"removed"`
}

func (MilestoneAttributes) HasSupertag(name string) bool { return name == KindMilestone }

// AttestationAttributes is what the row of an attestation carries, and that of each run that gave one.
type AttestationAttributes struct {
	Issue           string `json:"issue"`
	Project         string `json:"project"`
	Generation      int64  `json:"generation"`
	Task            string `json:"task"`
	Attester        string `json:"attester"`
	TaskBlockID     string `json:"task_block_id"`
	AttesterBlockID string `json:"attester_block_id"`
	Place           int    `json:"place"`
	Repo            string `json:"repo"`
	PullRequest     int    `json:"pull_request"`
	Run             string `json:"run"`
	Entry           int64  `json:"entry"`
	Attempt         int64  `json:"attempt"`
	SourceHead      string `json:"source_head"`
	ReadHead        string `json:"read_head"`
	Verdict         string `json:"verdict"`
	Report          string `json:"report"`
}

func (AttestationAttributes) HasSupertag(name string) bool {
	return name == KindAttestation || name == KindAttestationRun || name == KindPullRequestAttestation
}
