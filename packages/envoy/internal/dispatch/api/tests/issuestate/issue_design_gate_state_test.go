//go:build testhooks

package issuestate_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func storedVerdict(t *testing.T, database *store.Store, issueKey string) (string, bool) {
	t.Helper()
	var open *bool
	var present bool
	if err := database.Pool.QueryRow(t.Context(), `select open, open_present from design_gate_publications where issue = $1`, issueKey).Scan(&open, &present); err != nil {
		t.Fatalf("read the design-gate publication of %s: %v", issueKey, err)
	}
	return verdictOf(open), present
}

func storedPublisher(t *testing.T, database *store.Store, issueKey string) (string, string) {
	t.Helper()
	var kind, id string
	if err := database.Pool.QueryRow(t.Context(), `select published_by->>'kind', published_by->>'id' from design_gate_publications where issue = $1`, issueKey).Scan(&kind, &id); err != nil {
		t.Fatalf("read who published the design gates of %s: %v", issueKey, err)
	}
	return kind, id
}

func verdictOf(open *bool) string {
	if open == nil {
		return "null"
	}
	return strconv.FormatBool(*open)
}

type gateWrite struct {
	name   string
	sendAs func(t *testing.T, writer apitest.LegionCredential, key string, body map[string]any) *httptest.ResponseRecorder
}

func (write gateWrite) send(t *testing.T, rig *testserver.LegionStatusRig, credential, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return write.sendAs(t, rig.Credential(t, credential), key, body)
}

var putGates = gateWrite{"PUT /api/v1/issues/{key}/design-gates", func(t *testing.T, writer apitest.LegionCredential, key string, body map[string]any) *httptest.ResponseRecorder {
	return writer.Send(t, http.MethodPut, "/api/v1/issues/"+key+"/design-gates", body)
}}

var patchGates = gateWrite{"PATCH /api/v2/issues/{key}", func(t *testing.T, writer apitest.LegionCredential, key string, body map[string]any) *httptest.ResponseRecorder {
	patch := map[string]any{"design_gates": body["gates"]}
	if open, sent := body["open"]; sent {
		patch["design_gates_open"] = open
	}
	return writer.Send(t, http.MethodPatch, "/api/v2/issues/"+key, patch)
}}

var gateWrites = []gateWrite{putGates, patchGates}

func publishGates(t *testing.T, rig *testserver.LegionStatusRig, write gateWrite, credential string, body map[string]any) string {
	t.Helper()
	key := rig.Issue(t, nil, "", "")
	if response := write.send(t, rig, credential, key, body); response.Code != http.StatusOK {
		t.Fatalf("publish as %s: %d %s", credential, response.Code, response.Body.String())
	}
	return key
}

