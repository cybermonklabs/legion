//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
)

// The words of a check prove a joined approval, whichever writer stored the version that holds them
// and whichever codec reads it. A changed word ends the approval.
func TestAJoinedApprovalHoldsWhenTheWriterChanges(t *testing.T) {
	t.Parallel()
	const check, goWrites, editorWrites = "k1", "passes at [x].", `passes at \[x].`
	goWriter, editorWriter, olderWriter := doctext.Go().Writer(), doctext.EditorWriter, 12
	const forgetWords = `update workflow_task_carried_heads set joined_approvals =
		(select jsonb_agg(a - 'verification_words' order by n) from jsonb_array_elements(joined_approvals) with ordinality as e(a, n))
		where issue_key = $1 and jsonb_array_length(joined_approvals) > 0`
	for _, row := range []struct {
		name         string
		firstWriter  int
		forgetsWords bool
	}{
		{name: "recorded with words", firstWriter: goWriter},
		{name: "recorded by the release before, without words", firstWriter: goWriter, forgetsWords: true},
		{name: "on a version by writer 12", firstWriter: olderWriter},
		{name: "on a version by writer 12, without words", firstWriter: olderWriter, forgetsWords: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newApprovedJoin(t)
			byEditor := r
			r.deps.Text, byEditor.deps.Text = doctext.Go(), doctexttest.Respelled()
			r.gate, byEditor.gate = apidelivery.NewGateReader(r.deps, nil), apidelivery.NewGateReader(byEditor.deps, nil)

			doc := apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+r.Issue.Key, "verification.md",
				apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, "The joined work "+goWrites)+"\nA note.\n").Artifact.ID
			settle := func(version, writer int, written string) {
				t.Helper()
				testserver.AwaitSettled(t, r.Database, doc)
				text := apitest.VersionText(t, r.Database, doc, version)
				apitest.StoreVersionAs(t, r.Database, doc, version, strings.ReplaceAll(text, goWrites, written), &writer)
				apitest.ApproveVersion(t, r.Handler, doc, "alice", version)
			}
			edit := func(version int, find, with string) {
				t.Helper()
				apitest.EditToVersion(t, r.Handler, doc, version, map[string]any{"op": "replace", "find": find, "with": with})
			}
			holds := func(step string, gate approvedJoin, want int) {
				t.Helper()
				gate.settle(t)
				var all, live int
				if err := r.Database.Pool.QueryRow(t.Context(), `
					select count(*), count(*) filter (where a ->> 'ended_at' is null)
					from workflow_task_carried_heads c, jsonb_array_elements(c.joined_approvals) a where c.issue_key = $1`,
					r.Issue.Key).Scan(&all, &live); err != nil {
					t.Fatal(err)
				}
				if all != 1 || live != want {
					t.Fatalf("%s: %d joined approvals, %d of them live; want the first approval alone, live %d", step, all, live, want)
				}
			}

			settle(1, row.firstWriter, goWrites)
			apitest.WantStatus(t, "record the pass of the check", testserver.RecordResultAsRole(t, r.Handler, r.Issue.Key, "",
				apitest.ResultBody(check, "pass", r.head, map[string]any{"observed": "The joined work passed."})), http.StatusCreated)
			r.approve(t)
			if row.forgetsWords {
				if _, err := r.Database.Pool.Exec(t.Context(), forgetWords, r.Issue.Key); err != nil {
					t.Fatal(err)
				}
			}
			holds("nobody edits, the editor reads", byEditor, 1)
			edit(2, "A note.", "A longer note.")
			settle(2, editorWriter, editorWrites)
			holds("the editor wrote the version", byEditor, 1)
			holds("the Go code reads the editor's version", r, 1)
			edit(3, "A longer note.", "A note.")
			settle(3, goWriter, goWrites)
			holds("the Go code wrote the version after it", r, 1)
			edit(4, "The joined work", "All the joined work")
			settle(4, editorWriter, editorWrites)
			holds(fmt.Sprintf("a word of check %s changed", check), byEditor, 0)
		})
	}
}
