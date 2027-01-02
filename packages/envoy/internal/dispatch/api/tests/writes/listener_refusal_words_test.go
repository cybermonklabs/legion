//go:build testhooks

package writes_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/results"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func holdPlantedRefusal(t *testing.T, logged *apitest.LogBuffer, route core.ApiRouteForTest, canary, message string, code apicode.Code,
	write func(w http.ResponseWriter, r *http.Request)) {
	t.Helper()
	from := len(logged.String())
	path := strings.NewReplacer("{key}", "PLNT-1", "{id}", uuid.NewString()).Replace(route.Pattern)
	response := httptest.NewRecorder()
	api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, write)(response, httptest.NewRequest(route.Method, path, nil))
	name, status, _ := apirefusal.VersionPair(core.ApiRouteRefusalFormForTest(route), code)
	wire := code.Name()
	if code.IsServer() {
		name, status, wire = code.ServerName(), code.ServerStatus(), code.ServerName()
	}
	answered, _ := testserver.RefusalOf(t, response)
	if response.Code != status || answered != name || response.Header().Get("Content-Type") != core.ApiRouteRefusalFormForTest(route).ContentType() {
		t.Errorf("answered %d %s under %q, want %d %s under %s", response.Code, response.Body.String(),
			response.Header().Get("Content-Type"), status, name, core.ApiRouteRefusalFormForTest(route).ContentType())
	}
	if strings.Contains(response.Body.String(), canary) {
		t.Errorf("the refusal names the upstream's words: %s", response.Body.String())
	}
	logs := logged.String()[from:]
	if strings.Contains(logs, canary) {
		t.Errorf("the API's log names the upstream's words: %s", logs)
	}
	apitest.RequireConversionLog(t, logs, "", message, wire, []string{route.Method + " " + route.Pattern})
}

// A role-holder lookup that the Envoy listener fails is refused 503 ENVOY_UNAVAILABLE in
// Dispatch's own words on /api/v1 and /api/v2. The listener's reason reaches neither the answer
// nor the API's log, and the log records the code, the operation and the error's fields. Each
// lookup is held: the holder of a role and the successors of a session that a reply names
// (lookUpRoleHolderReply), and the holder of a role that a kept delivery names (keptRoleHolder).
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAListenerFailureOfARoleHolderLookupNamesNoneOfItsWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfTheListenersFailure"
	var asked atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, `{"error":%q}`, canary)
	}))
	testcleanup.Add(t, listener.Close)
	logged := apitest.CaptureDebugLog(t)
	s := testserver.DirectServer(core.Deps{Envoy: dispatchenvoy.New(listener.URL, dispatchenvoy.WithLogger(slog.New(slog.DiscardHandler)))})
	actor := model.Actor{Kind: "session", ID: "session-replier"}
	replaced := "session-replaced"
	lookups := []struct {
		name    string
		message string
		lookup  func(ctx context.Context) error
	}{
		{"the holder of a role a reply names", "dispatch: the Envoy listener did not say who holds a role", func(ctx context.Context) error {
			_, err := api.ServerLookUpRoleHolderReplyForTest(s, ctx, "role:planner", nil, actor, "")
			return err
		}},
		{"the successors of a session a reply names", "dispatch: the Envoy listener did not say which sessions replaced a session", func(ctx context.Context) error {
			_, err := api.ServerLookUpRoleHolderReplyForTest(s, ctx, "session:"+replaced, &replaced, actor, "")
			return err
		}},
		{"the holder of a role a kept delivery names", "dispatch: the Envoy listener did not say who holds a role", func(ctx context.Context) error {
			_, err := api.ServerKeptRoleHolderForTest(s, ctx, "role:planner")
			return err
		}},
	}
	if _, err := api.ServerDepsForTest(s).Envoy.Role(context.Background(), "planner"); err == nil || !strings.Contains(err.Error(), canary) {
		t.Fatalf("the listener's failure reads %v, want it to carry the canary", err)
	}
	for _, pattern := range []string{"/api/v1/messages/{id}", "/api/v2/messages/{id}"} {
		route := testserver.TableRoute(t, http.MethodGet+" "+pattern)
		for _, lookup := range lookups {
			t.Run(lookup.name+" on "+pattern, func(t *testing.T) {
				before := asked.Load()
				holdPlantedRefusal(t, logged, route, canary, lookup.message, apicode.EnvoyUnavailable, func(w http.ResponseWriter, r *http.Request) {
					api.ServerWriteHandlerErrorForTest(s, w, r, lookup.lookup(r.Context()))
				})
				if asked.Load() == before {
					t.Error("the lookup never asked the listener, so this held nothing")
				}
			})
		}
	}
}

