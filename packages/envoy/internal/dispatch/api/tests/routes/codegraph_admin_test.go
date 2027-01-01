//go:build testhooks

package routes_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/builder"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	codegraphAdminFixtureRepo          = "github.com/example/codegraph-fixture"
	codegraphAdminFixtureID      int64 = 471001
	codegraphOperatorFixtureRepo       = "github.com/example/private-fixture"
	codegraphOperatorFixtureID   int64 = 471002
	codegraphFixtureToken              = "ghs_codegraph_fixture_installation"
)

func codegraphIdentityGitHub(t *testing.T, handle http.HandlerFunc) apitest.GithubTestOptions {
	t.Helper()
	return apitest.GithubTestOptions{
		App: &auth.AppConfig{ClientID: "Iv1.test", PEM: apitest.FixtureAppPEM(t)},
		GithubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/installation"):
				fmt.Fprint(w, `{"id":7,"permissions":{"contents":"read","metadata":"read"}}`)
			case r.Method == http.MethodGet && r.URL.Path == "/app/installations/7":
				fmt.Fprint(w, `{"id":7,"permissions":{"contents":"read","metadata":"read"}}`)
			case r.Method == http.MethodPost && r.URL.Path == "/app/installations/7/access_tokens":
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"permissions":{"contents":"read","metadata":"read"}}`, codegraphFixtureToken, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			case r.Header.Get("Authorization") != "Bearer "+codegraphFixtureToken:
				t.Errorf("GitHub saw %s %s without the installation token", r.Method, r.URL.Path)
				http.NotFound(w, r)
			default:
				handle(w, r)
			}
		}}),
	}
}

func codegraphFixtureGitHub(t *testing.T) apitest.GithubTestOptions {
	t.Helper()
	return codegraphIdentityGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		id := map[string]int64{
			codegraphAdminFixtureRepo:    codegraphAdminFixtureID,
			codegraphOperatorFixtureRepo: codegraphOperatorFixtureID,
		}["github.com/"+strings.TrimPrefix(r.URL.Path, "/repos/")]
		if r.Method != http.MethodGet || id == 0 {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "full_name": strings.TrimPrefix(r.URL.Path, "/repos/"), "default_branch": "main"})
	})
}

func TestCodegraphEnrollmentRequiresMeasuredBuildPair(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Admins: []string{"alice"}, CodegraphOwnerProject: "CGB", GithubTestOptions: codegraphFixtureGitHub(t),
	})
	apitest.CreateTestProject(t, handler, "CGB")
	engine := codegraphTestEngine(true)
	testSource := codegraphSourceInput{Repo: codegraphAdminFixtureRepo, Test: true}
	assertCodegraphStatus(t, apitest.DispatchRequest(t, handler, "POST", "/api/v2/codegraph-sources", testSource, "alice"), http.StatusNoContent)

	measured := false
	served.Deps.CodegraphBuildProfile = func(repositoryID int64, hash string) error {
		if !measured || repositoryID != codegraphAdminFixtureID || hash != engine.Hash {
			return fmt.Errorf("%w: missing measured profile for repository %d and engine %s", codegraphsched.ErrInvalid, repositoryID, hash)
		}
		return nil
	}
	post := func(path string, body any, want int) {
		t.Helper()
		assertCodegraphStatus(t, apitest.DispatchRequest(t, handler, "POST", path, body, "alice"), want)
	}
	post("/api/v2/codegraph-engines", engine, http.StatusBadRequest)
	if got := apitest.CountRows(t, database, `select count(*) from codegraph_engines where test`); got != 0 {
		t.Fatalf("engine enrollment created %d rows despite missing measurements", got)
	}
	measured = true
	post("/api/v2/codegraph-engines", engine, http.StatusNoContent)
	post("/api/v2/codegraph-sources", codegraphSourceInput{Repo: codegraphOperatorFixtureRepo, Test: true}, http.StatusBadRequest)

	measured = false
	selection := codegraphEngineSelection{Hash: engine.Hash, Test: true}
	post("/api/v2/codegraph-engine-activations", selection, http.StatusBadRequest)
	if _, err := database.Pool.Exec(t.Context(), `update codegraph_engines set state = 'broken' where test and hash = $1`, engine.Hash); err != nil {
		t.Fatal(err)
	}
	post("/api/v2/codegraph-engine-retries", selection, http.StatusBadRequest)
}

// The engine route holds a registration's settings to the engine's setting names and refuses a NUL
// byte, and reads no setting's value: the engine alone canonicalizes settings, and the builder and
// the release gate run it with the recorded settings and compare its hash with the row's. So the
// route takes the engine JSON as the engine composes it (ambiguousNameCeiling at the top, the other
// two settings under settings), a setting written at its default, a setting left unset where the
// engine JSON holds a value the image sets, and values that are not the defaults.
func TestCodegraphEnrollmentJudgesSettingNamesAndNoValue(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Admins: []string{"alice"}, CodegraphOwnerProject: "CGB", GithubTestOptions: codegraphFixtureGitHub(t),
	})
	apitest.CreateTestProject(t, handler, "CGB")
	for search, row := range []struct {
		name             string
		ceiling, timeout int
		valueRefs        bool
		settings         map[string]string
		refusal          string
	}{
		{name: "the composed engine JSON with no setting", ceiling: 500, timeout: 10000, valueRefs: true, settings: map[string]string{}},
		{name: "each setting written at its default", ceiling: 500, timeout: 10000, valueRefs: true, settings: map[string]string{
			"CODEGRAPH_AMBIGUOUS_NAME_CEILING": "500", "CODEGRAPH_PARSE_TIMEOUT_MS": "10000", "CODEGRAPH_VALUE_REFS": "1",
		}},
		{name: "a value the image sets, which the registration leaves unset", ceiling: 500, timeout: 20000, valueRefs: true, settings: map[string]string{}},
		{name: "each setting at a value that is not its default", ceiling: 501, timeout: 20000, valueRefs: false, settings: map[string]string{
			"CODEGRAPH_AMBIGUOUS_NAME_CEILING": "501", "CODEGRAPH_PARSE_TIMEOUT_MS": "20000", "CODEGRAPH_VALUE_REFS": "0",
		}},
		{name: "an unknown setting", ceiling: 500, timeout: 10000, valueRefs: true, settings: map[string]string{"CODEGRAPH_UNKNOWN_SETTING": "1"}, refusal: "CODEGRAPH_UNKNOWN_SETTING"},
		{name: "a NUL byte", ceiling: 500, timeout: 10000, valueRefs: true, settings: map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "10000\x00"}, refusal: "NUL"},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := json.RawMessage(fmt.Sprintf(`{"cli":"1.2.3-fork.1","extraction":3,"schema":4,"search":%d,"resolutionInputs":4,"overlay":2,"baseFormat":2,"retirementContent":2,"ambiguousNameCeiling":%d,"settings":{"CODEGRAPH_PARSE_TIMEOUT_MS":%d,"CODEGRAPH_VALUE_REFS":%t}}`,
				search+1, row.ceiling, row.timeout, row.valueRefs))
			engine := codegraphEngineInput{
				Hash: fmt.Sprintf("%x", sha256.Sum256(body)), Release: "v1.2.3-fork.1",
				ArchiveSHA256: strings.Repeat("b", 64), Engine: body, Settings: row.settings, Test: true,
			}
			reply := apitest.DispatchRequest(t, handler, "POST", "/api/v2/codegraph-engines", engine, "alice")
			stored, err := codegraphsched.ReadEngineRegistration(t.Context(), database.Pool, engine.Hash, true)
			if row.refusal != "" {
				assertCodegraphStatus(t, reply, http.StatusBadRequest)
				if !strings.Contains(reply.Body.String(), row.refusal) {
					t.Errorf("the route refused %v without naming %s: %s", row.settings, row.refusal, reply.Body)
				}
				if err == nil {
					t.Errorf("the refused registration stored %+v", stored)
				}
				return
			}
			assertCodegraphStatus(t, reply, http.StatusNoContent)
			if err != nil || !maps.Equal(stored.Settings, row.settings) {
				t.Fatalf("registered engine settings = %+v, %v; want %v", stored, err, row.settings)
			}
		})
	}
}

func TestCodegraphEngineSettingGatesAgree(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Admins: []string{"alice"}, CodegraphOwnerProject: "CGB", GithubTestOptions: codegraphFixtureGitHub(t),
	})
	apitest.CreateTestProject(t, handler, "CGB")
	var releaseReads atomic.Int64
	release := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		releaseReads.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(release.Close)
	names := codegraphbases.EngineSettings()
	if len(names) == 0 {
		t.Fatal("the shared gate names no engine setting")
	}
	refused := []string{"CODEGRAPH_UNKNOWN_SETTING", "CODEGRAPH_SHARED_DIR", "PATH", "HOME", "NODE_OPTIONS", "__proto__"}
	for _, name := range names {
		refused = append(refused, strings.ToLower(name), "../"+name, name+"/")
	}
	for i, name := range append(slices.Clone(names), refused...) {
		t.Run(name, func(t *testing.T) {
			engine := codegraphTestEngine(true)
			engine.Engine = json.RawMessage(strings.Replace(string(engine.Engine), `"search":1,`, fmt.Sprintf(`"search":%d,`, i+1), 1))
			engine.Hash = fmt.Sprintf("%x", sha256.Sum256(engine.Engine))
			engine.Settings = map[string]string{name: ""}

			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			adminErr := codegraphsched.NewAdminTx(tx, nil).AddEngine(t.Context(), codegraphsched.Engine{
				Hash: engine.Hash, Release: engine.Release, ArchiveSHA256: engine.ArchiveSHA256,
				JSON: engine.Engine, Settings: engine.Settings, Test: true,
			})
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}

			readsBefore := releaseReads.Load()
			_, builderErr := builder.PrepareEngine(t.Context(), builder.EngineInputs{
				ReleaseBaseURL: release.URL, Release: engine.Release, ArchiveSHA256: engine.ArchiveSHA256,
				EngineHash: engine.Hash, WorkDir: t.TempDir(), Settings: engine.Settings,
			})
			builderAccepted := releaseReads.Load() > readsBefore

			reply := apitest.DispatchRequest(t, handler, "POST", "/api/v2/codegraph-engines", engine, "alice")

			want := !slices.Contains(refused, name)
			answers := []struct {
				gate     string
				accepted bool
				refusal  string
			}{
				{"Admin.AddEngine", adminErr == nil, fmt.Sprint(adminErr)},
				{"builder.PrepareEngine", builderAccepted, fmt.Sprint(builderErr)},
				{"the engine route (Admin.AddEngine)", reply.Code == http.StatusNoContent, reply.Body.String()},
			}
			for _, answer := range answers {
				if answer.accepted != want {
					t.Errorf("%s accepted %s: %t, want %t (%s)", answer.gate, name, answer.accepted, want, answer.refusal)
				}
				if !want && !strings.Contains(answer.refusal, name) {
					t.Errorf("%s refused %s without naming it: %s", answer.gate, name, answer.refusal)
				}
			}
			if !want {
				return
			}
			stored, err := codegraphsched.ReadEngineRegistration(t.Context(), database.Pool, engine.Hash, true)
			if err != nil || !reflect.DeepEqual(stored.Settings, engine.Settings) {
				t.Fatalf("registered engine settings = %+v, %v; want %v", stored, err, engine.Settings)
			}
		})
	}
}

func TestCodegraphEnrollmentDistinguishesEffectiveEngineIdentity(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Admins: []string{"alice"}, CodegraphOwnerProject: "CGB", GithubTestOptions: codegraphFixtureGitHub(t),
	})
	apitest.CreateTestProject(t, handler, "CGB")
	source := codegraphSourceInput{Repo: codegraphAdminFixtureRepo, Test: true}
	assertCodegraphStatus(t, apitest.DispatchRequest(t, handler, "POST", "/api/v2/codegraph-sources", source, "alice"), http.StatusNoContent)

	original := codegraphTestEngine(true)
	equivalent := original
	equivalent.Settings = map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "10000"}
	nondefault := original
	nondefault.Engine = json.RawMessage(strings.Replace(string(original.Engine), `"parseTimeoutMs":10000`, `"parseTimeoutMs":20000`, 1))
	nondefault.Settings = map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "20000"}
	nondefault.Hash = fmt.Sprintf("%x", sha256.Sum256(nondefault.Engine))
	newRelease := equivalent
	newRelease.Release = "v1.2.4-fork.1"
	newRelease.Engine = json.RawMessage(strings.Replace(string(original.Engine), `"cli":"1.2.3-fork.1"`, `"cli":"1.2.4-fork.1"`, 1))
	newRelease.Hash = fmt.Sprintf("%x", sha256.Sum256(newRelease.Engine))

	qualified := map[string]bool{original.Hash: true, nondefault.Hash: true, newRelease.Hash: true}
	served.Deps.CodegraphBuildProfile = func(repositoryID int64, hash string) error {
		if repositoryID != codegraphAdminFixtureID || !qualified[hash] {
			return fmt.Errorf("%w: wrong repository or engine for the measured disk pair", codegraphsched.ErrInvalid)
		}
		return nil
	}
	post := func(engine codegraphEngineInput, want int) *httptest.ResponseRecorder {
		t.Helper()
		reply := apitest.DispatchRequest(t, handler, "POST", "/api/v2/codegraph-engines", engine, "alice")
		assertCodegraphStatus(t, reply, want)
		return reply
	}
	post(original, http.StatusNoContent)
	if _, err := database.Pool.Exec(t.Context(), `update codegraph_engines set state = 'broken' where test and hash = $1`, original.Hash); err != nil {
		t.Fatal(err)
	}
	post(equivalent, http.StatusNoContent)
	for _, arm := range []struct {
		name          string
		engine        codegraphEngineInput
		oldJSONReason string
	}{
		{"non-default-timeout", nondefault, ""},
		{"new-release", newRelease, "engine CLI version does not match the release tag"},
	} {
		t.Run(arm.name, func(t *testing.T) {
			if arm.engine.Hash == original.Hash {
				t.Fatal("the changed engine fixture still carries the old hash")
			}
			oldHash := arm.engine
			oldHash.Hash = original.Hash
			refusal := post(oldHash, http.StatusBadRequest)
			if !strings.Contains(refusal.Body.String(), "hash does not match the engine JSON") {
				t.Fatalf("replacement failed before verifying engine identity: %s", refusal.Body.String())
			}
			if arm.oldJSONReason != "" {
				oldHash.Engine = original.Engine
				refusal = post(oldHash, http.StatusBadRequest)
				if !strings.Contains(refusal.Body.String(), arm.oldJSONReason) {
					t.Fatalf("changed input with the original JSON failed for a different reason: %s", refusal.Body.String())
				}
			}
			old, err := codegraphsched.ReadEngineRegistration(t.Context(), database.Pool, original.Hash, true)
			if err != nil || old.Release != equivalent.Release || !reflect.DeepEqual(old.Settings, equivalent.Settings) {
				t.Fatalf("mismatched input changed old engine: %+v, %v", old, err)
			}
			post(arm.engine, http.StatusNoContent)
			registered, err := codegraphsched.ReadEngineRegistration(t.Context(), database.Pool, arm.engine.Hash, true)
			if err != nil || registered.Release != arm.engine.Release || !reflect.DeepEqual(registered.Settings, arm.engine.Settings) {
				t.Fatalf("changed engine was not registered at its own hash: %+v, %v", registered, err)
			}
		})
	}
}

func TestCodegraphOperatorRoutesRefuseUnauthorizedCallers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Admins: []string{"alice"}, CodegraphOwnerProject: apitest.BrokerTestProject,
		GithubTestOptions: codegraphFixtureGitHub(t),
	})
	handler := rig.Handler
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "CodeGraph fixture")
	testserver.SeedProject(t, rig, "OTHER", "Unrelated fixture")
	if _, err := rig.Database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = $1`, apitest.BrokerTestProject); err != nil {
		t.Fatal(err)
	}
	caller := testserver.NewBrokerCaller(t)
	admin := apitest.SignInApproveAnswer(caller.Jkt)
	admin.Projects = []string{apitest.BrokerTestProject}
	rig.Broker.Says("fixture-owner-admin", admin)
	otherProject := admin
	otherProject.Projects = []string{"OTHER"}
	rig.Broker.Says("fixture-other-admin", otherProject)
	nonAdmin := admin
	nonAdmin.Person, nonAdmin.Session = "bob", "ses_7c37eb42b12b"
	rig.Broker.Says("fixture-non-admin", nonAdmin)
	const repo = codegraphOperatorFixtureRepo
	hash := strings.Repeat("a", 64)
	assertCodegraphStatus(t, apitest.DispatchRequest(t, handler, "POST", "/api/v2/codegraph-sources", map[string]any{
		"repo": repo, "branch": "main",
	}, "alice"), http.StatusNoContent)
	const path = "/api/v2/codegraph-sources"
	const requestKey = "fixture-codegraph-operator"
	input := map[string]any{"repo": repo, "branch": "test/pin", "test": true}
	send := func(method, target, token string, body any) *httptest.ResponseRecorder {
		request := caller.Presenting(t, method, target, token, body)
		if method == http.MethodPost {
			request.Header.Set("Idempotency-Key", requestKey)
		}
		return rig.Serve(request)
	}
	assertCodegraphStatus(t, send("POST", path, "fixture-owner-admin", input), http.StatusNoContent)
	replay := send("POST", path, "fixture-owner-admin", input)
	assertCodegraphStatus(t, replay, http.StatusNoContent)
	if replay.Header().Get("Idempotency-Replayed") != "?1" {
		t.Fatalf("the listed administrator did not replay their write: %v", replay.Header())
	}
	read := send("GET", path+"?test=true", "fixture-owner-admin", nil)
	assertCodegraphStatus(t, read, http.StatusOK)
	if !strings.Contains(read.Body.String(), repo) {
		t.Fatalf("the scoped administrator did not see the source they added: %s", read.Body)
	}
	for _, token := range []string{"fixture-other-admin", "fixture-non-admin"} {
		answer := send("POST", path, token, input)
		assertCodegraphStatus(t, answer, http.StatusForbidden)
		refusal := apitest.DecodeBody[struct {
			Code string `json:"code"`
		}](t, answer)
		if refusal.Code != "ADMIN_REQUIRED" {
			t.Fatalf("%s got %q before the administrator check: %s", token, refusal.Code, answer.Body)
		}
		if answer.Header().Get("Idempotency-Replayed") != "" {
			t.Fatalf("%s reached another credential's response", token)
		}
	}
	const probes = "/api/v2/codegraph-fetch-probes"
	assertCodegraphStatus(t, apitest.DispatchRequest(t, handler, "POST", "/api/v2/codegraph-engines", codegraphTestEngine(true), "alice"), http.StatusNoContent)
	probe := apitest.DispatchRequest(t, handler, "POST", probes, codegraphProbeInput{Repo: repo, Worker: "fixture-worker", Test: true}, "alice")
	assertCodegraphStatus(t, probe, http.StatusAccepted)
	job := apitest.DecodeBody[codegraphProbeReceipt](t, probe).Job
	if job == "" {
		t.Fatalf("scheduler request returned no Job name: %s", probe.Body)
	}
	statusPath := probes + "/" + job
	assertCodegraphStatus(t, send("GET", statusPath, "fixture-owner-admin", nil), http.StatusOK)
	for _, call := range []struct {
		method string
		path   string
		body   any
	}{
		{"GET", "/api/v2/codegraph-sources", nil},
		{"GET", "/api/v2/codegraph-engines", nil},
		{"GET", statusPath, nil},
		{"POST", "/api/v2/codegraph-sources", map[string]any{"repo": repo, "branch": "other"}},
		{"POST", "/api/v2/codegraph-source-removals", map[string]any{"repo": repo}},
		{"POST", "/api/v2/codegraph-source-faults", map[string]any{"repo": repo, "kind": "invariant"}},
		{"POST", "/api/v2/codegraph-withdrawals", map[string]any{"generation": "e264ab63-9a6f-4371-a0d5-890ba4d316f8"}},
		{"POST", "/api/v2/codegraph-engines", map[string]any{
			"hash": hash, "release": "v1.2.3-fork.1", "archive_sha256": hash,
			"engine": map[string]any{"cliVersion": "1.2.3-fork.1"}, "settings": map[string]string{},
		}},
		{"POST", "/api/v2/codegraph-engine-activations", map[string]any{"hash": hash}},
		{"POST", "/api/v2/codegraph-engine-retries", map[string]any{"hash": hash}},
		{"POST", "/api/v2/codegraph-engine-retirements", map[string]any{"hash": hash}},
		{"POST", probes, codegraphProbeInput{Repo: repo, Worker: "fixture-worker", Test: true}},
	} {
		t.Run(call.method+" "+call.path, func(t *testing.T) {
			for _, answer := range []*httptest.ResponseRecorder{
				apitest.DispatchRequest(t, handler, call.method, call.path, call.body, "bob"),
				apitest.AgentRequest(t, handler, call.method, call.path, call.body, "agent-token"),
				rig.Serve(caller.Presenting(t, call.method, call.path, "fixture-other-admin", call.body)),
				rig.Serve(caller.Presenting(t, call.method, call.path, "fixture-non-admin", call.body)),
			} {
				assertCodegraphStatus(t, answer, http.StatusForbidden)
				if strings.Contains(answer.Body.String(), repo) || strings.Contains(answer.Body.String(), job) {
					t.Fatalf("refusal exposed the repository or probe receipt: %s", answer.Body)
				}
			}
		})
	}
}

