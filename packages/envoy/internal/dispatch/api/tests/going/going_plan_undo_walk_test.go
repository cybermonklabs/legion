//go:build testhooks

package going_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
)

type undoWalkSeed struct {
	item             string
	issues           []string
	artifact         string
	documentComments bool
	names            map[string]string
	change           agentwire.PlanChange
	says             string
}

type undoWalkCase struct {
	name, operation string
	refused         string
	seed            func(t *testing.T, w testserver.CommandWitness) undoWalkSeed
}

var undoWalkLeftOut = []string{"updated_at", "last_seq", "rank_revision", "advances_revision", "cancelled_close_seq", "etag"}

var undoWalkInnerLeftOut = map[string][]string{
	"children":  {"active_at"},
	"artifacts": {"latest_version", "latest_version_at", "version_count"},
}

var undoWalkApprovalLeftOut = []string{"latest_version", "review_version", "version", "at", "seq", "carries_version", "reason"}

func walkRead(t *testing.T, w testserver.CommandWitness, path string) json.RawMessage {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
	apitest.RequireCommandStatus(t, "read "+path, res, http.StatusOK)
	return json.RawMessage(res.Body.Bytes())
}

func walkWithout(raw json.RawMessage, keys []string) string {
	var list []map[string]json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return string(raw)
	}
	for _, element := range list {
		for _, key := range keys {
			delete(element, key)
		}
		var approval map[string]json.RawMessage
		if json.Unmarshal(element["approval"], &approval) == nil && approval != nil {
			for _, key := range undoWalkApprovalLeftOut {
				delete(approval, key)
			}
			element["approval"], _ = json.Marshal(approval)
		}
	}
	kept, _ := json.Marshal(list)
	return string(kept)
}

func walkMembers(read map[string]string, prefix string, raw json.RawMessage) {
	var members map[string]json.RawMessage
	if json.Unmarshal(raw, &members) != nil || members == nil {
		read[prefix] = string(raw)
		return
	}
	for member, value := range members {
		switch {
		case slices.Contains(undoWalkLeftOut, member):
		case member == "claim" && string(value) != "null":
			var claim struct {
				Actor map[string]json.RawMessage `json:"actor"`
			}
			_ = json.Unmarshal(value, &claim)
			delete(claim.Actor, "act")
			actor, _ := json.Marshal(claim.Actor)
			read[prefix+" claim actor"] = string(actor)
		case undoWalkInnerLeftOut[member] != nil:
			read[prefix+" "+member] = walkWithout(value, undoWalkInnerLeftOut[member])
		default:
			read[prefix+" "+member] = string(value)
		}
	}
}

func walkItems(read map[string]string, prefix string, raw json.RawMessage) {
	var page struct {
		Items []json.RawMessage `json:"items"`
	}
	if json.Unmarshal(raw, &page) != nil {
		read[prefix] = string(raw)
		return
	}
	for _, item := range page.Items {
		var id struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(item, &id)
		walkMembers(read, prefix+" "+id.ID, item)
	}
}

func readUndoWalk(t *testing.T, w testserver.CommandWitness, seed undoWalkSeed) map[string]string {
	t.Helper()
	read := map[string]string{}
	for _, issue := range w.Issues(t) {
		read["issues "+issue.Key] = fmt.Sprintf("%s under %q: %s", issue.Status, issue.Parent, issue.Title)
	}
	for _, key := range seed.issues {
		walkMembers(read, key, walkRead(t, w, "/api/v2/issues/"+key+"?include=blocks,comment_count,open_asks,children,progress,design_gates"))
		walkItems(read, key+" asks", walkRead(t, w, "/api/v2/issues/"+key+"/asks?limit=50"))
		walkItems(read, key+" comments", walkRead(t, w, "/api/v2/issues/"+key+"/comments?limit=50"))
		stops := 0
		for _, event := range apitest.IssueAskEvents(t, w.Alice, key) {
			if event.Type == "issue.stopped" {
				stops++
			}
		}
		read[key+" stops"] = fmt.Sprint(stops)
	}
	if seed.artifact != "" {
		var document struct {
			Markdown *string `json:"markdown"`
		}
		if err := json.Unmarshal(walkRead(t, w, "/api/v2/artifacts/"+seed.artifact+"?include=text"), &document); err != nil || document.Markdown == nil {
			t.Fatalf("read the document %s: %v", seed.artifact, err)
		}
		read["document"] = *document.Markdown
		if seed.documentComments {
			walkItems(read, seed.artifact+" comments", walkRead(t, w, "/api/v2/artifacts/"+seed.artifact+"/comments?limit=50"))
		}
	}
	return read
}

