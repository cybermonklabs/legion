// Package resource holds the shared policies and pages of Dispatch's operations. A Kind supplies the
// policy of a list, a read of one thing, a create or a write; OffsetPage and TokenPage describe its pages,
// and Paging opens a token page in the list's declared order. Each operation keeps its own Huma declaration
// and handler.
package resource

import (
	"cmp"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Kind is one kind of thing. Policy is what its operations share, and Missing the refusal where no thing
// has the id. An operation states Policy's refusals before its own, and the key {id} where Policy names no
// other. It leaves out of Policy what does not concern it:
//   - a list: Scope, which is what a write belongs to, and IDs
//   - a read of one thing: Scope
//   - a create: Read, CrossProject, OnRequestPool and IDs
//   - a write of one thing: Read, CrossProject and OnRequestPool
//
// A write stays off the request pool because a route that takes an Idempotency-Key runs as the tables'
// owner until the tables of the kept answers are closed to requests.
//
// ListSight is the sight class of the list where the address of one thing names its project and that of the
// list names none. The list then leaves out ProjectOf too.
type Kind struct {
	Policy    routing.Policy
	Missing   apicode.Refusal
	ListSight routing.SightClass
}

// OffsetPage is the part of a list's input that names a page of it by the number of things before it.
type OffsetPage struct {
	Limit  int `query:"limit" minimum:"0" maximum:"200" default:"50" doc:"The most things that the page holds."`
	Offset int `query:"offset" minimum:"0" default:"0" doc:"How many things stand before the page."`
}

// Query is the page in the form that routing.NewPage and routing.PageOf take.
func (page OffsetPage) Query() routing.PageQuery {
	return routing.PageQuery{Limit: page.Limit, Offset: page.Offset}
}

// ActorInput is the body of a write that says only who acts, such as a delete.
type ActorInput struct {
	Actor *model.Actor `json:"actor" doc:"The session that writes, for a caller with a bearer token."`
}

// OffsetRefusals are those of an OffsetPage, which Huma reads and checks by its tags.
var OffsetRefusals = []apicode.Refusal{
	{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
	{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded},
}

// DecodedOffsetRefusals are those of an OffsetPage at an address that the server served before its
// operation, whose requests the server's decoder goes on reading (app.Module's Served).
var DecodedOffsetRefusals = []apicode.Refusal{
	{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit},
	{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset},
}

// List is the policy of GET of the kind's list, with the refusals of its page and its own in refusals. The
// kind says how the list is read (Policy.Read): a server does not start with a GET that says nothing of it.
func (kind Kind) List(refusals ...apicode.Refusal) routing.Policy {
	policy := kind.collection(refusals)
	policy.Scope = ""
	policy.List = Bounds
	if kind.ListSight != routing.SightUnset {
		policy.Sight, policy.ProjectOf = kind.ListSight, routing.ProjectPathNone
	}
	return policy
}

// PagedList is List for a list that embeds a TokenPage: paging gives its order and the refusals of its page.
func (kind Kind) PagedList(paging Paging, refusals ...apicode.Refusal) routing.Policy {
	policy := kind.List(slices.Concat(paging.Refusals(), refusals)...)
	policy.Orders = paging.Orders()
	return policy
}

// ReadOne is the policy of GET of one thing, whose address ends with its id.
func (kind Kind) ReadOne(refusals ...apicode.Refusal) routing.Policy {
	policy := kind.collection(slices.Concat([]apicode.Refusal{kind.Missing}, refusals))
	policy.Kind, policy.IDs, policy.Scope = routing.KindItem, kind.Policy.IDs, ""
	return policy
}

// Create is the policy of POST of the kind's list.
func (kind Kind) Create(refusals ...apicode.Refusal) routing.Policy { return kind.write(refusals) }

// WriteOne is the policy of PATCH and of DELETE of one thing, whose address ends with its id.
func (kind Kind) WriteOne(refusals ...apicode.Refusal) routing.Policy {
	policy := kind.write(slices.Concat([]apicode.Refusal{kind.Missing}, refusals))
	policy.Kind, policy.IDs = routing.KindItem, kind.Policy.IDs
	return policy
}

func (kind Kind) write(refusals []apicode.Refusal) routing.Policy {
	policy := kind.collection(refusals)
	policy.Read, policy.CrossProject, policy.OnRequestPool = routing.Read{}, false, false
	return policy
}

func (kind Kind) collection(refusals []apicode.Refusal) routing.Policy {
	policy := kind.Policy
	policy.Versions = cmp.Or(policy.Versions, routing.OnlyV2)
	policy.Kind, policy.Key, policy.IDs = routing.KindCollection, cmp.Or(policy.Key, "{id}"), nil
	policy.Refusals = slices.Concat(policy.Refusals, refusals)
	return policy
}
