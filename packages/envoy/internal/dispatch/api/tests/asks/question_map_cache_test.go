//go:build testhooks

package asks_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// If this test fails because it is brittle, delete it.
func TestASourcesQuestionMapIsKeptByTheBrowserForAMinute(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "QMC", "A spec with a question", "# Spec\n\nA passage.")
	testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
	apitest.SeedExec(t, database, "a version declaring a question block", `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1::uuid, (select coalesce(max(number), 0) + 1 from artifact_versions where artifact_id = $1::uuid), $2)
	`, issue.PrimaryArtifactID, "# Spec\n\n:::ask{#q1}\nWhich way?\n:::\n")
	blockAsk := apitest.ChosenID("fa000001", 1)
	apitest.SeedExec(t, database, "the ask settled for the question block", `
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2, $3::jsonb, 'Which way?', $4::uuid, 'q1')
	`, blockAsk, issue.Key, apitest.IdPrefixAuthor, issue.PrimaryArtifactID)
	apitest.SeedAskOpenedEvent(t, database, issue.Key, blockAsk)
	comment := apitest.ChosenID("fc000001", 1)
	apitest.SeedExec(t, database, "a comment of the issue", `
		insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'A remark.')
	`, comment, issue.Key, apitest.IdPrefixAuthor)
	message := apitest.ChosenID("fd000001", 1)
	apitest.SeedExec(t, database, "a message of the issue", `
		insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'A note.')
	`, message, issue.Key, apitest.IdPrefixAuthor)

	for _, read := range []struct {
		kind, id, cacheControl string
		variesOnCookie         bool
	}{
		{"ask", blockAsk, "private, max-age=60", true},
		{"comment", comment, "private, max-age=60", true},
		{"message", message, "private, max-age=60", true},
		{"artifact", issue.PrimaryArtifactID, "", false},
	} {
		answer := apitest.DispatchRequest(t, handler, http.MethodGet,
			"/api/v1/references/questions?kind="+read.kind+"&id="+read.id, nil, "alice")
		if answer.Code != http.StatusOK {
			t.Fatalf("the question map of %s %s: status=%d body=%s, want 200", read.kind, read.id, answer.Code, answer.Body.String())
		}
		if got := answer.Header().Get("Cache-Control"); got != read.cacheControl {
			t.Errorf("the question map of %s %s: Cache-Control=%q, want %q", read.kind, read.id, got, read.cacheControl)
		}
		if got := variesOnCookie(answer.Header()); got != read.variesOnCookie {
			t.Errorf("the question map of %s %s: Vary=%q names Cookie=%v, want %v", read.kind, read.id, answer.Header().Values("Vary"), got, read.variesOnCookie)
		}
	}

	direct := apitest.ChosenID("fe000001", 1)
	apitest.SeedExec(t, database, "a direct message", `
		insert into messages (id, issue_key, author, body, target)
		values ($1::uuid, null, $2::jsonb, 'Where is the dashboard?', 'session:s1')
	`, direct, apitest.IdPrefixAuthor)
	refused := apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/references/questions?kind=message&id="+direct, nil, "alice")
	if refused.Code != http.StatusNotFound {
		t.Fatalf("the question map of a message on no document: status=%d body=%s, want 404", refused.Code, refused.Body.String())
	}
	if got := refused.Header().Get("Cache-Control"); got != "" {
		t.Errorf("the 404 of a message on no document: Cache-Control=%q, want none", got)
	}
	if variesOnCookie(refused.Header()) {
		t.Errorf("the 404 of a message on no document: Vary=%q names Cookie, want it not named", refused.Header().Values("Vary"))
	}
}

func variesOnCookie(header http.Header) bool {
	for _, line := range header.Values("Vary") {
		for field := range strings.SplitSeq(line, ",") {
			if strings.EqualFold(strings.TrimSpace(field), "Cookie") {
				return true
			}
		}
	}
	return false
}