type plantedCIEvidence struct{ canary string }

func (p plantedCIEvidence) Read(context.Context, string, string) (cievents.Head, error) {
	return cievents.Head{}, errors.New("the CI record did not answer: " + p.canary)
}

func (p plantedCIEvidence) ReadHeads(context.Context, []cievents.HeadRef) ([]cievents.Head, error) {
	return nil, errors.New("the CI record did not answer: " + p.canary)
}

func holdUnreadCIRecord(t *testing.T, logged *apitest.LogBuffer, route core.ApiRouteForTest, canary, message string,
	read func(ctx context.Context) (checkkit.CiSupersedingRun, error)) {
	t.Helper()
	from := len(logged.String())
	var run checkkit.CiSupersedingRun
	var err error
	path := strings.NewReplacer("{key}", "PLNT-1").Replace(route.Pattern)
	api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, func(_ http.ResponseWriter, r *http.Request) {
		run, err = read(r.Context())
	})(httptest.NewRecorder(), httptest.NewRequest(route.Method, path, nil))
	if err != nil || run.Id != 0 {
		t.Errorf("the unread CI record gave the run %+v and the error %v, want no run and no error", run, err)
	}
	logs := logged.String()[from:]
	if strings.Contains(logs, canary) {
		t.Errorf("the API's log names the upstream's words: %s", logs)
	}
	var lines []string
	for line := range strings.Lines(logs) {
		if strings.Contains(line, fmt.Sprintf("msg=%q", message)) {
			lines = append(lines, line)
		}
	}
	if operation := fmt.Sprintf(" operation=%q", route.Method+" "+route.Pattern); len(lines) != 1 || !strings.Contains(lines[0], operation) {
		t.Errorf("the API's log holds %q in %d lines, want one with%s: %s", message, len(lines), operation, logs)
	}
}

// An agent's result beside a CI record that Dispatch cannot read is refused nothing on /api/v1 and
// /api/v2: no run is read, so none is stored with the result. The record's error reaches neither
// the API's answer nor its log, and the log records the operation and the error's fields.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAnUnreadCIRecordBesideAnAgentsResultRefusesNothingAndNamesNoneOfItsWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfAnUnreadCIRecord"
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	logged := apitest.CaptureDebugLog(t)
	s := testserver.DirectServer(core.Deps{Store: database, CIEvidence: plantedCIEvidence{canary: canary}})
	var check results.ResolvedCheckForTest
	check.BlockID, check.Attributes.CICheck = "c1", "test"
	subject := *checkkit.NewCheckStateSubjectForTest(checkkit.CheckStateSubjectFieldsForTest{Repo: "acme/widgets", Head: strings.Repeat("ab", 20)})
	for _, pattern := range []string{"/api/v1/issues/{key}/results", "/api/v2/issues/{key}/results"} {
		t.Run(pattern, func(t *testing.T) {
			holdUnreadCIRecord(t, logged, testserver.TableRoute(t, http.MethodPost+" "+pattern), canary,
				"dispatch: read the CI record beside an agent's result", func(ctx context.Context) (checkkit.CiSupersedingRun, error) {
					return api.ServerCountedCIRunForTest(s, ctx, check, subject)
				})
		})
	}
}

type plantedCIRecords struct{ canary string }

func (p plantedCIRecords) Head(context.Context, string, string, string, string) (cirecord.State, bool, error) {
	return cirecord.State{}, false, errors.New("the listener's CI bucket did not answer: " + p.canary)
}

