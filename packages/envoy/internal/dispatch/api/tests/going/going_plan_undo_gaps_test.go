//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func approveOneCall(t *testing.T, w testserver.CommandWitness, issue, words string, change agentwire.PlanChange) testserver.CommandCallRun {
	t.Helper()
	path, client := w.Propose(t, words, change)
	apitest.RequireCommandStatus(t, "approve "+words, w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	id := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	run, step := apitest.ClaimCommandRows(t, client, id, []int{0})
	return testserver.CommandCallRun{W: w, Issue: issue, Id: id, Path: path, Client: client, Run: run, Step: step}
}

func editedCommentRun(t *testing.T, words string) (testserver.CommandCallRun, string) {
	t.Helper()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	posted := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "Old words."}, "")
	apitest.RequireCommandStatus(t, "post the comment the run edits", posted, http.StatusCreated)
	comment := apitest.DecodeBody[struct{ ID string }](t, posted).ID
	c := approveOneCall(t, w, issue, "Edit the comment",
		apitest.CommandCall(t, http.MethodPut, "/api/v2/comments/"+comment+"/body", map[string]any{"body": words}))
	if answer := c.CarryOut(t, c.Step); answer.Status != http.StatusOK {
		t.Fatalf("the approved comment edit answered %d %s", answer.Status, answer.Body)
	}
	return c, comment
}

func mentionIntents(t *testing.T, c testserver.CommandCallRun, comment string) []string {
	t.Helper()
	var targets []string
	for _, intent := range testserver.IntentsOf(t, c.W.Db, comment) {
		if intent.Reason == model.IntentReasonMention {
			targets = append(targets, intent.Target)
		}
	}
	return targets
}

func TestTheUndoOfACommentEditThatSentAMentionSaysTheMentionStaysSent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, words, message string
		sent                 []string
	}{
		{"a_mention", "New words for [planner](dispatch://agent/s1).", "reversed; the mentions it sent stay sent", []string{"session:s1"}},
		{"no_mention", "New words.", "reversed", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, comment := editedCommentRun(t, tc.words)
			if sent := mentionIntents(t, c, comment); strings.Join(sent, ",") != strings.Join(tc.sent, ",") {
				t.Fatalf("the edit queued the mentions %v, want %v", sent, tc.sent)
			}
			line := c.Undo(t)
			if field := line.Fields[0]; field.Field != "body" || !field.OK || field.Message != tc.message {
				t.Fatalf("the Undo of the comment edit answered %+v, want the body reversed with the words %q", field, tc.message)
			}
			if body := c.CommentBody(t, comment); body != "Old words." {
				t.Fatalf("the comment holds %q after the Undo, want its words from before the run", body)
			}
			if sent := mentionIntents(t, c, comment); strings.Join(sent, ",") != strings.Join(tc.sent, ",") {
				t.Fatalf("after the Undo the comment holds the mentions %v, want %v still sent", sent, tc.sent)
			}
		})
	}
}

func TestTheUndoOfACommentTheRunMadeWithAMentionSaysTheMentionStaysSent(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	c := approveOneCall(t, w, issue, "Comment on the issue", apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments",
		map[string]any{"body": "Please look, [planner](dispatch://agent/s1)."}))
	answer := c.CarryOut(t, c.Step)
	if answer.Status != http.StatusCreated {
		t.Fatalf("the approved comment answered %d %s", answer.Status, answer.Body)
	}
	landings, err := goingplan.Landings(t.Context(), w.Db.Pool, c.Id)
	if err != nil || len(landings) != 1 || landings[0].Effect == nil || landings[0].Effect.Kind != "made" {
		t.Fatalf("the comment row kept %+v (%v), want one landing of the comment it made", landings, err)
	}
	comment := landings[0].Effect.Item
	if sent := mentionIntents(t, c, comment); strings.Join(sent, ",") != "session:s1" {
		t.Fatalf("the made comment queued the mentions %v, want session:s1", sent)
	}
	line := c.Undo(t)
	if field := line.Fields[0]; !field.OK || field.Message != "reversed; the mentions it sent stay sent" {
		t.Fatalf("the Undo of the made comment answered %+v, want it deleted with words that say its mention stays sent", field)
	}
}

