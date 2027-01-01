//go:build testhooks

package routes_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

type firstCommitDifference struct {
	Reason       string
	Status       int
	Tables       []string
	WritesByPath func(*testing.T, *testserver.RouteTour) string
}

const (
	relatedSearchRefresh = "The search starts the refresh of the project's search term statistics, which runs on the server's lifetime and is no write of the request."
	failedSyncRecord     = "The first write is the record that the sync failed, since the tour's GitHub lists no tree. The sync is started work, so no second attempt runs and the handler's own answer stands."
	refusedSyncWrite     = "The first write stores what the sync read of GitHub. The sync is started work, so no second attempt runs and the handler's own answer stands."
)

var (
	refreshesSearchTerms = firstCommitDifference{Tables: []string{"search_term_queue", "search_term_stats", "search_term_totals"}, Reason: relatedSearchRefresh}
	recordsAFailedSync   = firstCommitDifference{Status: http.StatusInternalServerError, Reason: failedSyncRecord}
	recordsAComparison   = firstCommitDifference{Tables: []string{"near_copy_checks"}, Reason: "The dry run opens no ask. It writes the row of its comparison outside a transaction, so it has no commit to refuse."}
	storesASyncedTree    = firstCommitDifference{Status: http.StatusInternalServerError, Reason: refusedSyncWrite}
)

var firstCommitDifferences = map[string]firstCommitDifference{
	"POST /api/v2/projects/{key}/architecture-syncs":                                   recordsAFailedSync,
	"POST /api/v2/projects/{key}/architecture-syncs: every source":                     recordsAFailedSync,
	"POST /api/v2/projects/{key}/architecture-syncs: one source that GitHub grants":    storesASyncedTree,
	"POST /api/v1/projects/{key}/architecture-source/sync":                             recordsAFailedSync,
	"POST /api/v1/projects/{key}/architecture-sources/sync":                            recordsAFailedSync,
	"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync":             recordsAFailedSync,
	"POST /api/v2/projects/{key}/related-searches":                                     refreshesSearchTerms,
	"POST /api/v2/projects/{key}/related-searches: with the other projects' questions": refreshesSearchTerms,
	"POST /api/v1/projects/{key}/related":                                              refreshesSearchTerms,
	"POST /api/v2/artifacts/{id}/asks: dry run":                                        recordsAComparison,
	"POST /api/v2/issues/{key}/asks: dry run":                                          recordsAComparison,
	"POST /api/v2/agents/{session_id}/interrupts: a stop that withdraws a message": {
		Tables: []string{"comment_deliveries", "events", "event_delivery_state", "event_recipients_written"}, Reason: stopsAnAgent,
	},
	"PUT /api/v2/going-runs/{id}/reversal": {
		Reason: "The reversal writes through a PATCH of the issue, which has attempts of its own.",
		WritesByPath: func(t *testing.T, tour *testserver.RouteTour) string {
			t.Helper()
			var key string
			if err := tour.Database.Pool.QueryRow(t.Context(), `select key from issues where project_key = $1`, apitest.CommandWitnessProject).Scan(&key); err != nil {
				t.Fatalf("read the issue that the reversal writes: %v", err)
			}
			return http.MethodPatch + " /api/v2/issues/" + key
		},
	},
}

const (
	brokerWrites   = "The secrets broker keeps the record, and Dispatch relays its answer."
	storesNoText   = "It answers what a text converts to and stores nothing."
	onlyDryRun     = "A dry run stores nothing."
	refusesRestore = "Dispatch refuses every restore."
	stopsAnAgent   = "It writes only for messages that a stopped turn hands back, in attempts of its own, which a conflict armed on the route's attempt does not reach."
	storesNoRank   = "It answers an order that it computes and stores nothing."
	storesNoCheck  = "It answers what it read of the pull request and stores nothing."
)

