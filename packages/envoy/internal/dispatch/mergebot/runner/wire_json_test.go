package runner

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

// The wire's JSON names each field as the bot and the other readers of a run's result read it:
// key_run only where a target's key came from an earlier run, the health's exclude_tags and
// probes, and the request's read access. Each literal document decodes to the value it was written
// from.
func TestTheWireJSONNamesEachField(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 21, 16, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		value   any
		literal string
	}{
		"a result": {
			value: Result{
				Run: "run-a", Repo: "owner/name", SHA: "1111111111111111111111111111111111111111", State: StateFinished, Verdict: Red, Reason: "tests",
				ExitCodes: map[string]int{"x86_64/tests": 3}, RequestedAt: at, StartedAt: at.Add(time.Second), EndedAt: at.Add(time.Minute),
				ServerRestarted: map[string]bool{"x86_64": false},
				Checks:          []CheckResult{{ID: "base", Outcome: Passed, Detail: "2222222222222222222222222222222222222222"}, {ID: "verdict", Outcome: Failed}},
				Targets: []TargetResult{
					{Label: "//a:a_test", Arch: "x86_64", Status: "FAILED", Key: "key-a"},
					{Label: "//b:b_test", Arch: "x86_64", Status: "PASSED", Key: "key-b", KeyRun: "run-0", Cached: true},
				},
				Outputs: Outputs{Invocations: []Invocation{{ID: "invocation-1", Command: "test", URL: "https://results.example/invocation-1"}}},
			},
			literal: `{
				"run": "run-a", "repo": "owner/name", "sha": "1111111111111111111111111111111111111111", "state": "finished",
				"verdict": "red", "reason": "tests", "exit_codes": {"x86_64/tests": 3},
				"requested_at": "2026-12-21T16:00:00Z", "started_at": "2026-12-21T16:00:01Z", "ended_at": "2026-12-21T16:01:00Z",
				"server_restarted": {"x86_64": false},
				"checks": [
					{"id": "base", "outcome": "passed", "detail": "2222222222222222222222222222222222222222"},
					{"id": "verdict", "outcome": "failed"}
				],
				"targets": [
					{"label": "//a:a_test", "arch": "x86_64", "status": "FAILED", "key": "key-a", "cached": false},
					{"label": "//b:b_test", "arch": "x86_64", "status": "PASSED", "key": "key-b", "key_run": "run-0", "cached": true}
				],
				"outputs": {"invocations": [{"id": "invocation-1", "command": "test", "url": "https://results.example/invocation-1"}]}
			}`,
		},
		"a health": {
			value:   Health{Arch: "x86_64", ExcludeTags: []string{"external"}, Probes: map[string]string{"arch=x86_64": "unreachable"}},
			literal: `{"arch": "x86_64", "exclude_tags": ["external"], "probes": {"arch=x86_64": "unreachable"}}`,
		},
		"a request": {
			value: Request{Run: "run-a", Repo: "owner/name", Staging: "01a28ee0-18e1-7a18-a035-eb9d57684edd", Push: 1,
				SHA: "1111111111111111111111111111111111111111", Base: "2222222222222222222222222222222222222222",
				Ref:  "automation/merge-bot-run/01a28ee0-18e1-7a18-a035-eb9d57684edd/1",
				Read: ReadAccess{Token: "token-one", Permissions: map[string]string{"contents": "read"}}},
			literal: `{
				"run": "run-a", "repo": "owner/name", "staging": "01a28ee0-18e1-7a18-a035-eb9d57684edd", "push": 1,
				"sha": "1111111111111111111111111111111111111111", "base": "2222222222222222222222222222222222222222",
				"ref": "automation/merge-bot-run/01a28ee0-18e1-7a18-a035-eb9d57684edd/1",
				"read": {"token": "token-one", "permissions": {"contents": "read"}}
			}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			data, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.literal), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("the JSON of %s is\n%s\nwant\n%s", name, data, tc.literal)
			}
			decoded := reflect.New(reflect.TypeOf(tc.value))
			if err := json.Unmarshal([]byte(tc.literal), decoded.Interface()); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(decoded.Elem().Interface(), tc.value) {
				t.Fatalf("the literal JSON of %s decodes to %+v, want %+v", name, decoded.Elem().Interface(), tc.value)
			}
		})
	}
}