// An agent's result is refused nothing on /api/v1 and /api/v2 when Dispatch serves CI from the
// listener's records and cannot read the head's record: no run is read, so none is stored with
// the result. The record's error reaches neither the API's answer nor its log, and the log records
// the operation and the error's fields.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAnUnreadListenerCIRecordBesideAnAgentsResultRefusesNothingAndNamesNoneOfItsWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfAnUnreadListenerCIRecord"
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	logged := apitest.CaptureDebugLog(t)
	s := testserver.DirectServer(core.Deps{Store: database, StagedCI: true, CIRecords: plantedCIRecords{canary: canary}})
	var check results.ResolvedCheckForTest
	check.BlockID, check.Attributes.CICheck = "c1", "test"
	subject := *checkkit.NewCheckStateSubjectForTest(checkkit.CheckStateSubjectFieldsForTest{Repo: "acme/widgets", Head: strings.Repeat("cd", 20), PullRequests: []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 7})}})
	bucket := checkkit.ReadHeadCIRecordsForTest(context.Background(), api.ServerDepsForTest(s).CIRecords, *checkkit.NewCheckStateHeadForTest(checkkit.CheckStateHeadFieldsForTest{Repo: checkkit.CheckStateSubjectRepoForTest(&subject), Sha: checkkit.CheckStateSubjectHeadForTest(&subject), PullRequests: checkkit.CheckStateSubjectPullRequestsForTest(&subject)}))
	if checkkit.HeadCIRecordsReadErrForTest(&bucket) == nil || !strings.Contains(checkkit.HeadCIRecordsReadErrForTest(&bucket).Error(), canary) {
		t.Fatalf("the listener's record read failed with %v, want it to carry the canary", checkkit.HeadCIRecordsReadErrForTest(&bucket))
	}
	for _, pattern := range []string{"/api/v1/issues/{key}/results", "/api/v2/issues/{key}/results"} {
		t.Run(pattern, func(t *testing.T) {
			holdUnreadCIRecord(t, logged, testserver.TableRoute(t, http.MethodPost+" "+pattern), canary,
				"dispatch: read the listener's CI record beside an agent's result", func(ctx context.Context) (checkkit.CiSupersedingRun, error) {
					return api.ServerCountedCIRunForTest(s, ctx, check, subject)
				})
		})
	}
}

// A test-hook call that no process answered is refused 503 TEST_HOOK_UNAVAILABLE naming what was
// not answered, on the disconnect hook of /api/v1 and /api/v2, and the failure's own words reach
// neither the answer nor the API's log, which records the code, the operation and the error's
// fields.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAnUnansweredTestHookCallNamesNoneOfItsFailuresWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfAnUnansweredTestHook"
	logged := apitest.CaptureDebugLog(t)
	fanout := api.NewTestHookFanoutForTest(api.TestHookFanoutFieldsForTest{Server: testserver.DirectServer(core.Deps{})})
	const disconnect = "/api/v1/live/_test/disconnect"
	hooked := apptest.ReadOnlyTable()
	for _, pattern := range []string{disconnect, core.TestHookV2PatternForTest(disconnect)} {
		t.Run(pattern, func(t *testing.T) {
			index := slices.IndexFunc(hooked, func(route core.ApiRouteForTest) bool {
				return route.Method == http.MethodPost && route.Pattern == pattern
			})
			if index < 0 {
				t.Fatalf("the route table with test hooks holds no POST %s", pattern)
			}
			holdPlantedRefusal(t, logged, hooked[index], canary,
				"dispatch: a test-hook call was not answered", apicode.TestHookUnavailable,
				func(w http.ResponseWriter, r *http.Request) {
					status, body := core.TestHookFanoutUnansweredForTest(fanout, r.Context(), errors.New("closed pool: "+canary), "the call was not sent")
					apirefusal.Relay(w, status, body)
				})
		})
	}
}

// A test-hook call whose notification does not decode is acknowledged 500 TEST_HOOK_FAILED, and
// the API's log line records the code and the listener's fixed operation, with the error's fields
// and none of the decoder's words.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAnUndecodedTestHookCallLogsItsCodeAndTheListenersOperation(t *testing.T) {
	logged := apitest.CaptureDebugLog(t)
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: slog.Default()})
	fanout := api.NewTestHookFanoutForTest(api.TestHookFanoutFieldsForTest{Server: served, Lifetime: context.Background(),
		Partial: make(map[string]*core.TestHookPartsForTest), Waiting: make(map[string]*core.TestHookWaitForTest)})
	const undecoded = `{"hook":ghs_undecoded}`
	var call core.TestHookCallForTest
	decodeErr := json.Unmarshal([]byte(undecoded), &call)
	if decodeErr == nil {
		t.Fatalf("%s decodes, so this holds nothing", undecoded)
	}
	from := len(logged.String())
	core.TestHookFanoutHeardForTest(fanout, "call-1 1 1 "+undecoded)
	logs := logged.String()[from:]
	if strings.Contains(logs, decodeErr.Error()) {
		t.Errorf("the API's log names the decoder's words %q: %s", decodeErr.Error(), logs)
	}
	apitest.RequireConversionLog(t, logs, "", "dispatch: a test-hook call could not be read", apicode.TestHookFailed.Name(), []string{"LISTEN " + core.TestHooksChannelForTest})
}