var routesWithNoCommitToRefuse = map[string]string{
	"DELETE /api/v2/credential-grants/{id}":                  brokerWrites,
	"DELETE /api/v2/machine-logins/{id}":                     brokerWrites,
	"DELETE /api/v2/me/signins/{id}":                         brokerWrites,
	"POST /api/v2/agents/{session_id}/interrupts":            stopsAnAgent,
	"POST /api/v2/artifacts/{id}/restores":                   refusesRestore,
	"POST /api/v2/issues/{key}/result-carries/dry-run":       onlyDryRun,
	"POST /api/v2/issues/{key}/results/dry-run":              onlyDryRun,
	"POST /api/v2/machine-login-lookups":                     brokerWrites,
	"POST /api/v2/markdown-file-round-trips":                 storesNoText,
	"POST /api/v2/markdown-round-trips":                      storesNoText,
	"POST /api/v2/projects/{key}/related-searches":           relatedSearchRefresh,
	"PUT /api/v2/credential-requests/{id}/state":             brokerWrites,
	"POST /api/v2/delivery-rank":                             storesNoRank,
	"POST /api/v2/issues/{key}/workflow/prepared-pull-check": storesNoCheck,
	"POST /api/v2/projects/{key}/delivery-rank":              storesNoRank,
	"POST /api/v1/agents/{session_id}/interrupts":            stopsAnAgent,
	"POST /api/v1/artifacts/{id}/restores":                   refusesRestore,
	"POST /api/v1/credential-grants/{id}/revoke":             brokerWrites,
	"POST /api/v1/credential-requests/machine-lookup":        brokerWrites,
	"POST /api/v1/credential-requests/{id}/approve":          brokerWrites,
	"POST /api/v1/credential-requests/{id}/deny":             brokerWrites,
	"POST /api/v1/credential-requests/{id}/dismiss":          brokerWrites,
	"POST /api/v1/issues/{key}/result-carries/dry-run":       onlyDryRun,
	"POST /api/v1/issues/{key}/results/dry-run":              onlyDryRun,
	"POST /api/v1/markdown/file-round-trip":                  storesNoText,
	"POST /api/v1/markdown/round-trip":                       storesNoText,
	"POST /api/v1/projects/{key}/related":                    relatedSearchRefresh,
	"POST /api/v1/delivery-rank":                             storesNoRank,
	"POST /api/v1/projects/{key}/delivery-rank":              storesNoRank,
}

func refuseFirstCommits(t *testing.T, tour *testserver.RouteTour, target string) func() []core.WriteAttemptTraceForTest {
	t.Helper()
	served := tour.Served
	if served == nil {
		for _, quiet := range testserver.QuietServersOn(tour.Database.Pool.Config().ConnConfig.Database) {
			served = quiet.Served
		}
	}
	if served == nil || (*api.ServerConflictHookForTest(served)) == nil {
		t.Fatalf("no server with its test hooks on serves %s, so no commit of it can be refused", target)
	}
	return testserver.RefuseCommits(served, target, 0)
}

type firstCommitWrite struct {
	name             string
	as               testserver.TourCaller
	session          string
	status           int
	unkeyed          bool
	request          func(t *testing.T, key string) *http.Request
	stateReadCommits int
}

func (write firstCommitWrite) Answers(code int) bool {
	if write.status == 0 {
		return code >= http.StatusOK && code < http.StatusMultipleChoices
	}
	return code == write.status
}