type codegraphOperatorCall struct {
	method, path string
	body         any
}

func codegraphOperatorCalls() []codegraphOperatorCall {
	engine := codegraphTestEngine(true)
	hold := map[string]any{"kind": "hold-replacement", "test": true, "repository_id": 711, "engine_hash": engine.Hash}
	arm := maps.Clone(hold)
	arm["seconds"] = 3600
	repo := codegraphOperatorFixtureRepo
	return []codegraphOperatorCall{
		{http.MethodGet, "/api/v2/codegraph-sources", nil},
		{http.MethodGet, "/api/v2/codegraph-engines", nil},
		{http.MethodGet, "/api/v2/codegraph-fetch-probes/codegraph-probe-fixture", nil},
		{http.MethodGet, "/api/v2/codegraph-test-hold-status?kind=hold-replacement&test=true&repository_id=711&engine_hash=" + engine.Hash, nil},
		{http.MethodGet, codegraphRegistrationPath + "?hash=" + engine.Hash + "&test=true", nil},
		{http.MethodPost, "/api/v2/codegraph-sources", map[string]any{"repo": repo, "branch": "main"}},
		{http.MethodPost, "/api/v2/codegraph-source-removals", map[string]any{"repo": repo}},
		{http.MethodPost, "/api/v2/codegraph-source-faults", map[string]any{"repo": repo, "kind": "invariant"}},
		{http.MethodPost, "/api/v2/codegraph-withdrawals", map[string]any{"generation": "e264ab63-9a6f-4371-a0d5-890ba4d316f8"}},
		{http.MethodPost, "/api/v2/codegraph-engines", engine},
		{http.MethodPost, "/api/v2/codegraph-engine-activations", map[string]any{"hash": engine.Hash}},
		{http.MethodPost, "/api/v2/codegraph-engine-retries", map[string]any{"hash": engine.Hash}},
		{http.MethodPost, "/api/v2/codegraph-engine-retirements", map[string]any{"hash": engine.Hash}},
		{http.MethodPost, "/api/v2/codegraph-fetch-probes", codegraphProbeInput{Repo: repo, Worker: "fixture-worker", Test: true}},
		{http.MethodPost, "/api/v2/codegraph-test-holds", arm},
		{http.MethodPost, "/api/v2/codegraph-test-hold-clears", hold},
	}
}

