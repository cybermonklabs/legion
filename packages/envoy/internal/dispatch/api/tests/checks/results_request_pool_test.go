//go:build testhooks

package checks_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheResultsAnswerFromARequestPool(t *testing.T) {
	t.Parallel()
	rig := newResultsListRig(t)
	handler := resultsOnARequestPool(t, rig.rig.Database, rig.rig.Served)
	for _, parameters := range [][]string{nil, {"include", "standing"}} {
		got, want := listResults(t, handler, rig.issue, parameters...), listResults(t, rig.rig.Handler, rig.issue, parameters...)
		if len(got.Items) != len(rig.every()) || !reflect.DeepEqual(got, want) {
			t.Errorf("%v: on a request pool the list answers\n\t%v\nwant\n\t%v", parameters, got, want)
		}
	}
}

// resultsOnARequestPool serves the operations of the results behind the chain of served, with handlers
// that read database through a request pool, which answers only what the caller sees.
func resultsOnARequestPool(t *testing.T, database *store.Store, served *api.ServerForTest) http.Handler {
	t.Helper()
	deps := served.Deps
	deps.Store = storetest.Request(t, database)
	answering := testserver.DirectServer(deps)
	background := api.ServerBackgroundForTest(served)
	seen := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			viewer, err := served.CallerViewer(r)
			if err != nil {
				t.Errorf("read what the caller of %s sees: %v", r.URL, err)
			}
			next.ServeHTTP(w, r.WithContext(store.WithViewer(r.Context(), store.Viewer{
				Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open,
			})))
		})
	}
	mux := http.NewServeMux()
	if err := routing.Compose(humaconfig.API(mux, humaconfig.New(routing.NewRegistry(api.SchemaNames()))), routing.Layer{
		Chain: func(facts routing.OperationFacts) func(http.Handler) http.Handler {
			chain := background.Chain(facts)
			return func(next http.Handler) http.Handler { return chain(seen(next)) }
		},
		Request: background.Request, Needs: api.OperationNeeds,
	}, checks.ResultOperations(func() *core.Server { return answering.Server })); err != nil {
		t.Fatal(err)
	}
	return mux
}