func TestAPutOfTheDesignGatesAnswersTheStoredVerdict(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	key := rig.Issue(t, nil, "", "")
	response := putGates.send(t, rig, apitest.LegionDaemonToken, key, map[string]any{"gates": []any{}, "open": true})
	var answer struct {
		Open        *bool      `json:"open"`
		PublishedAt *time.Time `json:"published_at"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if stored, _ := storedVerdict(t, rig.Database, key); verdictOf(answer.Open) != stored || answer.PublishedAt == nil || answer.PublishedAt.IsZero() {
		t.Fatalf("answered %s, want the stored open %s and a published_at", response.Body.String(), stored)
	}
}

func TestTheProjectsDaemonPublishesTheVerdict(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	for _, write := range gateWrites {
		for _, sent := range []bool{true, false} {
			t.Run(write.name+" "+strconv.FormatBool(sent), func(t *testing.T) {
				key := publishGates(t, rig, write, apitest.LegionDaemonToken, map[string]any{"gates": []any{}, "open": sent})
				if open, present := storedVerdict(t, rig.Database, key); open != strconv.FormatBool(sent) || !present {
					t.Errorf("stored open=%s open_present=%t, want open=%t open_present=true", open, present, sent)
				}
				if kind, id := storedPublisher(t, rig.Database, key); kind != "session" || id != core.LegionDaemonSessionPrefixForTest+apitest.BrokerTestProject {
					t.Errorf("published_by %s %q, want the daemon's session", kind, id)
				}
			})
		}
	}
}

// storedGates is every row that a write of an issue's design gates could change, and the issue with its events.
func storedGates(t *testing.T, database *store.Store, issue string) string {
	t.Helper()
	return apitest.StoredText(t, database, "the design gates and the issue", `select jsonb_build_object(
		'issue', (select to_jsonb(i) from issues i where i.key = $1),
		'gates', (select jsonb_agg(to_jsonb(g) order by g.step) from design_gates g where g.issue = $1),
		'publication', (select to_jsonb(p) from design_gate_publications p where p.issue = $1),
		'changes', (select count(*) from design_gate_changes c where c.issue = $1),
		'events', (select count(*) from events e where e.issue_key = $1))::text`, issue)
}

// publishedGates makes an issue whose gates its project's daemon published.
func publishedGates(t *testing.T, rig *testserver.LegionStatusRig) string {
	t.Helper()
	return publishGates(t, rig, putGates, apitest.LegionDaemonToken, map[string]any{
		"gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": "the-daemons-document", "holds": true}}, "open": false,
	})
}

func TestOnlyTheProjectsDaemonWritesDesignGates(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	if created := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": apitest.LegionOtherProject, "name": "Other"}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", apitest.LegionOtherProject, created.Code, created.Body.String())
	}
	daemon := core.LegionDaemonSessionPrefixForTest + apitest.BrokerTestProject
	writers := append(slices.Clone(rig.Credentials),
		rig.BrokerCredential(t, "the daemon of another project", func(answer *ciphertoken.Introspection) {
			answer.Session, answer.Scope = core.LegionDaemonSessionPrefixForTest+apitest.LegionOtherProject, cipheroauth.ScopeLegionStatus
			answer.Projects = []string{apitest.LegionOtherProject}
		}),
		rig.BrokerCredential(t, "the daemon's session on a token that names no project", func(answer *ciphertoken.Introspection) {
			answer.Session, answer.Scope = daemon, cipheroauth.ScopeLegionStatus
			answer.ProjectScope, answer.Projects = cipheroauth.ProjectScopePerson, nil
		}),
		rig.BrokerCredential(t, "the daemon's session on a token without legion-status", func(answer *ciphertoken.Introspection) {
			answer.Session = daemon
		}),
	)
	another := []map[string]any{{"step": model.GatedStepCriteria, "artifact_id": "another-document"}}
	bodies := []struct {
		name string
		body map[string]any
	}{
		{"another set", map[string]any{"gates": another}},
		{"another set with open", map[string]any{"gates": another, "open": true}},
		{"another set with open unknown", map[string]any{"gates": another, "open": nil}},
		{"no gate", map[string]any{"gates": []any{}}},
		{"the stored set", map[string]any{"gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": "the-daemons-document", "holds": true}}}},
	}
	key := publishedGates(t, rig)
	before := storedGates(t, rig.Database, key)
	for _, writer := range writers {
		if writer.Name == apitest.LegionDaemonToken {
			continue
		}
		code := "STEP_WRITER"
		if writer.Verdict == apitest.LegionRefusedFirst {
			code = writer.Code
		}
		for _, write := range gateWrites {
			for _, sent := range bodies {
				t.Run(write.name+" "+writer.Name+" "+sent.name, func(t *testing.T) {
					apitest.RequireRefused(t, write.sendAs(t, writer, key, sent.body), http.StatusForbidden, code)
					if after := storedGates(t, rig.Database, key); after != before {
						t.Errorf("the refused write left %s, want %s", after, before)
					}
				})
			}
		}
	}
}

func TestALimitedMemberWritesNoDesignGates(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	key := publishedGates(t, rig)
	const limited = "limited@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", "")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, apitest.BrokerTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	before := storedGates(t, rig.Database, key)
	writer := apitest.LegionCredential{Name: "a limited member of the project", Send: func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, method, path, body, limited)
	}}
	if read := writer.Send(t, http.MethodGet, "/api/v2/issues/"+key, nil); read.Code != http.StatusOK {
		t.Fatalf("the limited member reads %s: %d %s", key, read.Code, read.Body.String())
	}
	for write, code := range map[*gateWrite]string{&putGates: "RESTRICTED_MEMBER", &patchGates: "STEP_WRITER"} {
		apitest.RequireRefused(t, write.sendAs(t, writer, key, map[string]any{"gates": []any{}}), http.StatusForbidden, code)
		if after := storedGates(t, rig.Database, key); after != before {
			t.Errorf("%s: the refused write left %s, want %s", write.name, after, before)
		}
	}
}

func TestAPatchRefusedForItsDesignGatesWritesNothingElse(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	settled := &settledIssues{API: rig.Deps.Docs}
	api.ServerDepsForTest(rig.Served).Docs = settled
	for _, patch := range []struct {
		name   string
		fields map[string]any
	}{
		{"a title", map[string]any{"title": "A title beside the gates"}},
		{"a close", map[string]any{"status": "done"}},
		{"an admission check", map[string]any{"status": "in_progress", "check_admission": true}},
	} {
		t.Run(patch.name, func(t *testing.T) {
			key := publishedGates(t, rig)
			before := storedGates(t, rig.Database, key)
			patch.fields["design_gates"] = []any{}
			if patch.fields["check_admission"] == true {
				patch.fields["expected_sequence"] = apitest.ReadMarkedIssueState(t, rig.Database, key).LastSeq
			}
			apitest.RequireRefused(t, rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+key, patch.fields), http.StatusForbidden, "STEP_WRITER")
			if after := storedGates(t, rig.Database, key); after != before {
				t.Errorf("the refused patch left %s, want %s", after, before)
			}
			if slices.Contains(settled.keys(), key) {
				t.Errorf("the refused patch settled the documents of %s", key)
			}
		})
	}
	closed := rig.Issue(t, nil, "", "")
	apitest.RequireTaken(t, "close an issue without gates", rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+closed, map[string]any{"status": "done"}), http.StatusOK)
	if !slices.Contains(settled.keys(), closed) {
		t.Errorf("a close settled the documents of %v, want those of %s: the probe sees no settlement", settled.keys(), closed)
	}
}

type settledIssues struct {
	docs.API
	mu     sync.Mutex
	issues []string
}

func (d *settledIssues) SettleIssueDocuments(ctx context.Context, issue string) error {
	d.mu.Lock()
	d.issues = append(d.issues, issue)
	d.mu.Unlock()
	return d.API.SettleIssueDocuments(ctx, issue)
}

func (d *settledIssues) keys() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.issues)
}

func TestARepeatOfADesignGateWriteIsJudgedAsTheWriteIs(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "the-daemon-that-loses-its-scope"
	holds := testserver.LiveDaemonTokenOf(caller.Jkt, apitest.BrokerTestProject)
	lost := holds
	lost.Scope = "dispatch.write"
	rig.Broker.Says(token, holds)
	rig.Broker.Says("without-"+token, lost)
	for _, beside := range []map[string]any{nil, {"title": "A title beside the gates"}} {
		key, body := rig.Issue(t, nil, "", ""), map[string]any{"design_gates": []any{}, "design_gates_open": true}
		maps.Copy(body, beside)
		send := func(request *http.Request) *httptest.ResponseRecorder {
			request.Header.Set(contracts.IdempotencyKeyHeader, "the-gates-of-"+key)
			return rig.Serve(request)
		}
		path := "/api/v2/issues/" + key
		first := send(caller.Presenting(t, http.MethodPatch, path, token, body))
		apitest.RequireTaken(t, "the daemon's write", first, http.StatusOK)
		if again := send(caller.Presenting(t, http.MethodPatch, path, token, body)); !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
			t.Errorf("the daemon's repeat answers %d %s, want its first answer %s", again.Code, again.Body.String(), first.Body.String())
		}
		before := storedGates(t, rig.Database, key)
		refused := send(caller.Presenting(t, http.MethodPatch, path, "without-"+token, body))
		apitest.RequireRefused(t, refused, http.StatusForbidden, "STEP_WRITER")
		if after := storedGates(t, rig.Database, key); after != before {
			t.Errorf("the refused repeat left %s, want %s", after, before)
		}
		if again := send(caller.Presenting(t, http.MethodPatch, path, token, body)); !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
			t.Errorf("after the refused repeat the daemon's repeat answers %d %s, want its first answer", again.Code, again.Body.String())
		}
	}
}

func TestADesignGateWriteTellsNothingOfAnIssueItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	key := publishedGates(t, rig)
	const outsider = "outsider@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, apitest.BrokerTestProject)
	writer := apitest.LegionCredential{Name: "an outsider", Send: func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, method, path, body, outsider)
	}}
	const missing = apitest.BrokerTestProject + "-99999"
	for _, write := range gateWrites {
		hidden := write.sendAs(t, writer, key, map[string]any{"gates": []any{}})
		apitest.RequireRefused(t, hidden, http.StatusNotFound, "ISSUE_NOT_FOUND")
		none := write.sendAs(t, writer, missing, map[string]any{"gates": []any{}})
		if got, want := strings.ReplaceAll(hidden.Body.String(), key, "KEY"), strings.ReplaceAll(none.Body.String(), missing, "KEY"); got != want {
			t.Errorf("%s: a hidden issue answers %s, want the answer of a key that no issue has, %s", write.name, got, want)
		}
	}
}

func TestDesignGatePublicationDistinguishesMissingAndNullOpen(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	for _, tc := range []struct {
		name string
		body map[string]any
		want bool
	}{
		{"legacy", map[string]any{"gates": []any{}}, false},
		{"unknown", map[string]any{"gates": []any{}, "open": nil}, true},
	} {
		for _, write := range gateWrites {
			t.Run(write.name+" "+tc.name, func(t *testing.T) {
				key := publishGates(t, rig, write, apitest.LegionDaemonToken, tc.body)
				if _, present := storedVerdict(t, rig.Database, key); present != tc.want {
					t.Fatalf("publication open_present=%t, want %t", present, tc.want)
				}
			})
		}
	}
}

func TestAPatchWithoutTheVerdictKeepsTheOneTheDaemonPublished(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	key := publishGates(t, rig, patchGates, apitest.LegionDaemonToken, map[string]any{"gates": []any{}, "open": true})
	if response := patchGates.send(t, rig, apitest.LegionDaemonToken, key, map[string]any{"gates": []any{}}); response.Code != http.StatusOK {
		t.Fatalf("write the gates alone: %d %s", response.Code, response.Body.String())
	}
	if open, present := storedVerdict(t, rig.Database, key); open != "true" || !present {
		t.Fatalf("after design_gates alone the stored verdict is open=%s open_present=%t, want the published true true", open, present)
	}
}

func TestTheDaemonPublishesTheVerdictOfAClosedIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	for _, write := range gateWrites {
		t.Run(write.name, func(t *testing.T) {
			key := rig.Issue(t, nil, "", "")
			if closed := rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": "done"}); closed.Code != http.StatusOK {
				t.Fatalf("close %s: %d %s", key, closed.Code, closed.Body.String())
			}
			if response := write.send(t, rig, apitest.LegionDaemonToken, key, map[string]any{"gates": []any{}, "open": true}); response.Code != http.StatusOK {
				t.Fatalf("publish: %d %s", response.Code, response.Body.String())
			}
			if open, present := storedVerdict(t, rig.Database, key); open != "true" || !present {
				t.Fatalf("stored open=%s open_present=%t, want true true", open, present)
			}
		})
	}
}

func TestAPatchRefusesAVerdictItCannotStore(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	for _, tc := range []struct {
		name  string
		patch map[string]any
		code  string
	}{
		{"no design_gates beside it", map[string]any{"design_gates_open": true}, "INVALID_ISSUE"},
		{"null design_gates beside it", map[string]any{"design_gates": nil, "design_gates_open": true}, "INVALID_ISSUE"},
		{"a word", map[string]any{"design_gates": []any{}, "design_gates_open": "yes"}, "INVALID_ISSUE"},
		{"a status change with options", map[string]any{"status": "done", "include_children": true, "design_gates_open": true}, "STATUS_CHANGE_INPUT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := publishGates(t, rig, patchGates, apitest.LegionDaemonToken, map[string]any{"gates": []any{}, "open": false})
			response := rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPatch, "/api/v2/issues/"+key, tc.patch)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != tc.code {
				t.Fatalf("answered %d %s, want 400 %s", response.Code, response.Body.String(), tc.code)
			}
			if open, present := storedVerdict(t, rig.Database, key); open != "false" || !present {
				t.Fatalf("after the refusal the stored verdict is open=%s open_present=%t, want the published false true", open, present)
			}
		})
	}
}

func TestAPutRefusesAVerdictThatIsNoBooleanBeforeItReadsTheWriter(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	key := publishGates(t, rig, putGates, apitest.LegionDaemonToken, map[string]any{"gates": []any{}, "open": true})
	another := map[string]any{"kind": "session", "id": "another-session"}
	for _, tc := range []struct {
		name   string
		body   map[string]any
		status int
		code   string
	}{
		{"a word from the daemon", map[string]any{"gates": []any{}, "open": "yes"}, http.StatusBadRequest, "INVALID_JSON"},
		{"a verdict in the name of another session", map[string]any{"gates": []any{}, "open": false, "actor": another}, http.StatusForbidden, "ACTOR_SESSION_MISMATCH"},
		{"a word in the name of another session", map[string]any{"gates": []any{}, "open": "yes", "actor": another}, http.StatusBadRequest, "INVALID_JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apitest.RequireRefused(t, putGates.send(t, rig, apitest.LegionDaemonToken, key, tc.body), tc.status, tc.code)
			if open, present := storedVerdict(t, rig.Database, key); open != "true" || !present {
				t.Errorf("after the refusal the stored verdict is open=%s open_present=%t, want the published true true", open, present)
			}
		})
	}
}

func TestProbeTheDaemonOfAPersonOffTheList(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	caller := testserver.NewBrokerCaller(t)
	holds := testserver.LiveDaemonTokenOf(caller.Jkt, apitest.BrokerTestProject)
	holds.Person = "outsider@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, holds.Person, "full", "")
	rig.Broker.Says("probe", holds)
	path := "/api/v2/issues/" + rig.Issue(t, nil, "", "")
	send := func(method, path, key string, body map[string]any) {
		request := caller.Presenting(t, method, path, "probe", body)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		answer := rig.Serve(request)
		t.Logf("PROBE %s %s key %q: %d replayed %t %.120s", method, path, key, answer.Code, apitest.Replayed(answer), answer.Body.String())
	}
	gates := map[string]any{"design_gates": []any{}, "design_gates_open": true}
	send(http.MethodPatch, path, "before", gates)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, apitest.BrokerTestProject)
	send(http.MethodGet, path, "", nil)
	send(http.MethodPatch, path, "", map[string]any{"title": "Another title"})
	send(http.MethodPatch, path, "after", gates)
	send(http.MethodPatch, path, "before", gates)
}