func codegraphAdminRefused(t *testing.T, answer *httptest.ResponseRecorder) bool {
	t.Helper()
	return answer.Code == http.StatusForbidden && apitest.AnswersCode(apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code, apicode.AdminRequired)
}

// TestCodegraphOperatorRoutesRefuseEveryCallerWithNoOwnerProject holds an unset
// DISPATCH_CODEGRAPH_OWNER_PROJECT to the operator API off: an administrator signed in as
// themselves is refused 403 ADMIN_REQUIRED on every CodeGraph operator route, where the same
// request on a server that names an owner project passes the administrator check.
func TestCodegraphOperatorRoutesRefuseEveryCallerWithNoOwnerProject(t *testing.T) {
	t.Parallel()
	off, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Admins: []string{"alice"}, GithubTestOptions: codegraphFixtureGitHub(t)})
	on, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Admins: []string{"alice"}, CodegraphOwnerProject: "CGB", GithubTestOptions: codegraphFixtureGitHub(t),
	})
	apitest.CreateTestProject(t, on, "CGB")
	for _, call := range codegraphOperatorCalls() {
		t.Run(call.method+" "+call.path, func(t *testing.T) {
			if answer := apitest.DispatchRequest(t, on, call.method, call.path, call.body, "alice"); codegraphAdminRefused(t, answer) {
				t.Fatalf("with an owner project, the administrator's own sign-in was refused: %d %s", answer.Code, answer.Body)
			}
			if answer := apitest.DispatchRequest(t, off, call.method, call.path, call.body, "alice"); !codegraphAdminRefused(t, answer) {
				t.Fatalf("with no owner project, the administrator's own sign-in answered %d %s, want 403 ADMIN_REQUIRED", answer.Code, answer.Body)
			}
		})
	}
}

