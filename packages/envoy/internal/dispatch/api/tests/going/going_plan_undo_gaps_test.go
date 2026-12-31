//go:build testhooks

package going_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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
