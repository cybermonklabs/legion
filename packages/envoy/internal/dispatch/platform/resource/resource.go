// Package resource declares the operations of one kind of thing: the list of it, the read of one, and
// the writes that make, change and delete one. Each is an operation of package routing, with the
// answer, the policy and the refusals that every kind shares. A route with callers or an answer of its
// own is declared beside them with routing.Declare.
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
// /api/v2 alone. ID is why an id of the kind is no uuid, and Missing the refusal where no thing has
// the id.
type Kind[T any] struct {
	Path    string
	Policy  routing.Policy
	ID      string
	Missing apicode.Refusal
}

// ActorInput is the body of a delete, whose only input is who acts.
type ActorInput struct {
	Actor *model.Actor `json:"actor"`
}

// Answer is the output of an operation that answers a body.
type Answer[T any] struct {
	Body T
}

// New is the input of a create, whose body is an N.
type New[N any] struct {
	routing.Chain
	Body N
}

// Edit is the input of a change of one thing, whose body is a C.
type Edit[C any] struct {
	routing.Chain
	ID   string `path:"id"`
	Body C
}

// One is the input of a delete, which may come with no body.
type One struct {
	routing.Chain
	ID   string `path:"id"`
	Body *ActorInput
}

type none = struct{}

var (
	undeclaredKey = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	badLimit      = apicode.Refusal{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit}
	badOffset     = apicode.Refusal{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset}
)

// List declares GET of the kind's address. I is its input, which embeds its query Q, with the page's
// keys, and L its answer: a
// dispatchwire.Page, and what stands beside it.
func List[I, Q, L, T any](set *routing.Set, kind Kind[T], text string, refusals ...apicode.Refusal) routing.Operation[I, Answer[L]] {
	policy := kind.collection()
	policy.Scope, policy.CrossProject = "", true
	policy.Read = routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}
	policy.List = routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true}
	policy.Refusals = slices.Concat([]apicode.Refusal{undeclaredKey, badLimit, badOffset}, refusals)
	return routing.Declare(set, routing.Operation[I, Answer[L]]{
		Huma: huma.Operation{Method: http.MethodGet, Path: kind.Path, Description: text}, Policy: policy, Query: *new(Q),
		Answers: routing.AnswerSet{Status: http.StatusOK, Response: *new(L)},
	})
}

// Create declares POST of the kind's address, which answers 201 and the new thing. N is its body.
func Create[N, T any](set *routing.Set, kind Kind[T], text string, refusals ...apicode.Refusal) routing.Operation[New[N], Answer[T]] {
	policy := kind.collection()
	policy.Refusals = slices.Concat([]apicode.Refusal{undeclaredKey}, refusals)
	return routing.Declare(set, routing.Operation[New[N], Answer[T]]{
		Huma: huma.Operation{Method: http.MethodPost, DefaultStatus: http.StatusCreated, Path: kind.Path, Description: text}, Policy: policy,
		Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: *new(N)},
		Answers: routing.AnswerSet{Status: http.StatusCreated, Response: *new(T)},
	})
}

// Change declares PATCH of one thing, which answers the thing as it then is. C is its body.
func Change[C, T any](set *routing.Set, kind Kind[T], text string, refusals ...apicode.Refusal) routing.Operation[Edit[C], Answer[T]] {
	return routing.Declare(set, routing.Operation[Edit[C], Answer[T]]{
		Huma: huma.Operation{Method: http.MethodPatch, Path: kind.Path + "/{id}", Description: text}, Policy: kind.item(refusals),
		Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: *new(C)},
		Answers: routing.AnswerSet{Status: http.StatusOK, Response: *new(T)},
	})
}

// Delete declares DELETE of one thing, which answers 204.
func Delete[T any](set *routing.Set, kind Kind[T], text string, refusals ...apicode.Refusal) routing.Operation[One, none] {
	return routing.Declare(set, routing.Operation[One, none]{
		Huma: huma.Operation{Method: http.MethodDelete, DefaultStatus: http.StatusNoContent, Path: kind.Path + "/{id}", Description: text}, Policy: kind.item(refusals),
		Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: ActorInput{}, Optional: true},
		Answers: routing.AnswerSet{Status: http.StatusNoContent},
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
	policy.Kind, policy.IDs = routing.KindItem, &routing.IDRoute{Reason: kind.ID}
	policy.Refusals = slices.Concat([]apicode.Refusal{undeclaredKey, kind.Missing}, refusals)
	return policy
}
