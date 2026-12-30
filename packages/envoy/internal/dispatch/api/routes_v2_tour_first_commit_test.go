//go:build testhooks

package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

type firstCommitDifference struct {
	Reason       string
	Status       int
	Tables       []string
	Leaves       string
	WritesByPath func(*testing.T, *routeTour) string
}

const (
	relatedSearchRefresh = "The search starts the refresh of the project's search term statistics, which runs on the server's lifetime and is no write of the request."
	failedSyncRecord     = "The first write is the record that the sync failed, since the tour's GitHub lists no tree. The sync is started work, so no second attempt runs and the handler's own answer stands."
)

var (
	refreshesSearchTerms = firstCommitDifference{Tables: []string{"search_term_queue", "search_term_stats", "search_term_totals"}, Reason: relatedSearchRefresh}
	recordsAFailedSync   = firstCommitDifference{Status: http.StatusInternalServerError, Reason: failedSyncRecord}
)

var firstCommitDifferences = map[string]firstCommitDifference{
	"POST /api/v2/issues: an import of a reference already imported": {
		Status: http.StatusOK, Leaves: "related_checks",
		Reason: "The import writes only its related-item record. The answer does not depend on that record, and the server's background tracker writes it again after the refusal.",
	},
	"POST /api/v2/projects/{key}/architecture-syncs":                                   recordsAFailedSync,
	"POST /api/v2/projects/{key}/architecture-syncs: every source":                     recordsAFailedSync,
	"POST /api/v1/projects/{key}/architecture-source/sync":                             recordsAFailedSync,
	"POST /api/v1/projects/{key}/architecture-sources/sync":                            recordsAFailedSync,
	"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync":             recordsAFailedSync,
	"POST /api/v2/projects/{key}/related-searches":                                     refreshesSearchTerms,
	"POST /api/v2/projects/{key}/related-searches: with the other projects' questions": refreshesSearchTerms,
	"POST /api/v1/projects/{key}/related":                                              refreshesSearchTerms,
	"PUT /api/v2/going-runs/{id}/reversal": {
		Reason: "The reversal writes through a PATCH of the issue, which has attempts of its own.",
		WritesByPath: func(t *testing.T, tour *routeTour) string {
			t.Helper()
			var key string
			if err := tour.database.Pool.QueryRow(t.Context(), `select key from issues where project_key = $1`, commandWitnessProject).Scan(&key); err != nil {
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
	turnHasEnded   = "It writes only for messages that a stopped turn hands back, and the tour names a turn that has ended."
	storesNoRank   = "It answers an order that it computes and stores nothing."
	storesNoCheck  = "It answers what it read of the pull request and stores nothing."
)

var routesWithNoCommitToRefuse = map[string]string{
	"DELETE /api/v2/credential-grants/{id}":                  brokerWrites,
	"DELETE /api/v2/machine-logins/{id}":                     brokerWrites,
	"DELETE /api/v2/me/signins/{id}":                         brokerWrites,
	"POST /api/v2/agents/{session_id}/interrupts":            turnHasEnded,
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
	"POST /api/v1/agents/{session_id}/interrupts":            turnHasEnded,
	"POST /api/v1/artifacts/{id}/restores":                   refusesRestore,
	"POST /api/v1/credential-grants/{id}/revoke":             brokerWrites,
	"POST /api/v1/credential-requests/machine-lookup":        brokerWrites,
	"POST /api/v1/credential-requests/{id}/approve":          brokerWrites,
	"POST /api/v1/credential-requests/{id}/deny":             brokerWrites,
	"POST /api/v1/credential-requests/{id}/dismiss":          brokerWrites,
	"POST /api/v1/issues/{key}/result-carries/dry-run":       onlyDryRun,
	"POST /api/v1/issues/{key}/results/dry-run":              onlyDryRun,
	"POST /api/v1/machine-logins/{id}/revoke":                brokerWrites,
	"POST /api/v1/markdown/file-round-trip":                  storesNoText,
	"POST /api/v1/markdown/round-trip":                       storesNoText,
	"POST /api/v1/projects/{key}/related":                    relatedSearchRefresh,
	"POST /api/v1/delivery-rank":                             storesNoRank,
	"POST /api/v1/projects/{key}/delivery-rank":              storesNoRank,
	"POST /api/v1/signins/{id}/revoke":                       brokerWrites,
}

func refuseFirstCommits(t *testing.T, tour *routeTour, target string) func() []writeAttemptTrace {
	t.Helper()
	served := tour.served
	if served == nil {
		for _, quiet := range quietServersOn(tour.database.Pool.Config().ConnConfig.Database) {
			served = quiet.served
		}
	}
	if served == nil || served.conflictHook == nil {
		t.Fatalf("no server with its test hooks on serves %s, so no commit of it can be refused", target)
	}
	return refuseCommits(served, target, 0)
}

func refuseCommits(served *server, target string, attempt int) func() []writeAttemptTrace {
	hook, id := served.conflictHook, uuid.NewString()
	hook.mu.Lock()
	defer hook.mu.Unlock()
	earlier := slices.Clone(hook.traces)
	hook.cases = append(hook.cases, writeConflictCase{id: id, route: target, attempt: attempt, fault: store.ConflictFault{
		SQLState: pgerrcode.SerializationFailure, Place: store.CommitConflict, Transaction: 1,
	}})
	return func() []writeAttemptTrace {
		hook.mu.Lock()
		defer hook.mu.Unlock()
		hook.cases = slices.DeleteFunc(hook.cases, func(armed writeConflictCase) bool { return armed.id == id })
		var ran []writeAttemptTrace
		for _, trace := range hook.traces {
			if trace.route == target && !slices.Contains(earlier, trace) {
				ran = append(ran, *trace)
			}
		}
		return ran
	}
}

type firstCommitWrite struct {
	name    string
	as      tourCaller
	status  int
	unkeyed bool
	request func(t *testing.T, key string) *http.Request
}

func (write firstCommitWrite) answers(code int) bool {
	if write.status == 0 {
		return code >= http.StatusOK && code < http.StatusMultipleChoices
	}
	return code == write.status
}

func requireFirstCommitRefused(t *testing.T, tour *routeTour, write firstCommitWrite) bool {
	t.Helper()
	name, differs := write.name, firstCommitDifferences[write.name]
	tour.serve(tour.request(t, apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v2/me"}}, tourRequest{As: write.as}, ""))
	key := uuid.NewString()
	if write.unkeyed {
		key = ""
	}
	send := func() (*httptest.ResponseRecorder, []string) {
		quiet := func() {
			awaitQuietDatabase(t, tour.database, true)
			awaitRelayAndOutboxIdle(t, tour.database)
			awaitQuietDatabase(t, tour.database, true)
		}
		sending := write.request(t, key)
		proof, carried := dpopProofOf(t, sending)
		quiet()
		drainSearchItems(t, t.Context(), tour.database)
		before, proofs, owners := databaseFingerprint(t, tour.database), dpopProofRows(t, tour.database), sessionOwnerRows(t, tour.database)
		response := tour.serve(sending)
		quiet()
		return response, refusedWriteProblems(before, databaseFingerprint(t, tour.database), proofs, dpopProofRows(t, tour.database),
			owners, sessionOwnerRows(t, tour.database), proof, carried, tour.expectedTie(write.as.Token))
	}

	target := ""
	if differs.WritesByPath != nil {
		target = differs.WritesByPath(t, tour)
	} else {
		sending := write.request(t, key)
		target = sending.Method + " " + sending.URL.Path
	}
	attempts := refuseFirstCommits(t, tour, target)
	first, problems := send()
	ran := attempts()

	refused := slices.ContainsFunc(ran, func(attempt writeAttemptTrace) bool { return attempt.CaseID != "" })
	allowed := slices.Clone(differs.Tables)
	if differs.Leaves != "" {
		allowed = append(allowed, differs.Leaves)
		if !slices.Contains(problems, "changed table "+differs.Leaves) {
			t.Errorf("%s left %s as it was, want its row there: %s", name, differs.Leaves, differs.Reason)
		}
	}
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
		if !write.answers(first.Code) {
			t.Fatalf("%s wrote nothing and answered %d %s, want %d", name, first.Code, first.Body.String(), write.status)
		}
	case differs.Status != 0:
		if first.Code != differs.Status || first.Code >= http.StatusInternalServerError && len(ran) != 1 {
			t.Fatalf("%s answered %d %s after %d attempts, want %d and, for a failure, one: %s",
				name, first.Code, first.Body.String(), len(ran), differs.Status, differs.Reason)
		}
	default:
		requireWriteConflict(t, first, key)
		if len(ran) != 3 || slices.ContainsFunc(ran, func(attempt writeAttemptTrace) bool { return attempt.CaseID == "" }) {
			t.Errorf("%s ran the attempts %+v, want 3, each refused at its commit", name, ran)
		}
	}

	again, changed := send()
	if !write.answers(again.Code) {
		t.Fatalf("%s sent again, with no fault, answered %d %s, want %d", name, again.Code, again.Body.String(), write.status)
	}
	changed = slices.DeleteFunc(changed, func(problem string) bool { return problem == "changed table request_keys" })
	if refused && !write.unkeyed && first.Code >= http.StatusInternalServerError && len(changed) != 0 {
		var marked bool
		if err := tour.database.Pool.QueryRow(t.Context(), `select committed_at is not null or recovery is not null from request_keys where idempotency_key = $1`,
			key).Scan(&marked); err != nil {
			t.Fatalf("read the key of %s: %v", name, err)
		}
		if !marked {
			t.Errorf("%s wrote (%s), and its key is not marked and holds no recovery point", name, strings.Join(changed, ", "))
		}
	}
	return refused
}

func testFirstCommitRefused(t *testing.T, table []apiRoute) {
	tour := newRouteTour(t).walking(table)
	named := map[string]bool{}
	steps, refused, unrefused := map[string]int{}, map[string]int{}, map[string]int{}
	for _, step := range tourSteps() {
		named[step.name()] = true
		route := tour.stepRoute(t, step)
		if route.Method == http.MethodGet {
			continue
		}
		steps[step.route()]++
		t.Run(step.name(), func(t *testing.T) {
			tour, request := step.setup(t, tour)
			if requireFirstCommitRefused(t, tour, firstCommitWrite{name: step.name(), as: request.As, status: step.Status, unkeyed: !keyedMethod(route),
				request: func(t *testing.T, key string) *http.Request { return tour.request(t, route, request, key) }}) {
				refused[step.route()]++
			} else {
				unrefused[step.route()]++
			}
		})
	}
	prepared, sends := preparedFirstCommitWrites(), callerWriteSends()
	for _, route := range table {
		name := route.Method + " " + route.Pattern
		if route.Version != apiV2 || route.Method == http.MethodGet || steps[name] > 0 || strings.Contains(route.Pattern, "/_test") {
			continue
		}
		named[name] = true
		steps[name]++
		t.Run(name, func(t *testing.T) {
			tour, write, known := knownFirstCommitWrite(t, tour, name, prepared, sends)
			if !known {
				t.Fatalf("%s is no step of the tour and nothing here sends it: give it a step, or a request in callerWriteSends", name)
			}
			write.name, write.unkeyed = name, !keyedMethod(route)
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

func firstCommitSend(send callerSend, as tourCaller) firstCommitWrite {
	return firstCommitWrite{as: as, request: func(t *testing.T, key string) *http.Request {
		t.Helper()
		authorization, dpop := "", ""
		switch {
		case as.Broker != nil:
			signed := as.Broker.caller.Signed(t, send.method, testServerURL+send.target, as.Token)
			authorization, dpop = signed.Header.Get("Authorization"), signed.Header.Get("DPoP")
		case as.Token != "":
			authorization = "Bearer " + as.Token
		}
		sending := send.request(t, authorization, dpop)
		if as.Login != "" {
			sending.Header.Set("X-Dispatch-User", as.Login)
		}
		sending.Header.Set(contracts.IdempotencyKeyHeader, key)
		return sending
	}}
}

type prepareFirstCommit func(*testing.T, *routeTour) (*routeTour, firstCommitWrite)

func knownFirstCommitWrite(t *testing.T, tour *routeTour, name string, prepared map[string]prepareFirstCommit, sends map[string]callerWrite) (*routeTour, firstCommitWrite, bool) {
	t.Helper()
	if prepare, held := prepared[name]; held {
		tour, write := prepare(t, tour)
		return tour, write, true
	}
	if send, held := sends[name]; held {
		return tour, firstCommitSend(send(t, tour), tourPerson("alice")), true
	}
	return tour, firstCommitWrite{}, false
}

func preparedFirstCommitWrites() map[string]prepareFirstCommit {
	type prepare = prepareFirstCommit
	sends, alice, agent := callerWriteSends(), tourPerson("alice"), tourBearer("agent-token")
	byTheAgent := func(name string) prepare {
		return func(t *testing.T, tour *routeTour) (*routeTour, firstCommitWrite) {
			return tour, firstCommitSend(sends[name](t, tour), agent)
		}
	}
	onAnAnsweredComment := func(target string, body func(project, now string) map[string]any) prepare {
		return func(t *testing.T, tour *routeTour) (*routeTour, firstCommitWrite) {
			made := tour.issue(t)
			comments := "/api/v1/issues/" + made.Key + "/comments"
			root := ownDismissComment(t, tour.handler, comments, map[string]any{"body": "Ready to merge?"}, "alice")
			ownDismissComment(t, tour.handler, comments, map[string]any{"body": "Checks passed.", "reply_to": root.ID}, "bob")
			return tour, firstCommitSend(callerSend{method: http.MethodPost, target: target,
				body: body(tour.projectOf(t, made), time.Now().UTC().Format(time.RFC3339Nano))}, alice)
		}
	}
	onDeliverySettings := func(target string) prepare {
		return func(t *testing.T, _ *routeTour) (*routeTour, firstCommitWrite) {
			options := architectureAppOptions(t, deliverySettingsGitHub())
			options.testHooks = true
			handler, database, _, served := newRegisteredTestServer(t, options)
			return &routeTour{handler: handler, database: database, served: served}, firstCommitSend(callerSend{
				method: http.MethodPut, target: target, body: map[string]any{
					"deploy_repo": "acme/widgets", "deploy_workflow_path": "deploy.yml", "production_job_names": []string{"release"},
					"pr_checks_workflow_path": ".github/workflows/pr-checks.yml", "population_authors": []string{"octocat"},
				},
			}, alice)
		}
	}
	writes := map[string]prepare{
		"POST /api/v1/comments/{id}/reply":                       byTheAgent("POST /api/v1/comments/{id}/reply"),
		"POST /api/v1/messages/{id}/reply":                       byTheAgent("POST /api/v1/messages/{id}/reply"),
		"POST /api/v1/messages/{id}/deliveries/{attempt}/accept": byTheAgent("POST /api/v1/messages/{id}/deliveries/{attempt}/accept"),
		"POST /api/v1/issues/{key}/handoffs/{phase}": func(t *testing.T, tour *routeTour) (*routeTour, firstCommitWrite) {
			return tour, firstCommitSend(callerSend{method: http.MethodPost, target: "/api/v1/issues/" + tour.issue(t).Key + "/handoffs/plan",
				body: map[string]any{"body": `{"plan":"the tour"}`, "actor": map[string]any{"kind": "session", "id": tourSession}}}, agent)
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
		"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync": func(t *testing.T, tour *routeTour) (*routeTour, firstCommitWrite) {
			project, repo := tour.architectureSource(t)
			sync := firstCommitSend(callerSend{method: http.MethodPost, target: "/api/v1/projects/" + project + "/architecture-sources/" + repo + "/sync"}, alice)
			sync.status = http.StatusConflict
			return tour, sync
		},
		"POST /api/v1/projects/{key}/results": func(t *testing.T, _ *routeTour) (*routeTour, firstCommitWrite) {
			rig := newSpecResultsRigOn(t, testServerOptions{testHooks: true})
			token := rig.token(nil)
			return &routeTour{handler: rig.handler, database: rig.database, served: rig.served}, firstCommitWrite{as: tourCaller{Token: token},
				request: func(t *testing.T, key string) *http.Request {
					sending := rig.caller.presenting(t, http.MethodPost, "/api/v1/projects/"+specResultsProject+"/results", token, passOf(probeCheck))
					sending.Header.Set(contracts.IdempotencyKeyHeader, key)
					return sending
				}}
		},
		"PUT /api/v1/settings/delivery": onDeliverySettings("/api/v1/settings/delivery"),
		"PUT /api/v2/settings/delivery": onDeliverySettings("/api/v2/settings/delivery"),
	}
	maps.Copy(writes, firstCommitsBesideTheTour())
	return writes
}

func TestAV1WriteLeavesNothingWhenItsFirstCommitIsRefused(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	prepared, sends, steps := preparedFirstCommitWrites(), callerWriteSends(), callerTourWrites()
	mounted := map[string]bool{}
	for _, route := range readOnlyTable() {
		name := route.Method + " " + route.Pattern
		if route.Version != apiV1 || route.Method == http.MethodGet || strings.Contains(route.Pattern, "/_test") {
			continue
		}
		mounted[name] = true
		t.Run(name, func(t *testing.T) {
			tour, write, known := knownFirstCommitWrite(t, tour, name, prepared, sends)
			if step, held := steps[name]; !known && held {
				var request tourRequest
				tour, request = step.setup(t, tour)
				write, known = firstCommitWrite{as: request.As, request: func(t *testing.T, key string) *http.Request {
					return tour.request(t, apiRoute{routeRow: routeRow{Method: route.Method, Pattern: route.Pattern}}, request, key)
				}}, true
				if step.Status >= http.StatusMultipleChoices {
					write.status = step.Status
				}
			}
			if !known {
				t.Fatalf("no request is known for %s: give it one in callerWriteSends", name)
			}
			write.name, write.unkeyed = name, !keyedMethod(route)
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

func newHookedCommandWitness(t *testing.T) commandWitness {
	t.Helper()
	return newCookieCommandWitness(t, storetest.Open(t), true)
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
			w := newHookedCommandWitness(t)
			last := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
			first := w.newChild(t, "Unpublished log", last)
			path, client := w.propose(t, "Publish both titles", e4Rename(t, last, "Published chart"), e4Rename(t, first, "Published log"))
			plan := w.readPlan(t, path)
			requireCommandStatus(t, "approve the setup rows",
				w.review(t, path, plan, commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true}), http.StatusOK)
			applyCommandRows(t, client, plan.Run, []int{0, 1})
			applied, conflicting := "Published chart", http.MethodPatch+" /api/v2/issues/"+last
			if second.renamed != "" {
				requireCommandStatus(t, "rename the issue after the command",
					dispatchRequest(t, w.alice, http.MethodPatch, "/api/v1/issues/"+last, map[string]string{"title": second.renamed}, ""), http.StatusOK)
				applied, conflicting = second.renamed, http.MethodPut+" "+path+"/reversal"
			}

			const key = "two-row-reversal"
			reverse := func() *httptest.ResponseRecorder {
				sending := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
				sending.Header.Set(contracts.IdempotencyKeyHeader, key)
				response := httptest.NewRecorder()
				w.alice.ServeHTTP(response, sending)
				return response
			}
			registry := metrics.New()
			w.server.writeConflicts = registry.NewCounter("write_conflicts", "Writes answered 503 WRITE_CONFLICT.")
			attempts := refuseFirstCommits(t, &routeTour{database: w.db, served: w.server}, conflicting)
			conflicted := reverse()
			if ran := attempts(); len(ran) != second.runs {
				t.Errorf("%s ran %d times, want %d: %+v", conflicting, len(ran), second.runs, ran)
			}
			requireWriteConflict(t, conflicted, key)
			for _, route := range second.counted {
				if counted := string(registry.Text("write_conflicts")); !strings.Contains(counted, `{route="`+route+`"} 1`) {
					t.Errorf("the conflicts are counted as %s, want one of %s", counted, route)
				}
			}
			e4IssueTitle(t, w.alice, first, "", "Unpublished log")
			e4IssueTitle(t, w.alice, last, "", applied)

			done := reverse()
			requireCommandStatus(t, "the reversal sent again", done, http.StatusOK)
			if undo := decodeBody[goingplan.Undo](t, done); len(undo.Lines) != 2 {
				t.Fatalf("the reversal sent again answers %d rows, want both: %s", len(undo.Lines), done.Body)
			}
			e4IssueTitle(t, w.alice, last, "", second.title)
			for issue, want := range map[string]int64{first: 2, last: second.edits} {
				if edits := countRows(t, w.db, `select count(*) from events
					where issue_key = $1 and type = 'issue.updated' and actor->'act'->>'run' = $2`, issue, plan.Run); edits != want {
					t.Errorf("%s has %d edits of the command, want %d", issue, edits, want)
				}
			}
		})
	}
}