func requireFirstCommitRefused(t *testing.T, tour *testserver.RouteTour, write firstCommitWrite) bool {
	t.Helper()
	name, differs := write.name, firstCommitDifferences[write.name]
	tour.Serve(tour.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/me"}}), testserver.TourRequest{As: write.as}, ""))
	key := uuid.NewString()
	if write.unkeyed {
		key = ""
	}
	send := func(beforeCommit store.BeforeCommit) (*httptest.ResponseRecorder, []string) {
		quiet := func() {
			testserver.AwaitQuietDatabase(t, tour.Database, true)
			testserver.AwaitRelayAndOutboxIdle(t, tour.Database)
			testserver.AwaitQuietDatabase(t, tour.Database, true)
		}
		sending := write.request(t, key)
		if beforeCommit != nil {
			sending = sending.WithContext(store.WithBeforeRequestWriteCommit(sending.Context(), beforeCommit))
		}
		proof, carried := apitest.DpopProofOf(t, sending)
		body, err := io.ReadAll(sending.Body)
		if err != nil {
			t.Fatalf("read the body of %s: %v", name, err)
		}
		if len(body) > 0 {
			sending.Body = io.NopCloser(bytes.NewReader(body))
		}
		writer := cmp.Or(write.session, tour.WriterSession(testserver.TourRequest{As: write.as, Body: json.RawMessage(body)}), sending.URL.Query().Get("session"))
		quiet()
		apitest.DrainSearchItems(t, t.Context(), tour.Database)
		before, proofs, owners, sessions := apitest.DatabaseFingerprint(t, tour.Database), apitest.DpopProofRows(t, tour.Database), apitest.SessionOwnerRows(t, tour.Database), apitest.AgentSessionRows(t, tour.Database)
		response := tour.Serve(sending)
		quiet()
		after := apitest.DatabaseFingerprint(t, tour.Database)
		apitest.AllowTheUseOf(writer, before, after, sessions, apitest.AgentSessionRows(t, tour.Database))
		return response, apitest.RefusedWriteProblems(before, after, proofs, apitest.DpopProofRows(t, tour.Database),
			owners, apitest.SessionOwnerRows(t, tour.Database), proof, carried, tour.ExpectedTie(write.as.Token))
	}

	if write.stateReadCommits > 0 {
		commits := 0
		first, problems := send(func(context.Context, pgx.Tx) error {
			commits++
			return errors.New("refuse the state read's first writing transaction")
		})
		if first.Code != http.StatusInternalServerError || commits != 1 {
			t.Fatalf("%s after the failed commit: answered %d %s after %d commits, want 500 after one", name, first.Code, first.Body.String(), commits)
		}
		for _, problem := range problems {
			t.Errorf("%s with its first commit refused %s", name, problem)
		}
		commits = 0
		retry, _ := send(func(context.Context, pgx.Tx) error {
			commits++
			return nil
		})
		if !write.Answers(retry.Code) || commits != write.stateReadCommits {
			t.Fatalf("%s retried: answered %d %s after %d commits, want %d after %d", name, retry.Code, retry.Body.String(), commits, write.status, write.stateReadCommits)
		}
		return true
	}

	target := ""
	if differs.WritesByPath != nil {
		target = differs.WritesByPath(t, tour)
	} else {
		sending := write.request(t, key)
		target = sending.Method + " " + sending.URL.Path
	}
	attempts := refuseFirstCommits(t, tour, target)
	first, problems := send(nil)
	ran := attempts()

	refused := slices.ContainsFunc(ran, func(attempt core.WriteAttemptTraceForTest) bool { return attempt.CaseID != "" })
	allowed := slices.Clone(differs.Tables)
	if first.Code < http.StatusInternalServerError {
		allowed = append(allowed, "request_keys")
	}
	for _, problem := range problems {
		if !slices.ContainsFunc(allowed, func(table string) bool { return problem == "changed table "+table }) {
			t.Errorf("%s, whose first writing transaction fails at its commit, %s", name, problem)
		}
	}
	switch {
	case !refused:
		if differs.WritesByPath != nil {
			t.Fatalf("%s made no write by %s: it answered %d %s", name, target, first.Code, first.Body.String())
		}
		if !write.Answers(first.Code) {
			t.Fatalf("%s wrote nothing and answered %d %s, want %d", name, first.Code, first.Body.String(), write.status)
		}
	case differs.Status != 0:
		if first.Code != differs.Status || first.Code >= http.StatusInternalServerError && len(ran) != 1 {
			t.Fatalf("%s answered %d %s after %d attempts, want %d and, for a failure, one: %s",
				name, first.Code, first.Body.String(), len(ran), differs.Status, differs.Reason)
		}
	default:
		testserver.RequireWriteConflict(t, first, key)
		if len(ran) != 3 || slices.ContainsFunc(ran, func(attempt core.WriteAttemptTraceForTest) bool { return attempt.CaseID == "" }) {
			t.Errorf("%s ran the attempts %+v, want 3, each refused at its commit", name, ran)
		}
	}

	again, changed := send(nil)
	if !write.Answers(again.Code) {
		t.Fatalf("%s sent again, with no fault, answered %d %s, want %d", name, again.Code, again.Body.String(), write.status)
	}
	changed = slices.DeleteFunc(changed, func(problem string) bool { return problem == "changed table request_keys" })
	if refused && !write.unkeyed && first.Code >= http.StatusInternalServerError && len(changed) != 0 {
		var marked bool
		if err := tour.Database.Pool.QueryRow(t.Context(), `select committed_at is not null or recovery is not null from request_keys where idempotency_key = $1`,
			key).Scan(&marked); err != nil {
			t.Fatalf("read the key of %s: %v", name, err)
		}
		if !marked {
			t.Errorf("%s wrote (%s), and its key is not marked and holds no recovery point", name, strings.Join(changed, ", "))
		}
	}
	return refused
}

const firstV2CommitParts = 12

func TestAV2WriteLeavesNothingWhenItsFirstCommitIsRefused1(t *testing.T) {
	requireFirstV2CommitsRefused(t, 0)
}

func TestAV2WriteLeavesNothingWhenItsFirstCommitIsRefused2(t *testing.T) {
	requireFirstV2CommitsRefused(t, 1)
}

func TestAV2WriteLeavesNothingWhenItsFirstCommitIsRefused3(t *testing.T) {
	requireFirstV2CommitsRefused(t, 2)
}

func TestAV2WriteLeavesNothingWhenItsFirstCommitIsRefused4(t *testing.T) {
	requireFirstV2CommitsRefused(t, 3)
}

func TestAV2WriteLeavesNothingWhenItsFirstCommitIsRefused5(t *testing.T) {
	requireFirstV2CommitsRefused(t, 4)
}

func TestAV2WriteLeavesNothingWhenItsFirstCommitIsRefused6(t *testing.T) {
	requireFirstV2CommitsRefused(t, 5)
}

func TestAV2WriteLeavesNothingWhenItsFirstCommitIsRefused7(t *testing.T) {
	requireFirstV2CommitsRefused(t, 6)
}

func TestAV2WriteLeavesNothingWhenItsFirstCommitIsRefused8(t *testing.T) {
	requireFirstV2CommitsRefused(t, 7)
}

func TestAV2WriteLeavesNothingWhenItsFirstCommitIsRefused9(t *testing.T) {
	requireFirstV2CommitsRefused(t, 8)
}

func TestAV2WriteLeavesNothingWhenItsFirstCommitIsRefused10(t *testing.T) {
	requireFirstV2CommitsRefused(t, 9)
}

func TestAV2WriteLeavesNothingWhenItsFirstCommitIsRefused11(t *testing.T) {
	requireFirstV2CommitsRefused(t, 10)
}

func TestAV2WriteLeavesNothingWhenItsFirstCommitIsRefused12(t *testing.T) {
	requireFirstV2CommitsRefused(t, 11)
}

// requireFirstV2CommitsRefused fails the first writing transaction of each attempt of a write step at
// its commit. The step is answered 503 WRITE_CONFLICT and no table changes, but where
// firstCommitDifferences says why; sent again, under its key where it takes one, it answers its
// expected status, and its key is marked committed or holds its recovery point (R8). One part takes
// every step of a route, since a step can need what an earlier one wrote ("the narrowing put back"
// restores what the steps of its route before it dismissed) and a route is judged by all its steps.
func requireFirstV2CommitsRefused(t *testing.T, part int) {
	t.Helper()
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	named, dealt := map[string]bool{}, map[string]bool{}
	steps, refused, unrefused := map[string]int{}, map[string]int{}, map[string]int{}
	takes := func(route string) bool {
		steps[route]++
		if steps[route] == 1 {
			dealt[route] = len(steps)%firstV2CommitParts == part
		}
		return dealt[route]
	}
	for _, step := range testserver.TourSteps() {
		named[step.NameMethod()] = true
		route := tour.StepRoute(t, step)
		if route.Method == http.MethodGet || !takes(step.Route()) {
			continue
		}
		t.Run(step.NameMethod(), func(t *testing.T) {
			tour, request := step.SetupMethod(t, tour)
			if requireFirstCommitRefused(t, tour, firstCommitWrite{name: step.NameMethod(), as: request.As, status: step.Status, unkeyed: !usecases.KeyedMethodForTest(route),
				stateReadCommits: stateReadTourWrites[step.Route()],
				request:          func(t *testing.T, key string) *http.Request { return tour.Request(t, route, request, key) }}) {
				refused[step.Route()]++
			} else {
				unrefused[step.Route()]++
			}
		})
	}
	prepared, sends := preparedFirstCommitWrites(), callerfixture.CallerWriteSends()
	for _, route := range apptest.Table(true) {
		name := route.Method + " " + route.Pattern
		if route.Version != core.ApiV2ForTest || route.Method == http.MethodGet || route.AtSecondAddress() || steps[name] > 0 || strings.Contains(route.Pattern, "/_test") {
			continue
		}
		named[name] = true
		if !takes(name) {
			continue
		}
		t.Run(name, func(t *testing.T) {
			tour, write, known := knownFirstCommitWrite(t, tour, name, prepared, sends)
			if !known {
				t.Fatalf("%s is no step of the tour and nothing here sends it: give it a step, or a request in callerWriteSends", name)
			}
			write.name, write.unkeyed = name, !usecases.KeyedMethodForTest(route)
			if requireFirstCommitRefused(t, tour, write) {
				refused[name]++
			} else {
				unrefused[name]++
			}
		})
	}
	for name := range firstCommitDifferences {
		if strings.Contains(name, " /api/v2/") && !named[name] {
			t.Errorf("firstCommitDifferences names %s, which is no step of the tour", name)
		}
	}
	for route, count := range steps {
		if _, listed := routesWithNoCommitToRefuse[route]; unrefused[route] == count && !listed {
			t.Errorf("no step of %s had a commit to refuse, so the subtest proves nothing of it: add a step that writes, or give the reason in routesWithNoCommitToRefuse", route)
		} else if listed && refused[route] > 0 {
			t.Errorf("routesWithNoCommitToRefuse names %s, and a step of it had its commit refused", route)
		}
	}
	for route := range routesWithNoCommitToRefuse {
		if strings.Contains(route, " /api/v2/") && steps[route] == 0 {
			t.Errorf("routesWithNoCommitToRefuse names %s, which no writing step of the tour sends", route)
		}
	}
}

func firstCommitSend(send callerfixture.CallerSend, as testserver.TourCaller) firstCommitWrite {
	return firstCommitWrite{as: as, request: func(t *testing.T, key string) *http.Request {
		t.Helper()
		authorization, dpop := "", ""
		switch {
		case as.Broker != nil:
			signed := as.Broker.Caller.Signed(t, send.Method, apitest.TestServerURL+send.Target, as.Token)
			authorization, dpop = signed.Header.Get("Authorization"), signed.Header.Get("DPoP")
		case as.Token != "":
			authorization = "Bearer " + as.Token
		}
		sending := send.Request(t, authorization, dpop)
		if as.Login != "" {
			sending.Header.Set("X-Dispatch-User", as.Login)
		}
		sending.Header.Set(contracts.IdempotencyKeyHeader, key)
		return sending
	}}
}

type prepareFirstCommit func(*testing.T, *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite)

func knownFirstCommitWrite(t *testing.T, tour *testserver.RouteTour, name string, prepared map[string]prepareFirstCommit, sends map[string]callerfixture.CallerWrite) (*testserver.RouteTour, firstCommitWrite, bool) {
	t.Helper()
	if prepare, held := prepared[name]; held {
		tour, write := prepare(t, tour)
		return tour, write, true
	}
	if send, held := sends[name]; held {
		return tour, firstCommitSend(send(t, tour), testserver.TourPerson("alice")), true
	}
	return tour, firstCommitWrite{}, false
}

func preparedFirstCommitWrites() map[string]prepareFirstCommit {
	type prepare = prepareFirstCommit
	sends, alice, agent := callerfixture.CallerWriteSends(), testserver.TourPerson("alice"), testserver.TourBearer("agent-token")
	byTheAgent := func(name string) prepare {
		return func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			return tour, firstCommitSend(sends[name](t, tour), agent)
		}
	}
	byItsDaemon := func(name string) prepare {
		return func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			send := sends[name](t, tour)
			project, _, _ := strings.Cut(strings.Split(send.Target, "/")[4], "-")
			return tour, firstCommitSend(send, testserver.OutageByItsDaemon(t, tour, project, nil).As)
		}
	}
	onAnAnsweredComment := func(target string, body func(project, now string) map[string]any) prepare {
		return func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			made := tour.Issue(t)
			comments := "/api/v1/issues/" + made.Key + "/comments"
			root := apitest.OwnDismissComment(t, tour.Handler, comments, map[string]any{"body": "Ready to merge?"}, "alice")
			apitest.OwnDismissComment(t, tour.Handler, comments, map[string]any{"body": "Checks passed.", "reply_to": root.ID}, "bob")
			return tour, firstCommitSend(callerfixture.CallerSend{Method: http.MethodPost, Target: target,
				Body: body(tour.ProjectOf(t, made), time.Now().UTC().Format(time.RFC3339Nano))}, alice)
		}
	}
	onDeliverySettings := func(target string) prepare {
		return func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			options := testserver.ArchitectureAppOptions(t, apitest.DeliverySettingsGitHub())
			options.TestHooks = true
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			return &testserver.RouteTour{Handler: handler, Database: database, Served: served}, firstCommitSend(callerfixture.CallerSend{
				Method: http.MethodPut, Target: target, Body: map[string]any{
					"deploy_repo": "acme/widgets", "deploy_workflow_path": "deploy.yml", "production_job_names": []string{"release"},
					"pr_checks_workflow_path": ".github/workflows/pr-checks.yml", "population_authors": []string{"octocat"},
				},
			}, alice)
		}
	}
	onATourSource := func(path string) prepare {
		return func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			project, _ := tour.ArchitectureSource(t)
			return tour, firstCommitSend(callerfixture.CallerSend{Method: http.MethodPost, Target: "/api/v1/projects/" + project + path}, alice)
		}
	}
	writes := map[string]prepare{
		"POST /api/v1/comments/{id}/reply":                       byTheAgent("POST /api/v1/comments/{id}/reply"),
		"POST /api/v1/messages/{id}/reply":                       byTheAgent("POST /api/v1/messages/{id}/reply"),
		"POST /api/v1/messages/{id}/deliveries/{attempt}/accept": byTheAgent("POST /api/v1/messages/{id}/deliveries/{attempt}/accept"),
		"POST /api/v1/issues/{key}/handoffs/{phase}": func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			return tour, firstCommitSend(callerfixture.CallerSend{Method: http.MethodPost, Target: "/api/v1/issues/" + tour.Issue(t).Key + "/handoffs/plan",
				Body: map[string]any{"body": `{"plan":"the tour"}`, "actor": map[string]any{"kind": "session", "id": apitest.TourSession}}}, agent)
		},
		"POST /api/v1/me/inbox/read": onAnAnsweredComment("/api/v1/me/inbox/read", func(project, now string) map[string]any {
			return map[string]any{"project": []string{project}, "read_through": now}
		}),
		"POST /api/v1/me/inbox/dismiss": onAnAnsweredComment("/api/v1/me/inbox/dismiss", func(project, now string) map[string]any {
			return map[string]any{"project": []string{project}, "dismiss_through": now}
		}),
		"POST /api/v1/me/inbox/read-by-type": onAnAnsweredComment("/api/v1/me/inbox/read-by-type", func(_, now string) map[string]any {
			return map[string]any{"type": []string{"comment"}, "read_through": now}
		}),
		"POST /api/v1/me/inbox/dismiss-by-type": onAnAnsweredComment("/api/v1/me/inbox/dismiss-by-type", func(_, now string) map[string]any {
			return map[string]any{"type": []string{"comment"}, "dismiss_through": now}
		}),
		"POST /api/v1/projects/{key}/architecture-source/sync":  onATourSource("/architecture-source/sync"),
		"POST /api/v1/projects/{key}/architecture-sources/sync": onATourSource("/architecture-sources/sync"),
		"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync": func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			project, repo := tour.ArchitectureSource(t)
			sync := firstCommitSend(callerfixture.CallerSend{Method: http.MethodPost, Target: "/api/v1/projects/" + project + "/architecture-sources/" + repo + "/sync"}, alice)
			sync.status = http.StatusConflict
			return tour, sync
		},
		"POST /api/v1/projects/{key}/results": func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, firstCommitWrite) {
			rig := testserver.NewSpecResultsRigOn(t, testserver.TestServerOptions{TestHooks: true})
			token := rig.Token(nil)
			return tourOnBroker(rig.BrokerTokenRig), firstCommitWrite{as: testserver.TourCaller{Token: token}, session: apitest.ResultsOnlyToken("", apitest.SpecResultsProject).Session,
				request: func(t *testing.T, key string) *http.Request {
					sending := rig.Caller.Presenting(t, http.MethodPost, "/api/v1/projects/"+apitest.SpecResultsProject+"/results", token, apitest.PassOf(apitest.ProbeCheck))
					sending.Header.Set(contracts.IdempotencyKeyHeader, key)
					return sending
				}}
		},
		"PUT /api/v1/issues/{key}/design-gates": byItsDaemon("PUT /api/v1/issues/{key}/design-gates"),
		"PUT /api/v1/settings/delivery":         onDeliverySettings("/api/v1/settings/delivery"),
		"PUT /api/v2/settings/delivery":         onDeliverySettings("/api/v2/settings/delivery"),
	}
	maps.Copy(writes, firstCommitsBesideTheTour())
	return writes
}