func blockEditRun(t *testing.T, w testserver.CommandWitness, block string) (testserver.CommandCallRun, string) {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour access plan",
		"Harbour access.\n\n"+block+"\n\nKeep the tide notice here.\n")
	blocks := apitest.ReadDocumentPreconditionBlocks(t, w.Alice, issue.PrimaryArtifactID)
	if len(blocks) != 3 {
		t.Fatalf("the seed has %d blocks, want 3", len(blocks))
	}
	path := "/api/v2/artifacts/" + issue.PrimaryArtifactID + "/block-edits"
	c := approveOneCall(t, w, issue.Key, "Take the long block out", apitest.CommandCall(t, http.MethodPost, path,
		map[string]any{"version": 1, "edits": []map[string]string{{"block": blocks[1].ID, "markdown": ""}}}))
	if answer := c.CarryOut(t, c.Step); answer.Status != http.StatusOK {
		t.Fatalf("the approved block edit answered %d %s", answer.Status, answer.Body)
	}
	if err := c.Client.End(t.Context(), agentwire.EndRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	return c, issue.PrimaryArtifactID
}

func TestABlockEditWhoseAnswerIsPastTheLimitSaysItWasMadeAndCannotBeUndone(t *testing.T) {
	t.Parallel()
	t.Run("control_a_short_block", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		c, _ := blockEditRun(t, w, "See the old ferry map.")
		if row := w.ReadPlan(t, c.Path).Rows[0]; row.State != "done" || row.Reason != "" {
			t.Fatalf("the short block edit reads %s (%q), want done with no reason", row.State, row.Reason)
		}
		w.RequireRunOffersUndo(t, c.Path)
	})
	t.Run("a_block_past_half_the_limit", func(t *testing.T) {
		t.Parallel()
		w := testserver.NewCommandWitness(t)
		long := strings.Repeat("tide", 3*agentwire.CallBodyLimit/16)
		c, artifact := blockEditRun(t, w, long)
		read := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/artifacts/"+artifact+"?include=text", nil, "")
		apitest.RequireCommandStatus(t, "read the document", read, http.StatusOK)
		if text := apitest.DecodeBody[struct{ Markdown string }](t, read).Markdown; strings.Contains(text, long) {
			t.Fatal("the document still holds the long block, want the block edit made")
		}
		landings, err := goingplan.Landings(t.Context(), w.Db.Pool, c.Id)
		if err != nil || len(landings) != 1 {
			t.Fatalf("the block edit kept %+v (%v), want one landing", landings, err)
		}
		if row := w.ReadPlan(t, c.Path).Rows[0]; row.State != "done" ||
			row.Reason != "Dispatch made this change but cannot undo it: its answer was longer than the 1 MiB Dispatch reads, so Dispatch did not get the way to put it back." {
			t.Fatalf("the block edit whose answer was cut reads %s (%q), want done with words that say it cannot be undone", row.State, row.Reason)
		}
		if run := readCommandRun(t, w, c.Path); run.Undoable {
			t.Fatal("the run offers an Undo of a block edit whose way back it never read")
		}
	})
}

type issueComponentsRead struct {
	Components model.IssueComponents `json:"components"`
}

func readIssueComponents(t *testing.T, w testserver.CommandWitness, key string) (model.IssueComponents, bool) {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+key, nil, "")
	apitest.RequireCommandStatus(t, "read "+key, res, http.StatusOK)
	var own bool
	if err := w.Db.Pool.QueryRow(t.Context(), `select exists (select from issue_components where issue_key = $1)`, key).Scan(&own); err != nil {
		t.Fatal(err)
	}
	return apitest.DecodeBody[issueComponentsRead](t, res).Components, own
}

