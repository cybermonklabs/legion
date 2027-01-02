package humaprobe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// OwnerFilters is a filter struct with a Resolve of its own.
type OwnerFilters struct {
	Owner string `query:"owner"`
	ran   bool
}

func (in *OwnerFilters) Resolve(huma.Context) []error { in.ran = true; return nil }

// TypeFilters is a second filter struct with a Resolve of its own.
type TypeFilters struct {
	Type string `query:"type"`
	ran  bool
}

func (in *TypeFilters) Resolve(huma.Context) []error { in.ran = true; return nil }

type sideBySide struct {
	routing.Chain
	OwnerFilters
}

type threeSideBySide struct {
	routing.Chain
	OwnerFilters
	TypeFilters
}

type ownResolve struct {
	routing.Chain
	Owner string `query:"owner"`
	ran   bool
}

func (in *ownResolve) Resolve(huma.Context) []error { in.ran = true; return nil }

type Base struct{ routing.Chain }

type chainDeeper struct {
	Base
	OwnerFilters
}

// called is what a handler can tell of its input: the caller that Chain names, and which of the
// other Resolve methods ran.
type called struct {
	Caller  string
	Resolve []bool
}

func resolved[I any](t *testing.T, callers func(*I) routing.Callers, ran func(*I) []bool) (answer called, hasResolve bool) {
	t.Helper()
	op := routing.DeclarePlain(routing.NewSet("probe", routing.Policy{}), routing.Operation[I, Answer]{Huma: huma.Operation{Method: http.MethodGet, Path: "/resolvers"}})
	binding := routing.BindPlain(op, func(_ context.Context, in *I) (*Answer, error) {
		answer.Resolve = ran(in)
		defer func() {
			if fault := recover(); fault != nil {
				answer.Caller = fmt.Sprintf("panic: %v", fault)
			}
		}()
		caller, _, err := callers(in).Optional()
		answer.Caller = fmt.Sprint(caller)
		return &Answer{}, err
	}, routing.Hooks{})
	mux := http.NewServeMux()
	layer := routing.Layer{
		Needs: func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{} },
		Chain: func(routing.OperationFacts) func(http.Handler) http.Handler {
			return func(h http.Handler) http.Handler { return h }
		},
		Request: func(r *http.Request) *routing.Request {
			return &routing.Request{PathValue: r.PathValue, Headers: r.Header, Callers: routing.Callers{
				Optional: func() (any, bool, error) { return "ann", true, nil },
			}}
		},
	}
	if err := routing.Compose(humaconfig.API(mux, humaconfig.New(routing.NewRegistry(nil))), layer, []routing.Binding{binding}); err != nil {
		t.Fatal(err)
	}
	send(mux, http.MethodGet, "/api/v2/resolvers?owner=a", "", "")
	return answer, reflect.TypeFor[*I]().Implements(reflect.TypeFor[huma.Resolver]())
}

// TestHumaCallsEachResolveThatGoDoesNotPromote holds which Resolve methods Huma calls for an input
// that embeds several. Go promotes neither of two methods of one name at one depth, so the input
// has no Resolve, and Huma goes down into both. An input that has one, its own or a promoted one,
// hides the rest.
func TestHumaCallsEachResolveThatGoDoesNotPromote(t *testing.T) {
	const noCaller = "panic: runtime error: invalid memory address or nil pointer dereference"
	check := func(name string, got called, has bool, want called, wantHas bool) {
		t.Helper()
		seen, _ := json.Marshal(got)
		t.Logf("%s: the input has a Resolve: %t; the handler sees %s", name, has, seen)
		if has != wantHas || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the input has a Resolve: %t, want %t; the handler sees %+v, want %+v", name, has, wantHas, got, want)
		}
	}

	got, has := resolved(t, func(in *sideBySide) routing.Callers { return in.Callers() }, func(in *sideBySide) []bool { return []bool{in.ran} })
	check("Chain beside one filter struct", got, has, called{"ann", []bool{true}}, false)

	got, has = resolved(t, func(in *threeSideBySide) routing.Callers { return in.Callers() }, func(in *threeSideBySide) []bool { return []bool{in.OwnerFilters.ran, in.TypeFilters.ran} })
	check("Chain beside two filter structs", got, has, called{"ann", []bool{true, true}}, false)

	got, has = resolved(t, func(in *ownResolve) routing.Callers { return in.Callers() }, func(in *ownResolve) []bool { return []bool{in.ran} })
	check("a Resolve on the input itself", got, has, called{noCaller, []bool{true}}, true)

	got, has = resolved(t, func(in *chainDeeper) routing.Callers { return in.Callers() }, func(in *chainDeeper) []bool { return []bool{in.ran} })
	check("Chain one level deeper than the filter struct", got, has, called{noCaller, []bool{true}}, true)
}