const firstV1CommitParts = 6

func TestAV1WriteLeavesNothingWhenItsFirstCommitIsRefused1(t *testing.T) {
	requireFirstV1CommitsRefused(t, 0)
}

func TestAV1WriteLeavesNothingWhenItsFirstCommitIsRefused2(t *testing.T) {
	requireFirstV1CommitsRefused(t, 1)
}

func TestAV1WriteLeavesNothingWhenItsFirstCommitIsRefused3(t *testing.T) {
	requireFirstV1CommitsRefused(t, 2)
}

func TestAV1WriteLeavesNothingWhenItsFirstCommitIsRefused4(t *testing.T) {
	requireFirstV1CommitsRefused(t, 3)
}

func TestAV1WriteLeavesNothingWhenItsFirstCommitIsRefused5(t *testing.T) {
	requireFirstV1CommitsRefused(t, 4)
}

func TestAV1WriteLeavesNothingWhenItsFirstCommitIsRefused6(t *testing.T) {
	requireFirstV1CommitsRefused(t, 5)
}

func requireFirstV1CommitsRefused(t *testing.T, part int) {
	t.Helper()
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	prepared, sends, steps := preparedFirstCommitWrites(), callerfixture.CallerWriteSends(), callerfixture.CallerTourWrites(testserver.TourSteps())
	mounted := map[string]bool{}
	for _, route := range apptest.ReadOnlyTable() {
		name := route.Method + " " + route.Pattern
		if route.Version != core.ApiV1ForTest || route.Method == http.MethodGet || strings.Contains(route.Pattern, "/_test") {
			continue
		}
		mounted[name] = true
		if len(mounted)%firstV1CommitParts != part {
			continue
		}
		t.Run(name, func(t *testing.T) {
			tour, write, known := knownFirstCommitWrite(t, tour, name, prepared, sends)
			if step, held := steps[name]; !known && held {
				var request testserver.TourRequest
				tour, request = step.SetupMethod(t, tour)
				write, known = firstCommitWrite{as: request.As, request: func(t *testing.T, key string) *http.Request {
					return tour.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: route.Method, Pattern: route.Pattern}}), request, key)
				}}, true
				if step.Status >= http.StatusMultipleChoices {
					write.status = step.Status
				}
			}
			if !known {
				t.Fatalf("no request is known for %s: give it one in callerWriteSends", name)
			}
			write.name, write.unkeyed = name, !usecases.KeyedMethodForTest(route)
			refused := requireFirstCommitRefused(t, tour, write)
			if _, listed := routesWithNoCommitToRefuse[name]; refused == listed {
				t.Errorf("a commit of %s was refused = %t, and routesWithNoCommitToRefuse names it = %t: give it a request that writes, or its reason there", name, refused, listed)
			}
		})
	}
	for name := range firstCommitDifferences {
		if strings.Contains(name, " /api/v1/") && !mounted[name] {
			t.Errorf("firstCommitDifferences names %s, which is no write of /api/v1", name)
		}
	}
	for name := range routesWithNoCommitToRefuse {
		if strings.Contains(name, " /api/v1/") && !mounted[name] {
			t.Errorf("routesWithNoCommitToRefuse names %s, which is no write of /api/v1", name)
		}
	}
}

