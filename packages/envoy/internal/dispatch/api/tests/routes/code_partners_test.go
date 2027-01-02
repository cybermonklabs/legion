//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func unusedPartners(codes []apicode.Code, routes []core.ApiRouteForTest, answersOf func(core.ApiRouteForTest) routeAnswers) []string {
	used := map[string]bool{}
	for _, route := range routes {
		if route.Version != core.ApiV2ForTest {
			continue
		}
		for _, refusal := range route.Refusals {
			used[refusal.Code.String()] = true
		}
		for _, code := range answersOf(route).layers {
			used[code.String()] = true
		}
	}
	var unused []string
	for _, code := range codes {
		if partner, paired := code.Partner(); paired && !used[code.String()] {
			unused = append(unused, fmt.Sprintf("%s has the partner %s, and no /api/v2 route refuses with it: take the partner away", code.Name(), partner.Name()))
		}
	}
	return unused
}

// TestEachPartnerIsOfACodeThatARouteRefusesWith holds a partner (apicode.Code.Partner) to a code that
// the row of some /api/v2 route, or a layer before its handler, refuses with. Once the last such route
// names the code of the case itself, the partner goes.
func TestEachPartnerIsOfACodeThatARouteRefusesWith(t *testing.T) {
	t.Parallel()
	for _, fault := range unusedPartners(apicode.All(), apptest.Table(false), decodedAnswers) {
		t.Error(fault)
	}

	v1, v2 := core.ApiRouteForTest{Method: http.MethodGet, Version: core.ApiV1ForTest}, core.ApiRouteForTest{Method: http.MethodGet, Version: core.ApiV2ForTest}
	declared := v2
	declared.Refusals = []apicode.Refusal{core.LimitRefusal}
	unused := []string{"INVALID_LIMIT has the partner INVALID_INPUT, and no /api/v2 route refuses with it: take the partner away"}
	for _, control := range []struct {
		name   string
		route  core.ApiRouteForTest
		layers []apicode.Code
		want   []string
	}{
		{"the code of a row passes", declared, nil, nil},
		{"the code of a layer passes", v2, []apicode.Code{apicode.InvalidLimit}, nil},
		{"a code that no route refuses with fails", v2, []apicode.Code{apicode.InvalidInput}, unused},
		{"a code of /api/v1 alone fails", v1, []apicode.Code{apicode.InvalidLimit}, unused},
	} {
		faults := unusedPartners([]apicode.Code{apicode.InvalidLimit, apicode.AskNotFound}, []core.ApiRouteForTest{control.route}, func(core.ApiRouteForTest) routeAnswers {
			return routeAnswers{layers: control.layers}
		})
		if !slices.Equal(faults, control.want) {
			t.Errorf("%s: faults %q, want %q", control.name, faults, control.want)
		}
	}
}
