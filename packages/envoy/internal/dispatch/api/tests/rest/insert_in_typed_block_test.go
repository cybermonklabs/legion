//go:build testhooks

package rest_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func insertAfter(t *testing.T, handler http.Handler, artifactID, text, markdown string) (int, string, string) {
	t.Helper()
	return testserver.PostEdits(t, handler, artifactID, []map[string]any{{
		"op": "insert", "after": "block:" + testserver.ParagraphIDOf(t, handler, artifactID, text), "markdown": markdown,
	}})
}

func TestAnInsertAnchoredInsideATypedBlockLandsInsideIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name             string
		verification     bool
		anchor, markdown string
		holds            string
		requirement      string
	}{
		{
			name:        "a requirement",
			anchor:      "The read succeeds.",
			markdown:    "It answers within a second.",
			holds:       ":::requirement{#r1}\nThe read succeeds.\n\nIt answers within a second.\n:::\n",
			requirement: "It answers within a second.",
		},
		{
			name:     "an ask",
			anchor:   "Which transport?",
			markdown: "The one the daemon already holds.",
			holds:    "Which transport?\n\nThe one the daemon already holds.\n\n- NATS\n- HTTP\n:::\n",
		},
		{
			name:         "a check",
			verification: true,
			anchor:       "The read returns 200.",
			markdown:     "And within a second.",
			holds:        "\nThe read returns 200.\n\nAnd within a second.\n:::\n",
			requirement:  "The read succeeds.",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := testserver.NewTestHandler(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TYPED", "Insert into a typed block", apitest.TypedInsertSpec)
			verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CheckServing("k1", "dispatch://"+issue.Key+"/spec#b-r1")+"\n"+
					":::check{#k2 serves=\"dispatch://"+issue.Key+"/spec#b-r1\" surface=\"api\" run=\"go test ./x\"}\nThe read returns 200.\n:::\n")
			artifactID := issue.PrimaryArtifactID
			if test.verification {
				artifactID = verification.Artifact.ID
			}
			if status, code, refusal := insertAfter(t, handler, artifactID, test.anchor, test.markdown); status != http.StatusOK {
				t.Fatalf("insert after %q: status=%d code=%q error=%q, want 200", test.anchor, status, code, refusal)
			}
			if markdown := testserver.DocumentMarkdown(t, handler, artifactID); !strings.Contains(markdown, test.holds) {
				t.Fatalf("document after the insert = %q, want the typed block to hold it: %q", markdown, test.holds)
			}
			if test.requirement == "" {
				return
			}
			coverage := apitest.ReadCoverage(t, handler, issue.Key)
			r1 := apitest.RequirementOf(t, coverage, "r1")
			if !strings.Contains(r1.Text, test.requirement) || r1.Checks != 2 || len(coverage.Gaps) != 0 {
				t.Fatalf("coverage after the insert: r1 = %+v, gaps %q; want r1 holding %q, served by both checks, and no gap", r1, coverage.Gaps, test.requirement)
			}
		})
	}
}

func TestAnInsertATypedBlockCannotHoldIsRefused(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, anchor, markdown string
		wants                  []string
	}{
		{
			name:     "a heading in a requirement",
			anchor:   "The read succeeds.",
			markdown: "## Latency",
			wants:    []string{"operation 0", `requirement block "r1"`, "paragraph+", "a heading", `after: "block:r1"`},
		},
		{
			name:     "a paragraph after an ask's options",
			anchor:   "- NATS\n- HTTP",
			markdown: "Pick one by Friday.",
			wants:    []string{"operation 0", `ask block "a1"`, "paragraph+ bullet_list?", "a paragraph after its options", `after: "block:a1"`},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
			issue := apitest.CreateInteractionIssue(t, handler, "TYPED", "Refused insert", apitest.TypedInsertSpec)
			before, versions := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID))
			status, code, refusal := insertAfter(t, handler, issue.PrimaryArtifactID, test.anchor, test.markdown)
			if status != http.StatusBadRequest || code != "INSERT_DOES_NOT_FIT" {
				t.Fatalf("insert of %q after %q: status=%d code=%q error=%q, want 400 INSERT_DOES_NOT_FIT", test.markdown, test.anchor, status, code, refusal)
			}
			for _, want := range test.wants {
				if !strings.Contains(refusal, want) {
					t.Fatalf("refusal = %q, want it to say %q", refusal, want)
				}
			}
			if after := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
				t.Fatalf("document after the refused insert = %q, want %q unchanged", after, before)
			}
			if after := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)); after != versions {
				t.Fatalf("versions after the refused insert = %d, want %d", after, versions)
			}
		})
	}
}

