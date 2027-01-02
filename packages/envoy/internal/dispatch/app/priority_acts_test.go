//go:build testhooks

package app_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/priorities"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheActsOfAPriorityAreCalledWithTheirOwnTypes reads what a create, a change and a delete of one priority
// state, on a composed server, with the input and the output that the operation declares.
func TestTheActsOfAPriorityAreCalledWithTheirOwnTypes(t *testing.T) {
	t.Parallel()
	client, address := calledAs(t, "alice", apptest.New(t, apptest.WithDatabase(storetest.Open(t))).Mux)
	write := func(method, path, body string, status int) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), method, address+"/api/v2/priorities"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			t.Fatalf("%s /priorities%s answered %d, want %d", method, path, response.StatusCode, status)
		}
	}
	read := func(input priorities.ListActsInput) *priorities.ListActsAnswer {
		t.Helper()
		answer, err := apptest.Call(t.Context(), priorities.ListActs, client, address, input)
		if err != nil || answer.Status != http.StatusOK || len(answer.Output.Body.Items) != 1 {
			t.Fatalf("the acts of %+v answered %d %+v, %v, want 200 and one act", input, answer.Status, answer.Output, err)
		}
		return answer.Output
	}

	write(http.MethodPost, "", `{"id": "ship-it", "title": "Ship it"}`, http.StatusCreated)
	write(http.MethodPatch, "/ship-it", `{"title": "Ship it now"}`, http.StatusOK)
	newest := read(priorities.ListActsInput{ID: "ship-it", Limit: 1}).Body
	if act := newest.Items[0]; act.Field != "title" || act.Value != "Ship it now" || newest.Total < 2 {
		t.Errorf("the newest act is %+v of %d, want the new title, one of two or more", act, newest.Total)
	}
	last := read(priorities.ListActsInput{ID: "ship-it", Limit: 1, Offset: newest.Total - 1, Sort: "at"}).Body
	if last.Items[0].Value != "Ship it now" {
		t.Errorf("the last act from the oldest on is %+v, want the new title", last.Items[0])
	}

	write(http.MethodDelete, "/ship-it", "", http.StatusNoContent)
	if gone := read(priorities.ListActsInput{ID: "ship-it", Limit: 1}).Body.Items[0]; gone.Field != "state" || gone.Value != "gone" {
		t.Errorf("the newest act of the deleted priority is %+v, want its delete", gone)
	}
	_, err := apptest.Call(t.Context(), priorities.ListActs, client, address, priorities.ListActsInput{ID: "none"})
	if problem := (*routing.Problem)(nil); !errors.As(err, &problem) || problem.Code() != "PRIORITY_NOT_FOUND" {
		t.Errorf("the acts of no priority answered %v, want PRIORITY_NOT_FOUND", err)
	}
}
