package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type firstCommitDifference struct {
	Reason       string
	Status       int
	Tables       []string
	Leaves       string
	WritesByPath func(*testing.T, *routeTour) string
}

const relatedSearchRefresh = "The search starts the refresh of the project's search term statistics, which runs on the server's lifetime and is no write of the request."

var firstCommitDifferences = map[string]firstCommitDifference{
	"POST /api/v2/issues: an import of a reference already imported": {
		Status: http.StatusOK, Leaves: "related_checks",
		Reason: "The import writes only its related-item record. The answer does not depend on that record, and the server's background tracker writes it again after the refusal.",
	},
	"POST /api/v2/projects/{key}/architecture-syncs": {
		Status: http.StatusInternalServerError,
		Reason: "The first write is the record that the sync failed, since the tour's GitHub lists no tree. The sync is started work, so R3 runs no second attempt and the handler's own answer stands.",
	},
	"POST /api/v2/projects/{key}/architecture-syncs: every source": {
		Status: http.StatusInternalServerError,
		Reason: "The first write is the record that the sync failed, since the tour's GitHub lists no tree. The sync is started work, so R3 runs no second attempt and the handler's own answer stands.",
	},
	"POST /api/v2/projects/{key}/related-searches": {
		Tables: []string{"search_term_queue", "search_term_stats", "search_term_totals"}, Reason: relatedSearchRefresh,
	},
	"POST /api/v2/projects/{key}/related-searches: with the other projects' questions": {
		Tables: []string{"search_term_queue", "search_term_stats", "search_term_totals"}, Reason: relatedSearchRefresh,
	},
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
	brokerWrites = "The secrets broker keeps the record, and Dispatch relays its answer."
	storesNoText = "It answers what a text converts to and stores nothing."
	onlyDryRun   = "A dry run stores nothing."
)

var routesWithNoCommitToRefuse = map[string]string{
	"DELETE /api/v2/credential-grants/{id}":            brokerWrites,
	"DELETE /api/v2/machine-logins/{id}":               brokerWrites,
	"DELETE /api/v2/me/signins/{id}":                   brokerWrites,
	"POST /api/v2/agents/{session_id}/interrupts":      "It writes only for messages that a stopped turn hands back, and the tour names a turn that has ended.",
	"POST /api/v2/artifacts/{id}/restores":             "Dispatch refuses every restore.",
	"POST /api/v2/issues/{key}/result-carries/dry-run": onlyDryRun,
	"POST /api/v2/issues/{key}/results/dry-run":        onlyDryRun,
	"POST /api/v2/machine-login-lookups":               brokerWrites,
	"POST /api/v2/markdown-file-round-trips":           storesNoText,
	"POST /api/v2/markdown-round-trips":                storesNoText,
	"POST /api/v2/projects/{key}/related-searches":     relatedSearchRefresh,
	"PUT /api/v2/credential-requests/{id}/state":       brokerWrites,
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
	hook, id := served.conflictHook, uuid.NewString()
	hook.mu.Lock()
	defer hook.mu.Unlock()
	ran := len(hook.attempts[target])
	hook.cases = append(hook.cases, writeConflictCase{id: id, route: target, fault: store.ConflictFault{
		SQLState: pgerrcode.SerializationFailure, Place: store.CommitConflict, Transaction: 1,
	}})
	return func() []writeAttemptTrace {
		hook.mu.Lock()
		defer hook.mu.Unlock()
		hook.cases = slices.DeleteFunc(hook.cases, func(c writeConflictCase) bool { return c.id == id })
		return slices.Clone(hook.attempts[target][ran:])
	}
}

func requireFirstCommitRefused(t *testing.T, name string, tour *routeTour, route apiRoute, request tourRequest, status int) bool {
	t.Helper()
	differs := firstCommitDifferences[name]
	tour.serve(tour.request(t, apiRoute{Method: http.MethodGet, Pattern: "/api/v2/me"}, tourRequest{As: request.As}, ""))
	key := uuid.NewString()
	sending := tour.request(t, route, request, key)
	proof, carried := dpopProofOf(t, sending)
	target := route.Method + " " + sending.URL.Path
	if differs.WritesByPath != nil {
		target = differs.WritesByPath(t, tour)
	}
	quiet := func() {
		awaitQuietDatabase(t, tour.database, true)
		awaitRelayAndOutboxIdle(t, tour.database)
		awaitQuietDatabase(t, tour.database, true)
	}

	attempts := refuseFirstCommits(t, tour, target)
	quiet()
	before, proofs, owners := databaseFingerprint(t, tour.database), dpopProofRows(t, tour.database), sessionOwnerRows(t, tour.database)
	first := tour.serve(sending)
	quiet()
	problems := refusedWriteProblems(before, databaseFingerprint(t, tour.database), proofs, dpopProofRows(t, tour.database),
		owners, sessionOwnerRows(t, tour.database), proof, carried, tour.expectedTie(request.As.Token))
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
		if first.Code != status {
			t.Fatalf("%s wrote nothing and answered %d %s, want %d", name, first.Code, first.Body.String(), status)
		}
	case differs.Status != 0:
		if first.Code != differs.Status {
			t.Fatalf("%s answered %d %s, want %d: %s", name, first.Code, first.Body.String(), differs.Status, differs.Reason)
		}
	default:
		requireWriteConflict(t, first, key)
		if len(ran) != maxWriteAttempts || slices.ContainsFunc(ran, func(attempt writeAttemptTrace) bool { return attempt.CaseID == "" }) {
			t.Errorf("%s ran the attempts %+v, want %d, each refused at its commit", name, ran, maxWriteAttempts)
		}
	}

	again := tour.send(t, route, request, key)
	if again.Code != status {
		t.Fatalf("%s sent again under its key, with no fault, answered %d %s, want %d", name, again.Code, again.Body.String(), status)
	}
	if refused && first.Code >= http.StatusInternalServerError {
		var marked bool
		if err := tour.database.Pool.QueryRow(t.Context(), `select committed_at is not null or recovery is not null from request_keys where idempotency_key = $1`,
			key).Scan(&marked); err != nil {
			t.Fatalf("read the key of %s: %v", name, err)
		}
		if !marked {
			t.Errorf("%s wrote, and its key is not marked and holds no recovery point", name)
		}
	}
	return refused
}