func TestAnInsertAnchoredOnATopLevelBlockLandsBesideIt(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TYPED", "Top-level insert", apitest.TypedInsertSpec)
	if status, code, refusal := insertAfter(t, handler, issue.PrimaryArtifactID, "After.", "Closing."); status != http.StatusOK {
		t.Fatalf("insert after a top-level paragraph: status=%d code=%q error=%q, want 200", status, code, refusal)
	}
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":   []map[string]any{{"op": "insert", "after": "block:r1", "markdown": "Beside the requirement."}},
		"actor": apitest.SessionActor(),
	})
	if response.Code != http.StatusOK {
		t.Fatalf("insert after the requirement's own block: status=%d body=%s", response.Code, response.Body.String())
	}
	markdown := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	for _, want := range []string{
		":::requirement{#r1}\nThe read succeeds.\n:::\n\nBeside the requirement.\n\n:::ask",
		"\nAfter.\n\nClosing.\n",
	} {
		if !strings.Contains(markdown, want) {
			t.Fatalf("document after the top-level inserts = %q, want %q", markdown, want)
		}
	}
}

const (
	typedMoveSpec = "Moved.\n\n:::requirement{#r1}\nThe read succeeds.\n:::\n\n## Latency\n\nAfter.\n"
	typedMovePlan = "Moved.\n\n:::plan_task{#t1 steps=\"implementer reviewer\"}\nDo the change.\n:::\n"
)

func moveBeside(t *testing.T, handler http.Handler, artifactID, moved, field, anchor string) (int, string, string) {
	t.Helper()
	if text, ok := strings.CutPrefix(anchor, "block:"); ok {
		anchor = "block:" + testserver.ParagraphIDOf(t, handler, artifactID, text)
	}
	return testserver.PostEdits(t, handler, artifactID, []map[string]any{{
		"op": "move", "block": testserver.ParagraphIDOf(t, handler, artifactID, moved), field: anchor,
	}})
}

func TestAMoveAnchoredInsideATypedBlockLandsInsideIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name          string
		plan          bool
		field, anchor string
		holds         string
	}{
		{
			name: "before a requirement's paragraph, by its block", field: "before", anchor: "block:The read succeeds.",
			holds: ":::requirement{#r1}\nMoved.\n\nThe read succeeds.\n:::\n",
		},
		{
			name: "after a requirement's paragraph, by its block", field: "after", anchor: "block:The read succeeds.",
			holds: ":::requirement{#r1}\nThe read succeeds.\n\nMoved.\n:::\n",
		},
		{
			name: "before a requirement's paragraph, by a quote of it", field: "before", anchor: "read succeeds",
			holds: ":::requirement{#r1}\nMoved.\n\nThe read succeeds.\n:::\n",
		},
		{
			name: "after a requirement's paragraph, by a quote of it", field: "after", anchor: "read succeeds",
			holds: ":::requirement{#r1}\nThe read succeeds.\n\nMoved.\n:::\n",
		},
		{
			name: "before a plan task's paragraph, by its block", plan: true, field: "before", anchor: "block:Do the change.",
			holds: "\"}\nMoved.\n\nDo the change.\n:::\n",
		},
		{
			name: "after a plan task's paragraph, by its block", plan: true, field: "after", anchor: "block:Do the change.",
			holds: "\"}\nDo the change.\n\nMoved.\n:::\n",
		},
		{
			name: "before a plan task's paragraph, by a quote of it", plan: true, field: "before", anchor: "the change",
			holds: "\"}\nMoved.\n\nDo the change.\n:::\n",
		},
		{
			name: "after a plan task's paragraph, by a quote of it", plan: true, field: "after", anchor: "the change",
			holds: "\"}\nDo the change.\n\nMoved.\n:::\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := testserver.NewTestHandler(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TYPED", "Move into a typed block", typedMoveSpec)
			artifactID := issue.PrimaryArtifactID
			if test.plan {
				artifactID = testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md", typedMovePlan).ID
			}
			if status, code, refusal := moveBeside(t, handler, artifactID, "Moved.", test.field, test.anchor); status != http.StatusOK {
				t.Fatalf("move %s %q: status=%d code=%q error=%q, want 200", test.field, test.anchor, status, code, refusal)
			}
			markdown := testserver.DocumentMarkdown(t, handler, artifactID)
			if !strings.Contains(markdown, test.holds) || strings.HasPrefix(markdown, "Moved.") {
				t.Fatalf("document after the move = %q, want the typed block to hold it: %q", markdown, test.holds)
			}
			if test.plan {
				return
			}
			if r1 := apitest.RequirementOf(t, apitest.ReadCoverage(t, handler, issue.Key), "r1"); !strings.Contains(r1.Text, "Moved.") {
				t.Fatalf("coverage after the move: r1 = %+v, want it holding the moved words", r1)
			}
		})
	}
}