func TestCodegraphReleaseGateIdentityPassesOnlyTheRegistrationRule(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Admins: []string{"alice"}, CodegraphOwnerProject: "CGB", GithubTestOptions: codegraphFixtureGitHub(t),
		CodegraphRegistration: registrationTestConfig(),
	})
	apitest.CreateTestProject(t, handler, "CGB")
	mounted := http.NewServeMux()
	unreached := map[string]bool{}
	for _, route := range api.ServerRoutesForTest(served) {
		if strings.Contains(route.Pattern, "codegraph") {
			mounted.Handle(route.Method+" "+route.Pattern, http.NotFoundHandler())
			unreached[route.Method+" "+route.Pattern] = true
		}
	}
	if len(unreached) == 0 {
		t.Fatal("the mounted route table supplied no CodeGraph route")
	}
	subject := registrationTestSubject
	gate := core.ResolvedCaller{Actor: model.Actor{Service: &subject, Proven: true, Credential: core.CodegraphGateCredential}}
	registration := 0
	for _, call := range codegraphOperatorCalls() {
		request := apitest.NewDispatchRequest(t, call.method, call.path, call.body, "")
		_, pattern := mounted.Handler(request)
		delete(unreached, pattern)
		t.Run(call.method+" "+call.path, func(t *testing.T) {
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKey{}, gate)))
			if strings.HasPrefix(call.path, codegraphRegistrationPath+"?") {
				registration++
				if answer.Code == http.StatusUnauthorized || answer.Code == http.StatusForbidden {
					t.Fatalf("the registration read refused the release gate: %d %s", answer.Code, answer.Body)
				}
				return
			}
			if answer.Code != http.StatusForbidden {
				t.Fatalf("the release gate's identity answered %d %s, want the caller rule's 403", answer.Code, answer.Body)
			}
			if code := apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code; !apitest.AnswersCode(code, apicode.AdminRequired) && !apitest.AnswersCode(code, apicode.OAuthScopeRequired) {
				t.Fatalf("the release gate's identity was refused %s, want the caller rule's ADMIN_REQUIRED or OAUTH_SCOPE_REQUIRED", answer.Body)
			}
		})
	}
	if registration != 1 || len(unreached) != 0 {
		t.Fatalf("the calls reached the registration read %d times and missed the mounted CodeGraph routes %v", registration, slices.Sorted(maps.Keys(unreached)))
	}
}

