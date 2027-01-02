package dispatchdaemon

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const planWritePath = "/legion/v1/plans/register"
const testPlan = "DSP-1/plan@v3"
const explicitPlan = "DSP-1/" + testArtifact + "@v3"
const basePlanBody = `{"issue":"DSP-1","artifactId":"` + testArtifact + `","version":3`

func TestPlanRegisterResolvesNamedPlan(t *testing.T) {
	cli, _, daemon, dispatch := setupClient(t, nil)
	dispatch.answer = func(*http.Request) (int, string) {
		daemon.check(t, 0, 0)
		if len(dispatch.checked) != 1 {
			t.Error("lookup started before the operation check")
		}
		return http.StatusOK, `{"key":"DSP-1","artifacts":[{"id":"` + testArtifact + `","slug":"plan-md","name":"plan.md"}]}`
	}
	answer, err := cli.PlanRegister(t.Context(), PlanRegisterOptions{Ref: testPlan})
	if err != nil {
		t.Error(err)
	}
	wantJSON(t, answer, `{"plan":{"version":3,"tasks":[]}}`)
	if !reflect.DeepEqual(dispatch.checked, []string{"GET /api/v2/issues/{key}"}) {
		t.Errorf("operation checks = %v", dispatch.checked)
	}
	if !reflect.DeepEqual(dispatch.read, []string{"GET https://dispatch.example.test/api/v2/issues/DSP-1"}) {
		t.Errorf("Dispatch reads = %v", dispatch.read)
	}
	wantCall(t, daemon, planWritePath, basePlanBody+`}`)
}

func TestPlanRegisterChecksArtifactListQuery(t *testing.T) {
	cli, _, daemon, dispatch := setupClient(t, nil)
	dispatch.answer = func(r *http.Request) (int, string) {
		daemon.check(t, 0, 0)
		switch r.URL.Path {
		case "/api/v2/issues/DSP-1":
			return http.StatusOK, `{"key":"DSP-1","artifacts":[]}`
		case "/api/v1/issues/DSP-1/artifacts":
			if len(dispatch.checked) != 2 || dispatch.checked[1] != "GET /api/v1/issues/{key}/artifacts include_deleted" {
				t.Errorf("artifact list sent without checking include_deleted: %v", dispatch.checked)
			}
			if r.URL.RawQuery != "include_deleted=true" {
				t.Errorf("artifact list query = %q, want include_deleted=true", r.URL.RawQuery)
			}
			return http.StatusOK, `[{"id":"` + testArtifact + `","slug":"plan-md","name":"plan.md"}]`
		default:
			t.Fatalf("unexpected lookup path %q", r.URL.Path)
			return 0, ""
		}
	}
	_, err := cli.PlanRegister(t.Context(), PlanRegisterOptions{Ref: testPlan})
	if err != nil {
		t.Fatal(err)
	}
	wantCall(t, daemon, planWritePath, basePlanBody+`}`)
}

func TestPlanRegisterRefusesDeletedArtifact(t *testing.T) {
	const deleted = `[{"id":"` + testArtifact + `","slug":"plan-md","name":"plan.md","deleted_at":"2026-01-01T00:00:00Z"}]`
	const issueURL = "GET https://dispatch.example.test/api/v2/issues/DSP-1"
	const listURL = "GET https://dispatch.example.test/api/v1/issues/DSP-1/artifacts?include_deleted=true"
	for _, tc := range []struct {
		name, artifacts string
		reads           []string
	}{
		{"v2 issue", deleted, []string{issueURL}},
		{"v1 list", "[]", []string{issueURL, listURL}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli, _, daemon, dispatch := setupClient(t, nil)
			dispatch.answer = func(r *http.Request) (int, string) {
				switch r.URL.Path {
				case "/api/v2/issues/DSP-1":
					return http.StatusOK, `{"artifacts":` + tc.artifacts + `}`
				case "/api/v1/issues/DSP-1/artifacts":
					return http.StatusOK, deleted
				default:
					t.Fatalf("unexpected lookup path %q", r.URL.Path)
					return 0, ""
				}
			}
			_, err := cli.PlanRegister(t.Context(), PlanRegisterOptions{Ref: testPlan})
			wantError(t, err, 1, "PLAN_NOT_FOUND", `the plan artifact "plan-md" is deleted`)
			if !reflect.DeepEqual(dispatch.read, tc.reads) {
				t.Errorf("Dispatch reads = %v, want %v", dispatch.read, tc.reads)
			}
			daemon.check(t, 0, 0)
		})
	}
}

func TestPlanRegisterMissingOperation(t *testing.T) {
	cli, _, daemon, dispatch := setupClient(t, nil)
	dispatch.checkErr = errors.New("server lacks the issue lookup operation")
	_, err := cli.PlanRegister(t.Context(), PlanRegisterOptions{Ref: testPlan})
	wantError(t, err, 1, "SERVER_LACKS_OPERATION", "server lacks the issue lookup operation")
	if !reflect.DeepEqual(dispatch.checked, []string{"GET /api/v2/issues/{key}"}) || len(dispatch.read) != 0 {
		t.Errorf("operation checks = %v, Dispatch reads = %v", dispatch.checked, dispatch.read)
	}
	daemon.check(t, 0, 0)
}

func TestPlanRegisterExplicitArtifact(t *testing.T) {
	for _, ref := range []string{explicitPlan, "dispatch://DSP-1/artifact/" + testArtifact + "@v3"} {
		t.Run(ref, func(t *testing.T) {
			cli, _, daemon, dispatch := setupClient(t, nil)
			_, err := cli.PlanRegister(t.Context(), PlanRegisterOptions{Ref: ref})
			if err != nil {
				t.Error(err)
			}
			dispatch.noCalls(t)
			wantCall(t, daemon, planWritePath, basePlanBody+`}`)
		})
	}
}

