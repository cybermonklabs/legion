//go:build testhooks

package sight_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

func TestTheIssueReadPassesTheDaemonsTaskLaunchClaimsThroughAndLeavesAnUnnamedListOut(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	project := apitest.BrokerTestProject
	issue := rig.Issue(t, project, "Native work", nil)
	const attempt = "209db86a-35ed-4f17-a283-25dc38cccd76"
	named := fmt.Sprintf(`,"taskLaunchClaims":[
		{"task":"tests/check","attempt":%q,"launch":2,"session":"native-session-2","claim":"second-test-claim"},
		{"task":"tests/check","attempt":%q,"launch":1,"session":"native-session-1","claim":"first-test-claim"}]`, attempt, attempt)
	var mu sync.Mutex
	claims := named
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/legion/v1/issues/"+issue+"/record" || r.URL.Query().Get("view") != report.RetainedWaitsView ||
			r.Header.Get("Authorization") != "Bearer test-only-reader" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		member := claims
		mu.Unlock()
		w.Header().Set(report.StateViewHeader, report.RetainedWaitsView)
		fmt.Fprintf(w, `{"key":%q,"waits":[
			{"id":"retained-wait","task":"default","kind":"step","position":1,"attempt":2,"claim":"retained-test-claim","waitingOn":"a build result","declaredAt":"2027-01-01T22:00:00Z","wakeAt":"2027-01-01T23:00:00Z"}
		]%s}`, issue, member)
	}))
	defer daemon.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, project), []byte("test-only-reader"), 0o600); err != nil {
		t.Fatal(err)
	}
	api.ServerDepsForTest(rig.Served).LegionStateReaders = legion.StateReaders{TokenDir: dir, URLs: map[string]string{project: daemon.URL}}
	apitest.NameLegionDaemon(t, rig.Handler, project, daemon.URL)
	path := "/api/v2/issues/" + issue + "?include=legion"
	read := func(what, member string) map[string]json.RawMessage {
		t.Helper()
		mu.Lock()
		claims = member
		mu.Unlock()
		response := rig.AsPerson(t, http.MethodGet, path, nil)
		apitest.RequireTaken(t, what, response, http.StatusOK)
		var members map[string]json.RawMessage
		if err := json.Unmarshal(apitest.LegionOfIssue(t, what, response.Body.Bytes()), &members); err != nil {
			t.Fatal(err)
		}
		if _, carried := members["retained_waits"]; !carried {
			t.Fatalf("%s: the legion read carries no retained_waits, so the daemon's view was not read: %v", what, members)
		}
		return members
	}
	claimsOf := func(what string, raw json.RawMessage) []legion.TaskLaunchClaim {
		t.Helper()
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		var got []legion.TaskLaunchClaim
		if err := decoder.Decode(&got); err != nil || got == nil {
			t.Fatalf("%s: task_launch_claims is %s, want a list of task, attempt, launch, session and claim (%v)", what, raw, err)
		}
		return got
	}

	members := read("a daemon that names two launch claims", named)
	want := []legion.TaskLaunchClaim{
		{Task: "tests/check", Attempt: attempt, Launch: 2, Session: "native-session-2", Claim: "second-test-claim"},
		{Task: "tests/check", Attempt: attempt, Launch: 1, Session: "native-session-1", Claim: "first-test-claim"},
	}
	if got := claimsOf("named", members["task_launch_claims"]); !slices.Equal(got, want) {
		t.Errorf("the issue read passed the launch claims %+v, want %+v", got, want)
	}
	members = read("a daemon that holds no launch of the issue", `,"taskLaunchClaims":[]`)
	if got := claimsOf("empty", members["task_launch_claims"]); len(got) != 0 {
		t.Errorf("the issue read of an empty list passed %+v, want an empty list", got)
	}
	members = read("a daemon before native-task-wait-read", "")
	if raw, carried := members["task_launch_claims"]; carried {
		t.Errorf("a daemon answer without taskLaunchClaims gave the issue read task_launch_claims %s, want no key: unknown is not empty", raw)
	}
}
