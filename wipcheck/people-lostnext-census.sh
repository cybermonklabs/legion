#!/usr/bin/env bash
# people-lostnext-census.sh: every keyed route with what holds the repeat of its stored answer, from the server's own table
cat > packages/envoy/internal/dispatch/api/tests/routes/keyed_census_test.go <<'GO'
//go:build testhooks

package routes_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestKeyedCensus(t *testing.T) {
	rig := testserver.NewBrokerTokenRig(t)
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		if !core.KeyedMethodForTest(route) {
			continue
		}
		var held []string
		for name, set := range map[string]bool{
			"hides-row": route.HidesRow != nil, "replay": route.Replay != nil, "reread": route.Reread != nil, "keyed-for": route.KeyedFor != nil,
			"key-check": route.AuthorizeRequestKey != nil, "success-check": route.AuthorizeStoredSuccess != nil, "secret": route.AnswerHoldsSecret,
			"no-key": route.NoRequestKey, "resumes": route.Resumes,
		} {
			if set {
				held = append(held, name)
			}
		}
		fmt.Printf("KEYED|%s %s|%v|%v|%v|%v|%s|%v\n", route.Method, route.Pattern, route.Scope, route.Sight, route.ProjectOf, route.Caller.Kind, strings.Join(held, "+"), reflect.TypeOf(route.Shape.Response))
	}
}
GO
cd packages/envoy && go test -tags testhooks -count=1 -v -run '^TestKeyedCensus$' ./internal/dispatch/api/tests/routes 2>&1 | grep -a '^KEYED\|^ok\|FAIL\|_test.go' | cut -c1-260; rc=${PIPESTATUS[0]}
rm internal/dispatch/api/tests/routes/keyed_census_test.go; echo "CENSUS_EXIT $rc"; exit "$rc"