const (
	lastTaskPlan = "Intro.\n\n:::plan_task{#s8f steps=\"implementer reviewer\"}\n**S8f. The scored Job.** It writes the gateway entries.\n\n" +
		"It carries no compaction role.\n\nChecks: the Job's surface, at each new head.\n:::\n"
	strayAfterTask = lastTaskPlan + "\nThe pin is the checkout's.\n"
)

func TestAnEditAnchoredInsideAPlanTaskThatEndsThePlanLandsInsideIt(t *testing.T) {
	t.Parallel()
	const pin = "The pin is the checkout's."
	for _, test := range []struct {
		name             string
		plan, op, anchor string
		holds            string
	}{
		{
			name: "an insert after the task's middle paragraph", plan: lastTaskPlan, op: "insert", anchor: "It carries no compaction role.",
			holds: "It carries no compaction role.\n\n" + pin + "\n\nChecks: the Job's surface, at each new head.\n:::\n",
		},
		{
			name: "an insert after the task's last paragraph", plan: lastTaskPlan, op: "insert", anchor: "Checks: the Job's surface, at each new head.",
			holds: "Checks: the Job's surface, at each new head.\n\n" + pin + "\n:::\n",
		},
		{
			name: "a move after a quote of the task's last paragraph", plan: strayAfterTask, op: "move", anchor: "the Job's surface",
			holds: "Checks: the Job's surface, at each new head.\n\n" + pin + "\n:::\n",
		},
		{
			name: "a move after a quote of the task's middle paragraph", plan: strayAfterTask, op: "move", anchor: "no compaction role",
			holds: "It carries no compaction role.\n\n" + pin + "\n\nChecks: the Job's surface, at each new head.\n:::\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := testserver.NewTestHandler(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TYPED", "Edit a plan task that ends the plan", typedMoveSpec)
			artifactID := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md", test.plan).ID
			var status int
			var code, refusal string
			if test.op == "insert" {
				status, code, refusal = insertAfter(t, handler, artifactID, test.anchor, pin)
			} else {
				status, code, refusal = moveBeside(t, handler, artifactID, pin, "after", test.anchor)
			}
			if status != http.StatusOK {
				t.Fatalf("%s after %q: status=%d code=%q error=%q, want 200", test.op, test.anchor, status, code, refusal)
			}
			markdown := testserver.DocumentMarkdown(t, handler, artifactID)
			if !strings.Contains(markdown, test.holds) || !strings.HasSuffix(markdown, ":::\n") || strings.Count(markdown, pin) != 1 {
				t.Fatalf("plan after the %s = %q, want the task, the plan's last block, to hold the paragraph once: %q", test.op, markdown, test.holds)
			}
		})
	}
}