func inheritingChild(t *testing.T, w testserver.CommandWitness) (string, string) {
	t.Helper()
	parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	setIssueComponents(t, w, parent, map[string]any{"mode": "none", "reason": "It changes the timetable alone."})
	filed := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": apitest.CommandWitnessProject, "title": "Winter timetable", "parent": parent}, "")
	apitest.RequireCommandStatus(t, "file the child", filed, http.StatusCreated)
	return parent, apitest.DecodeBody[struct{ Key string }](t, filed).Key
}

func setIssueComponents(t *testing.T, w testserver.CommandWitness, key string, components map[string]any) {
	t.Helper()
	apitest.RequireCommandStatus(t, "set the components of "+key, apitest.DispatchRequest(t, w.Alice, http.MethodPatch, "/api/v2/issues/"+key,
		map[string]any{"components": components}, ""), http.StatusOK)
}

func TestUndoOfAnIssuesOwnComponentsLeavesItInheritingAgain(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	parent, child := inheritingChild(t, w)
	before, own := readIssueComponents(t, w, child)
	if own || before.InheritedFrom == nil || *before.InheritedFrom != parent {
		t.Fatalf("control: the child holds the components %+v (own %t), want them inherited from %s", before, own, parent)
	}
	path := w.CarryOutAll(t, "give the winter timetable its own components", apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+child,
		map[string]any{"components": map[string]any{"mode": "none", "reason": "It changes the winter timetable alone."}}))
	if _, own := readIssueComponents(t, w, child); !own {
		t.Fatal("control: the row left the child with no components of its own")
	}
	requireUndoField(t, undoLineOf(t, w.Undo(t, path, http.StatusOK), 0), "components", true, "reversed")
	after, own := readIssueComponents(t, w, child)
	if own || !goingplan.SameValue(apitest.CommandJSON(t, after), apitest.CommandJSON(t, before)) {
		t.Fatalf("after the Undo the child holds the components %+v (own %t), want %+v inherited from %s again", after, own, before, parent)
	}
}

func TestUndoPutsBackTheComponentsAnIssueHeldOfItsOwnThoughWhatItInheritsChangedSince(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	parent, child := inheritingChild(t, w)
	setIssueComponents(t, w, child, map[string]any{"mode": "none", "reason": "It changes the winter timetable alone."})
	before, own := readIssueComponents(t, w, child)
	if !own || before.InheritedFrom != nil {
		t.Fatalf("control: the child holds the components %+v (own %t), want its own", before, own)
	}
	path := w.CarryOutAll(t, "let the winter timetable inherit its components", apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+child,
		map[string]any{"components": map[string]any{"mode": "inherit"}}))
	setIssueComponents(t, w, parent, map[string]any{"mode": "none", "reason": "It changes the timetable and its signs."})
	if inherited, own := readIssueComponents(t, w, child); own || inherited.Reason == nil || *inherited.Reason != "It changes the timetable and its signs." {
		t.Fatalf("control: after the parent changed the child holds the components %+v (own %t), want the parent's new ones", inherited, own)
	}
	requireUndoField(t, undoLineOf(t, w.Undo(t, path, http.StatusOK), 0), "components", true, "reversed")
	after, own := readIssueComponents(t, w, child)
	if !own || !goingplan.SameValue(apitest.CommandJSON(t, after), apitest.CommandJSON(t, before)) {
		t.Fatalf("after the Undo the child holds the components %+v (own %t), want its own %+v again", after, own, before)
	}
}

type twoWrites struct {
	field, target string
	values        [3]string
	change        func(string) agentwire.PlanChange
	read          func() string
}

