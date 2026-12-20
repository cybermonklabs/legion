package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

// TestEachRoutesStepIsJudgedByTheLayersItsRequestMeets: for every route of the table, test hooks
// included, a request served through routeLayers meets the rows of routeLayerTable that apply to
// the route, in the table's order, and then the route's handler; and judgeStep, for a step of that
// route, runs the judges of the same rows in the same order, and then the route's judge.
func TestEachRoutesStepIsJudgedByTheLayersItsRequestMeets(t *testing.T) {
	// Not parallel: it replaces routeLayerTable, a package variable that every server's routeLayers and judgeStep read, with rows that record which of them ran.
	const routesOwn = -1
	var met, judged []int
	recording := make([]routeLayer, len(routeLayerTable))
	for row, layer := range routeLayerTable {
		recording[row] = routeLayer{
			applies: layer.applies,
			wrap: func(_ *server, _ apiRoute, next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					met = append(met, row)
					next(w, r)
				}
			},
			judge: func(*server, context.Context, queryer, ruleCaller, *ruleStep, []byte) (layerJudgement, error) {
				judged = append(judged, row)
				return layerJudgement{}, nil
			},
		}
	}
	table := routeLayerTable
	routeLayerTable = recording
	defer func() { routeLayerTable = table }()

	served := &server{deps: Deps{TestHooksEnabled: true}}
	routes := served.routes()
	if len(routes) == 0 {
		t.Fatal("the table holds no route")
	}
	judge := func(*server, context.Context, queryer, ruleCaller, ruleStep) (*ruleAtCall, error) {
		judged = append(judged, routesOwn)
		return nil, nil
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		var want []int
		for row, layer := range table {
			if layer.applies(&route) {
				want = append(want, row)
			}
		}
		want = append(want, routesOwn)

		met, judged = nil, nil
		route.Handler = func(http.ResponseWriter, *http.Request) { met = append(met, routesOwn) }
		served.routeLayers(route)(httptest.NewRecorder(), httptest.NewRequest(route.Method, "/", nil))
		if !slices.Equal(met, want) {
			t.Errorf("%s: a request meets the rows %v (%d is the route's handler), want %v", name, met, routesOwn, want)
		}
		verdict, err := served.judgeStep(context.Background(), nil, nil, ruleCaller{}, plannedStep{route: &route, path: route.Pattern, values: stepPath{}}, judge)
		if err != nil || verdict != allowedStep() || !slices.Equal(judged, want) {
			t.Errorf("%s: judgeStep answers %+v and %v after the judges of the rows %v (%d is the route's judge), want allowed after %v",
				name, verdict, err, judged, routesOwn, want)
		}
	}
}
