//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type afterTheRankPlan struct {
	tries atomic.Int64
	act   func()
}

func (h *afterTheRankPlan) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == `select project_key from issues where key = $1` && h.tries.Add(1) == 1 {
		h.act()
	}
	return ctx
}

func (h *afterTheRankPlan) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestABlockerNamedTwiceCountsOnceWhenItsRankMoveIsTriedAgain(t *testing.T) {
	t.Parallel()
	for _, member := range []string{"blocked_by", "needs_add"} {
		t.Run(member, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			for key, rank := range map[string]string{"PUB-1": "z", "PUB-2": "G", "PUB-3": "M", "PUB-4": "T"} {
				apitest.SeedIssueWriteRow(t, database, key, "", "triage", rank, nil)
			}
			hook := &afterTheRankPlan{act: func() {
				apitest.SeedExec(t, database, "move another issue behind the neighbour", `update issues set rank = 'H' where key = 'PUB-4'`)
			}}
			mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{Tracer: hook})
			response := testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v2/issues/PUB-1", map[string]any{
				member: []string{"PUB-3", "PUB-3"}, "rank": map[string]string{"after": "PUB-2"},
			})
			apitest.RequireTaken(t, "a rank move whose first plan changed", response, http.StatusOK)
			if tries := hook.tries.Load(); tries != 2 {
				t.Errorf("the write was tried %d times, want 2", tries)
			}
			if got := apitest.DecodeBody[model.Issue](t, response).BlockedBy; !slices.Equal(got, []string{"PUB-3"}) {
				t.Errorf("blocked_by = %v, want PUB-3 once", got)
			}
		})
	}
}

func TestANeedsChangeIsRefusedAlikeForACallerWhoMissesIssues(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", nil)
	apitest.SeedIssueWriteRow(t, database, "PUB-1", "", "triage", "B", nil)
	for number := 2; number <= 21; number++ {
		apitest.SeedIssueWriteRow(t, database, "PUB-"+strconv.Itoa(number), "", "triage", "C"+strconv.Itoa(number), nil)
	}
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
	changes := map[string]map[string]any{
		"more than twenty added, one of them missing": {"needs_add": append(publicIssueKeys(2, 21), "PUB-999")},
		"a missing key both added and removed":        {"needs_add": []string{"PUB-999"}, "needs_remove": []string{"PUB-999"}},
	}
	type answer struct {
		status int
		body   string
	}
	send := func() map[string]answer {
		t.Helper()
		answers := map[string]answer{}
		for name, change := range changes {
			for _, version := range []string{"v1", "v2"} {
				response := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/"+version+"/issues/PUB-1", change)
				answers[version+", "+name] = answer{response.Code, response.Body.String()}
			}
		}
		return answers
	}
	public := send()
	apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
	for name, got := range send() {
		if want := public[name]; want.status != http.StatusBadRequest || got != want {
			t.Errorf("%s: a caller who misses an issue is answered %d %s, and %d %s while every project is public", name, got.status, got.body, want.status, want.body)
		}
	}
}