func TestTheUndoOfTheSecondOfTwoWritesToOneFieldPutsBackWhatTheFirstWrote(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct {
		name    string
		code    apicode.Code
		lasting bool
	}{
		{"refused_for_now", apicode.ParentStatusConflict, false},
		{"refused_for_good", apicode.NotAuthor, true},
	} {
		t.Run("a_comment_body_"+refusal.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
			posted := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "Old words."}, "")
			apitest.RequireCommandStatus(t, "post the comment the run edits twice", posted, http.StatusCreated)
			comment := apitest.DecodeBody[struct{ ID string }](t, posted).ID
			reader := testserver.CommandCallRun{W: w}
			requireTheFirstWriteStands(t, w, twoWrites{field: "body", target: "/comments/" + comment + "/body",
				values: [3]string{"Old words.", "First words.", "Second words."},
				change: func(words string) agentwire.PlanChange {
					return apitest.CommandCall(t, http.MethodPut, "/api/v2/comments/"+comment+"/body", map[string]any{"body": words})
				},
				read: func() string { return reader.CommentBody(t, comment) }}, refusal.code, refusal.lasting)
		})
		t.Run("an_issue_title_"+refusal.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
			requireTheFirstWriteStands(t, w, twoWrites{field: "title", target: "/issues/" + issue,
				values: [3]string{"Ferry timetable", "Ferry timetable for May", "Ferry timetable for June"},
				change: func(title string) agentwire.PlanChange { return apitest.E4Rename(t, issue, title) },
				read: func() string {
					var title string
					if err := w.Db.Pool.QueryRow(t.Context(), `select title from issues where key = $1`, issue).Scan(&title); err != nil {
						t.Fatalf("read the title of %s: %v", issue, err)
					}
					return title
				}}, refusal.code, refusal.lasting)
		})
	}
}

func requireTheFirstWriteStands(t *testing.T, w testserver.CommandWitness, c twoWrites, refusal apicode.Code, lasting bool) {
	t.Helper()
	original, first, second := c.values[0], c.values[1], c.values[2]
	path := w.CarryOutAll(t, "write the "+c.field+" twice", c.change(first), c.change(second))
	if got := c.read(); got != second {
		t.Fatalf("control: after both writes the %s is %q, want %q", c.field, got, second)
	}
	landings, err := goingplan.Landings(t.Context(), w.Db.Pool, apitest.RunIDOf(path))
	if err != nil || len(landings) != 2 || landings[1].Effect == nil {
		t.Fatalf("the run kept %+v (%v), want the landings of both writes", landings, err)
	}
	if want, _ := json.Marshal(first); !goingplan.SameValue(landings[1].Effect.Before[c.field], want) {
		t.Errorf("the second write keeps %s as the %s before it, want %s: the first write left it, and the read just before the second write saw it",
			landings[1].Effect.Before[c.field], c.field, want)
	}
	routes, writes := testserver.GoingWritesOf(w.Server).Handler(), new(atomic.Int32)
	refusing := http.NewServeMux()
	refusing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && strings.HasSuffix(r.URL.Path, c.target) && writes.Add(1) == 2 {
			core.WriteErrorForTest(out, r, refusal, "the write was refused")
			return
		}
		routes.ServeHTTP(out, r)
	})
	testserver.GoingWritesOf(w.Server).Put(refusing)
	undone := w.Undo(t, path, http.StatusOK)
	if got := c.read(); got != first {
		t.Fatalf("after the Undo of the second write alone the %s is %q, want %q: the first write's value stands; the Undo answered %+v", c.field, got, first, undone.Lines)
	}
	refused := core.GoingKeptRefusedWords + ": the write was refused"
	requireOwnUndoField(t, undoLineOf(t, undone, 1), c.field, true, "reversed")
	requireOwnUndoField(t, undoLineOf(t, undone, 0), c.field, false, refused)
	testserver.GoingWritesOf(w.Server).Put(routes)
	again := w.Undo(t, path, http.StatusOK)
	if lasting {
		requireOwnUndoField(t, undoLineOf(t, again, 0), c.field, false, refused)
		if got := c.read(); got != first {
			t.Errorf("after the second Undo the %s is %q, want %q: %s refuses for good, so the first Undo kept that refusal and the second does not try again",
				c.field, got, first, refusal.Name())
		}
		return
	}
	requireOwnUndoField(t, undoLineOf(t, again, 0), c.field, true, "reversed")
	if got := c.read(); got != original {
		t.Errorf("after the second Undo the %s is %q, want %q, which it held before the run", c.field, got, original)
	}
}

