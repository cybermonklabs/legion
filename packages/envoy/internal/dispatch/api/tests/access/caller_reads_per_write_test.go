//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestABodyThatArrivesAtOnceCostsNoReadOfTheCaller counts how often a write reads what its caller may see. A body that takes
// long costs one read more than the same body does when it arrives at once.
func TestABodyThatArrivesAtOnceCostsNoReadOfTheCaller(t *testing.T) {
	t.Parallel()
	trace := &apitest.PoolStatements{}
	rig := &lateRig{PrivateProjectRig: testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: trace})}
	issue := rig.Issue(t, lateProject, "The issue written to", nil)
	login := rig.member(t, "restricted", lateProject)
	named := apitest.LiveNamedToken(rig.Caller.Jkt)
	named.Person, named.Projects = login, []string{lateProject}
	var slow bool
	*api.ServerAgeOfCallerReadForTest(rig.Served) = func(age time.Duration) time.Duration {
		switch {
		case slow:
			return time.Minute
		case age < time.Hour:
			return 0
		}
		return age
	}
	reads := func(t *testing.T, what string, r *http.Request) int {
		t.Helper()
		from := trace.Count()
		answer := httptest.NewRecorder()
		rig.Handler.ServeHTTP(answer, r.WithContext(context.WithValue(r.Context(), apitest.CountedRead{}, true)))
		if answer.Code >= http.StatusBadRequest {
			t.Fatalf("%s: %d %s", what, answer.Code, answer.Body)
		}
		count := 0
		for _, statement := range trace.Since(from) {
			if statement.Marked && statement.Sql == access.VisibleProjectsSQL {
				count++
			}
		}
		return count
	}
	for _, version := range []string{"v1", "v2"} {
		rig.version = version
		sends := map[string]func(t *testing.T) *http.Request{
			"a person's comment": rig.as(login, http.MethodPost, "/issues/"+issue+"/comments", map[string]any{"body": "Counted."}),
			"a token's comment":  rig.byToken(named, http.MethodPost, "/issues/"+issue+"/comments", map[string]any{"body": "Counted."}),
			"a person's answer": func(t *testing.T) *http.Request {
				method, path, body := rig.answers("Yes")
				return rig.as(login, method, "/asks/"+rig.asked(t, issue)+path, body)(t)
			},
			"a person's upload": func(t *testing.T) *http.Request {
				return rig.uploads(login, issue, uuid.NewString()+".txt")(t)
			},
		}
		for _, keyed := range []bool{false, true} {
			for write, send := range sends {
				what := fmt.Sprintf("%s on %s, keyed: %t", write, version, keyed)
				sent := func() *http.Request {
					r := send(t)
					if keyed {
						r.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
					}
					return r
				}
				slow = false
				atOnce := reads(t, what, sent())
				slow = true
				late := reads(t, what, sent())
				t.Logf("%s: %d reads at once and %d for a slow body", what, atOnce, late)
				if late != atOnce+1 {
					t.Errorf("%s: a slow body costs %d reads of the caller and one that arrives at once %d, want one more", what, late, atOnce)
				}
			}
		}
	}
}