func undoWalkDifferences(before, after map[string]string) []string {
	var keys []string
	for key, value := range before {
		if now, held := after[key]; !held || now != value {
			keys = append(keys, key)
		}
	}
	for key := range after {
		if _, held := before[key]; !held {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

var undoWalkSources = map[string]string{
	"needs": "blocked_by", "eligible": "blocked_by", "unmet_blockers": "blocked_by",
	"resolved_priority": "priority", "priority_from": "priority", "resolved_repo": "repo",
	"closed_at": "status", "claim actor": "claim", "artifacts": "document",
}

func undoWalkName(seed undoWalkSeed, key string) string {
	named, longest := "", -1
	for prefix, name := range seed.names {
		if (key == prefix || strings.HasPrefix(key, prefix+" ")) && len(prefix) > longest {
			named, longest = name, len(prefix)
		}
	}
	if longest >= 0 {
		return named
	}
	words := strings.Fields(key)
	switch {
	case words[0] == "document":
		return "document"
	case len(words) > 1 && words[1] == "stops":
		return "stops"
	case len(words) > 1 && (words[1] == "asks" || words[1] == "open_asks"):
		return "questions"
	case len(words) > 1 && (words[1] == "comments" || words[1] == "comment_count"):
		return "comment"
	case words[0] == "issues" && words[1] == seed.item:
		return "status"
	case words[0] != seed.item:
		return "issues"
	}
	member := strings.Join(words[1:], " ")
	if source, held := undoWalkSources[member]; held {
		return source
	}
	return member
}

func walkCall(t *testing.T, method, path string, body map[string]any) agentwire.PlanChange {
	t.Helper()
	return apitest.CommandCall(t, method, path, body)
}

func walkPatch(t *testing.T, w testserver.CommandWitness, issue string, body map[string]any) {
	t.Helper()
	apitest.RequireCommandStatus(t, "seed "+issue, apitest.DispatchRequest(t, w.Alice, http.MethodPatch, "/api/v2/issues/"+issue, body, ""), http.StatusOK)
}

func walkIssues(t *testing.T, w testserver.CommandWitness, titles ...string) []string {
	t.Helper()
	keys := []string{testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, titles[0])}
	for _, title := range titles[1:] {
		keys = append(keys, w.FileIssue(t, title))
	}
	return keys
}

func walkComment(t *testing.T, w testserver.CommandWitness, issue string, body map[string]any) string {
	t.Helper()
	posted := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues/"+issue+"/comments", body, "")
	apitest.RequireCommandStatus(t, "seed a comment on "+issue, posted, http.StatusCreated)
	return apitest.DecodeBody[struct{ ID string }](t, posted).ID
}

func walkProjectDocument(t *testing.T, w testserver.CommandWitness) string {
	t.Helper()
	walkIssues(t, w, "Ferry timetable")
	return testserver.CreateProjectDocument(t, w.Alice, apitest.CommandWitnessProject, "harbour-access.md", testserver.CommandDocumentBefore).ID
}

func walkDocumentComment(t *testing.T, w testserver.CommandWitness, document string, body map[string]any) string {
	t.Helper()
	posted := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/artifacts/"+document+"/comments", body, "")
	apitest.RequireCommandStatus(t, "seed a comment on the document "+document, posted, http.StatusCreated)
	return apitest.DecodeBody[struct{ ID string }](t, posted).ID
}

func walkFieldCase(name string, body func(t *testing.T, w testserver.CommandWitness, issue string) map[string]any) undoWalkCase {
	return undoWalkCase{name: name, operation: goingIssuePatch, seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
		issue := walkIssues(t, w, "Ferry work")[0]
		return undoWalkSeed{item: issue, issues: []string{issue}, change: walkCall(t, http.MethodPatch, "/api/v2/issues/"+issue, body(t, w, issue))}
	}}
}

func walkRefusedCase(member string, value any) undoWalkCase {
	return undoWalkCase{name: "refused_" + member, operation: goingIssuePatch, refused: "the body holds " + member + ", which the person would not see on the change",
		seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			parent := walkIssues(t, w, "Ferry refit")[0]
			w.NewChild(t, "Paint the hull", parent)
			body := map[string]any{member: value}
			if member != "design_gates" && member != "advances_revision" && member != "check_in" {
				body["status"] = "done"
			}
			return undoWalkSeed{change: walkCall(t, http.MethodPatch, "/api/v2/issues/"+parent, body)}
		}}
}

