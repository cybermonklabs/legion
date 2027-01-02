//go:build testhooks

package sight_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const (
	scratchWitnessService = "staging-check-witness"
	scratchWitnessSession = "staging-check-witness-legion-delivery"
	scratchWitnessName    = "the staging-check witness's read-only token"
)

func scratchDeref(s *string) string {
	if s == nil {
		return "<null>"
	}
	return *s
}

func scratchAnswerText(r *httptest.ResponseRecorder) string {
	body := strings.TrimSpace(r.Body.String())
	if len(body) > 300 {
		body = body[:300] + "..."
	}
	return body
}

func scratchWitnessRig(t *testing.T) *testserver.PrivateDocumentRig {
	t.Helper()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	token := apitest.ReadOnlyToken(rig.Caller.Jkt)
	token.Service, token.Session = scratchWitnessService, scratchWitnessSession
	rig.Broker.Says(scratchWitnessName, token)
	t.Logf("token: the stub broker introspects the witness's token as active=%t service=%s session=%s project_scope=%s scope=%s person=%q projects=%v client=%s",
		token.Active, token.Service, token.Session, token.ProjectScope, token.Scope, token.Person, token.Projects, token.ClientID)
	t.Logf("rig: public project %s issue %s document %s; private project %s issue %s document %s",
		rig.Public.Project, rig.Public.Issue, rig.Public.Document, rig.Private.Project, rig.Private.Issue, rig.Private.Document)
	return rig
}