func requireOwnUndoField(t *testing.T, line goingplan.UndoLine, field string, ok bool, message string) {
	t.Helper()
	if len(line.Fields) == 0 || line.Fields[0].Field != field || line.Fields[0].OK != ok || line.Fields[0].Message != message ||
		!goingplan.BesideReceipt(line.Fields, 1) {
		t.Fatalf("change %d undid %+v, want %s ok=%t %q and only named leftovers after it", line.Row+1, line.Fields, field, ok, message)
	}
}

func TestAnUndoWhoseReadIsRefusedSaysItCouldNotCheckTheChangeAndTakesItBackWhenAskedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		code apicode.Code
	}{{"not_found", apicode.GoingRunNotFound}, {"conflict", apicode.ParentStatusConflict}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
			path := w.CarryOutAll(t, "comment on the ferry", walkCall(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "The ferry is late."}))
			landings, err := goingplan.Landings(t.Context(), w.Db.Pool, apitest.RunIDOf(path))
			if err != nil || len(landings) != 1 || landings[0].Effect == nil || landings[0].Effect.Read == "" {
				t.Fatalf("the run kept %+v (%v), want the landing of the comment with the read its Undo checks", landings, err)
			}
			read := landings[0].Effect.Read
			w.RefuseTheNextReadOf(read, func(out http.ResponseWriter, r *http.Request) {
				core.WriteErrorForTest(out, r, tc.code, "the read was refused")
			})
			line := undoLineOf(t, w.Undo(t, path, http.StatusOK), 0)
			if len(line.Fields) == 0 || slices.ContainsFunc(line.Fields, func(field goingplan.UndoField) bool {
				return field.OK || field.Message != "not undone; Dispatch could not read it to check it, so Undo can try it again"
			}) {
				t.Fatalf("the Undo whose read of %s was refused answers %+v, want each field of the change not undone, because it could not be checked", read, line.Fields)
			}
			var standing bool
			if err := w.Db.Pool.QueryRow(t.Context(), `select deleted_at is null from comments where id = $1::uuid`, landings[0].Effect.Item).Scan(&standing); err != nil || !standing {
				t.Fatalf("after the unchecked Undo the comment %s stands %t (%v), want it there as the change made it", landings[0].Effect.Item, standing, err)
			}
			again := undoLineOf(t, w.Undo(t, path, http.StatusOK), 0)
			if len(again.Fields) == 0 || !again.Fields[0].OK {
				t.Errorf("Undo asked again answers %+v, want the comment taken back", again.Fields)
			}
		})
	}
}

func TestANewIssueUndoneIsPlannedAgainWhenTheConversationAsksForItAgain(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry refit")
	words := "File an issue to paint the hull"
	first, client := w.ParkProposal(t, words, walkCall(t, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": apitest.CommandWitnessProject, "title": "Paint the hull"}))
	path := apitest.CommandBarRuns + "/" + first
	apitest.RequireCommandStatus(t, "approve the new issue", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, first, []int{0})
	line := undoLineOf(t, w.Undo(t, path, http.StatusOK), 0)
	if len(line.Fields) != 2 || line.Fields[0].Field != "status" || !line.Fields[0].OK || line.Fields[1].Field != "issue" || line.Fields[1].OK {
		t.Fatalf("control: the Undo of the new issue answers %+v, want its status taken back and the issue named as staying beside it", line.Fields)
	}
	again := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: words, Continues: first,
		Context: &apiMoveGoing.GoingContextInputForTest{Path: "/issues/" + apitest.CommandWitnessProject + "-1", Project: apitest.CommandWitnessProject}}, "")
	apitest.RequireCommandStatus(t, "ask for the issue again", again, http.StatusCreated)
	id := apitest.DecodeBody[struct{ ID string }](t, again).ID
	_, listener := testserver.AgentOf(w.Server, t.Context())
	claim, refusal := core.AgentListenerClaimForTest(listener, t.Context(), agentwire.ClaimRequest{Instance: "asked-again"})
	if refusal != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("the planner claims %+v (%v), want the request asked again, %s", claim.Run, refusal, id)
	}
	if earlier := claim.Run.Earlier; len(earlier) != 1 || earlier[0].Words != words || earlier[0].Done || !earlier[0].Dropped {
		t.Errorf("the planner of the request asked again reads the earlier turns as %+v, want the first dropped and not done: its Undo took back the change it made, so already_done leaves it out and the request is planned again", earlier)
	}
}

