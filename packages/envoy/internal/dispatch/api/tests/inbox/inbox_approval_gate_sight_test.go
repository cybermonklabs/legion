//go:build testhooks

package inbox_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func gatesByIssue(t *testing.T, response *httptest.ResponseRecorder, target string) map[string][]json.RawMessage {
	t.Helper()
	var rows []apitest.GateReadRow
	if strings.HasPrefix(target, "/api/v2/me/inbox") {
		apitest.RequireGateStatus(t, response, http.StatusOK)
		for _, entry := range apitest.DecodeBody[struct {
			Items []struct {
				Ask    *apitest.GateReadRow `json:"ask"`
				Thread *apitest.GateReadRow `json:"thread"`
			} `json:"items"`
		}](t, response).Items {
			for _, row := range []*apitest.GateReadRow{entry.Ask, entry.Thread} {
				if row != nil {
					rows = append(rows, *row)
				}
			}
		}
	} else {
		rows = apitest.GateRows(t, response, target)
	}
	gates := map[string][]json.RawMessage{}
	for _, row := range rows {
		if row.Issue != nil {
			gates[row.Issue.Key] = append(gates[row.Issue.Key], row.Gate)
		}
	}
	return gates
}

func TestNoInboxReadsApprovalGateNamesASessionOfAProjectItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	private := apitest.PrivateTestProject
	foreign := model.Actor{Kind: "session", ID: "a-session-of-the-private-project", Project: &private, Proven: true}
	reviewed := seedGateIssue(t, rig.Handler, gateSeed{project: apitest.BrokerTestProject, spec: "draft"}, "A spec that a private project's session reviewed").issue
	apitest.SeedExec(t, rig.Database, "a review by the private project's session", `
		insert into artifact_reviews (artifact_id, version, state, actor, reason) values ($1, 1, 'changes_requested', $2::jsonb, 'Name the rollback path.')
	`, reviewed.PrimaryArtifactID, foreign)
	requested := seedGateIssue(t, rig.Handler, gateSeed{project: apitest.BrokerTestProject, spec: "awaiting"}, "A spec that a private project's session sent for approval").issue
	apitest.SeedExec(t, rig.Database, "a request by the private project's session", `update asks set author = $2::jsonb where issue_key = $1 and kind = 'approval'`, requested.Key, foreign)
	var threads []string
	for _, key := range []string{reviewed.Key, requested.Key} {
		thread := seedGateReply(t, rig.Handler, key, "comment")
		apitest.CreateThreadComment(t, rig.Handler, key, map[string]any{"body": "Shipping.", "reply_to": thread}, "alice")
		threads = append(threads, inbox.InboxDismissReplyPrefixForTest+thread)
	}
	rig.MakePrivate(t)
	cut := apitest.DatabaseCut(t, rig.Database)

	reviewer := func(line displaymodel.ApprovalGateLine) *model.Actor { return line.Approval.By }
	requester := func(line displaymodel.ApprovalGateLine) *model.Actor { return line.Approval.RequestedBy }
	present := map[string]func(displaymodel.ApprovalGateLine) *model.Actor{reviewed.Key: reviewer, requested.Key: requester}
	past := map[string]func(displaymodel.ApprovalGateLine) *model.Actor{reviewed.Key: reviewer}
	readers := []struct {
		login string
		want  model.Actor
	}{
		{apitest.BrokerTestPerson, foreign},
		{"bob", model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}},
	}
	read := func(target string, rows int, named map[string]func(displaymodel.ApprovalGateLine) *model.Actor) {
		t.Helper()
		for _, reader := range readers {
			gates := gatesByIssue(t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, reader.login), target)
			for key, actor := range named {
				if len(gates[key]) != rows {
					t.Fatalf("GET %s as %s answers %d rows of %s, want %d", target, reader.login, len(gates[key]), key, rows)
				}
				for _, gate := range gates[key] {
					var lines []displaymodel.ApprovalGateLine
					if err := json.Unmarshal(gate, &lines); err != nil || len(lines) != 1 || lines[0].Approval == nil {
						t.Fatalf("GET %s as %s: the gate of %s = %s, want one line with an approval (%v)", target, reader.login, key, gate, err)
					}
					if got := actor(lines[0]); got == nil || !reflect.DeepEqual(*got, reader.want) {
						t.Errorf("GET %s as %s: the gate of %s names %+v, want %+v", target, reader.login, key, got, reader.want)
					}
					if reader.want.ID != foreign.ID && bytes.Contains(gate, []byte(foreign.ID)) {
						t.Errorf("GET %s as %s: the gate of %s names the private project's session: %s", target, reader.login, key, gate)
					}
				}
			}
		}
	}
	read("/api/v1/inbox", 1, present)
	read("/api/v1/me/replies?state=inbox", 1, present)
	read("/api/v2/me/threads?state=inbox", 1, present)
	read("/api/v2/me/inbox?waiting_on=anyone", 2, present)
	read(testserver.WithAsOf(t, "/api/v1/inbox", cut), 1, past)
	read(testserver.WithAsOf(t, "/api/v2/me/inbox?waiting_on=anyone", cut), 1, past)
	for _, reader := range readers {
		if got := testserver.DismissRows(t, rig.Handler, rig.Database, reader.login, threads...); got != len(threads) {
			t.Fatalf("%s dismissed %d threads, want %d", reader.login, got, len(threads))
		}
	}
	read("/api/v1/me/replies?state=dismissed", 1, present)
	read("/api/v2/me/threads?state=dismissed", 1, present)
}