func TestPlanRegisterLists(t *testing.T) {
	for _, list := range []struct {
		field string
		body  string
		set   func(*PlanRegisterOptions, Input)
	}{
		{"cancellations", `[{"task":"probe","reason":"no longer needed"}]`, func(o *PlanRegisterOptions, i Input) { o.Cancellations = i }},
		{"transfers", `[{"task":"build","binding":"other-team"}]`, func(o *PlanRegisterOptions, i Input) { o.Transfers = i }},
		{"archives", `[{"task":"build","repository":"acme/demo","tag":"archive/build","commit":"deadbeef"}]`, func(o *PlanRegisterOptions, i Input) { o.Archives = i }},
	} {
		for _, mode := range []string{"inline", "file", "stdin"} {
			t.Run(list.field+"/"+mode, func(t *testing.T) {
				cli, _, daemon, dispatch := setupClient(t, nil)
				cli.Files = boundedReader{stdin: strings.NewReader(list.body)}
				options := PlanRegisterOptions{Ref: explicitPlan}
				switch mode {
				case "inline":
					list.set(&options, Input{Inline: new(list.body)})
				case "file":
					list.set(&options, Input{File: new(textFile(t, list.body))})
				case "stdin":
					list.set(&options, Input{File: new("-")})
				}
				_, err := cli.PlanRegister(t.Context(), options)
				if err != nil {
					t.Error(err)
				}
				dispatch.noCalls(t)
				wantCall(t, daemon, planWritePath, basePlanBody+`,"`+list.field+`":`+list.body+`}`)
			})
		}
	}
}

func TestPlanRegisterFileBoundBeforeLookup(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int
	}{
		{"at_limit", fileBound},
		{"over_limit", fileBound + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli, _, daemon, dispatch := setupClient(t, nil)
			cli.Files = boundedReader{}
			path := textFile(t, "[]"+strings.Repeat(" ", tc.size-2))
			_, err := cli.PlanRegister(t.Context(), PlanRegisterOptions{Ref: testPlan, Cancellations: Input{File: &path}})
			if tc.size > fileBound {
				wantError(t, err, 2, "FILE_TOO_LARGE", "--cancellations-json-file")
				wantError(t, err, 2, "FILE_TOO_LARGE", "1,048,576")
				dispatch.noCalls(t)
				daemon.check(t, 0, 0)
				return
			}
			if err != nil || len(dispatch.read) != 1 {
				t.Errorf("error = %v, Dispatch reads = %v", err, dispatch.read)
			}
			wantCall(t, daemon, planWritePath, basePlanBody+`,"cancellations":[]}`)
		})
	}
}

func TestPlanRegisterInvalidUsageBeforeNetwork(t *testing.T) {
	for _, tc := range []struct {
		name, ref string
		input     Input
		code      string
	}{
		{"missing_version", "DSP-1/plan", Input{}, "INVALID_PLAN_REFERENCE"},
		{"invalid_version", "DSP-1/plan@v0", Input{}, "INVALID_PLAN_REFERENCE"},
		{"missing_owner", testArtifact + "@v3", Input{}, "INVALID_PLAN_REFERENCE"},
		{"bad_json", testPlan, Input{Inline: new("not JSON")}, "INVALID_JSON_LIST"},
		{"null_list", testPlan, Input{Inline: new("null")}, "INVALID_JSON_LIST"},
		{"wrong_fields", testPlan, Input{Inline: new(`[{"task":"build","cause":"moved"}]`)}, "INVALID_JSON_LIST"},
		{"wrong_member_case", testPlan, Input{Inline: new(`[{"Task":"build","reason":"moved"}]`)}, "INVALID_JSON_LIST"},
		{"missing_field", testPlan, Input{Inline: new(`[{"task":"build"}]`)}, "INVALID_JSON_LIST"},
		{"both_sources", testPlan, Input{Inline: new("[]"), File: new("-")}, "CONFLICTING_INPUT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli, _, daemon, dispatch := setupClient(t, nil)
			_, err := cli.PlanRegister(t.Context(), PlanRegisterOptions{Ref: tc.ref, Cancellations: tc.input})
			wantError(t, err, 2, tc.code, "")
			dispatch.noCalls(t)
			daemon.check(t, 0, 0)
		})
	}
}

func TestPlanRegisterDryRun(t *testing.T) {
	cli, _, daemon, dispatch := setupClient(t, nil)
	answer, err := cli.PlanRegister(t.Context(), PlanRegisterOptions{Ref: testPlan, DryRun: true})
	if err != nil {
		t.Error(err)
	}
	wantJSON(t, answer, `{"method":"POST","path":"/legion/v1/plans/register","body":{"issue":"DSP-1","artifactId":"plan","version":3}}`)
	dispatch.noCalls(t)
	daemon.check(t, 0, 0)
}

func TestPlanRegisterWithLauncher(t *testing.T) {
	cli, env, daemon, _ := setupClient(t, nil)
	checkLauncher(t, func(path string) {
		env["ENVOY_LAUNCHER_SOCKET"] = path
		if _, err := cli.PlanRegister(t.Context(), PlanRegisterOptions{Ref: testPlan}); err != nil {
			t.Error(err)
		}
	})
	wantCall(t, daemon, planWritePath, basePlanBody+`}`)
}
