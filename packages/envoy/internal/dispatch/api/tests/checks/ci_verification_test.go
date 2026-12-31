//go:build testhooks

package checks_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestCIVerificationRefusesAnIncompleteOrInvalidHeadQuery(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "ci-verification-query-reader"
	rig.Broker.Says(token, apitest.ReadOnlyToken(caller.Jkt))
	type change struct {
		name  string
		apply func(url.Values)
	}
	var changes []change
	for _, key := range []string{"issue", "owner", "repo", "number", "sha"} {
		changes = append(changes,
			change{key + " absent", func(query url.Values) { query.Del(key) }},
			change{key + " empty", func(query url.Values) { query.Set(key, "") }})
	}
	for _, row := range []struct{ key, value string }{
		{"issue", "not-an-issue"},
		{"owner", "bad/owner"},
		{"repo", ".."},
		{"number", "0"},
		{"number", "-1"},
		{"number", "1.5"},
		{"number", "9223372036854775808"},
		{"sha", "abc123"},
		{"sha", "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"},
		{"sha", strings.Repeat("a", 63)},
		{"sha", strings.Repeat("A", 64)},
		{"subject", "arbitrary-kv-subject"},
		{"key", "verify.arbitrary"},
	} {
		changes = append(changes, change{row.key + "=" + row.value, func(query url.Values) { query.Set(row.key, row.value) }})
	}
	for _, version := range []string{"v1", "v2"} {
		for _, change := range changes {
			query := apitest.CiVerificationQueryValues("READ-1", apitest.CiVerificationHead())
			change.apply(query)
			path := "/api/" + version + "/ci-verification?" + query.Encode()
			response := rig.Serve(caller.Presenting(t, http.MethodGet, path, token, nil))
			if response.Code != http.StatusBadRequest {
				t.Errorf("%s with %s: status=%d body=%s, want 400", version, change.name, response.Code, response.Body.String())
			}
		}
	}
}
