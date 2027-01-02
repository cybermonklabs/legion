//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func envInt(name string, otherwise int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return otherwise
}

func TestZZTheCostOfALargeResultsRead(t *testing.T) {
	checks, commits, rounds := envInt("ZZ_CHECKS", 300), envInt("ZZ_COMMITS", 10), envInt("ZZ_ROUNDS", 10)
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	github.Carry("main", apitest.FormerA, apitest.FormerB)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	var tracer testserver.PoolTracer
	options.Tracer = &tracer
	options.Register = testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest)
	rig := testserver.NewPrivateProjectRig(t, options)
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		testserver.SetDefaultRepository(t, rig.Handler, project, apitest.MarksOwnRepo)
	}
	parent := rig.Issue(t, apitest.BrokerTestProject, "Holds the checks", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Runs the checks", map[string]any{"parent": parent})
	var words strings.Builder
	for check := range checks {
		words.WriteString(apitest.CheckStatesBlock(fmt.Sprintf("c%d", check), "", fmt.Sprintf("The server holds rule %d.", check)))
	}
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", words.String())
	apitest.WriteHeadOf(t, rig.Database, apitest.MarksOwnRepo, 7, parent, apitest.PrEventOf("opened", apitest.FormerA, 0))
	address := "dispatch://" + parent + "/artifact/verification-md#b-c0"
	for _, issue := range []string{parent, child} {
		apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, apitest.BrokerTestPerson, apitest.ResultBody(address, "pass", apitest.FormerA, map[string]any{"run": "bash run.sh", "run_branch": "main", "surface": "cli"}))
	}
	apitest.SeedExec(t, rig.Database, "copy the results", `
		insert into check_results select (jsonb_populate_record(r, jsonb_build_object('id', gen_random_uuid(), 'check_block_id', 'c' || c,
			'check_sha256', coalesce((select b.text_sha256 from document_blocks b where b.artifact_id = r.check_artifact_id and b.block_id = 'c' || c limit 1), r.check_sha256),
			'commit_sha', substr(md5(c || '/' || n) || md5('x' || c || '/' || n), 1, 40), 'created_at', r.created_at + make_interval(secs => n)))).*
		from check_results r, generate_series(0, $1::int - 1) c, generate_series(1, $2::int) n where (n % 4 = 0) = (r.issue_key = $3)`, checks, commits, child)
	apitest.SeedExec(t, rig.Database, "analyze", `analyze`)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")

	patterns := []string{"GET /api/v1/issues/{key}/results", "GET /api/v2/issues/{key}/checks"}
	system := testserver.OnTheServersPool(t, rig.Served, patterns...)
	requests := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		if name := route.Method + " " + route.Pattern; slices.Contains(patterns, name) {
			route.OnRequestPool = true
			requests.HandleFunc(name, api.ServerRouteHandlerForTest(rig.Served, route))
		}
	}
	read := func(handler http.Handler, pattern, person string) (time.Duration, string) {
		path := strings.NewReplacer("GET ", "", "{key}", parent).Replace(pattern)
		request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, person)
		answer, began := httptest.NewRecorder(), time.Now()
		handler.ServeHTTP(answer, request)
		took := time.Since(began)
		if answer.Code != http.StatusOK {
			t.Fatalf("%s: %d %.600s", pattern, answer.Code, answer.Body)
		}
		return took, answer.Body.String()
	}
	for _, pattern := range patterns {
		for range 2 {
			took, body := read(system, pattern, apitest.BrokerTestPerson)
			t.Logf("COST warm %s: %s, %d bytes", pattern, took.Round(time.Millisecond), len(body))
		}
	}
	measure := func(state string) {
		for _, pattern := range patterns {
			for _, person := range []string{apitest.BrokerTestPerson, apitest.UnlistedPerson} {
				tracer.Take()
				_, before := read(system, pattern, person)
				sentBefore := tracer.Take()
				_, after := read(requests, pattern, person)
				sentAfter := tracer.Take()
				onRequests, shapes := 0, map[string]int{}
				for _, statement := range sentAfter {
					if statement.OnRequests {
						onRequests++
					}
					shapes[fmt.Sprintf("%t %.90s", statement.OnRequests, statement.SQL)]++
				}
				t.Logf("COST %s, %s by %s: statements %d on the server's pool, %d after the move (%d on the request pool), same bytes: %t",
					state, pattern, person, len(sentBefore), len(sentAfter), onRequests, before == after)
				if person == apitest.UnlistedPerson {
					names := make([]string, 0, len(shapes))
					for shape := range shapes {
						names = append(names, shape)
					}
					slices.SortFunc(names, func(a, b string) int { return shapes[b] - shapes[a] })
					for _, name := range names[:min(12, len(names))] {
						t.Logf("COST   %6d %s", shapes[name], name)
					}
				}
				var old, moved []time.Duration
				for round := range rounds {
					a, b := system, http.Handler(requests)
					if round%2 == 1 {
						a, b = b, a
					}
					first, _ := read(a, pattern, person)
					second, _ := read(b, pattern, person)
					if round%2 == 1 {
						first, second = second, first
					}
					old, moved = append(old, first), append(moved, second)
				}
				slices.Sort(old)
				slices.Sort(moved)
				t.Logf("COST %s, %s by %s: median %s before, %s after, %+.1f %%; fastest %s and %s, slowest %s and %s", state, pattern, person,
					old[rounds/2].Round(time.Millisecond), moved[rounds/2].Round(time.Millisecond), 100*(float64(moved[rounds/2])/float64(old[rounds/2])-1),
					old[0].Round(time.Millisecond), moved[0].Round(time.Millisecond), old[rounds-1].Round(time.Millisecond), moved[rounds-1].Round(time.Millisecond))
			}
		}
	}
	measure("row security off")
	storetest.TurnRowSecurityOn(t, rig.Database)
	measure("row security on")
}
