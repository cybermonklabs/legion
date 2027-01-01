package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type Priority struct {
	ID                   string      `json:"id"`
	Title                string      `json:"title"`
	Description          string      `json:"description"`
	DescriptionTree      DisplayTree `json:"description_tree,omitempty"`
	DescriptionTreeExact *bool       `json:"description_tree_exact,omitempty" description:"Whether the server's parser takes description whole, so a writer's editor may take its markdown: false where it refuses a block of it or the whole of it, which description_tree draws as no write would store it. description_tree still resets the attributes the server owns either way, so it is drawn and never written back. Present exactly where description_tree is."`
	Owner                string      `json:"owner"`
	Rank                 string      `json:"rank"`
	State                string      `json:"state"`
	MadeAt               time.Time   `json:"made_at"`
	MadeBy               model.Actor `json:"made_by"`
}

type Priorities struct {
	Priorities          []PriorityRow             `json:"priorities"`
	WorkUnderNoPriority model.WorkUnderNoPriority `json:"work_under_no_priority"`
	PriorityWorkParked  model.PriorityWorkParked  `json:"priority_work_parked"`
	Empty               string                    `json:"empty,omitempty"`
}

type PriorityRow struct {
	Priority
	Work                  model.PriorityWork `json:"work" description:"The work under the priority: the issues that state it, and every issue below one of them."`
	DescriptionReferences []ReferenceTarget  `json:"description_references,omitempty" description:"Each reference description cites, for a caller that sent Dispatch-Trees: 1: one member per distinct reference, in the order the description first cites it, each as GET /api/v1/reference-targets answers it (its ref as the description writes it, or dispatch://<KEY> for an issue key written bare). A reference written in code, a party (a person, a session or a role) and an external URL are left out, and so is each reference past the first 256 distinct ones the listing's descriptions cite. Absent for a description that cites none, and on every row when the references could not be read."`
}

type PriorityAct struct {
	Field     string      `json:"field"`
	Value     string      `json:"value"`
	ValueTree DisplayTree `json:"value_tree,omitempty"`
	Issue     string      `json:"issue"`
	Asserted  bool        `json:"asserted"`
	Actor     model.Actor `json:"actor"`
	At        time.Time   `json:"at"`
}
