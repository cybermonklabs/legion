//go:build testhooks

package asks_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestEachWriteStatesItsRelationsInTheGraph(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t, withOutsideListener(t))
	alice, session, another := apitest.OutsidePerson("alice"), apitest.OutsideSession("session-asks"), apitest.OutsideSession(apitest.OutsideOddsSession)
	ask := func(t *testing.T, owner string, body map[string]any) string {
		t.Helper()
		return apitest.DecodeBody[apitest.OutsideAsk](t, session.Must(t, rig.handler, http.MethodPost, "/api/v2"+owner+"/asks", body, http.StatusCreated)).ID
	}
	question := func(t *testing.T, issue apitest.OutsideIssue) string {
		t.Helper()
		return ask(t, "/issues/"+issue.Key, map[string]any{"question": "Which way?"})
	}
	insert := func(t *testing.T, issue apitest.OutsideIssue, block, question string) {
		t.Helper()
		session.Must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits", apitest.OutsideInsert(apitest.OutsideAskBlock(block, question)), http.StatusOK)
	}
	block := func(t *testing.T, issue apitest.OutsideIssue) string {
		t.Helper()
		insert(t, issue, "way", "Which way?")
		rig.Settle(t, issue.Spec)
		return apitest.OutsideAskOfBlock(t, apitest.OutsideAsksOf(t, rig.handler, issue.Key, "all"), "way").ID
	}
	request := func(t *testing.T, issue apitest.OutsideIssue) string {
		t.Helper()
		return apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, session.Must(t, rig.handler, http.MethodPost, apitest.ApprovalRequestsAt("v2", issue.Spec), nil, http.StatusCreated)).Ask.ID
	}
	comment := func(t *testing.T, issue apitest.OutsideIssue, ask string, caller apitest.OutsideCaller, body map[string]any) string {
		t.Helper()
		body["ask_id"] = ask
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, caller.Must(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", body, http.StatusCreated)).ID
	}
	follow := func(t *testing.T, method, ask string, status int) {
		t.Helper()
		another.Must(t, rig.handler, method, "/api/v2/asks/"+ask+"/followers/"+apitest.OutsideOddsSession, nil, status)
	}
	move := func(t *testing.T, issue apitest.OutsideIssue, status string) {
		t.Helper()
		alice.Must(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": status}, http.StatusOK)
	}
	stated := func(relations ...string) []string {
		return append(relations, "authored_by session session-asks by ask.opened", "followed_by session session-asks by ask.opened")
	}
	joined := func(event string) []string {
		return stated("followed_by session " + apitest.OutsideOddsSession + " by " + event)
	}

	for _, row := range []struct {
		name string
		ask  func(*testing.T, apitest.OutsideIssue) string
		then func(*testing.T, apitest.OutsideIssue, string)
		want []string
	}{
		{name: "a question on a quote", want: stated("anchored_to artifact {spec} by ask.opened"), ask: func(t *testing.T, issue apitest.OutsideIssue) string {
			t.Helper()
			return ask(t, "/issues/"+issue.Key, map[string]any{"question": "Why brown?", "anchor": map[string]any{"artifact": "spec", "quote": "brown"}})
		}},
		{name: "a question on a document of the project", want: stated("owned_by artifact RELATIONS/notes by ask.opened"), ask: func(t *testing.T, _ apitest.OutsideIssue) string {
			t.Helper()
			return ask(t, "/artifacts/"+testserver.CreateProjectDocument(t, rig.handler, "RELATIONS", "Notes", "# Notes\n").ID, map[string]any{"question": "Which way?"})
		}},
		{name: "a request for approval", want: stated(), ask: request},
		{name: "a second request for the same approval", want: joined("ask.follower_added"), ask: request, then: func(t *testing.T, issue apitest.OutsideIssue, _ string) {
			t.Helper()
			another.Must(t, rig.handler, http.MethodPost, apitest.ApprovalRequestsAt("v2", issue.Spec), nil, http.StatusOK)
		}},
		{name: "a request that another session asks again", want: joined("ask.handed_back"), ask: request, then: func(t *testing.T, issue apitest.OutsideIssue, _ string) {
			t.Helper()
			apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "spec.md", "# Revised\n\nTwo.\n")
			rig.Settle(t, issue.Spec)
			another.Must(t, rig.handler, http.MethodPost, apitest.ApprovalRequestsAt("v2", issue.Spec), nil, http.StatusCreated)
		}},
		{name: "a question's block", want: stated("anchored_to artifact {spec} by ask.opened", "part_of artifact {spec} by ask.opened"), ask: block},
		{name: "a question's block that settles after a repair of another", want: stated("anchored_to artifact {spec} by ask.opened", "part_of artifact {spec} by ask.opened"), ask: func(t *testing.T, issue apitest.OutsideIssue) string {
			t.Helper()
			block(t, issue)
			insert(t, issue, "day", "Which day?")
			peer := apitest.ConnectBrowserPeer(t, rig.documents, issue.Spec)
			testcleanup.Add(t, peer.Close)
			peer.Edit(t, func(tree *pmdoc.Node) error {
				for _, child := range tree.Children {
					if child.ID() == "way" {
						child.Attrs.Block["state"], child.Attrs.Block["answered_by"] = "answered", "mallory"
					}
				}
				return nil
			})
			peer.Barrier(t)
			rig.Settle(t, issue.Spec)
			var repairedFirst bool
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select exists(
					select 1 from events repaired join events opened on opened.xmin = repaired.xmin and opened.id > repaired.id
					where repaired.issue_key = $1 and repaired.type = 'block.repaired' and opened.type = 'ask.opened'
				)
			`, issue.Key).Scan(&repairedFirst); err != nil || !repairedFirst {
				t.Fatalf("one settlement repaired a question's block and then opened another question = %t, %v", repairedFirst, err)
			}
			return apitest.OutsideAskOfBlock(t, apitest.OutsideAsksOf(t, rig.handler, issue.Key, "all"), "day").ID
		}},
		{name: "a comment by another session", want: joined("comment.created"), ask: question, then: func(t *testing.T, issue apitest.OutsideIssue, ask string) {
			t.Helper()
			comment(t, issue, ask, another, map[string]any{"body": "The left one."})
		}},
		{name: "a comment by the session that asked", want: stated(), ask: question, then: func(t *testing.T, issue apitest.OutsideIssue, ask string) {
			t.Helper()
			comment(t, issue, ask, session, map[string]any{"body": "It has to be today."})
		}},
		{name: "a reply by a session that a comment names", want: joined("comment.answered"), ask: question, then: func(t *testing.T, issue apitest.OutsideIssue, ask string) {
			t.Helper()
			named := comment(t, issue, ask, alice, map[string]any{"body": "What do you say?", "mentions": []map[string]any{{"target": "session:" + apitest.OutsideOddsSession}}})
			another.Must(t, rig.handler, http.MethodPost, "/api/v2/comments/"+named+"/replies", map[string]any{"attempt": 1, "body": "The left one."}, http.StatusCreated)
		}},
		{name: "a session that follows it", want: joined("ask.follower_added"), ask: question, then: func(t *testing.T, _ apitest.OutsideIssue, ask string) {
			t.Helper()
			follow(t, http.MethodPut, ask, http.StatusOK)
		}},
		{name: "a session that no longer follows it", want: stated(), ask: question, then: func(t *testing.T, _ apitest.OutsideIssue, ask string) {
			t.Helper()
			follow(t, http.MethodPut, ask, http.StatusOK)
			follow(t, http.MethodDelete, ask, http.StatusNoContent)
		}},
		{name: "a reopening of its issue", want: stated("answer_state open by ask.opened"), ask: question, then: func(t *testing.T, issue apitest.OutsideIssue, _ string) {
			t.Helper()
			move(t, issue, "done")
			move(t, issue, "todo")
		}},
		{name: "a browser that takes out its block", want: stated("anchored_to artifact {spec} by ask.opened", "part_of artifact {spec} by ask.opened",
			"answer_state resolved by ask.resolved", "resolution by ask.resolved"), ask: block, then: func(t *testing.T, issue apitest.OutsideIssue, _ string) {
			t.Helper()
			apitest.RemoveBlockAsABrowserDoes(t, rig.documents, issue.Spec, "way")
			rig.Settle(t, issue.Spec)
		}},
		{name: "an approval that a later version carries to it", want: stated("answer_state answered by ask.answered", "answer by ask.answered", "selected by ask.answered",
			"answered_at by ask.answered", "answered_by person alice by ask.answered", "decided_by person alice by ask.answered"), ask: func(t *testing.T, issue apitest.OutsideIssue) string {
			t.Helper()
			verification := apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n").Artifact.ID
			for _, document := range []string{issue.Spec, verification} {
				alice.Must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+document+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
			}
			revise := func(find, with string) {
				session.Must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+verification+"/edits",
					map[string]any{"ops": []map[string]string{{"op": "replace", "find": find, "with": with}}}, http.StatusOK)
				rig.Settle(t, verification)
			}
			revise("One.", "One, revised.")
			request := apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, session.Must(t, rig.handler, http.MethodPost, apitest.ApprovalRequestsAt("v2", issue.Spec),
				map[string]any{"include_verification": true}, http.StatusCreated)).Ask.ID
			revise("One, revised.", "One.")
			return request
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := apitest.CreateOutsideIssue(t, rig.handler, "RELATIONS", row.name, "The quick brown fox.\n")
			rig.Settle(t, issue.Spec)
			ask := row.ask(t, issue)
			if row.then != nil {
				row.then(t, issue, ask)
			}

			var relations []string
			for _, relation := range outsideRelationsOf(t, rig.database, ask) {
				line := relation.Kind
				switch {
				case relation.Kind == "project" || relation.Kind == "state" || relation.Kind == "visibility":
					continue
				case relation.ToKind != "value":
					line += " " + relation.ToKind + " " + relation.To
				case relation.Kind == "answer_state":
					line += " " + relation.To
				}
				relations = append(relations, line+" by "+relation.Event)
			}
			slices.Sort(relations)
			slices.Sort(row.want)
			if want := strings.ReplaceAll(strings.Join(row.want, "\n"), "{spec}", issue.Key+"/spec"); strings.Join(relations, "\n") != want {
				t.Errorf("the graph states\n%s\nwant\n%s", strings.Join(relations, "\n"), want)
			}
		})
	}
}
