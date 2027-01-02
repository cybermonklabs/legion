//go:build testhooks

package issuestate_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A change of an issue and its old address store the same rows, hand the outbox the same envelopes and leave the same
// questions waiting for a web push. The order of a project's ranks is compared in the rows alone: the outbox announces it
// by itself, some time after the write that moved it.
func TestAChangeOfAnIssueStoresAndSendsWhatItsOldAddressDoes(t *testing.T) {
	t.Parallel()
	w := newIssuePatchWorld(t)
	outbox := &apitest.RecordingOutboxPublisher{}
	testserver.RunOutboxBeside(t, w.Deps, outbox)
	published := func(t *testing.T) int {
		t.Helper()
		testwait.UntilPolling(t, 10*time.Millisecond, "the outbox to publish each event", func() (int64, bool) {
			left := apitest.CountRows(t, w.Database, `select count(*) from event_delivery where published_at is null`)
			return left, left == 0
		})
		outbox.Mu.Lock()
		defer outbox.Mu.Unlock()
		return len(outbox.Items)
	}
	sends := func(t *testing.T, since int, key string) []string {
		t.Helper()
		until := published(t)
		outbox.Mu.Lock()
		defer outbox.Mu.Unlock()
		var sent []string
		for _, item := range outbox.Items[since:until] {
			if strings.Contains(item.Payload, `"`+key+`"`) && !strings.Contains(item.Topic, ".project.updated") {
				sent = append(sent, ofNoIssue(item.Topic+" "+item.Payload, key))
			}
		}
		slices.Sort(sent)
		return sent
	}
	waits := func(t *testing.T, key string) int {
		t.Helper()
		pairs, err := platform.WaitingPairs(t.Context(), w.Database.Pool, []string{apitest.BrokerTestPerson}, time.Now())
		if err != nil {
			t.Fatalf("read who waits for a web push: %v", err)
		}
		return len(slices.DeleteFunc(pairs, func(pair platform.WaitingPair) bool { return pair.IssueKey == nil || *pair.IssueKey != key }))
	}
	for _, write := range issuePatchCases() {
		t.Run(write.name, func(t *testing.T) {
			old, patched := w.issue(t, write), w.issue(t, write)
			before, since := ofNoIssue(w.stored(t, old), old), published(t)
			if waiting := [2]int{waits(t, old), waits(t, patched)}; write.asked != (waiting == [2]int{1, 1}) {
				t.Fatalf("premise: %v questions wait for a web push, want one on each issue: %t", waiting, write.asked)
			}
			oldBody, _ := write.body(apitest.ReadMarkedIssueState(t, w.Database, old).LastSeq)
			_, patchBody := write.body(apitest.ReadMarkedIssueState(t, w.Database, patched).LastSeq)

			apitest.WantStatus(t, "the write at the old address", w.sent(t, w.request(t, write.method, "/api/v2/issues/"+old+write.path, oldBody)), http.StatusOK)
			apitest.WantStatus(t, "the change", w.sent(t, w.request(t, http.MethodPatch, "/api/v2/issues/"+patched, patchBody)), http.StatusOK)

			want := ofNoIssue(w.stored(t, old), old)
			if want == before {
				t.Fatalf("the write at the old address stored nothing: %s", want)
			}
			if got := ofNoIssue(w.stored(t, patched), patched); got != want {
				t.Errorf("the change stored\n%s\nand the old address\n%s", got, want)
			}
			wantSent := sends(t, since, old)
			if len(wantSent) == 0 {
				t.Fatalf("the write at the old address sent nothing to Envoy")
			}
			if got := sends(t, since, patched); !slices.Equal(got, wantSent) {
				t.Errorf("the change sent\n%s\nand the old address\n%s", strings.Join(got, "\n"), strings.Join(wantSent, "\n"))
			}
			if got, want := waits(t, patched), waits(t, old); got != want || want != 0 {
				t.Errorf("after the change %d questions wait for a web push and after the old address %d, want none", got, want)
			}
		})
	}
}

type issuePatchCaller struct {
	name, session string
	request       func(t *testing.T, method, path string, body map[string]any) *http.Request
}

func (w *issuePatchWorld) callers(t *testing.T) []issuePatchCaller {
	t.Helper()
	person := func(login string) func(*testing.T, string, string, map[string]any) *http.Request {
		return func(t *testing.T, method, path string, body map[string]any) *http.Request {
			t.Helper()
			return apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), login)
		}
	}
	bearer := func(authorization string) func(*testing.T, string, string, map[string]any) *http.Request {
		return func(t *testing.T, method, path string, body map[string]any) *http.Request {
			t.Helper()
			return apitest.BrokerRequest(t, method, path, body, authorization, "")
		}
	}
	agent := func(token string) func(*testing.T, string, string, map[string]any) *http.Request {
		return func(t *testing.T, method, path string, body map[string]any) *http.Request {
			t.Helper()
			return w.Caller.Presenting(t, method, path, token, body)
		}
	}
	daemon := w.DaemonOf(t, apitest.PrivateTestProject)
	return []issuePatchCaller{
		{name: "a person of the project", request: person(apitest.BrokerTestPerson)},
		{name: "a person outside the project", request: person(apitest.UnlistedPerson)},
		{name: "an agent of the project", session: apitest.BrokerTestSession, request: agent(apitest.NamingToken)},
		{name: "an agent of another project", session: apitest.BrokerTestSession, request: agent(apitest.ScopedToken)},
		{name: "the project's daemon", session: "legion-daemon:" + apitest.PrivateTestProject,
			request: func(_ *testing.T, method, path string, body map[string]any) *http.Request {
				return daemon(method, path, body)
			}},
		{name: "the shared token", session: "session-of-the-shared-token", request: bearer("Bearer agent-token")},
		{name: "nobody", request: bearer("")},
	}
}

