//go:build testhooks

package issuelists_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func TestIssueListUnreadComparesTheCallersReadMark(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	asked := tour.Issue(t)
	project := tour.ProjectOf(t, asked)
	tour.Ask(t, asked)
	testserver.CreateProjectIssue(t, tour.Handler, project, "An issue without an ask", "")
	if mark := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v1/me/issues/"+asked.Key+"/state",
		map[string]int{"last_read_seq": 2147483647}, "alice"); mark.Code != http.StatusOK {
		t.Fatalf("mark issue read: %d %s", mark.Code, mark.Body.String())
	}
	path := "/api/v2/projects/" + project + "/issues?open_asks=true"
	for _, test := range []struct {
		login  string
		suffix string
		total  int
	}{{"alice", "", 1}, {"alice", "&unread=true", 0}, {"bob", "&unread=true", 1}} {
		response := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, path+test.suffix, nil, test.login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %s", path+test.suffix, test.login, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response)
		if answer.Total != test.total || len(answer.Items) != test.total {
			t.Errorf("%s as %s: got %d rows, total %d; want %d", path+test.suffix, test.login, len(answer.Items), answer.Total, test.total)
		}
		if test.total == 1 && len(answer.Items) == 1 && answer.Items[0].Key != asked.Key {
			t.Errorf("%s as %s: got %s, want %s", path+test.suffix, test.login, answer.Items[0].Key, asked.Key)
		}
	}
}

func TestIssueListOpenAsksKeepsIssuesWithAnOpenAsk(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	asked := tour.Issue(t)
	project := tour.ProjectOf(t, asked)
	tour.Ask(t, asked)
	testserver.CreateProjectIssue(t, tour.Handler, project, "An issue without an ask", "")
	response := apitest.DispatchRequest(t, tour.Handler, http.MethodGet,
		"/api/v2/projects/"+project+"/issues?open_asks=true", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list open asks: %d %s", response.Code, response.Body.String())
	}
	answer := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response)
	if answer.Total != 1 || len(answer.Items) != 1 || answer.Items[0].Key != asked.Key {
		t.Errorf("got %+v; want only %s", answer, asked.Key)
	}
}
