//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	keptProblemPath = "/api/v2/test/a/writes"
	problemTypeBase = "https://cybermonklabs.github.io/legion/dispatch/reference/problems/#"
)

type keptAnswer struct {
	response []byte
	headers  http.Header
}

func keptAnswerOf(t *testing.T, database *store.Store, key string) keptAnswer {
	t.Helper()
	var kept keptAnswer
	if err := database.Pool.QueryRow(t.Context(), `
		select response, headers from request_keys where login = 'alice' and idempotency_key = $1`, key).Scan(&kept.response, &kept.headers); err != nil {
		t.Fatalf("read the kept answer of %s: %v", key, err)
	}
	return kept
}

func requireNoPrivateHeader(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	for name, values := range response.Header() {
		if strings.Contains(name, " ") || strings.Contains(strings.Join(values, " "), core.StoredSuccessorValueForTest) {
			t.Errorf("the answer carries the kept answer's private header %q: %q", name, values)
		}
	}
}

// A keyed write keeps a problem as the plain refusal it extends, byte for byte, beside a private
// header that holds the problem's name and title, and a repeat answers the problem's own bytes.
func TestAKeptProblemIsStoredPlainAndRepeatedExactly(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	for _, row := range []struct {
		name, title string
		code        apicode.Code
		status      int
		callStatus  int
	}{
		{"ISSUE_CYCLE", "Conflict", apicode.ParentCycle, http.StatusConflict, 0},
		{"INTERNAL", "Conflict", apicode.Relayed("INTERNAL", http.StatusConflict), http.StatusConflict, 0},
		{"ANSWER_NOT_KEPT", "Answer Not Kept", apicode.AnswerNotKept, http.StatusCreated, http.StatusCreated},
	} {
		plain := `{"changed":[{"n":1e+02,"text":"\u003c"}],"error":"own m \u003c","code":"` + row.name + `"}` + "\n"
		problem := `{"type":"` + problemTypeBase + strings.ToLower(row.name) + `","title":"` + row.title + `","status":` + strconv.Itoa(row.status) +
			`,"detail":"own m \u003c",` + plain[1:]
		runs := 0
		writes := rig.V2Writes(func(w http.ResponseWriter, r *http.Request) {
			runs++
			apirefusal.WriteBody(w, r, apirefusal.V2Problem, row.code, row.callStatus, func(name string) any {
				return struct {
					Changed json.RawMessage `json:"changed"`
					Error   string          `json:"error"`
					Code    string          `json:"code"`
				}{json.RawMessage(`[{"n":1e+02,"text":"\u003c"}]`), "own m <", name}
			})
		})
		first := apitest.KeyedRequest(t, writes, http.MethodPost, keptProblemPath, nil, "alice", row.name)
		repeat := apitest.KeyedRequest(t, writes, http.MethodPost, keptProblemPath, nil, "alice", row.name)
		for label, response := range map[string]*httptest.ResponseRecorder{"first": first, "repeat": repeat} {
			if response.Code != row.status || response.Body.String() != problem || response.Header().Get("Content-Type") != apirefusal.ProblemContentType {
				t.Errorf("%s: the %s answer is %d %s %s, want %d %s", row.name, label, response.Code, response.Header().Get("Content-Type"), response.Body, row.status, problem)
			}
			requireNoPrivateHeader(t, response)
		}
		if runs != 1 || apitest.Replayed(first) || !apitest.Replayed(repeat) {
			t.Errorf("%s: the write ran %d times, want the repeat answered from its key", row.name, runs)
		}
		kept := keptAnswerOf(t, rig.Database, row.name)
		if string(kept.response) != plain || kept.headers.Get("Content-Type") != "application/json" ||
			!slices.Equal(kept.headers[requestkit.StoredProblemRepresentationForTest], []string{row.name, row.title}) {
			t.Errorf("%s: the key keeps %v %s, want the plain refusal %s and the problem's name and title", row.name, kept.headers, kept.response, plain)
		}
	}
}

