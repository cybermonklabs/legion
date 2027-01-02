//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestStoredLinkWordsReadWhatTheRunsOwnerMaySeeAndNoMore(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	rig.MakePrivate(t)
	type place struct{ issue, document, documentShort, issueDocument, issueDocumentShort, comment, ask, message string }
	seed := func(project, thing string) place {
		t.Helper()
		issue := rig.Issue(t, project, "Rotate the "+thing+" credentials", nil)
		document := apitest.CorrectedTitle(t, rig.Handler, testserver.CreateProjectDocument(t, rig.Handler, project, "handbook.md", "# Handbook\n").ID, "The "+thing+" runbook")
		issueDocument := apitest.CorrectedTitle(t, rig.Handler, testserver.CreateIssueDocument(t, rig.Handler, issue, "steps.md", "# Steps\n").ID, "The "+thing+" checklist")
		comment := apitest.CreateThreadComment(t, rig.Handler, issue, map[string]any{"body": "The " + thing + " key sits under the mat."}, apitest.BrokerTestPerson)
		message := apitest.CreateIssueMessage(t, rig.Handler, issue, map[string]any{"body": "The " + thing + " opens at noon."}, apitest.BrokerTestPerson)
		return place{
			issue: issue, document: "dispatch://" + project + "/artifact/" + document.Slug, documentShort: project + "/" + document.Slug,
			issueDocument: "dispatch://" + issue + "/artifact/" + issueDocument.Slug, issueDocumentShort: issue + " " + issueDocument.Slug,
			comment: "dispatch://" + issue + "/comment/" + comment.ID,
			ask:     "dispatch://" + issue + "/ask/" + apitest.CreateReferenceAPIAsk(t, rig.Handler, issue, "Which "+thing+" holds the spare key?").ID,
			message: "dispatch://" + issue + "/message/" + message.ID,
		}
	}
	hidden, shown := seed(apitest.PrivateTestProject, "vault"), seed(apitest.BrokerTestProject, "door")
	status := "dispatch://" + shown.issue + "/comment/" + testserver.StoreLegacyStatusComment(t, rig, shown.issue,
		"Dispatch's parent status rule (R24): "+hidden.issue+", in work, is under this issue, so Dispatch moved it from `todo` to `in_progress`.")
	statusMessage := strings.Replace(status, "/comment/", "/message/", 1)
	apitest.RequireTaken(t, "read the private issue as a person off its project",
		apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+hidden.issue, nil, apitest.UnlistedPerson), http.StatusNotFound)

	link := func(words, href string) string { return "[" + words + "](" + href + ")" }
	beside := func(words, short, href string) string { return words + " ([" + short + "](" + href + "))" }
	cases := []struct{ name, sent, want string }{
		{"the private issue a status comment names", link(hidden.issue, status), beside(hidden.issue, shown.issue+" comment", status)},
		{"the private issue a status comment names, by its message address", link(hidden.issue, statusMessage), beside(hidden.issue, shown.issue+" message", statusMessage)},
		{"the words the status comment shows its reader", link("Dispatch changed this issue", status), link("Dispatch changed this issue", status)},
		{"a private issue's title", link("Rotate the vault credentials", "dispatch://"+hidden.issue),
			beside("Rotate the vault credentials", hidden.issue, "dispatch://"+hidden.issue)},
		{"a private document's name", link("The vault runbook", hidden.document), beside("The vault runbook", hidden.documentShort, hidden.document)},
		{"the name of a private issue's document", link("The vault checklist", hidden.issueDocument),
			beside("The vault checklist", hidden.issueDocumentShort, hidden.issueDocument)},
		{"words a private issue does not hold", link("Paint the harbour wall", "dispatch://"+hidden.issue),
			beside("Paint the harbour wall", hidden.issue, "dispatch://"+hidden.issue)},
		{"a private comment", link("The vault key sits under the mat", hidden.comment),
			beside("The vault key sits under the mat", hidden.issue+" comment", hidden.comment)},
		{"a private ask", link("Which vault holds the spare key", hidden.ask), beside("Which vault holds the spare key", hidden.issue+" ask", hidden.ask)},
		{"a private message", link("The vault opens at noon", hidden.message), beside("The vault opens at noon", hidden.issue+" message", hidden.message)},
		{"a public issue's title", link("Rotate the door credentials", "dispatch://"+shown.issue), link("Rotate the door credentials", "dispatch://"+shown.issue)},
		{"a public document's name", link("The door runbook", shown.document), link("The door runbook", shown.document)},
		{"a public comment", link("The door key sits under the mat", shown.comment), link("The door key sits under the mat", shown.comment)},
		{"a public ask", link("Which door holds the spare key", shown.ask), link("Which door holds the spare key", shown.ask)},
		{"a public message", link("The door opens at noon", shown.message), link("The door opens at noon", shown.message)},
	}
	onProject := map[string]string{
		"the words the status comment shows its reader": beside("Dispatch changed this issue", shown.issue+" comment", status),
		"words a private issue does not hold":           beside("Paint the harbour wall", hidden.issue, "dispatch://"+hidden.issue),
	}
	sent := make([]string, len(cases))
	for i, c := range cases {
		sent[i] = c.sent
	}

	listener, err := api.ServerListenAgentAtItsDirectoryForTest(rig.Served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	ctx := t.Context()
	for _, reader := range []string{apitest.UnlistedPerson, apitest.BrokerTestPerson} {
		id := apitest.StartCommandBarRun(t, rig.Handler, reader)
		claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "link-words"})
		if err != nil || claim.Run == nil || claim.Run.ID != id {
			t.Fatalf("claim = %+v, %v; want %s", claim.Run, err, id)
		}
		reply, _ := json.Marshal(map[string]string{"text": strings.Join(sent, "\n\n")})
		step := agentwire.StepRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Step: 1, Kind: agentwire.StepModel,
			Body: json.RawMessage(`{}`), Frames: []agentwire.Frame{{Name: going.GoingReplyFrameForTest, Data: reply}}}
		if _, err := client.Step(ctx, step); err != nil {
			t.Fatal(err)
		}
		var stored string
		if err := rig.Database.Pool.QueryRow(ctx, `select data->>'text' from going_run_events where run_id = $1 and name = $2`,
			id, going.GoingReplyFrameForTest).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		got := strings.Split(stored, "\n\n")
		if len(got) != len(cases) {
			t.Fatalf("stored reply %q has %d paragraphs, want %d", stored, len(got), len(cases))
		}
		for i, c := range cases {
			want := c.want
			if reader == apitest.BrokerTestPerson {
				if want = onProject[c.name]; want == "" {
					want = c.sent
				}
			}
			if got[i] != want {
				t.Errorf("%s, for %s: stored %q, want %q", c.name, reader, got[i], want)
			}
		}
	}
}