func TestAMovedBlockATypedBlockCannotHoldIsRefused(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, field, anchor string
		wants               []string
	}{
		{
			name: "a heading after a requirement's paragraph, by its block", field: "after", anchor: "block:The read succeeds.",
			wants: []string{`operation 0: move after "block:`, `lands inside the requirement block "r1", whose content rule, paragraph+, cannot hold a heading there; anchor the move on the requirement block itself (after: "block:r1") to land the block beside it`},
		},
		{
			name: "a heading before a requirement's paragraph, by a quote of it", field: "before", anchor: "read succeeds",
			wants: []string{`operation 0: move before "read succeeds" lands inside the requirement block "r1", whose content rule, paragraph+, cannot hold a heading there; anchor the move on the requirement block itself (before: "block:r1") to land the block beside it`},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
			issue := apitest.CreateInteractionIssue(t, handler, "TYPED", "Refused move", typedMoveSpec)
			before, versions := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID))
			status, code, refusal := moveBeside(t, handler, issue.PrimaryArtifactID, "## Latency", test.field, test.anchor)
			if status != http.StatusBadRequest || code != "INSERT_DOES_NOT_FIT" {
				t.Fatalf("move of a heading %s %q: status=%d code=%q error=%q, want 400 INSERT_DOES_NOT_FIT", test.field, test.anchor, status, code, refusal)
			}
			for _, want := range test.wants {
				if !strings.Contains(refusal, want) {
					t.Fatalf("refusal = %q, want it to say %q", refusal, want)
				}
			}
			if after := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
				t.Fatalf("document after the refused move = %q, want %q unchanged", after, before)
			}
			if after := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)); after != versions {
				t.Fatalf("versions after the refused move = %d, want %d", after, versions)
			}
		})
	}
}

func TestAMovedListItemJoinsItsAnchorsList(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TYPED", "Move a list item", "- alpha\n  - xray\n  - yankee\n- bravo\n\nAfter.\n")
	if status, code, refusal := moveBeside(t, handler, issue.PrimaryArtifactID, "bravo", "after", "block:xray"); status != http.StatusOK {
		t.Fatalf("move of an item after a nested item's text: status=%d code=%q error=%q, want 200", status, code, refusal)
	}
	if markdown, want := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), "- alpha\n  - xray\n  - bravo\n  - yankee\n\nAfter.\n"; markdown != want {
		t.Fatalf("document after the move = %q, want %q", markdown, want)
	}
}

func TestAMoveAnchoredOnATopLevelBlockLandsBesideIt(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TYPED", "Top-level move", typedMoveSpec)
	artifactID := issue.PrimaryArtifactID
	if status, code, refusal := moveBeside(t, handler, artifactID, "Moved.", "after", "block:After."); status != http.StatusOK {
		t.Fatalf("move after a top-level paragraph: status=%d code=%q error=%q, want 200", status, code, refusal)
	}
	if markdown := testserver.DocumentMarkdown(t, handler, artifactID); !strings.HasSuffix(markdown, "\nAfter.\n\nMoved.\n") {
		t.Fatalf("document after the move after a top-level paragraph = %q, want it ending After. and Moved.", markdown)
	}
	status, code, refusal := testserver.PostEdits(t, handler, artifactID, []map[string]any{{
		"op": "move", "block": testserver.ParagraphIDOf(t, handler, artifactID, "Moved."), "after": "block:r1",
	}})
	if status != http.StatusOK {
		t.Fatalf("move after the requirement's own block: status=%d code=%q error=%q, want 200", status, code, refusal)
	}
	if markdown, want := testserver.DocumentMarkdown(t, handler, artifactID), ":::requirement{#r1}\nThe read succeeds.\n:::\n\nMoved.\n\n## Latency\n\nAfter.\n"; markdown != want {
		t.Fatalf("document after the move after the requirement's own block = %q, want %q", markdown, want)
	}
}