func walkStopCase(name string, seedBody, body map[string]any) undoWalkCase {
	return undoWalkCase{name: name, operation: goingIssuePatch, seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
		parent := walkIssues(t, w, "Ferry refit")[0]
		walkPatch(t, w, parent, seedBody)
		child := w.NewChild(t, "Paint the hull", parent)
		return undoWalkSeed{item: parent, issues: []string{parent, child}, change: walkCall(t, http.MethodPatch, "/api/v2/issues/"+parent, body),
			says: "Also stops 1 open issue under it."}
	}}
}

func undoWalkCases() []undoWalkCase {
	return []undoWalkCase{
		{name: "close_with_questions_and_claim", operation: goingIssuePatch, seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			issue := walkIssues(t, w, "Ferry work")[0]
			for _, question := range []string{"Which paint?", "Which crew?"} {
				apitest.RequireCommandStatus(t, "ask "+question, apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues/"+issue+"/asks",
					map[string]any{"question": question}, ""), http.StatusCreated)
			}
			apitest.RequireCommandStatus(t, "claim", apitest.DispatchRequest(t, w.Alice, http.MethodPut, "/api/v2/issues/"+issue+"/claim", map[string]any{}, ""), http.StatusOK)
			return undoWalkSeed{item: issue, issues: []string{issue}, change: apitest.GoingClose(t, issue),
				says: "Also withdraws 2 open questions and releases the claim."}
		}},
		walkStopCase("backlog_stops_the_issue_under_it", map[string]any{"status": "todo"}, map[string]any{"status": "backlog"}),
		walkStopCase("labels_without_legion_stop_the_issue_under_it", map[string]any{"labels": []string{"legion"}}, map[string]any{"labels": []string{}}),
		walkRefusedCase("include_children", true),
		walkRefusedCase("unlink_children", true),
		walkRefusedCase("include_parent", true),
		walkRefusedCase("folded_into", "FERRY-9"),
		walkRefusedCase("design_gates", []map[string]any{}),
		walkRefusedCase("advances_revision", 1),
		walkRefusedCase("check_in", map[string]any{"thread_id": "00000000-0000-4000-8000-000000000001", "session_id": "ses-ferry-check-in"}),
		walkFieldCase("title", func(*testing.T, testserver.CommandWitness, string) map[string]any {
			return map[string]any{"title": "Ferry work, renamed"}
		}),
		walkFieldCase("priority", func(*testing.T, testserver.CommandWitness, string) map[string]any {
			return map[string]any{"priority": 1}
		}),
		walkFieldCase("due_date", func(*testing.T, testserver.CommandWitness, string) map[string]any {
			return map[string]any{"due_date": "2027-03-01"}
		}),
		walkFieldCase("labels_add", func(*testing.T, testserver.CommandWitness, string) map[string]any {
			return map[string]any{"labels_add": []string{"ferry"}}
		}),
		walkFieldCase("components", func(*testing.T, testserver.CommandWitness, string) map[string]any {
			return map[string]any{"components": map[string]any{"mode": "none", "reason": "process"}}
		}),
		walkFieldCase("advances", func(t *testing.T, w testserver.CommandWitness, _ string) map[string]any {
			apitest.CreateTestPriority(t, w.Alice, map[string]any{"id": "ferry-goal", "title": "Ferry goal"}, "")
			return map[string]any{"advances": []string{"ferry-goal"}}
		}),
		{name: "parent", operation: goingIssuePatch, seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			keys := walkIssues(t, w, "Ferry refit", "Ferry repaint")
			issue := w.NewChild(t, "Paint the hull", keys[0])
			return undoWalkSeed{item: issue, issues: []string{issue, keys[0], keys[1]}, change: walkCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"parent": keys[1]})}
		}},
		{name: "needs_add", operation: goingIssuePatch, seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			keys := walkIssues(t, w, "Ferry work", "Ferry parts")
			return undoWalkSeed{item: keys[0], issues: keys, change: walkCall(t, http.MethodPatch, "/api/v2/issues/"+keys[0], map[string]any{"needs_add": []string{keys[1]}})}
		}},
		{name: "rank", operation: goingIssuePatch, seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			keys := walkIssues(t, w, "Ferry parts", "Ferry work")
			return undoWalkSeed{item: keys[1], issues: []string{keys[1], keys[0]}, change: walkCall(t, http.MethodPatch, "/api/v2/issues/"+keys[1],
				map[string]any{"rank": map[string]any{"before": keys[0]}})}
		}},
		{name: "create", operation: "POST /api/v2/issues", seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			parent := walkIssues(t, w, "Ferry refit")[0]
			return undoWalkSeed{issues: []string{parent}, names: map[string]string{"issues": "issue", parent: "issue"},
				change: walkCall(t, http.MethodPost, "/api/v2/issues", map[string]any{"project": apitest.CommandWitnessProject, "title": "Paint the hull", "parent": parent})}
		}},
		{name: "claim", operation: "PUT /api/v2/issues/{key}/claim", seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			issue := walkIssues(t, w, "Ferry work")[0]
			return undoWalkSeed{item: issue, issues: []string{issue}, change: walkCall(t, http.MethodPut, "/api/v2/issues/"+issue+"/claim", map[string]any{})}
		}},
		{name: "release", operation: "DELETE /api/v2/issues/{key}/claim", seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			issue := walkIssues(t, w, "Ferry work")[0]
			apitest.RequireCommandStatus(t, "claim", apitest.DispatchRequest(t, w.Alice, http.MethodPut, "/api/v2/issues/"+issue+"/claim", map[string]any{}, ""), http.StatusOK)
			return undoWalkSeed{item: issue, issues: []string{issue}, change: walkCall(t, http.MethodDelete, "/api/v2/issues/"+issue+"/claim", map[string]any{})}
		}},
		{name: "comment", operation: "POST /api/v2/issues/{key}/comments", seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			issue := walkIssues(t, w, "Ferry timetable")[0]
			return undoWalkSeed{item: issue, issues: []string{issue}, change: walkCall(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "The ferry is late."})}
		}},
		{name: "reply_to_a_resolved_thread", operation: "POST /api/v2/issues/{key}/comments", seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			issue := walkIssues(t, w, "Ferry timetable")[0]
			root := walkComment(t, w, issue, map[string]any{"body": "Is the ferry late?"})
			apitest.RequireCommandStatus(t, "resolve the thread", apitest.DispatchRequest(t, w.Alice, http.MethodPut, "/api/v2/comments/"+root+"/state",
				map[string]string{"state": "resolved"}, ""), http.StatusOK)
			return undoWalkSeed{item: issue, issues: []string{issue}, names: map[string]string{issue + " comments " + root: "thread"},
				change: walkCall(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "It is late again.", "reply_to": root}),
				says:   "Also opens the resolved thread again."}
		}},
		{name: "suggestion_its_undo_rejects", operation: "POST /api/v2/issues/{key}/comments", seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			f := testserver.SeedCommandDocument(t, w)
			return undoWalkSeed{item: f.Issue, issues: []string{f.Issue}, artifact: f.Artifact, change: f.SuggestChange(t)}
		}},
		{name: "project_document_comment", operation: "POST /api/v2/artifacts/{id}/comments", seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			document := walkProjectDocument(t, w)
			return undoWalkSeed{item: document, artifact: document, documentComments: true,
				change: walkCall(t, http.MethodPost, "/api/v2/artifacts/"+document+"/comments", map[string]any{"body": "The ferry is late."})}
		}},
		{name: "project_document_reply_to_a_resolved_thread", operation: "POST /api/v2/artifacts/{id}/comments", seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			document := walkProjectDocument(t, w)
			root := walkDocumentComment(t, w, document, map[string]any{"body": "Is the ferry late?"})
			apitest.RequireCommandStatus(t, "resolve the thread", apitest.DispatchRequest(t, w.Alice, http.MethodPut, "/api/v2/comments/"+root+"/state",
				map[string]string{"state": "resolved"}, ""), http.StatusOK)
			return undoWalkSeed{item: document, artifact: document, documentComments: true, names: map[string]string{document + " comments " + root: "thread"},
				change: walkCall(t, http.MethodPost, "/api/v2/artifacts/"+document+"/comments", map[string]any{"body": "It is late again.", "reply_to": root}),
				says:   "Also opens the resolved thread again."}
		}},
		{name: "project_document_suggestion_its_undo_rejects", operation: "POST /api/v2/artifacts/{id}/comments", seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			document := walkProjectDocument(t, w)
			return undoWalkSeed{item: document, artifact: document, documentComments: true,
				change: walkCall(t, http.MethodPost, "/api/v2/artifacts/"+document+"/comments", map[string]any{
					"body":       "Give the updated time.",
					"anchor":     map[string]string{"artifact": document, "quote": "North gate opens at eight."},
					"suggestion": map[string]string{"replace_with": "North gate opens at nine."},
				})}
		}},
		{name: "comment_body", operation: "PUT /api/v2/comments/{id}/body", seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			issue := walkIssues(t, w, "Ferry timetable")[0]
			comment := walkComment(t, w, issue, map[string]any{"body": "Old words."})
			return undoWalkSeed{item: issue, issues: []string{issue}, change: walkCall(t, http.MethodPut, "/api/v2/comments/"+comment+"/body", map[string]any{"body": "New words."})}
		}},
		{name: "block_edits_under_an_anchored_comment_and_question", operation: "POST /api/v2/artifacts/{id}/block-edits", seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			f := testserver.SeedCommandDocument(t, w)
			anchored := walkComment(t, w, f.Issue, map[string]any{"body": "Is eight right?", "anchor": map[string]string{"artifact": f.Artifact, "quote": "North gate opens at eight."}})
			asked := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues/"+f.Issue+"/asks",
				map[string]any{"question": "Which map is current?", "anchor": map[string]string{"artifact": f.Artifact, "quote": "See the old ferry map."}}, "")
			apitest.RequireCommandStatus(t, "ask on the map", asked, http.StatusCreated)
			question := apitest.DecodeBody[struct{ ID string }](t, asked).ID
			return undoWalkSeed{item: f.Issue, issues: []string{f.Issue}, artifact: f.Artifact,
				names:  map[string]string{f.Issue + " comments " + anchored: "comments", f.Issue + " asks " + question: "questions"},
				change: f.EditChange(t), says: "Also detaches 1 comment and 1 question anchored in these blocks."}
		}},
		{name: "block_edits_of_an_approved_document", operation: "POST /api/v2/artifacts/{id}/block-edits", seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			f := testserver.SeedCommandDocument(t, w)
			apitest.ApproveAdviceDocument(t, w.Bob, f.Artifact)
			return undoWalkSeed{item: f.Issue, issues: []string{f.Issue}, artifact: f.Artifact, change: f.EditChange(t)}
		}},
		{name: "project_document_block_edits_under_an_anchored_comment", operation: "POST /api/v2/artifacts/{id}/block-edits", seed: func(t *testing.T, w testserver.CommandWitness) undoWalkSeed {
			document := walkProjectDocument(t, w)
			anchored := walkDocumentComment(t, w, document, map[string]any{"body": "Is eight right?", "anchor": map[string]string{"artifact": document, "quote": "North gate opens at eight."}})
			blocks := apitest.ReadDocumentPreconditionBlocks(t, w.Alice, document)
			return undoWalkSeed{item: document, artifact: document, documentComments: true, names: map[string]string{document + " comments " + anchored: "comments"},
				change: walkCall(t, http.MethodPost, "/api/v2/artifacts/"+document+"/block-edits", map[string]any{
					"version": 1, "edits": []map[string]string{{"block": blocks[1].ID, "markdown": "North gate opens at nine."}}}),
				says: "Also detaches 1 comment anchored in these blocks."}
		}},
	}
}