func TestAReversalWhoseSecondRowConflictsFinishesUnderItsKey(t *testing.T) {
	t.Parallel()
	const patchRoute, reversalRoute = "PATCH /api/v2/issues/{key}", "PUT /api/v2/going-runs/{id}/reversal"
	for _, second := range []struct {
		name, renamed string
		runs          int
		counted       []string
		title         string
		edits         int64
	}{
		{name: "a row that a route reverses", runs: 3, counted: []string{patchRoute, reversalRoute}, title: "Unpublished chart", edits: 2},
		{name: "a row with nothing to change", renamed: "Chart of the northern dock", runs: 1, counted: []string{reversalRoute},
			title: "Chart of the northern dock", edits: 1},
	} {
		t.Run(second.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewHookedCommandWitness(t)
			last := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
			first := w.NewChild(t, "Unpublished log", last)
			path, client := w.Propose(t, "Publish both titles", apitest.E4Rename(t, last, "Published chart"), apitest.E4Rename(t, first, "Published log"))
			plan := w.ReadPlan(t, path)
			apitest.RequireCommandStatus(t, "approve the setup rows",
				w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0, 1})
			applied, conflicting := "Published chart", http.MethodPatch+" /api/v2/issues/"+last
			if second.renamed != "" {
				apitest.RequireCommandStatus(t, "rename the issue after the command",
					apitest.DispatchRequest(t, w.Alice, http.MethodPatch, "/api/v1/issues/"+last, map[string]string{"title": second.renamed}, ""), http.StatusOK)
				applied, conflicting = second.renamed, http.MethodPut+" "+path+"/reversal"
			}

			const key = "two-row-reversal"
			reverse := func() *httptest.ResponseRecorder {
				sending := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
				sending.Header.Set(contracts.IdempotencyKeyHeader, key)
				response := httptest.NewRecorder()
				w.Alice.ServeHTTP(response, sending)
				return response
			}
			registry := metrics.New()
			(*api.ServerWriteConflictsForTest(w.Server)) = registry.NewCounter("write_conflicts", "Writes answered 503 WRITE_CONFLICT.")
			attempts := refuseFirstCommits(t, &testserver.RouteTour{Database: w.Db, Served: w.Server}, conflicting)
			conflicted := reverse()
			if ran := attempts(); len(ran) != second.runs {
				t.Errorf("%s ran %d times, want %d: %+v", conflicting, len(ran), second.runs, ran)
			}
			testserver.RequireWriteConflict(t, conflicted, key)
			for _, route := range second.counted {
				if counted := string(registry.Text("write_conflicts")); !strings.Contains(counted, `{route="`+route+`"} 1`) {
					t.Errorf("the conflicts are counted as %s, want one of %s", counted, route)
				}
			}
			apitest.E4IssueTitle(t, w.Alice, first, "", "Unpublished log")
			apitest.E4IssueTitle(t, w.Alice, last, "", applied)

			done := reverse()
			apitest.RequireCommandStatus(t, "the reversal sent again", done, http.StatusOK)
			if undo := apitest.DecodeBody[goingplan.Undo](t, done); len(undo.Lines) != 2 {
				t.Fatalf("the reversal sent again answers %d rows, want both: %s", len(undo.Lines), done.Body)
			}
			apitest.E4IssueTitle(t, w.Alice, last, "", second.title)
			for issue, want := range map[string]int64{first: 2, last: second.edits} {
				if edits := apitest.CountRows(t, w.Db, `select count(*) from events
					where issue_key = $1 and type = 'issue.updated' and actor->'act'->>'run' = $2`, issue, plan.Run); edits != want {
					t.Errorf("%s has %d edits of the command, want %d", issue, edits, want)
				}
			}
		})
	}
}
