package humaprobe

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type pairFields struct {
	Issue    routing.Optional[string] `query:"issue"`
	Artifact routing.Optional[string] `query:"artifact"`
	After    routing.Optional[int64]  `query:"after" minimum:"0"`
	AfterSeq routing.Optional[int64]  `query:"after_seq" minimum:"0"`
	Types    []string                 `query:"types"`
}

func (in pairFields) wrong() []error {
	owned := in.Issue.Set || in.Artifact.Set
	for _, pair := range []struct {
		wrong        bool
		member, text string
	}{
		{in.Issue.Set && in.Artifact.Set, "artifact", "artifact cannot go with issue"},
		{in.After.Set && in.AfterSeq.Set, "after_seq", "after_seq cannot go with after"},
		{in.AfterSeq.Set && !owned, "after_seq", "after_seq goes with issue or artifact"},
		{in.Types != nil && !owned, "types", "types goes with issue or artifact"},
	} {
		if pair.wrong {
			return []error{&huma.ErrorDetail{Location: "query." + pair.member, Message: pair.text}}
		}
	}
	return nil
}

type Filters pairFields

func (in *Filters) Resolve(huma.Context) []error { return pairFields(*in).wrong() }

// PairsOnTheInput has a Resolve of its own beside the one of Chain.
type PairsOnTheInput struct {
	routing.Chain
	Issue    routing.Optional[string] `query:"issue"`
	Artifact routing.Optional[string] `query:"artifact"`
	After    routing.Optional[int64]  `query:"after" minimum:"0"`
	AfterSeq routing.Optional[int64]  `query:"after_seq" minimum:"0"`
	Types    []string                 `query:"types"`
}

func (in *PairsOnTheInput) Resolve(huma.Context) []error {
	return pairFields{in.Issue, in.Artifact, in.After, in.AfterSeq, in.Types}.wrong()
}

// PairsThatCallTheChain is PairsOnTheInput that runs the Resolve of Chain first.
type PairsThatCallTheChain struct{ PairsOnTheInput }

func (in *PairsThatCallTheChain) Resolve(ctx huma.Context) []error {
	return append(in.Chain.Resolve(ctx), in.PairsOnTheInput.Resolve(ctx)...)
}

// PairsInAnEmbeddedStruct leaves both to Huma: the two methods have one name, so the input has none.
type PairsInAnEmbeddedStruct struct {
	routing.Chain
	Filters
}

func chained[I any](callers func(*I) routing.Callers) routing.Binding {
	op := routing.DeclarePlain(routing.NewSet("probe", routing.Policy{}), routing.Operation[I, Answer]{Huma: huma.Operation{Method: http.MethodGet, Path: "/pairs"}})
	return routing.BindPlain(op, func(_ context.Context, in *I) (answer *Answer, err error) {
		answer = &Answer{}
		defer func() {
			if fault := recover(); fault != nil {
				answer.Body.Read = fmt.Sprintf("the handler asks who calls and panics: %v", fault)
			}
		}()
		callers(in)
		answer.Body.Read = "the handler knows the callers; " + shown(reflect.ValueOf(in).Elem())
		return answer, nil
	}, routing.Hooks{})
}

func TestHumaPairs(t *testing.T) {
	for _, form := range []struct {
		name string
		made routing.Binding
	}{
		{"Resolve on the input", chained(func(in *PairsOnTheInput) routing.Callers { return in.Callers() })},
		{"Resolve that calls Chain's", chained(func(in *PairsThatCallTheChain) routing.Callers { return in.Callers() })},
		{"Resolve on an embedded struct", chained(func(in *PairsInAnEmbeddedStruct) routing.Callers { return in.Callers() })},
	} {
		handler := served(t, form.made)
		for _, query := range []string{
			"", "issue=KEY-1", "issue=KEY-1&types=a", "types=a", "types=", "after_seq=0", "after=0&after_seq=0&issue=KEY-1", "issue=KEY-1&artifact=DOC", "issue=&artifact=DOC", "issue=&types=a",
			"issue=KEY-1&artifact=DOC&after=x", "after=x&types=a",
		} {
			fmt.Printf("EV pairs %s ?%s => %s\n", form.name, query, clipped(send(handler, http.MethodGet, "/api/v2/pairs?"+query, "", "")))
		}
	}
}
