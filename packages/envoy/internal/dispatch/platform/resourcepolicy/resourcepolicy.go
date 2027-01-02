// Package resourcepolicy holds what the operations of every kind of thing repeat: the page of a list, and
// the policy of a list, a create, and an operation on one thing. Huma's operation, the input and the output
// stand where they are declared. An operation that one of these policies does not fit states its own.
package resourcepolicy

import (
	"cmp"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Kind is one kind of thing. Policy is what its operations share, ID why an id of it is no uuid, and
// Missing the refusal where no thing has the id.
type Kind struct {
	Policy  routing.Policy
	ID      string
	Missing apicode.Refusal
}

// Page is the part of a list's input that names a page of it.
type Page struct {
	Limit  int `query:"limit" minimum:"0" maximum:"200" default:"50" doc:"The most things that the page holds."`
	Offset int `query:"offset" minimum:"0" default:"0" doc:"How many things stand before the page."`
}

// Query is the page in the form that routing.NewPage and routing.PageOf take.
func (page Page) Query() routing.PageQuery {
	return routing.PageQuery{Limit: page.Limit, Offset: page.Offset}
}

var (
	undeclaredKey = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	badLimit      = apicode.Refusal{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit}
	badOffset     = apicode.Refusal{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset}
)

// List is the policy of GET of the kind's list, for an input with a Page. Unless the kind says how it is
// read, the list writes nothing and answers no past time.
func (kind Kind) List(refusals ...apicode.Refusal) routing.Policy {
	policy := kind.collection()
	policy.Scope, policy.CrossProject = "", true
	policy.Read = cmp.Or(policy.Read, routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory})
	policy.List = routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true}
	policy.Refusals = slices.Concat([]apicode.Refusal{undeclaredKey, badLimit, badOffset}, refusals)
	return policy
}

// Create is the policy of POST of the kind's list.
func (kind Kind) Create(refusals ...apicode.Refusal) routing.Policy {
	policy := kind.collection()
	policy.Read = routing.Read{}
	policy.Refusals = slices.Concat([]apicode.Refusal{undeclaredKey}, refusals)
	return policy
}

// One is the policy of a write of one thing, whose address ends with its id.
func (kind Kind) One(refusals ...apicode.Refusal) routing.Policy {
	policy := kind.collection()
	policy.Read = routing.Read{}
	policy.Kind, policy.IDs = routing.KindItem, &routing.IDRoute{Reason: kind.ID}
	policy.Refusals = slices.Concat([]apicode.Refusal{undeclaredKey, kind.Missing}, refusals)
	return policy
}

func (kind Kind) collection() routing.Policy {
	policy := kind.Policy
	policy.Versions = cmp.Or(policy.Versions, routing.OnlyV2)
	policy.Kind, policy.Key = routing.KindCollection, "{id}"
	return policy
}
