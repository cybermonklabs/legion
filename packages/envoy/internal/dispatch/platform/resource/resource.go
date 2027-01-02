// Package resource declares the operations of one kind of thing: the list of it, and the writes that
// make, change and delete one. Each is an operation of package routing in Huma's own form, with the
// input, the answer, the policy and the refusals that every kind shares. An operation with callers or
// an answer of its own is declared beside them with package routing.
package resource

import (
	"cmp"
	"net/http"
	"path"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Kind is one kind of thing, answered as a T. Path is the address of its list, and one thing is at
// Path/{id}. Policy says who may call, what a caller must see and what a write belongs to; the
// operations take from it what their method needs, and a kind that names no Versions is served under
// /api/v2 alone. Pages is how the list names its next page, for a list whose input embeds a TokenPage.
// ID is why an id of the kind is no uuid, and Missing the refusal where no thing has the id; the list
// and the create read neither.
type Kind[T any] struct {
	Path    string
	Policy  routing.Policy
	Pages   Paging
	ID      string
	Missing apicode.Refusal
}

// Page is the part of a list's input that names a page of it by its offset. A list's input embeds
// routing.Chain, a Page or a TokenPage, and the filters of its kind.
type Page struct {
	Limit  int `query:"limit" minimum:"0" maximum:"200" default:"50" doc:"The most things that the page holds."`
	Offset int `query:"offset" minimum:"0" default:"0" doc:"How many things stand before the page."`
}

// Query is the page in the form that routing.NewPage and routing.PageOf take.
func (page Page) Query() routing.PageQuery {
	return routing.PageQuery{Limit: page.Limit, Offset: page.Offset}
}

// New is the input of a create, whose body is the new thing.
type New[N any] struct {
	routing.Chain
	Body N
}

// Edit is the input of a change of one thing.
type Edit[C any] struct {
	routing.Chain
	ID   string `path:"id"`
	Body C
}

// One is the input of a delete. Its body says only who acts, and a request can leave it out.
type One struct {
	routing.Chain
	ID   string `path:"id"`
	Body *ActorInput
}

// Actor is who the body says acts, and nil where it says nothing or there is no body.
func (one *One) Actor() *model.Actor {
	if one.Body == nil {
		return nil
	}
	return one.Body.Actor
}

// ActorInput is a body whose only member is who acts.
type ActorInput struct {
	Actor *model.Actor `json:"actor"`
}

// Answer is the output of an operation that answers a body.
type Answer[T any] struct {
	Body T
}

var (
	undeclaredKey = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	badLimit      = apicode.Refusal{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit}
	badOffset     = apicode.Refusal{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset}
)

// listBounds is what Page and TokenPage state of limit in their tags.
var listBounds = routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true}

// List declares GET of the kind's address. I is its input, and L its answer: a dispatchwire.List, or a
// dispatchwire.Page where it has no next page, and what stands beside it. A kind whose policy says how it is read keeps that; any other list writes
// nothing and answers no past time.
func List[I, L, T any](set *routing.Set, kind Kind[T], text string, refusals ...apicode.Refusal) routing.Operation[I, Answer[L]] {
	policy := kind.collection()
	policy.Scope, policy.CrossProject = "", true
	policy.Read = cmp.Or(policy.Read, routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory})
	policy.List = listBounds
	policy.Orders = kind.Pages.Orders
	policy.Refusals = slices.Concat([]apicode.Refusal{undeclaredKey, badLimit}, kind.Pages.refusals(), refusals)
	return routing.DeclarePlain(set, routing.Operation[I, Answer[L]]{
		Huma: huma.Operation{Method: http.MethodGet, Path: kind.Path, Description: text}, Policy: policy,
	})
}

// Create declares POST of the kind's address, which answers 201 and the new thing. N is its body.
func Create[N, T any](set *routing.Set, kind Kind[T], text string, refusals ...apicode.Refusal) routing.Operation[New[N], Answer[T]] {
	policy := kind.collection()
	policy.Read = routing.Read{}
	policy.Refusals = slices.Concat([]apicode.Refusal{undeclaredKey}, refusals)
	return routing.DeclarePlain(set, routing.Operation[New[N], Answer[T]]{
		Huma: huma.Operation{Method: http.MethodPost, Path: kind.Path, DefaultStatus: http.StatusCreated, Description: text}, Policy: policy,
	})
}

// Change declares PATCH of one thing, which answers the thing as it then is. C is its body.
func Change[C, T any](set *routing.Set, kind Kind[T], text string, refusals ...apicode.Refusal) routing.Operation[Edit[C], Answer[T]] {
	return routing.DeclarePlain(set, routing.Operation[Edit[C], Answer[T]]{
		Huma: huma.Operation{Method: http.MethodPatch, Path: kind.Path + "/{id}", Description: text}, Policy: kind.item(refusals),
	})
}

// Delete declares DELETE of one thing, which answers 204.
func Delete[T any](set *routing.Set, kind Kind[T], text string, refusals ...apicode.Refusal) routing.Operation[One, struct{}] {
	return routing.DeclarePlain(set, routing.Operation[One, struct{}]{
		Huma: huma.Operation{Method: http.MethodDelete, Path: kind.Path + "/{id}", DefaultStatus: http.StatusNoContent, Description: text}, Policy: kind.item(refusals),
	})
}

func (kind Kind[T]) collection() routing.Policy {
	policy := kind.Policy
	policy.Versions = cmp.Or(policy.Versions, routing.OnlyV2)
	policy.Resource, policy.Kind, policy.Key = path.Base(kind.Path), routing.KindCollection, "{id}"
	return policy
}

func (kind Kind[T]) item(refusals []apicode.Refusal) routing.Policy {
	policy := kind.collection()
	policy.Read = routing.Read{}
	policy.Kind, policy.IDs = routing.KindItem, &routing.IDRoute{Reason: kind.ID}
	policy.Refusals = slices.Concat([]apicode.Refusal{undeclaredKey, kind.Missing}, refusals)
	return policy
}
