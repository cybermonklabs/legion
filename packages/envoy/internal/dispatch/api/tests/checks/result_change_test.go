//go:build testhooks

package checks_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

// resultChange is one change as the address of its kind takes it, and as the result's own address does.
type resultChange struct {
	id, address string
	there, here map[string]any
}

func retractionOf(id, reason string) resultChange {
	return resultChange{id, "/state", map[string]any{"state": "retracted", "reason": reason}, map[string]any{"retracted": true, "reason": reason}}
}

func replacementBy(id, earlier, reason string) resultChange {
	body := apitest.SupersessionBody(earlier, reason)
	return resultChange{id, "/supersession", body, body}
}

// sendChange sends body as the person by, or as the session by where its name begins with ses-.
func sendChange(t *testing.T, handler http.Handler, by, method, path string, body map[string]any, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, method, "/api/v2/results/"+path, body, by)
	if strings.HasPrefix(by, "ses-") {
		body = maps.Clone(body)
		body["actor"] = map[string]any{"kind": "session", "id": by}
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request = httptest.NewRequest(method, "/api/v2/results/"+path, bytes.NewReader(encoded))
		request.Header.Set("Authorization", "Bearer agent-token")
		request.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// changedResult is the result in the body of response, without who hears of the write, which a read does not say.
func changedResult(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	result, err := contracts.WithoutMembers(bytes.TrimSpace(response.Body.Bytes()), "write_recipients")
	if err != nil {
		t.Fatalf("decode %s: %v", response.Body, err)
	}
	return string(result)
}

// TestAChangeOfAResultAnswersAsTheAddressOfItsKind sends each change once to the address of its kind and
// once to the result's own, each to a result of its own, and then repeats the second under its key.
func TestAChangeOfAResultAnswersAsTheAddressOfItsKind(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	handler := rig.rig.Handler
	record := func(check, verdict string) string {
		more := map[string]any{"run_branch": "main"}
		if verdict == "fail" {
			more["failed"] = 1
		}
		return apitest.RecordBranchResultAsPerson(t, handler, rig.issue, "bob", apitest.ResultBody(check, verdict, branchNewestC, more)).ID
	}
	ofSession := func() string {
		return apitest.RecordResultAsSession(t, handler, rig.issue, "ses-recorder", apitest.ResultBody("d9", "pass", branchNewestC, nil)).ID
	}
	const reason = "A clean environment confirmed the outcome."
	replacing := func(reason string) resultChange {
		earlier := record("c9", "fail")
		return replacementBy(record("c9", "pass"), earlier, reason)
	}
	for _, test := range []struct {
		name, by string
		taken    bool
		change   func() resultChange
	}{
		{"a person retracts", "alice", true, func() resultChange { return retractionOf(record("d9", "pass"), reason) }},
		{"the session that recorded it retracts", "ses-recorder", true, func() resultChange { return retractionOf(ofSession(), reason) }},
		{"another session retracts", "ses-other", false, func() resultChange { return retractionOf(ofSession(), reason) }},
		{"a retraction with a blank reason", "alice", false, func() resultChange { return retractionOf(record("d9", "pass"), "  ") }},
		{"a retraction of no result", "alice", false, func() resultChange { return retractionOf(uuid.NewString(), reason) }},
		{"a retraction of an id that is none", "alice", false, func() resultChange { return retractionOf("not-a-result", reason) }},
		{"a person who recorded neither replaces", "alice", true, func() resultChange { return replacing(reason) }},
		{"the person who recorded them replaces", "bob", false, func() resultChange { return replacing(reason) }},
		{"a session replaces", "ses-other", false, func() resultChange { return replacing(reason) }},
		{"a replacement with a blank reason", "alice", false, func() resultChange { return replacing("  ") }},
		{"a replacement of no result", "alice", false, func() resultChange { return replacementBy(record("c9", "pass"), uuid.NewString(), reason) }},
		{"a replacement by no result", "alice", false, func() resultChange { return replacementBy(uuid.NewString(), record("c9", "fail"), reason) }},
		{"a replacement of a later result", "alice", false, func() resultChange {
			earlier := record("c9", "fail")
			return replacementBy(earlier, record("c9", "pass"), reason)
		}},
		{"a replacement of another check's result", "alice", false, func() resultChange { return replacementBy(record("c9", "pass"), record("d9", "fail"), reason) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			first, second, key := test.change(), test.change(), uuid.NewString()
			there := sendChange(t, handler, test.by, http.MethodPut, first.id+first.address, first.there, key+"-there")
			here := sendChange(t, handler, test.by, http.MethodPatch, second.id, second.here, key)
			if taken := there.Code == http.StatusOK; taken != test.taken {
				t.Fatalf("the address of its kind answered %d %s, want it taken: %t", there.Code, there.Body, test.taken)
			}
			code := apitest.GateRefusalOf(there).Code
			if there.Code == http.StatusBadRequest {
				code = "INVALID_INPUT"
			}
			if here.Code != there.Code || apitest.GateRefusalOf(here).Code != code {
				t.Fatalf("the result's own address answered %d %s, and the address of its kind %d %s, want the code %q", here.Code, here.Body, there.Code, there.Body, code)
			}
			again := sendChange(t, handler, test.by, http.MethodPatch, second.id, second.here, key)
			if again.Code != here.Code || apitest.GateRefusalOf(again).Code != apitest.GateRefusalOf(here).Code {
				t.Errorf("the repeat answered %d %s, and the first %d %s", again.Code, again.Body, here.Code, here.Body)
			}
			if !test.taken {
				return
			}
			read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/results/"+second.id, nil, "alice")
			if want := changedResult(t, here); read.Code != http.StatusOK || changedResult(t, read) != want || changedResult(t, again) != want {
				t.Errorf("the change answered %s, its repeat %s and the read %d %s, want the one result", here.Body, again.Body, read.Code, read.Body)
			}
		})
	}

	hidden, older := record("c9", "pass"), record("c9", "fail")
	project, _, _ := strings.Cut(rig.issue, "-")
	apitest.SeedExec(t, rig.rig.Database, "the project made private", `update projects set visibility = 'private', owner = 'bob' where key = $1`, project)
	for _, change := range []resultChange{retractionOf(hidden, reason), replacementBy(older, hidden, reason)} {
		there := sendChange(t, handler, "carol", http.MethodPut, change.id+change.address, change.there, "")
		here := sendChange(t, handler, "carol", http.MethodPatch, change.id, change.here, "")
		if here.Code != http.StatusNotFound || here.Code != there.Code || apitest.GateRefusalOf(here).Code != apitest.GateRefusalOf(there).Code {
			t.Errorf("of a result that is not in the caller's list the result's own address answered %d %s, and %s %d %s, want 404 of both", here.Code, here.Body, change.address, there.Code, there.Body)
		}
	}
}

// TestAChangeOfAResultNamesOneChange: a request names a retraction or a replacement, and nothing takes a
// retraction back.
func TestAChangeOfAResultNamesOneChange(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	id := rig.Record(t, "c9", "tester", "pass", branchNewestC)
	both := apitest.SupersessionBody(uuid.NewString(), "A second run.")
	both["retracted"] = true
	for name, body := range map[string]map[string]any{
		"both": both, "neither": {"reason": "A second run."}, "a retraction taken back": {"retracted": false, "reason": "A second run."},
	} {
		response := sendChange(t, rig.rig.Handler, "alice", http.MethodPatch, id, body, "")
		if code := apitest.GateRefusalOf(response).Code; response.Code != http.StatusBadRequest || code != "INVALID_INPUT" {
			t.Errorf("%s: answered %d %s, want 400 INVALID_INPUT", name, response.Code, response.Body)
		}
	}
	if _, stands := apitest.StoredRetraction(t, rig.rig.Database, id); stands {
		t.Error("a refused change retracted the result")
	}
}

// TestARepeatedChangeNamesOnlyResultsInTheCallersList: what is kept under a key was the answer of its time.
func TestARepeatedChangeNamesOnlyResultsInTheCallersList(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	handler, database := rig.rig.Handler, rig.rig.Database
	const reason = "A clean environment confirmed the outcome."
	apitest.SeedExec(t, database, "another project", `insert into projects (key, name, default_assignee) values ('VAULT', 'Vault', 'alice')`)
	elsewhere := apitest.CreateIssue(t, handler, map[string]any{"project": "VAULT", "title": "Another issue", "spec": "A spec\n", "force": true}, "alice").Key
	record := func(verdict string, more map[string]any) string {
		return apitest.RecordBranchResultAsPerson(t, handler, rig.issue, "bob", apitest.ResultBody("c9", verdict, branchNewestC, more)).ID
	}
	earlier := record("fail", map[string]any{"run_branch": "main", "failed": 1})
	later := record("pass", map[string]any{"run_branch": "main"})
	replaced := sendChange(t, handler, "alice", http.MethodPatch, later, apitest.SupersessionBody(earlier, reason), "")
	apitest.RequireTaken(t, "replace the earlier result", replaced, http.StatusOK)

	retraction := map[string]any{"retracted": true, "reason": reason}
	keys := map[string]string{later: uuid.NewString(), earlier: uuid.NewString()}
	// A retracted result replaces nothing, so the earlier one is retracted while the later one stands.
	pairs := [][2]string{{earlier, later}, {later, earlier}}
	for _, pair := range pairs {
		changed, other := pair[0], pair[1]
		first := sendChange(t, handler, "alice", http.MethodPatch, changed, retraction, keys[changed])
		if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), other) {
			t.Fatalf("the retraction of %s answered %d %s, want it to name %s", changed, first.Code, first.Body, other)
		}
	}
	apitest.SeedExec(t, database, "the other project made private", `update projects set visibility = 'private', owner = 'stranger@example.com' where key = 'VAULT'`)
	for _, pair := range pairs {
		changed, other := pair[0], pair[1]
		apitest.SeedExec(t, database, "the other result recorded elsewhere", `update check_results set issue_key = case when id = $1 then $2 else check_issue_key end`, other, elsewhere)
		again := sendChange(t, handler, "alice", http.MethodPatch, changed, retraction, keys[changed])
		if again.Code != http.StatusOK || strings.Contains(again.Body.String(), other) || !strings.Contains(again.Body.String(), changed) {
			t.Errorf("the repeated retraction of %s answered %d %s, want the result without the name of %s", changed, again.Code, again.Body, other)
		}
	}
}
