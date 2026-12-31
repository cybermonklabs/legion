//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type secondProjectRead struct {
	armed   atomic.Bool
	outside atomic.Int32
	inside  atomic.Int32
	before  func()
}

func (s *secondProjectRead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !s.armed.Load() || !strings.Contains(data.SQL, "join public.projects p on p.key = i.project_key") {
		return ctx
	}
	if conn.PgConn().TxStatus() == 'I' {
		s.outside.Add(1)
	} else if s.inside.Add(1) == 1 {
		s.before()
	}
	return ctx
}

func (*secondProjectRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *secondProjectRead) turnPrivate(t *testing.T, rig *testserver.PrivateProjectRig) {
	t.Helper()
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner write: %v", err)
	}
	if _, _, err := access.SetOwner(ctx, tx, rig.Deps.Events, apitest.PrivateTestProject, apitest.BrokerTestPerson, by); err != nil {
		t.Fatalf("give %s to %s: %v", apitest.PrivateTestProject, apitest.BrokerTestPerson, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the owner write: %v", err)
	}
	s.before = func() {
		if _, err := rig.Database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = $1`, apitest.PrivateTestProject); err != nil {
			t.Errorf("turn %s private: %v", apitest.PrivateTestProject, err)
		}
	}
	s.armed.Store(true)
}

// A status change whose issue's project turns private between the route's project check and the
// status change's own check under its locks is refused 403 PROJECT_SCOPE, as a problem, by the
// handler, and the route policy records no violation, since PATCH /api/v2/issues/{key} declares
// the code. The route's check reads the project on the pool, outside a transaction; the status
// change's own check reads it inside the transaction that holds its locks, and the project turns
// private just before that read.
func TestAProjectThatTurnsPrivateBeforeAStatusChangesOwnCheckAnswersItsDeclaredProjectScope(t *testing.T) {
	t.Parallel()
	reads := &secondProjectRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: reads})
	issue := rig.Issue(t, apitest.PrivateTestProject, "A status change whose project turns private", nil)
	reads.turnPrivate(t, rig)
	response := rig.Serve(rig.Caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+issue, apitest.ScopedToken,
		map[string]any{"status": "in_progress", "dry_run": true}))
	if reads.outside.Load() < 1 || reads.inside.Load() < 1 {
		t.Fatalf("the status change read its issue's project %d times outside a transaction and %d times inside one, want the route's read outside and its own inside",
			reads.outside.Load(), reads.inside.Load())
	}
	code, _ := testserver.RefusalOf(t, response)
	if response.Code != http.StatusForbidden || code != apicode.ProjectScope.Name() ||
		response.Header().Get("Content-Type") != apirefusal.ProblemContentType {
		t.Fatalf("answered %d %s under %q, want 403 PROJECT_SCOPE as a problem",
			response.Code, response.Body.String(), response.Header().Get("Content-Type"))
	}
	if violations := apitest.TakeRoutePolicyViolations("PATCH /api/v2/issues/{key}"); len(violations) != 0 {
		t.Errorf("PATCH /api/v2/issues/{key} recorded %s", apitest.FormatRoutePolicyViolations(violations))
	}
}

// A retraction whose check's project turns private between the route's project check and the
// retraction's own check is refused 403 PROJECT_SCOPE, as a problem, writes no retraction, and
// records no violation, since PUT /api/v2/results/{id}/state declares the code.
//
// Control: a row that does not declare the code records the refusal as a violation.
func TestAProjectThatTurnsPrivateBeforeARetractionsOwnCheckAnswersItsDeclaredProjectScope(t *testing.T) {
	t.Parallel()
	const route = "PUT /api/v2/results/{id}/state"
	reads := &secondProjectRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: reads})
	result := testserver.SeedCheckResult(t, rig.BrokerTokenRig, apitest.ProjectFixture{
		Issue: rig.Issue(t, apitest.PrivateTestProject, "A retraction whose project turns private", nil),
	}).Result
	reads.turnPrivate(t, rig)
	response := rig.Serve(rig.Caller.Presenting(t, http.MethodPut, "/api/v2/results/"+result+"/state", apitest.ScopedToken,
		map[string]any{"state": "retracted", "reason": "The run was against the wrong commit."}))
	if reads.inside.Load() != 1 {
		t.Fatalf("the retraction read its check's project %d times inside its transaction, want once", reads.inside.Load())
	}
	code, _ := testserver.RefusalOf(t, response)
	if response.Code != http.StatusForbidden || code != apicode.ProjectScope.Name() ||
		response.Header().Get("Content-Type") != apirefusal.ProblemContentType {
		t.Fatalf("answered %d %s under %q, want 403 PROJECT_SCOPE as a problem",
			response.Code, response.Body.String(), response.Header().Get("Content-Type"))
	}
	if _, stands := apitest.StoredRetraction(t, rig.Database, result); stands {
		t.Error("the refused retraction was written")
	}
	if violations := apitest.TakeRoutePolicyViolations(route); len(violations) != 0 {
		t.Errorf("%s recorded %s", route, apitest.FormatRoutePolicyViolations(violations))
	}
}
