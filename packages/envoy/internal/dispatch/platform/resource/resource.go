// Package resource holds what the operations on every kind of thing repeat: the page of a list, and the
// policy of a list, of a create and of a write of one thing. Huma's operation, the input and the output of
// each stand where it is declared, and an operation that no policy here fits states its own.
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
//   - a create: Read, CrossProject, OnRequestPool and IDs
//   - a write of one thing: Read, CrossProject and OnRequestPool
//
// A write stays off the request pool because a route that takes an Idempotency-Key runs as the tables'
// owner until the tables of the kept answers are closed to requests.
type Kind struct {
	Policy  routing.Policy
	Missing apicode.Refusal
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
	Actor *model.Actor `json:"actor"`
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

// List is the policy of GET of the kind's list, with the refusals of its page and its own in refusals.
// Unless the kind says how it is read, the list writes nothing and answers no past time.
func (kind Kind) List(refusals ...apicode.Refusal) routing.Policy {
	policy := kind.collection(refusals)
	policy.Scope = ""
	policy.Read = cmp.Or(policy.Read, routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory})
	policy.List = routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true}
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
