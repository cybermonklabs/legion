package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Priority is one thing the whole deployment is working towards: a node that belongs to no
// project, which work in any project advances (internal/dispatch/prioritystore). Rank is the
// fractional order key the priorities are drawn in, written as the issue board's rank is, and
// State is `live` or `gone` — a delete writes `gone` and removes no row, so a reader of a
// priority somebody deleted is told that rather than told nothing. MadeAt and MadeBy stay as
// the first write left them however often the priority is written again.
//
// DescriptionTree is the ProseMirror tree Description is shown as, present only for a caller
// that sent `Dispatch-Trees: 1` and only for a description that is not empty. It stands on this
// row rather than on a read shape of the api package's own (display_trees.go), because no event
// payload carries a priority: `priority.updated` names the id and the change alone
// (model.PriorityEventPayload).
//
// DescriptionTreeExact stands beside DescriptionTree, present exactly where it is. It is true
// where Parse takes the description whole, so a writer's editor may take its markdown; the tree
// still resets the attributes the server owns (pmdoc.ReadForDisplay), so an answered ask in it
// draws open, and it is never a text to write back. It is false where Parse refuses a block of
// the description or the whole of it - a block of HTML, a description past the element limit or
// nested past the mark bound - which the tree draws as no write would store it
// (pmdoc.DisplayExact): a writer's editor then shows the tree read-only, since an editor filled
// from it and written back writes that reading over the text.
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

// Priorities is the body GET /api/v1/priorities answers, and what GET /api/v2/priorities pages
// (api.listPrioritiesV2): every live priority, in rank order, each with the work under it, and the
// two fault lists. It is an object rather than a bare array because the counts of the work under
// each priority and the two fault lists — work in flight under no priority, and priority work
// parked in `backlog` or `icebox` — are answered by the same read, under keys of their own, and a
// bare array would have no room for them.
//
// Empty carries the sentence the page draws when the store holds no live priority at all: the
// answer is then 200 with an empty list rather than an error, since a deployment that has
// written no priority yet is not a failed read. It is absent as soon as one priority is live,
// however the two faults read.
//
// /api/v1's `?summary=true`, and /api/v2's limit=0 with no include=fault_issues, answer the two
// fault counts alone: Priorities is then empty, and each fault carries its Count with no list
// beside it, which is what the navigation rail reads.
type Priorities struct {
	Priorities          []PriorityRow             `json:"priorities"`
	WorkUnderNoPriority model.WorkUnderNoPriority `json:"work_under_no_priority"`
	PriorityWorkParked  model.PriorityWorkParked  `json:"priority_work_parked"`
	Empty               string                    `json:"empty,omitempty"`
}

// PriorityRow is one priority as the priorities page draws it: the priority itself and the work
// that advances it, which is counted over the issues of the projects the request named, or over
// every project when it named none.
//
// DescriptionReferences is each reference the description cites, for a caller that sent
// `Dispatch-Trees: 1`: one member per distinct reference, in the order the description first
// cites it, each what GET /api/v1/reference-targets answers for it, so the page draws each
// reference's title - an issue's status mark and key, a post's citation, a document's name - from
// the first frame that draws the description, with no read of its own. A reference past the first
// batch of the batched read the listing's descriptions cite is left out, and every one where the
// listing could not read them, and the page reads those itself. It is on the listing's row and
// not on Priority, since a write's answer carries no read of the graph.
type PriorityRow struct {
	Priority
	Work                  model.PriorityWork `json:"work"`
	DescriptionReferences []ReferenceTarget  `json:"description_references,omitempty" description:"Each reference description cites, for a caller that sent Dispatch-Trees: 1: one member per distinct reference, in the order the description first cites it, each as GET /api/v1/reference-targets answers it (its ref as the description writes it, or dispatch://<KEY> for an issue key written bare). A reference written in code, a party (a person, a session or a role) and an external URL are left out, and so is each reference past the first 256 distinct ones the listing's descriptions cite. Absent for a description that cites none, and on every row when the references could not be read."`
}

// PriorityAct is one act of a priority's own history, as GET /api/v1/priorities/{id}/history and
// GET /api/v2/priorities/{id}/acts answer it: one tuple of the log the priority is the projection
// of (internal/dispatch/prioritystore). Field is what was stated — `title`, `description`, `owner`,
// `rank`, `state` and `visibility` are the attributes, `advances` the one relation — and the act
// carries Value or Issue by which of the two it is: an attribute write carries the value it
// wrote in Value and no Issue, and an `advances` act carries the issue at the other end in Issue
// and no Value.
//
// Asserted is false on an act that ended what an earlier one stated, which is how a retracted
// `advances` reads; an attribute write asserts, because the log holds no retraction of one.
// Actor is who stated it and At is when, so the margin names every act's writer and moment.
//
// ValueTree is the ProseMirror tree Value is shown as, present only for a caller that sent
// `Dispatch-Trees: 1` and only on a `description` act, the one act whose value is a stored text:
// every other states a title, an owner, a rank, a state, a visibility or an issue, none of which
// any writer stores a tree of. It stands on this act, as Priority.DescriptionTree stands on the
// priority and for the same reason: no event payload carries an act.
type PriorityAct struct {
	Field     string      `json:"field"`
	Value     string      `json:"value"`
	ValueTree DisplayTree `json:"value_tree,omitempty"`
	Issue     string      `json:"issue"`
	Asserted  bool        `json:"asserted"`
	Actor     model.Actor `json:"actor"`
	At        time.Time   `json:"at"`
}
