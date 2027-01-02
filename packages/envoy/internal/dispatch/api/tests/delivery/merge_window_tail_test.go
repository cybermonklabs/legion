//go:build testhooks

package delivery_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	tailRepo   = "acme/widgets"
	tailTarget = "/api/v2/merge-window/tail?repo=" + tailRepo
)

func tailOptions() apitest.DeliveryTestOptions {
	return apitest.DeliveryTestOptions{MergeWindowRepos: []string{tailRepo}, MergeWindowQueueCaps: mergewindow.QueueCaps{tailRepo: 1}}
}

func TestMergeWindowTailAnswersTheOldRoutesBytes(t *testing.T) {
	t.Parallel()
	handler, db, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Clock: clocktest.New(time.Date(2026, time.December, 7, 10, 0, 0, 0, time.UTC)), DeliveryTestOptions: tailOptions(),
	})
	apitest.SeedPeople(t, db, "alice")
	apitest.SeedExec(t, db, "the read of the repository", storetest.WindowSeed(`insert into merge_window_repositories
		(repo, followed_branch, followed_commit, required_checks, read_at, github_readiness_complete_at)
		values ($1, 'main', 'base', $2, '2026-12-07T09:58:00Z', '2026-12-07T09:58:00Z')`),
		tailRepo, []string{checknames.MergeWindowCheck})
	apitest.SeedExec(t, db, "the read of its queue", `insert into merge_window_queues (repo, read_at, entries) values ($1, '2026-12-07T09:59:00Z',
		'[{"number": 7, "head": "head-7", "group": "group-7", "position": 1, "state": "AWAITING_CHECKS"},
		  {"position": 2, "state": "QUEUED"}, {"number": 9, "head": "head-9", "position": 3, "state": "QUEUED", "against_held": true}]')`, tailRepo)

	const want = `{"repo":"acme/widgets","queue_read_at":"2026-12-07T09:59:00Z","github_read_at":"2026-12-07T09:58:00Z",` +
		`"made_at":"2026-12-07T10:00:00Z","queue_entries":3,"queue_cap":1,"refused":"",` +
		`"building":[{"place":1,"number":7,"head":"head-7","group":"group-7","state":"AWAITING_CHECKS","against_held":false}],` +
		`"remove":[{"place":3,"number":9,"head":"head-9","group":"","state":"QUEUED","against_held":true},` +
		`{"place":2,"number":0,"head":"","group":"","state":"QUEUED","against_held":false}]}`
	for _, target := range []string{"/api/v1/merge-window/repos/acme/widgets/tail", tailTarget, "/api/v2/merge-window/tail?repo=ACME/Widgets"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if got := strings.TrimSpace(response.Body.String()); response.Code != http.StatusOK || got != want {
			t.Errorf("GET %s = %d %s, want 200 %s", target, response.Code, got, want)
		}
	}
}

func TestMergeWindowTailRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	handler, db, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DeliveryTestOptions: tailOptions()})
	apitest.SeedPeople(t, db, "alice")
	for _, tc := range []struct {
		query, login string
		status       int
		code         string
	}{
		{"?repo=acme/widgets", "", http.StatusUnauthorized, "NO_IDENTITY"},
		{"?repo=acme", "", http.StatusUnauthorized, "NO_IDENTITY"},
		{"", "alice", http.StatusBadRequest, "INVALID_REPOSITORY"},
		{"?repo=", "alice", http.StatusBadRequest, "INVALID_REPOSITORY"},
		{"?repo=acme", "alice", http.StatusBadRequest, "INVALID_REPOSITORY"},
		{"?repo=acme/widgets/extra", "alice", http.StatusBadRequest, "INVALID_REPOSITORY"},
		{"?repo=acme/widgets&day=2026-12-07", "alice", http.StatusBadRequest, "QUERY_KEY_UNKNOWN"},
		{"?repo=acme/other", "alice", http.StatusNotFound, "NOT_FOUND"},
	} {
		t.Run(tc.login+tc.query, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/tail"+tc.query, nil, tc.login)
			if form := response.Header().Get("Content-Type"); form != "application/problem+json" {
				t.Errorf("the refusal is %s, want application/problem+json", form)
			}
			apitest.RequireRefused(t, response, tc.status, tc.code)
		})
	}
}

func TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeWindowsTail(t *testing.T) {
	t.Parallel()
	const (
		vaultBuilding, vaultQueued, hubQueued = 907101, 907102, 907103
		agentToken                            = "a-token-of-alices-agent"
	)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{DeliveryTestOptions: tailOptions()})
	apitest.SeedPeople(t, rig.Database, "alice", "bob")
	apitest.CreateTestProject(t, rig.Handler, "HUB", "VAULT")
	apitest.SeedExec(t, rig.Database, "the repository the merge window serves", storetest.WindowSeed(`insert into merge_window_repositories
		(repo, followed_branch, followed_commit, required_checks, read_at, github_readiness_complete_at) values ($1, 'main', 'base', '{}', now(), now())`), tailRepo)
	for _, pull := range []struct {
		number                int
		project, issue, title string
	}{
		{vaultBuilding, "VAULT", "Quokka ledger", "narwhal export"},
		{vaultQueued, "VAULT", "Quokka index", "narwhal import"},
		{hubQueued, "HUB", "Plum harvest", "plum jam"},
	} {
		issue := apitest.CreatedIssue(t, "file "+pull.issue, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": pull.project, "title": pull.issue, "force": true}, "alice")).Key
		apitest.WriteHeadOnBase(t, rig.Database, tailRepo, pull.number, fmt.Sprintf("%040d", pull.number), "open", issue, "main")
		apitest.SeedExec(t, rig.Database, "the pull request's title and branch", `update pull_request_heads set title = $1, head_ref = $2 where number = $3`,
			"feat: "+pull.title, "legion/"+issue, pull.number)
	}

	markers := []string{"VAULT", "Quokka", "narwhal"}
	caller := testserver.NewBrokerCaller(t)
	scoped := apitest.PersonScopedTokenAnswer(caller.Jkt)
	scoped.Projects = []string{"HUB"}
	rig.Broker.Says(agentToken, scoped)
	madeAt := regexp.MustCompile(`"made_at":"[^"]*"`)
	read := func(t *testing.T, request *http.Request) string {
		t.Helper()
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s, want 200", tailTarget, response.Code, response.Body)
		}
		return madeAt.ReplaceAllString(response.Body.String(), `"made_at":"now"`)
	}
	asPerson := func(t *testing.T, login string) string {
		t.Helper()
		return read(t, apitest.NewDispatchRequest(t, http.MethodGet, tailTarget, nil, login))
	}
	asAgent := func(t *testing.T) string {
		t.Helper()
		return read(t, caller.Presenting(t, http.MethodGet, tailTarget, agentToken, nil))
	}
	makeVault := func(t *testing.T, visibility string) {
		t.Helper()
		apitest.SeedExec(t, rig.Database, "VAULT made "+visibility, `update projects set owner = 'alice', visibility = $1 where key = 'VAULT'`, visibility)
	}
	entry := func(position, number int, state string) string {
		return fmt.Sprintf(`{"number": %d, "head": "%040d", "group": "group-%d", "position": %d, "state": %q}`, number, number, number, position, state)
	}

	capped := []string{checknames.MergeWindowCheck}
	for _, state := range []struct {
		name     string
		required []string
		readAgo  time.Duration
		queue    []string
		holds    []string
	}{
		{"a plan", capped, 0, []string{entry(1, vaultBuilding, "AWAITING_CHECKS"), entry(2, vaultQueued, "QUEUED"), entry(3, hubQueued, "QUEUED")}, []string{
			fmt.Sprintf(`"building":[{"place":1,"number":%d,"head":"%040d","group":"group-%d","state":"AWAITING_CHECKS"`, vaultBuilding, vaultBuilding, vaultBuilding),
			fmt.Sprintf(`{"place":2,"number":%d,"head":"%040d","group":"group-%d","state":"QUEUED"`, vaultQueued, vaultQueued, vaultQueued),
			fmt.Sprintf(`"remove":[{"place":3,"number":%d,"head":"%040d","group":"group-%d","state":"QUEUED"`, hubQueued, hubQueued, hubQueued),
		}},
		{"no cap", []string{}, 0, []string{entry(1, vaultQueued, "QUEUED")}, []string{`"refused":"acme/widgets has no queue cap"`}},
		{"GitHub not read for an hour", capped, time.Hour, []string{entry(1, vaultQueued, "QUEUED")}, []string{`"refused":"GitHub not read since `}},
		{"the queue not read", capped, 0, nil, []string{`"refused":"the merge queue of acme/widgets not read"`}},
		{"an entry with no state", capped, 0, []string{entry(1, vaultQueued, "")}, []string{`"refused":"the state of the merge queue entry at place 1 was not recorded"`}},
		{"an entry out of its place", capped, 0, []string{entry(2, vaultQueued, "QUEUED")}, []string{`at place 1 is at position 2"`}},
	} {
		t.Run(state.name, func(t *testing.T) {
			makeVault(t, "public")
			apitest.SeedExec(t, rig.Database, "the read of the repository", `update merge_window_repositories
				set required_checks = $1, read_at = now() - make_interval(secs => $2)`, state.required, state.readAgo.Seconds())
			apitest.SeedExec(t, rig.Database, "no read of the queue", `delete from merge_window_queues`)
			if state.queue != nil {
				apitest.SeedExec(t, rig.Database, "the read of the queue", `insert into merge_window_queues (repo, read_at, entries) values ($1, now(), $2)`,
					tailRepo, "["+strings.Join(state.queue, ",")+"]")
			}

			before := asPerson(t, "alice")
			for _, held := range state.holds {
				if !strings.Contains(before, held) {
					t.Fatalf("the tail answers alice nothing with %s: %s", held, before)
				}
			}
			if bob, agent := asPerson(t, "bob"), asAgent(t); bob != before || agent != before {
				t.Errorf("while VAULT is public bob is answered\n%s\nand alice's agent\n%s\nwant alice's\n%s", bob, agent, before)
			}

			makeVault(t, "private")
			if after := asPerson(t, "alice"); after != before {
				t.Errorf("once VAULT is private alice is answered\n%s\nwant\n%s", after, before)
			}
			outside := asPerson(t, "bob")
			if agent := asAgent(t); agent != outside {
				t.Errorf("once VAULT is private alice's agent of HUB alone is answered\n%s\nwant bob's\n%s", agent, outside)
			}
			if fields := apitest.LeakedFields(outside, markers, apitest.SightCall{}); len(fields) > 0 {
				slices.Sort(fields)
				t.Errorf("the tail shows bob %q of VAULT's in %s", apitest.HeldMarkers(markers, apitest.SightCall{}, outside), strings.Join(fields, ", "))
			}
			if held := state.holds[len(state.holds)-1]; !strings.Contains(outside, held) {
				t.Errorf("the tail no longer answers bob %s: %s", held, outside)
			}
		})
	}
}