// A kept problem whose private header or plain refusal is malformed is a fault of the store: the
// repeat answers 500 INTERNAL, never a guess at the problem.
func TestAMalformedKeptProblemAnswersInternal(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	writes := rig.V2Writes(func(w http.ResponseWriter, r *http.Request) {
		apirefusal.Write(w, r, apirefusal.V2Problem, apicode.IssueChanged, "m")
	})
	marker := []string{"ISSUE_CHANGED", "Conflict"}
	for _, row := range []struct {
		name   string
		marker []string
		body   string
	}{
		{"an empty header", []string{}, `{"code":"ISSUE_CHANGED","error":"m"}`},
		{"no title", []string{"ISSUE_CHANGED"}, `{"code":"ISSUE_CHANGED","error":"m"}`},
		{"a third value", []string{"ISSUE_CHANGED", "Conflict", "extra"}, `{"code":"ISSUE_CHANGED","error":"m"}`},
		{"a name that is no code", []string{"not a code", "Conflict"}, `{"code":"ISSUE_CHANGED","error":"m"}`},
		{"no error", marker, `{"code":"ISSUE_CHANGED"}`},
		{"an error that is no string", marker, `{"code":"ISSUE_CHANGED","error":null}`},
		{"another code", marker, `{"code":"FOREIGN_CHILD_OPEN","error":"m"}`},
		{"two errors", marker, `{"code":"ISSUE_CHANGED","error":"m","error":"n"}`},
		{"a member of the problem", marker, `{"code":"ISSUE_CHANGED","error":"m","detail":"n"}`},
		{"no JSON", marker, `{"code":"ISSUE_CHANGED","error":`},
	} {
		key := strings.ReplaceAll(row.name, " ", "-")
		if first := apitest.KeyedRequest(t, writes, http.MethodPost, keptProblemPath, nil, "alice", key); first.Code != http.StatusConflict {
			t.Fatalf("%s: the first answer is %d %s, want 409", row.name, first.Code, first.Body)
		}
		headers := http.Header{"Content-Type": {"application/json"}, requestkit.StoredProblemRepresentationForTest: row.marker, core.StoredOwnRefusalForTest: {}}
		if _, err := rig.Database.Pool.Exec(t.Context(), `
			update request_keys set headers = $1, response = $2 where login = 'alice' and idempotency_key = $3`, headers, []byte(row.body), key); err != nil {
			t.Fatal(err)
		}
		repeat := apitest.KeyedRequest(t, writes, http.MethodPost, keptProblemPath, nil, "alice", key)
		if repeat.Code != http.StatusInternalServerError || apitest.RefusalCode(repeat.Body.Bytes()) != "INTERNAL" {
			t.Errorf("%s: the repeat answers %d %s, want 500 INTERNAL", row.name, repeat.Code, repeat.Body)
		}
		requireNoPrivateHeader(t, repeat)
	}
}

// The bound of a kept answer counts the bytes the client received, so a problem past it is not
// kept although its plain refusal would fit.
func TestAKeptProblemsBoundCountsTheProblem(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	const head = `{"type":"` + problemTypeBase + `answer_not_kept","title":"Answer Not Kept","status":201,"detail":"m","code":"ANSWER_NOT_KEPT","error":"m","padding":"`
	const end = "\"}\n"
	for _, row := range []struct {
		name string
		past int
	}{{"at-the-bound", 0}, {"past-the-bound", 1}} {
		padding := strings.Repeat("x", core.KeyedAnswerKeptForTest-len(head)-len(end)+row.past)
		problem := head + padding + end
		writes := rig.V2Writes(func(w http.ResponseWriter, r *http.Request) {
			apirefusal.WriteBody(w, r, apirefusal.V2Problem, apicode.AnswerNotKept, http.StatusCreated, func(name string) any {
				return struct {
					Code    string `json:"code"`
					Error   string `json:"error"`
					Padding string `json:"padding"`
				}{name, "m", padding}
			})
		})
		first := apitest.KeyedRequest(t, writes, http.MethodPost, keptProblemPath, nil, "alice", row.name)
		repeat := apitest.KeyedRequest(t, writes, http.MethodPost, keptProblemPath, nil, "alice", row.name)
		if first.Code != http.StatusCreated || first.Body.String() != problem || repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) {
			t.Fatalf("%s: answered %d with %d bytes, then %d, want 201 with %d and its repeat", row.name, first.Code, first.Body.Len(), repeat.Code, len(problem))
		}
		kept := keptAnswerOf(t, rig.Database, row.name).response
		switch {
		case row.past == 0 && (kept == nil || repeat.Body.String() != problem):
			t.Errorf("%s: the key keeps %d bytes and repeats %d, want the problem repeated", row.name, len(kept), repeat.Body.Len())
		case row.past > 0 && (kept != nil || apitest.RefusalCode(repeat.Body.Bytes()) != "ANSWER_NOT_KEPT" || repeat.Body.String() == problem):
			t.Errorf("%s: the key keeps %d bytes and repeats %.200s, want the answer not kept", row.name, len(kept), repeat.Body)
		}
	}
}