func answeredOfNoIssue(t *testing.T, response *httptest.ResponseRecorder, key string) map[string]any {
	t.Helper()
	var answer map[string]any
	if err := json.Unmarshal([]byte(ofNoIssue(response.Body.String(), key)), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", response.Body, err)
	}
	return answer
}

func (write issuePatchCase) atPatch(old map[string]any) map[string]any {
	switch write.chosen {
	case "state":
		want := maps.Clone(old["issue"].(map[string]any))
		for member, value := range old {
			if member != "issue" {
				want[member] = value
			}
		}
		others := []any{}
		changed, _ := old["changed"].([]any)
		for _, entry := range changed {
			if entry.(map[string]any)["key"] != "ISSUE" {
				others = append(others, entry)
			}
		}
		want["changed"] = others
		return want
	case "close":
		return map[string]any{"close": map[string]any{"request": old}}
	case "claim":
		want := maps.Clone(old)
		delete(want, "legion_managed_status")
		want["advice"] = map[string]any{"legion_managed_status": old["legion_managed_status"]}
		return want
	}
	return old
}

func lackedBy(got, want any, at string) []string {
	wanted, ok := want.(map[string]any)
	if !ok {
		if !reflect.DeepEqual(got, want) {
			return []string{fmt.Sprintf("%s is %v, want %v", at, got, want)}
		}
		return nil
	}
	held, _ := got.(map[string]any)
	var lacks []string
	for _, member := range slices.Sorted(maps.Keys(wanted)) {
		value, ok := held[member]
		if !ok {
			lacks = append(lacks, fmt.Sprintf("%s.%s is not there, want %v", at, member, wanted[member]))
			continue
		}
		lacks = append(lacks, lackedBy(value, wanted[member], at+"."+member)...)
	}
	return lacks
}

// Each write goes to PATCH and to its old address, on two like issues, as each kind of caller. Both take it or both
// refuse it with one code, both store the same, and PATCH answers all that the old address does.
func TestAChangeOfAnIssueAnswersEachCallerAsItsOldAddressDoes(t *testing.T) {
	t.Parallel()
	w := newIssuePatchWorld(t)
	callers := w.callers(t)
	for _, write := range issuePatchCases() {
		t.Run(write.name, func(t *testing.T) {
			taken, refused := 0, 0
			for _, caller := range callers {
				t.Run(caller.name, func(t *testing.T) {
					send := func(t *testing.T, issue, method, path string, body map[string]any) *httptest.ResponseRecorder {
						t.Helper()
						if caller.session != "" && write.chosen != "close" {
							body = apitest.WithFields(body, map[string]any{"actor": map[string]any{"kind": "session", "id": caller.session}})
						}
						return w.sent(t, caller.request(t, method, "/api/v2/issues/"+issue+path, body))
					}
					old, patched := w.issue(t, write), w.issue(t, write)
					oldBody, _ := write.body(apitest.ReadMarkedIssueState(t, w.Database, old).LastSeq)
					_, patchBody := write.body(apitest.ReadMarkedIssueState(t, w.Database, patched).LastSeq)
					before, after := send(t, old, write.method, write.path, oldBody), send(t, patched, http.MethodPatch, "", patchBody)

					if got, want := ofNoIssue(w.stored(t, patched), patched), ofNoIssue(w.stored(t, old), old); got != want {
						t.Errorf("the change stored\n%s\nand the old address\n%s", got, want)
					}
					if before.Code != http.StatusOK {
						refused++
						want, _ := testserver.RefusalOf(t, before)
						if got, _ := testserver.RefusalOf(t, after); after.Code != before.Code || got != want {
							t.Errorf("the change answered %d %s and the old address %d %s", after.Code, after.Body, before.Code, before.Body)
						}
						return
					}
					taken++
					apitest.WantStatus(t, "the change", after, http.StatusOK)
					got, want := answeredOfNoIssue(t, after, patched), write.atPatch(answeredOfNoIssue(t, before, old))
					for _, lacked := range lackedBy(got, want, "the answer") {
						t.Error(lacked)
					}
					for member := range got {
						if _, held := want[member]; !held && write.chosen != "close" && member != "changed" && member != "close" {
							t.Errorf("the answer adds %s: %v", member, got[member])
						}
					}
				})
			}
			if taken == 0 || refused == 0 {
				t.Errorf("premise: the old address took the write of %d callers and refused %d, want some of each", taken, refused)
			}
		})
	}
}