func twoBlockEditsUndone(t *testing.T) (testserver.CommandDocumentFixture, goingplan.Undo) {
	t.Helper()
	w := testserver.NewCommandWitness(t)
	f := testserver.SeedCommandDocument(t, w)
	walkComment(t, w, f.Issue, map[string]any{"body": "Is eight right?", "anchor": map[string]string{"artifact": f.Artifact, "quote": "North gate opens at eight."}})
	walkComment(t, w, f.Issue, map[string]any{"body": "Which map is current?", "anchor": map[string]string{"artifact": f.Artifact, "quote": "See the old ferry map."}})
	path := "/api/v2/artifacts/" + f.Artifact + "/block-edits"
	run := w.CarryOutAll(t, "Give the updated time and map",
		apitest.CommandCall(t, http.MethodPost, path, map[string]any{"version": 1, "edits": []map[string]string{{"block": f.Blocks[1].ID, "markdown": "North gate opens at nine."}}}),
		apitest.CommandCall(t, http.MethodPost, path, map[string]any{"version": 2, "edits": []map[string]string{{"block": f.Blocks[2].ID, "markdown": "See the current ferry map."}}}))
	return f, w.Undo(t, run, http.StatusOK)
}

func TestEachBlockEditOfOneDocumentInARunNamesOnlyTheAnchorsItsOwnEditDetached(t *testing.T) {
	t.Parallel()
	_, undone := twoBlockEditsUndone(t)
	line := undoLineOf(t, undone, 1)
	detached := slices.IndexFunc(line.Fields, func(field goingplan.UndoField) bool { return field.Field == "comments" })
	if !slices.ContainsFunc(line.Fields, func(field goingplan.UndoField) bool { return field.OK }) || detached < 0 ||
		line.Fields[detached].Message != "1 anchored in the edited blocks stays detached from its words; Undo does not attach it again" {
		t.Errorf("the Undo of edit %d answered %+v, want the edit taken back and the 1 comment its own edit detached named: the other edit's comment is in a block this edit did not touch", line.Row+1, line.Fields)
	}
}

func TestEveryBlockEditOfOneDocumentInARunIsTakenBack(t *testing.T) {
	t.Parallel()
	f, undone := twoBlockEditsUndone(t)
	line := undoLineOf(t, undone, 0)
	detached := slices.IndexFunc(line.Fields, func(field goingplan.UndoField) bool { return field.Field == "comments" })
	if !slices.ContainsFunc(line.Fields, func(field goingplan.UndoField) bool { return field.OK }) || detached < 0 ||
		line.Fields[detached].Message != "1 anchored in the edited blocks stays detached from its words; Undo does not attach it again" {
		t.Errorf("the Undo of edit 1 answered %+v, want it taken back with the 1 comment it detached named: every version of the document after it is the run's own, edit 2 and edit 2's Undo", line.Fields)
	}
	if text := f.Document(t).Markdown; text != testserver.CommandDocumentBefore {
		t.Errorf("after the Undo the document reads %q, want %q", text, testserver.CommandDocumentBefore)
	}
}