func requireUndoWalkRefused(t *testing.T, w testserver.CommandWitness, change agentwire.PlanChange, refused string) {
	t.Helper()
	created := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: "change the refit"}, "")
	apitest.RequireCommandStatus(t, "start command run", created, http.StatusCreated)
	client, request := testserver.E4Lease(t, w.Server, apitest.DecodeBody[struct{ ID string }](t, created).ID)
	request.Proposal = &agentwire.PlanProposal{Summary: "change the refit", Changes: []agentwire.PlanChange{change}}
	answer, err := client.Call(t.Context(), request)
	if err == nil || !strings.Contains(err.Error(), refused) {
		t.Fatalf("the bar took a change it cannot show whole and so cannot undo whole: HTTP %d %s, %v; want %q", answer.Status, answer.Body, err, refused)
	}
}

// TestEveryDeclaredUndoLeavesItsItemAsItWasOrNamesWhatItLeaves walks each change the command bar
// may make whose route declares an Undo, and the side effects a write of that change can carry.
// Each case reads the item and its side records as the person before the change and again after
// the change and its Undo; each difference must be named by a field of the Undo's answer that
// says it was not brought back, and the row names before approval what it is known to end. A
// member of an issue change that keeps no field of its own must be refused before it is shown.
func TestEveryDeclaredUndoLeavesItsItemAsItWasOrNamesWhatItLeaves(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPIForTest(servedV2Routes())
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	cases := undoWalkCases()
	declared := 0
	for _, operation := range catalogue.Operations() {
		if !operation.Undo.Made() && operation.Kept == "" {
			continue
		}
		declared++
		if !slices.ContainsFunc(cases, func(c undoWalkCase) bool { return c.operation == operation.Name && c.refused == "" }) {
			t.Errorf("%s declares an Undo and the walk has no case of it", operation.Name)
		}
	}
	if declared == 0 {
		t.Fatal("the catalogue declares no Undo, so the walk walked nothing")
	}
	for _, tc := range cases {
		if _, held := catalogue.Named(tc.operation); !held {
			t.Errorf("the case %s walks %s, which the catalogue does not offer", tc.name, tc.operation)
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			seed := tc.seed(t, w)
			if tc.refused != "" {
				requireUndoWalkRefused(t, w, seed.change, tc.refused)
				return
			}
			before := readUndoWalk(t, w, seed)
			path, client := w.Propose(t, tc.name, seed.change)
			plan := w.ReadPlan(t, path)
			if !plan.Rows[0].Undoable {
				t.Fatalf("the row of %s is not offered an Undo", tc.operation)
			}
			if also := plan.Rows[0].Also; also != seed.says {
				t.Errorf("the row says %q and also %q before approval, want also %q", plan.Rows[0].Says, also, seed.says)
			}
			apitest.RequireCommandStatus(t, "approve "+tc.name, w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			apitest.ApplyCommandRows(t, client, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"), []int{0})
			changed := undoWalkDifferences(before, readUndoWalk(t, w, seed))
			if len(changed) == 0 {
				t.Fatalf("control: the change of %s changed nothing the walk reads, so the walk cannot see its Undo", tc.name)
			}
			line := undoLineOf(t, w.Undo(t, path, http.StatusOK), 0)
			after := readUndoWalk(t, w, seed)
			left := undoWalkDifferences(before, after)
			t.Logf("WALK %s | changed %d | left %v | undo %+v", tc.name, len(changed), left, line.Fields)
			for _, key := range left {
				name := undoWalkName(seed, key)
				if field, named := undoFieldOf(line, name); !named || field.OK {
					t.Errorf("%s was %.200q before the change and is %.200q after its Undo; the Undo says %+v, want %q named as not brought back",
						key, before[key], after[key], line.Fields, name)
				}
			}
		})
	}
}