func TestCodegraphOperatorRoutesKeepTestRowsSeparate(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Admins: []string{"alice"}, CodegraphOwnerProject: "CGB", GithubTestOptions: codegraphFixtureGitHub(t),
	})
	apitest.CreateTestProject(t, handler, "CGB")
	const repo = codegraphAdminFixtureRepo
	const sources = "/api/v2/codegraph-sources"
	const engines = "/api/v2/codegraph-engines"
	const fault = "/api/v2/codegraph-source-faults"
	const probes = "/api/v2/codegraph-fetch-probes"
	call := func(method, path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, method, path, body, "alice")
		assertCodegraphStatus(t, answer, status)
		return answer
	}
	type listedSources struct {
		Revision int64 `json:"revision"`
		Sources  []struct {
			Repo         string `json:"repo"`
			RepositoryID int64  `json:"repositoryId"`
			Branch       string `json:"default_branch"`
		} `json:"sources"`
	}
	read := func(path string) listedSources {
		return apitest.DecodeBody[listedSources](t, call("GET", path, nil, http.StatusOK))
	}
	beforeProd, beforeTest := read(sources), read(sources+"?test=true")
	call("POST", sources, map[string]any{"repo": repo, "branch": "main"}, http.StatusNoContent)
	prod := read(sources)
	if prod.Revision != beforeProd.Revision+1 || len(prod.Sources) != 1 || prod.Sources[0].Repo != repo || prod.Sources[0].RepositoryID != codegraphAdminFixtureID {
		t.Fatalf("production list after production add: %+v", prod)
	}
	if got := read(sources + "?test=true"); !reflect.DeepEqual(got, beforeTest) {
		t.Fatalf("production add changed test list: %+v", got)
	}
	call("POST", fault, map[string]any{"repo": repo, "kind": "invariant"}, http.StatusNotFound)
	if count := apitest.CountRows(t, database, "select count(*) from codegraph_sources where repo = $1 and fault is not null", repo); count != 0 {
		t.Fatalf("refused fault changed the production-only source: %d faulted rows", count)
	}
	productionEngine := codegraphTestEngine(false)
	call("POST", engines, productionEngine, http.StatusNoContent)
	prodEngines := call("GET", engines, nil, http.StatusOK).Body.String()
	probeInput := codegraphProbeInput{Repo: repo, Worker: "fixture-worker", Test: true}
	call("POST", probes, probeInput, http.StatusNotFound)
	if count := apitest.CountRows(t, database, "select count(*) from codegraph_runs where kind = 'fetch-probe'"); count != 0 {
		t.Fatalf("a production-only chain queued %d fetch probes", count)
	}

	body := map[string]any{"repo": repo, "branch": "feature/test-pin", "test": true}
	const requestKey = "e264ab63-9a6f-4371-a0d5-890ba4d316f8"
	for attempt := range 2 {
		request := apitest.NewDispatchRequest(t, "POST", sources, body, "alice")
		request.Header.Set("Idempotency-Key", requestKey)
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		assertCodegraphStatus(t, answer, http.StatusNoContent)
		if attempt == 1 && answer.Header().Get("Idempotency-Replayed") != "?1" {
			t.Fatalf("the second submission did not replay the request key: %v", answer.Header())
		}
	}
	if count := apitest.CountRows(t, database, "select count(*) from request_keys where idempotency_key = $1 and committed_at is not null", requestKey); count != 1 {
		t.Fatalf("the write did not commit its request key: %d committed rows", count)
	}
	test := read(sources + "?test=true")
	if test.Revision != beforeTest.Revision+1 || len(test.Sources) != 1 || test.Sources[0].Repo != repo ||
		test.Sources[0].Branch != "feature/test-pin" || test.Sources[0].RepositoryID != codegraphAdminFixtureID {
		t.Fatalf("test list after keyed addition and replay: %+v", test)
	}
	call("POST", fault, map[string]any{"repo": repo, "kind": "invariant"}, http.StatusNoContent)
	if count := apitest.CountRows(t, database, "select count(*) from codegraph_sources where repo = $1 and not test and fault is not null", repo); count != 0 {
		t.Fatalf("fault on the test row also set the production row: %d faulted production rows", count)
	}
	if got := read(sources + "?test=true"); !reflect.DeepEqual(got, test) {
		t.Fatalf("fault changed the list revision or branch: %+v", got)
	}
	probeInput.Test = false
	call("POST", probes, probeInput, http.StatusBadRequest)
	probeInput.Test = true
	call("POST", probes, probeInput, http.StatusNotFound)
	testEngine := codegraphTestEngine(true)
	hash := testEngine.Hash
	testEngine.Hash = strings.Repeat("c", 64)
	call("POST", engines, testEngine, http.StatusBadRequest)
	testEngine.Hash = hash
	call("POST", engines, testEngine, http.StatusNoContent)
	probe := call("POST", probes, probeInput, http.StatusAccepted)
	job := apitest.DecodeBody[codegraphProbeReceipt](t, probe).Job
	if job == "" {
		t.Fatalf("scheduler request returned no Job name: %s", probe.Body)
	}
	if count := apitest.CountRows(t, database, "select count(*) from codegraph_runs where test and kind = 'fetch-probe'"); count != 1 {
		t.Fatalf("the authorized request queued %d test fetch probes, want 1", count)
	}
	call("GET", probes+"/cgb-absent", nil, http.StatusNotFound)
	status := apitest.DecodeBody[struct {
		Job   string `json:"job"`
		State string `json:"state"`
	}](t, call("GET", probes+"/"+job, nil, http.StatusOK))
	if status.Job != job || status.State != "open" {
		t.Fatalf("probe status = %+v, want an open probe for %s", status, job)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		with attempt as (
			update codegraph_attempts set finished_at = now(), outcome = 'ok', result = $2::jsonb
			where job_name = $1 returning run_id
		)
		update codegraph_runs set state = 'done', finished_at = now(), outcome = 'ok'
		where run_id in (select run_id from attempt)`,
		job, `{"cluster":"fixture-cluster","buckets":{}}`); err != nil {
		t.Fatal(err)
	}
	finished := apitest.DecodeBody[struct {
		State   string `json:"state"`
		Outcome string `json:"outcome"`
		Result  struct {
			Cluster string `json:"cluster"`
		} `json:"result"`
	}](t, call("GET", probes+"/"+job, nil, http.StatusOK))
	if finished.State != "done" || finished.Outcome != "ok" || finished.Result.Cluster != "fixture-cluster" {
		t.Fatalf("probe GET did not return the stored completion: %+v", finished)
	}
	if got := call("GET", engines, nil, http.StatusOK).Body.String(); got != prodEngines {
		t.Fatalf("test engine registration changed production engines: %s", got)
	}
	if got := call("GET", engines+"?test=true", nil, http.StatusOK).Body.String(); !strings.Contains(got, hash) {
		t.Fatalf("test list did not contain test engine: %s", got)
	}
	if count := apitest.CountRows(t, database, "select count(*) from codegraph_chains"); count != 2 {
		t.Fatalf("one repo and engine in each scope made %d chains, want 2", count)
	}
	call("POST", "/api/v2/codegraph-source-removals", map[string]any{"repo": repo, "test": true}, http.StatusNoContent)
	if got := read(sources + "?test=true"); got.Revision != test.Revision+1 || len(got.Sources) != 0 {
		t.Fatalf("test list after removal: %+v", got)
	}
	if got := read(sources); !reflect.DeepEqual(got, prod) {
		t.Fatalf("test operations changed production list: %+v", got)
	}
}

// The withdrawal route makes one withdraw run, with no chain until the scheduler finds the index
// that holds the generation, and a repeated request makes no second run.
func TestCodegraphWithdrawalRouteMakesOneWithdrawRun(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Admins: []string{"alice"}, CodegraphOwnerProject: "CGB", GithubTestOptions: codegraphFixtureGitHub(t),
	})
	apitest.CreateTestProject(t, handler, "CGB")
	const generation = "8e38ed3c-89e4-49d0-9dd8-136b13c6ea31"
	for range 2 {
		answer := apitest.DispatchRequest(t, handler, "POST", "/api/v2/codegraph-withdrawals", codegraphWithdrawal{Generation: generation, Test: true}, "alice")
		assertCodegraphStatus(t, answer, http.StatusNoContent)
	}
	runs := apitest.CountRows(t, database, "select count(*) from codegraph_runs where kind = 'withdraw'")
	asked := apitest.CountRows(t, database, `select count(*) from codegraph_runs where test and kind = 'withdraw'
		and work_key = $1 and chain_id is null and state = 'open'`, "withdraw:"+generation)
	if runs != 1 || asked != 1 {
		t.Fatalf("two withdrawal requests made %d withdraw runs, %d of them open for %s without a chain; want one", runs, asked, generation)
	}
}

func TestCodegraphSourceEnrollmentRequiresLiveGitHubIdentityEvenWithBranch(t *testing.T) {
	t.Parallel()
	upstream := codegraphIdentityGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		repo := strings.ToLower(strings.TrimPrefix(r.URL.Path, "/repos/"))
		switch repo {
		case "example/verified":
			fmt.Fprint(w, `{"id":471003,"full_name":"Example/Verified","default_branch":"github-default"}`)
		case "example/missing-id":
			fmt.Fprint(w, `{"full_name":"Example/Missing-ID","default_branch":"main"}`)
		case "example/obsolete-name":
			fmt.Fprint(w, `{"id":471004,"full_name":"Example/Renamed","default_branch":"main"}`)
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Admins: []string{"alice"}, CodegraphOwnerProject: "CGB", GithubTestOptions: upstream,
	})
	apitest.CreateTestProject(t, handler, "CGB")
	const path = "/api/v2/codegraph-sources"
	for _, input := range []map[string]any{
		{"repo": "github.com/example/verified", "branch": "explicit", "repositoryId": 471005},
		{"repo": "github.com/example/missing-id", "branch": "explicit"},
		{"repo": "github.com/example/obsolete-name", "branch": "explicit"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, path, input, "alice")
		if response.Code < 400 || response.Code >= 500 {
			t.Fatalf("unverified enrollment %+v returned %d: %s", input, response.Code, response.Body)
		}
	}
	assertCodegraphStatus(t, apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{"repo": "github.com/Example/Verified"}, "alice"), http.StatusNoContent)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	assertCodegraphStatus(t, response, http.StatusOK)
	list := apitest.DecodeBody[codegraphSourceList](t, response)
	if list.Revision != 1 || len(list.Sources) != 1 || list.Sources[0] != (codegraphSourceView{
		Repo: "github.com/example/verified", RepositoryID: 471003, DefaultBranch: "github-default",
	}) {
		t.Fatalf("GitHub-verified source list = %+v", list)
	}
}

func TestCodegraphSourceEnrollmentReadsNoRepositoryWithoutAnInstallation(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	upstream := apitest.GithubTestOptions{
		App: &auth.AppConfig{ClientID: "Iv1.test", PEM: apitest.FixtureAppPEM(t)},
		GithubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/repos/example/uninstalled" {
				reads.Add(1)
				fmt.Fprint(w, `{"id":471007,"full_name":"example/uninstalled","default_branch":"main"}`)
				return
			}
			http.NotFound(w, r)
		}}),
	}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Admins: []string{"alice"}, CodegraphOwnerProject: "CGB", GithubTestOptions: upstream,
	})
	apitest.CreateTestProject(t, handler, "CGB")
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/codegraph-sources", map[string]any{"repo": "github.com/example/uninstalled"}, "alice")
	assertCodegraphStatus(t, response, http.StatusConflict)
	if !strings.Contains(response.Body.String(), "SOURCE_ACCESS") || reads.Load() != 0 {
		t.Fatalf("enrollment with no installation answered %s after %d repository reads; want SOURCE_ACCESS and no read", response.Body, reads.Load())
	}
}

func TestCodegraphAuthorizationOnlyEnrollmentRequiresGuardAndApprovedIdentity(t *testing.T) {
	t.Parallel()
	const repo = "github.com/example/authorization-private"
	const repositoryID int64 = 471006
	upstream := codegraphIdentityGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("authorization-only enrollment reached GitHub: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	})
	for _, fixture := range []struct {
		name                    string
		guard                   func(context.Context) error
		id                      int64
		test, authorizationOnly bool
		status                  int
	}{
		{name: "missing guard", id: repositoryID, test: true, authorizationOnly: true, status: http.StatusServiceUnavailable},
		{name: "failing guard", guard: func(context.Context) error { return errors.New("test bucket refused") }, id: repositoryID, test: true, authorizationOnly: true, status: http.StatusServiceUnavailable},
		{name: "wrong id", guard: func(context.Context) error { return nil }, id: repositoryID + 1, test: true, authorizationOnly: true, status: http.StatusBadRequest},
		{name: "production", guard: func(context.Context) error { return nil }, id: repositoryID, authorizationOnly: true, status: http.StatusBadRequest},
		{name: "ordinary add", guard: func(context.Context) error { return nil }, id: repositoryID, test: true, status: http.StatusBadRequest},
		{name: "approved", guard: func(context.Context) error { return nil }, id: repositoryID, test: true, authorizationOnly: true, status: http.StatusNoContent},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
				Admins: []string{"alice"}, CodegraphOwnerProject: "CGB", GithubTestOptions: upstream,
				CodegraphTestGuard: fixture.guard, CodegraphAuthorizationOnlySources: map[string]int64{repo: repositoryID},
			})
			apitest.CreateTestProject(t, handler, "CGB")
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/codegraph-sources", map[string]any{
				"repo": "github.com/Example/Authorization-Private", "repositoryId": fixture.id,
				"test": fixture.test, "authorization_only": fixture.authorizationOnly,
			}, "alice")
			source, err := codegraphsched.NewAdmin(database.Pool, nil).LookupSource(t.Context(), repo, repositoryID, true)
			assertCodegraphStatus(t, response, fixture.status)
			if fixture.status == http.StatusNoContent {
				if err != nil || !source.AuthorizationOnly {
					t.Fatalf("approved exact hosted lookup = %+v, %v", source, err)
				}
			} else if !errors.Is(err, codegraphsched.ErrNotFound) {
				t.Fatalf("refused enrollment left row %+v, %v", source, err)
			}
			if count := apitest.CountRows(t, database, "select count(*) from codegraph_runs"); count != 0 {
				t.Fatalf("authorization-only enrollment queued %d jobs", count)
			}
		})
	}
}

func codegraphTestEngine(test bool) codegraphEngineInput {
	engine := json.RawMessage(`{"cli":"1.2.3-fork.1","extraction":3,"schema":4,"search":1,"resolutionInputs":3,"overlay":2,"ambiguousNameCeiling":500,"parseTimeoutMs":10000,"valueReferences":true}`)
	return codegraphEngineInput{
		Hash: fmt.Sprintf("%x", sha256.Sum256(engine)), Release: "v1.2.3-fork.1",
		ArchiveSHA256: strings.Repeat("b", 64), Engine: engine, Settings: map[string]string{}, Test: test,
	}
}

func assertCodegraphStatus(t *testing.T, answer *httptest.ResponseRecorder, want int) {
	t.Helper()
	if answer.Code != want {
		t.Fatalf("answered %d, want %d: %s", answer.Code, want, answer.Body)
	}
}

type codegraphSourceInput = api.CodegraphSourceInputForTest
type codegraphSourceRemoval = api.CodegraphSourceRemovalForTest
type codegraphFaultInput = api.CodegraphFaultInputForTest
type codegraphWithdrawal = api.CodegraphWithdrawalForTest
type codegraphSourceList = api.CodegraphSourceListForTest
type codegraphSourceView = api.CodegraphSourceViewForTest
type codegraphEngineInput = api.CodegraphEngineInputForTest
type codegraphEngineSelection = api.CodegraphEngineSelectionForTest
type codegraphProbeInput = api.CodegraphProbeInputForTest
type codegraphProbeReceipt = api.CodegraphProbeReceiptForTest
type codegraphHoldInput = api.CodegraphHoldInputForTest
type codegraphRegistrationResponse = api.CodegraphRegistrationResponseForTest
