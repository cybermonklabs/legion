//go:build testhooks

package conversations_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAMessageOrARoleHolderOfAHiddenIssueAnswersAsOfAMissingOne(t *testing.T) {
	t.Parallel()
	const (
		outsider    = "bob"
		otherDaemon = "a-daemon-token-of-the-public-project"
		ownDaemon   = "a-daemon-token-of-the-private-project"
	)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	rig.Broker.Says(otherDaemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))
	rig.Broker.Says(ownDaemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject))
	issue := rig.Issue(t, apitest.PrivateTestProject, "An issue that takes messages and role holders", nil)

	type target struct{ project, issue string }
	hidden, missing := target{apitest.PrivateTestProject, issue}, target{apitest.MissingProject, apitest.MissingIssue}
	type caller struct {
		name string
		send func(method, path string, to target, body map[string]any) *httptest.ResponseRecorder
	}
	withToken := func(name, token string) caller {
		return caller{name, func(method, path string, _ target, body map[string]any) *httptest.ResponseRecorder {
			return rig.Send(t, token, method, path, body)
		}}
	}
	person := caller{"a person", func(method, path string, _ target, body map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, method, path, body, outsider)
	}}
	sharedToken := caller{"the shared agent token", func(method, path string, to target, body map[string]any) *httptest.ResponseRecorder {
		body = maps.Clone(body)
		body["actor"] = apitest.DaemonSessionOf(to.project)
		return apitest.BearerRequest(t, rig.Handler, method, path, body)
	}}
	agent, daemon := withToken("another project's agent", apitest.ScopedToken), withToken("another project's daemon", otherDaemon)

	type write struct {
		method, route string
		body          map[string]any
		status        int
		takes         []caller
	}
	holders := func(sessions ...string) map[string]any {
		held := []map[string]any{}
		for _, session := range sessions {
			held = append(held, map[string]any{"role": "tester", "session": session})
		}
		return map[string]any{"holders": held}
	}
	var writes []write
	for _, version := range []string{"v1", "v2"} {
		writes = append(writes, write{http.MethodPost, "/api/" + version + "/issues/{key}/messages", nil, http.StatusCreated,
			[]caller{person, agent}})
	}
	for _, route := range []string{"/api/v1/issues/{key}/role-holders", "/api/v2/issues/{key}/role-holder-set", "/api/v2/issues/{key}/role-holder-session-set"} {
		for _, body := range []map[string]any{holders(), holders("another-tester"), holders("the-stored-tester")} {
			writes = append(writes, write{http.MethodPut, route, body, http.StatusOK, []caller{sharedToken, daemon}})
		}
	}
	remarks := 0
	send := func(from caller, each write, to target) *httptest.ResponseRecorder {
		body := each.body
		if each.method == http.MethodPost {
			remarks++
			body = map[string]any{"body": fmt.Sprintf("Remark %d.", remarks)}
		}
		return from.send(each.method, strings.Replace(each.route, "{key}", to.issue, 1), to, body)
	}
	for _, each := range writes {
		for _, from := range each.takes {
			apitest.RequireTaken(t, "while everything is public, "+each.route+" by "+from.name, send(from, each, hidden), each.status)
		}
	}
	rig.MakePrivate(t)

	stored := func() string {
		t.Helper()
		var rows string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select concat_ws(', ',
				'messages ' || (select count(*) from messages),
				'deliveries ' || (select count(*) from message_deliveries),
				'events ' || (select count(*) from events where issue_key = $1),
				'holders ' || (select coalesce(string_agg(role || ' ' || session || ' ' || recorded_at, ' ' order by role), '') from issue_role_holders where issue_key = $1),
				'holders by session ' || (select coalesce(string_agg(role || ' ' || session || ' ' || recorded_at || ' ' || daemon_proven, ' ' order by session), '')
					from issue_role_session_holders where issue_key = $1))
		`, issue).Scan(&rows); err != nil {
			t.Fatalf("read what the writes could change: %v", err)
		}
		return rows
	}
	before := stored()
	if !strings.Contains(before, "the-stored-tester") {
		t.Fatalf("the issue holds %s, want the tester stored while everything was public", before)
	}
	for _, each := range writes {
		for _, from := range []caller{person, agent, daemon, sharedToken} {
			refused, absent := send(from, each, hidden), send(from, each, missing)
			want := strings.ReplaceAll(strings.ReplaceAll(absent.Body.String(), missing.issue, hidden.issue), missing.project, hidden.project)
			if refused.Code < http.StatusBadRequest || refused.Code != absent.Code || refused.Body.String() != want {
				t.Errorf("%s %v by %s answers %d %s for the hidden issue, and %d %s for a missing one, want one refusal",
					each.route, each.body, from.name, refused.Code, refused.Body, absent.Code, absent.Body)
			}
			if after := stored(); after != before {
				t.Fatalf("%s %v by %s changed %s to %s, want nothing written", each.route, each.body, from.name, before, after)
			}
		}
	}
	for _, each := range writes {
		insider := withToken("the project's own daemon", ownDaemon)
		if each.method == http.MethodPost {
			insider = withToken("the project's own agent", apitest.NamingToken)
		}
		apitest.RequireTaken(t, "with a private project, "+each.route+" by "+insider.name, send(insider, each, hidden), each.status)
	}
}