func testFirstCommitRefused(t *testing.T) {
	tour := newRouteTour(t)
	named := map[string]bool{}
	steps, refused, unrefused := map[string]int{}, map[string]int{}, map[string]int{}
	for _, step := range tourSteps() {
		named[step.name()] = true
		route := tour.stepRoute(t, step)
		if !keyedMethod(route) {
			continue
		}
		steps[step.route()]++
		t.Run(step.name(), func(t *testing.T) {
			tour, request := step.setup(t, tour)
			if requireFirstCommitRefused(t, step.name(), tour, route, request, step.Status) {
				refused[step.route()]++
			} else {
				unrefused[step.route()]++
			}
		})
	}
	for name := range firstCommitDifferences {
		if !named[name] {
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
		if steps[route] == 0 {
			t.Errorf("routesWithNoCommitToRefuse names %s, which no keyed step of the tour sends", route)
		}
	}
}

type v1WriteRequest struct {
	Setup  func(*testing.T) (*routeTour, tourRequest)
	Status int
}

func v1WriteRequests() map[string]v1WriteRequest {
	requests := map[string]v1WriteRequest{}
	for _, fixture := range nativeCreateProofFixtures() {
		if _, held := requests[fixture.Route]; !held {
			requests[fixture.Route] = v1WriteRequest{Status: fixture.Status, Setup: func(t *testing.T) (*routeTour, tourRequest) { return fixture.Setup(t, nil) }}
		}
	}
	onNode := func(prepare func(*testing.T, reasoningRig) (string, map[string]any)) v1WriteRequest {
		return v1WriteRequest{Status: http.StatusOK, Setup: func(t *testing.T) (*routeTour, tourRequest) {
			rig := newReasoningRigOn(t, testServerOptions{testHooks: true})
			node, body := prepare(t, rig)
			return &routeTour{handler: rig.handler, database: rig.database},
				tourRequest{Path: map[string]string{"key": rig.issue, "id": node}, Body: body, As: tourPerson("alice")}
		}}
	}
	requests["POST /api/v1/issues/{key}/nodes/{id}/pointers"] = onNode(func(t *testing.T, rig reasoningRig) (string, map[string]any) {
		constraint := decodeBody[constraintRead](t, rig.post("/constraints", map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}, "alice"))
		return rig.requirementNode, map[string]any{"kind": graphstore.TupleConstrainedBy, "action": pointerAppend, "to": constraint.Address}
	})
	requests["POST /api/v1/issues/{key}/nodes/{id}/state"] = onNode(func(_ *testing.T, rig reasoningRig) (string, map[string]any) {
		return rig.invoke(rig.spec, "trade-off", "alice", nil).Address, map[string]any{"state": graphstore.StateOvertaken}
	})
	requests["POST /api/v1/issues/{key}/nodes/{id}/settle"] = onNode(func(_ *testing.T, rig reasoningRig) (string, map[string]any) {
		lens := rig.invoke(rig.spec, "trade-off", "alice", nil).Address
		rig.writeState(lens, graphstore.StateProposed)
		return lens, nil
	})
	return requests
}

func TestAV1WriteLeavesNothingWhenItsFirstCommitIsRefused(t *testing.T) {
	t.Parallel()
	requests := v1WriteRequests()
	for _, name := range []string{
		"POST /api/v1/issues/{key}/constraints",
		"POST /api/v1/issues/{key}/risks",
		"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
		"POST /api/v1/issues/{key}/nodes/{id}/findings",
		"POST /api/v1/issues/{key}/nodes/{id}/pointers",
		"POST /api/v1/issues/{key}/nodes/{id}/settle",
		"POST /api/v1/issues/{key}/nodes/{id}/state",
		"POST /api/v1/projects/{key}/results",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prepared, held := requests[name]
			if !held {
				t.Fatalf("%s has no request in v1WriteRequests", name)
			}
			tour, request := prepared.Setup(t)
			if !requireFirstCommitRefused(t, name, tour, createProofRoute(t, tour, name), request, prepared.Status) {
				t.Fatalf("%s wrote nothing, so the test proves nothing of it", name)
			}
		})
	}
}