func scratchWritten(t *testing.T, rig *testserver.PrivateDocumentRig) string {
	t.Helper()
	var extra string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select 'projects ' || (select count(*) from projects)
		    || '; artifacts ' || (select count(*) from artifacts)
		    || '; comments ' || (select count(*) from comments)
		    || '; project_rank_orders ' || (select count(*) from project_rank_orders)
		    || '; delivery_rank_project_revisions ' || (select count(*) from delivery_rank_project_revisions)
		    || '; delivery_rank_issue_revisions ' || (select count(*) from delivery_rank_issue_revisions)
	`).Scan(&extra); err != nil {
		t.Fatalf("count the rows a write could add: %v", err)
	}
	return rig.Written(t, rig.Public.Issue, rig.Private.Issue) + "; " + extra
}

func scratchRows(t *testing.T, rig *testserver.PrivateDocumentRig) map[string]bool {
	t.Helper()
	rows, err := rig.Database.Pool.Query(context.Background(), `
		select 'asks ' || row_to_json(a)::text from asks a
		union all select 'events ' || row_to_json(e)::text from events e`)
	if err != nil {
		t.Fatalf("read the asks and events: %v", err)
	}
	defer rows.Close()
	held := map[string]bool{}
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("read a row: %v", err)
		}
		held[row] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the asks and events: %v", err)
	}
	return held
}

func TestScratchWitnessMeIsAReadOnlyAgentWithNoProject(t *testing.T) {
	t.Parallel()
	rig := scratchWitnessRig(t)
	me := rig.Send(t, scratchWitnessName, http.MethodGet, "/api/v2/me", nil)
	t.Logf("me: GET /api/v2/me -> %d %s", me.Code, scratchAnswerText(me))
	if me.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/me = %d %s, want 200", me.Code, scratchAnswerText(me))
	}
	answer := apitest.DecodeBody[apitest.MeAnswer](t, me)
	if answer.Kind != "agent" || answer.Person != nil || answer.Project != nil || scratchDeref(answer.ProjectScope) != "none" ||
		scratchDeref(answer.Session) != scratchWitnessSession || scratchDeref(answer.Service) != scratchWitnessService || !slices.Equal(answer.Scopes, []string{"read"}) {
		t.Errorf("GET /api/v2/me = %+v (kind %s, person %s, project %s, project_scope %s, session %s, service %s, scopes %v), want kind agent, person null, project null, project_scope none, session %s, service %s, scopes [read]",
			answer, answer.Kind, scratchDeref(answer.Person), scratchDeref(answer.Project), scratchDeref(answer.ProjectScope), scratchDeref(answer.Session), scratchDeref(answer.Service), answer.Scopes,
			scratchWitnessSession, scratchWitnessService)
	}
}

func TestScratchWitnessReadsPublicAndNotPrivate(t *testing.T) {
	t.Parallel()
	rig := scratchWitnessRig(t)
	reads := func(issue, document string) []string {
		return []string{
			"/api/v1/issues/" + issue + "/events",
			"/api/v2/issues/" + issue,
			"/api/v1/artifacts/" + document,
			"/api/v2/artifacts/" + document,
		}
	}
	for _, path := range reads(rig.Public.Issue, rig.Public.Document) {
		got := rig.Send(t, scratchWitnessName, http.MethodGet, path, nil)
		t.Logf("read public: GET %s -> %d (%d bytes)", path, got.Code, got.Body.Len())
		if got.Code != http.StatusOK {
			t.Errorf("GET %s (public project) = %d %s, want 200", path, got.Code, scratchAnswerText(got))
		}
	}
	private, missing := reads(rig.Private.Issue, rig.Private.Document), reads(apitest.MissingIssue, apitest.MissingDocument)
	for i, path := range private {
		got := rig.Send(t, scratchWitnessName, http.MethodGet, path, nil)
		absent := rig.Send(t, scratchWitnessName, http.MethodGet, missing[i], nil)
		t.Logf("read private: GET %s -> %d %s; the same read of a target that does not exist (%s) -> %d %s",
			path, got.Code, apitest.GateRefusalOf(got).Code, missing[i], absent.Code, apitest.GateRefusalOf(absent).Code)
		if got.Code != http.StatusNotFound {
			t.Errorf("GET %s (private project the token does not list) = %d %s, want 404", path, got.Code, scratchAnswerText(got))
		}
		if got.Code != absent.Code || apitest.GateRefusalOf(got).Code != apitest.GateRefusalOf(absent).Code {
			t.Errorf("GET %s answers %d %s and a missing target %d %s, want the same answer", path, got.Code, apitest.GateRefusalOf(got).Code, absent.Code, apitest.GateRefusalOf(absent).Code)
		}
	}
	for _, path := range []string{"/api/v1/issues/" + rig.Public.Issue + "/events", "/api/v1/artifacts/" + rig.Public.Document, "/api/v2/issues/" + rig.Public.Issue, "/api/v2/artifacts/" + rig.Public.Document} {
		got := rig.Serve(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""))
		t.Logf("control: GET %s with no credential -> %d %s", path, got.Code, apitest.GateRefusalOf(got).Code)
		if got.Code != http.StatusUnauthorized || apitest.GateRefusalOf(got).Code != "NO_IDENTITY" {
			t.Errorf("GET %s with no credential = %d %s, want 401 NO_IDENTITY", path, got.Code, scratchAnswerText(got))
		}
	}
}

func TestScratchWitnessEveryWriteIsReadOnlyRefused(t *testing.T) {
	t.Parallel()
	rig := scratchWitnessRig(t)
	pub, priv := rig.Public, rig.Private
	comment := map[string]any{"body": "A note by the witness."}
	artifact := map[string]any{"name": "witness.md", "content": "# Witness\n"}
	ask := map[string]any{"question": "Does the witness write?", "options": []map[string]any{{"label": "No"}}}
	rank := map[string]any{"returned": []string{}, "starting": []string{pub.Issue}}
	writes := []struct {
		class, method, path string
		body                any
	}{
		{"comment", http.MethodPost, "/api/v2/issues/" + pub.Issue + "/comments", comment},
		{"comment", http.MethodPost, "/api/v1/issues/" + pub.Issue + "/comments", comment},
		{"comment", http.MethodPost, "/api/v1/artifacts/" + pub.Document + "/comments", comment},
		{"comment", http.MethodPost, "/api/v2/artifacts/" + pub.Document + "/comments", comment},
		{"issue create", http.MethodPost, "/api/v2/issues", map[string]any{"project": pub.Project, "title": "Filed by the witness", "force": true}},
		{"issue create", http.MethodPost, "/api/v1/issues", map[string]any{"project": pub.Project, "title": "Filed by the witness", "force": true}},
		{"issue update", http.MethodPatch, "/api/v2/issues/" + pub.Issue, map[string]any{"title": "Retitled by the witness"}},
		{"issue update", http.MethodPatch, "/api/v1/issues/" + pub.Issue, map[string]any{"title": "Retitled by the witness"}},
		{"artifact create", http.MethodPost, "/api/v2/issues/" + pub.Issue + "/artifacts", artifact},
		{"artifact create", http.MethodPost, "/api/v1/issues/" + pub.Issue + "/artifacts", artifact},
		{"artifact create", http.MethodPost, "/api/v2/projects/" + pub.Project + "/artifacts", artifact},
		{"artifact create", http.MethodPost, "/api/v1/projects/" + pub.Project + "/artifacts", artifact},
		{"artifact update", http.MethodPatch, "/api/v1/artifacts/" + pub.Document, map[string]any{"content": "# Rewritten by the witness\n"}},
		{"artifact update", http.MethodPatch, "/api/v2/artifacts/" + pub.Document, map[string]any{"content": "# Rewritten by the witness\n"}},
		{"artifact delete", http.MethodDelete, "/api/v1/artifacts/" + pub.Document, nil},
		{"artifact delete", http.MethodDelete, "/api/v2/artifacts/" + pub.Document, nil},
		{"project create", http.MethodPost, "/api/v2/projects", map[string]any{"key": "WIT", "name": "Witness"}},
		{"project create", http.MethodPost, "/api/v1/projects", map[string]any{"key": "WIT", "name": "Witness"}},
		{"ask", http.MethodPost, "/api/v2/issues/" + pub.Issue + "/asks", ask},
		{"ask", http.MethodPost, "/api/v1/issues/" + pub.Issue + "/asks", ask},
		{"ask", http.MethodPost, "/api/v1/artifacts/" + pub.Document + "/asks", ask},
		{"ask", http.MethodPost, "/api/v2/artifacts/" + pub.Document + "/asks", ask},
		{"ask answer", http.MethodPost, "/api/v1/asks/00000000-0000-4000-8000-000000000001/answer", map[string]any{"option": "No"}},
		{"delivery-rank", http.MethodPost, "/api/v2/projects/" + pub.Project + "/delivery-rank", rank},
		{"delivery-rank", http.MethodPost, "/api/v1/projects/" + pub.Project + "/delivery-rank", rank},
		{"delivery-rank", http.MethodPost, "/api/v2/delivery-rank", map[string]any{"project": pub.Project, "returned": []string{}, "starting": []string{pub.Issue}}},
		{"delivery-rank", http.MethodPost, "/api/v1/delivery-rank", map[string]any{"project": pub.Project, "returned": []string{}, "starting": []string{pub.Issue}}},
		{"comment (private target)", http.MethodPost, "/api/v2/issues/" + priv.Issue + "/comments", comment},
		{"issue update (private target)", http.MethodPatch, "/api/v2/issues/" + priv.Issue, map[string]any{"title": "Retitled by the witness"}},
		{"artifact update (private target)", http.MethodPatch, "/api/v2/artifacts/" + priv.Document, map[string]any{"content": "# Rewritten by the witness\n"}},
		{"delivery-rank (private target)", http.MethodPost, "/api/v2/projects/" + priv.Project + "/delivery-rank", map[string]any{"returned": []string{}, "starting": []string{priv.Issue}}},
	}
	before := scratchWritten(t, rig)
	heldBefore := scratchRows(t, rig)
	t.Logf("rows before the writes: %s; %d asks and events", before, len(heldBefore))
	for _, write := range writes {
		got := rig.Send(t, scratchWitnessName, write.method, write.path, write.body)
		code := apitest.GateRefusalOf(got).Code
		t.Logf("write %s: %s %s -> %d %s", write.class, write.method, write.path, got.Code, code)
		if got.Code != http.StatusForbidden || code != "READ_ONLY_TOKEN" {
			t.Errorf("%s %s (%s) = %d %s, want 403 READ_ONLY_TOKEN", write.method, write.path, write.class, got.Code, scratchAnswerText(got))
		}
	}
	after := scratchWritten(t, rig)
	t.Logf("rows after the writes: %s", after)
	if after != before {
		t.Errorf("the refused writes changed the rows from %s to %s, want nothing written", before, after)
	}
	for row := range scratchRows(t, rig) {
		if heldBefore[row] {
			continue
		}
		t.Logf("ask or event added while the writes ran: %s", row)
		if strings.Contains(row, scratchWitnessSession) || strings.Contains(row, scratchWitnessService) {
			t.Errorf("a row added while the witness's writes ran names the witness: %s", row)
		}
	}
}
