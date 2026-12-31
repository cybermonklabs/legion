//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A write keeps the link of each picture that it brings, on every way that text enters a document,
// and whether or not the document holds a linked picture before it. The size limit of a document is
// the one exception (TestAWriteTooLargeWithItsImageLinksIsStoredWithoutThem).
func TestAWriteKeepsTheLinkOfEachPictureThatItBrings(t *testing.T) {
	t.Parallel()
	const (
		linked   = "[![x](i.png \"t\")](https://u.com \"lt\")"
		plain    = "![x](i.png \"t\")"
		ask      = ":::ask{#flip urgency=\"med\" multiple=\"false\"}\n%s\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n"
		table    = "| Badge |\n| --- |\n| none |\n"
		decision = ":::decision{#d1 replaced=\"false\"}\nWe show it.\n:::\n"
	)
	alice := model.Actor{Kind: "user", ID: "alice"}
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	apply := func(t *testing.T, artifactID string, ops ...model.EditOp) {
		t.Helper()
		if err := joinedWrite(service, func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, ops, alice, nil)
			return err
		}); err != nil {
			t.Fatalf("apply the edit: %v", err)
		}
	}
	replaceLine := func(with string) func(*testing.T, string) {
		return func(t *testing.T, artifactID string) {
			apply(t, artifactID, model.EditOp{Op: "replace", Find: "Before  after.", With: with})
		}
	}
	putBack := func(op model.EditOp) func(*testing.T, string) {
		return func(t *testing.T, artifactID string) {
			tree, put := liveTree(t, service, artifactID), op
			if put.Into != "" {
				put.Into = "block:" + blockIDOfType(t, tree, put.Into)
			}
			apply(t, artifactID, model.EditOp{Op: "delete", Block: blockIDOfText(t, tree, "Shown: ")}, put)
		}
	}
	documents := 0
	newDocument := func(t *testing.T, markdown string) string {
		t.Helper()
		documents++
		return createIssueDocument(t, database, documents, markdown)
	}
	storeUnloadable := func(t *testing.T, artifactID string) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), `
			insert into doc_updates (artifact_id, version, update, content_changed) values ($1, 1, $2, true)
		`, artifactID, refusedDeleteRangeUpdate(7, 1<<53, 2)); err != nil {
			t.Fatalf("store a history that cannot load: %v", err)
		}
	}
	for _, way := range []struct {
		name          string
		before, after string
		cannotLoad    bool
		write         func(t *testing.T, artifactID string)
	}{
		{name: "a replace within a line", before: "Before PICTURE after.\n", after: "Before PICTURE later.\n", write: replaceLine("Before " + linked + " later.")},
		{name: "a replace within a line that refers to a footnote", before: "Before PICTURE after.[^a]\n\n[^a]: Note.\n", after: "Before PICTURE later[^a].[^a]\n\n[^a]: Note.\n",
			write: replaceLine("Before " + linked + " later[^a].")},
		{name: "an accepted suggestion", before: "Before PICTURE after.\n", after: "Before PICTURE later.\n",
			write: func(t *testing.T, artifactID string) {
				if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: alice}, "Before  after.", nil); err != nil {
					t.Fatalf("suggest another line: %v", err)
				}
				if err := joinedWrite(service, func(ctx context.Context) error {
					return service.AcceptSuggestion(ctx, artifactID, "", "s1", "Before "+linked+" later.", alice)
				}); err != nil {
					t.Fatalf("accept the suggestion: %v", err)
				}
			}},
		{name: "an ask's question", before: fmt.Sprintf(ask, "PICTURE Ship it?"), after: fmt.Sprintf(ask, "PICTURE Ship it now?"),
			write: func(t *testing.T, artifactID string) {
				question := linked + " Ship it now?"
				if err := sendAskBlockEdit(service, artifactID, "flip", AskBlockEdit{Question: &question, QuestionMarkdown: true}); err != nil {
					t.Fatalf("write the ask's question: %v", err)
				}
			}},
		{name: "an upload", before: "Before PICTURE after.\n", after: "Before PICTURE uploaded.\n",
			write: func(t *testing.T, artifactID string) {
				if _, err := joinedReplaceText(service, artifactID, "Before "+linked+" uploaded.\n", alice); err != nil {
					t.Fatalf("upload the document: %v", err)
				}
			}},
		{name: "an upload that repairs a document outside the schema", before: "Before PICTURE after.\n", after: "Before PICTURE repaired.\n",
			write: func(t *testing.T, artifactID string) {
				leaveTheSchema(t, service, artifactID)
				if _, err := joinedReplaceText(service, artifactID, "Before "+linked+" repaired.\n", alice); err != nil {
					t.Fatalf("repair the document: %v", err)
				}
			}},
		{name: "a rebuild from given Markdown", before: "Before PICTURE after.\n", after: "Before PICTURE rebuilt.\n", cannotLoad: true,
			write: func(t *testing.T, artifactID string) {
				markdown := "Before " + linked + " rebuilt.\n"
				if _, _, err := rebuildDocument(t, service, artifactID, &markdown); err != nil {
					t.Fatalf("rebuild the document: %v", err)
				}
			}},
		{name: "an insert at the end by the request that deletes the picture", before: "Shown: PICTURE\n\nLast.\n", after: "Last.\n\nPICTURE\n",
			write: putBack(model.EditOp{Op: "insert", After: "end", Markdown: linked})},
		{name: "a replace within a line by the request that deletes the picture", before: "Shown: PICTURE\n\nLast.\n", after: "Last PICTURE one.\n",
			write: putBack(model.EditOp{Op: "replace", Find: "Last.", With: "Last " + linked + " one."})},
		{name: "an insert into a decision by the request that deletes the picture", before: "Shown: PICTURE\n\n" + decision, after: strings.Replace(decision, "it.\n", "it.\n\nPICTURE\n", 1),
			write: putBack(model.EditOp{Op: "insert", Into: "decision", Markdown: linked})},
		{name: "a table's row by the request that deletes the picture", before: "Shown: PICTURE\n\n" + table, after: table + "| PICTURE |\n",
			write: putBack(model.EditOp{Op: "insert", After: "none", Markdown: "| " + linked + " |"})},
	} {
		for held, picture := range map[string]string{"a linked picture": linked, "the picture without a link": plain} {
			before := strings.ReplaceAll(way.before, "PICTURE", picture)
			artifactID := newDocument(t, before)
			t.Run(way.name+" in a document that holds "+held, func(t *testing.T) {
				if !way.cannotLoad {
					seedServiceText(t, service, artifactID, before)
				} else {
					storeUnloadable(t, artifactID)
				}
				way.write(t, artifactID)
				want := strings.ReplaceAll(way.after, "PICTURE", linked)
				if stored, err := service.Text(context.Background(), artifactID); err != nil || stored != want {
					t.Errorf("after the write the document reads %q (%v), want %q", stored, err, want)
				}
			})
		}
	}
	for _, from := range []RebuildFrom{FromStoredUpdates, FromSavedVersion} {
		t.Run("a rebuild from "+string(from)+" of a document that holds a linked picture", func(t *testing.T) {
			before := "Before " + linked + " after.\n"
			artifactID := newDocument(t, before)
			rebuilding, held, _ := newUnloadableService(t, database)
			if from == FromStoredUpdates {
				seedServiceText(t, rebuilding, artifactID, before)
				breakHistory(t, rebuilding, held, artifactID)
			} else {
				storeUnloadable(t, artifactID)
			}
			report, _, err := rebuildDocument(t, rebuilding, artifactID, nil)
			if err != nil || report.Source != from {
				t.Fatalf("the rebuild took its text from %q (%v), want %q", report.Source, err, from)
			}
			if stored, err := rebuilding.Text(context.Background(), artifactID); err != nil || stored != before {
				t.Errorf("after the rebuild the document reads %q (%v), want %q", stored, err, before)
			}
		})
	}
	t.Run("an upload that rebuilds the history past the decode cap", func(t *testing.T) {
		const after = "Before " + linked + " after.\n"
		artifactID := newDocument(t, "Before.\n")
		seedServiceText(t, service, artifactID, "Before.\n")
		if err := joinedWrite(service, func(ctx context.Context) error {
			op, err := service.openLiveOperation(ctx, artifactID)
			if err != nil {
				return err
			}
			defer op.abandon()
			held, err := service.readForkTree(op.fork)
			if err != nil {
				return err
			}
			written, err := pmdoc.ParseForWrite(after, held.Node())
			if err != nil {
				return err
			}
			op.capRebuild = capRebuildUpload
			_, _, err = service.rebuildUpload(ctx, &op, written)
			return err
		}); err != nil {
			t.Fatalf("rebuild the document: %v", err)
		}
		if stored, err := service.Text(context.Background(), artifactID); err != nil || stored != after {
			t.Errorf("after the rebuild the document reads %q (%v), want %q", stored, err, after)
		}
	})
	t.Run("an ask's option that holds a linked picture", func(t *testing.T) {
		before := fmt.Sprintf(ask, "Ship it?") + "\n" + linked + "\n"
		before = strings.Replace(before, "- Hold: Wait for review\n", "- Hold: Wait for review\n\n  "+linked+"\n", 1)
		artifactID := newDocument(t, before)
		seedServiceText(t, service, artifactID, before)
		options := []model.AskOption{{Label: "Ship", Description: "Release it"}, {Label: "Hold", Description: "Wait for one more review"}}
		if err := sendAskBlockEdit(service, artifactID, "flip", AskBlockEdit{Options: &options}); err != nil {
			t.Fatalf("write the ask's options: %v", err)
		}
		if stored, err := service.Text(context.Background(), artifactID); err != nil || strings.Count(stored, linked) != 2 || !strings.Contains(stored, "Wait for one more review") {
			t.Errorf("after the write the document reads %q (%v), want the new wording and both links", stored, err)
		}
	})
	// kept for one release: decisions-step
	t.Run("a question that the decisions step puts back into a spec that holds no picture", func(t *testing.T) {
		const spec = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n"
		question := fmt.Sprintf(ask, linked+" Ship it?")
		issue := newRestoreIssue(t, spec+"\n"+question)
		issue.answer(issue.spec, "flip", "Ship")
		issue.replace(issue.spec, spec)
		if result := issue.run(false); len(result.Restored) != 1 {
			t.Fatalf("the decisions step did %+v, want its one ask put back", result)
		}
		if stored := issue.latest(issue.spec); !strings.Contains(stored, linked+" Ship it?") {
			t.Errorf("the spec's newest version reads\n%s\nwant the question with its picture's link", stored)
		}
	})
	// kept for one release: decisions-step
	t.Run("a section that the decisions step moves into a spec that holds no picture", func(t *testing.T) {
		issue := newRestoreIssue(t, "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n")
		issue.document("decisions-md", "decisions.md", false, "decisions", "## The badge stands first\n\nWe show "+linked+" above the text.\n")
		if result := issue.run(true); result.Decisions != 1 || result.Left != 0 || !result.Retired {
			t.Fatalf("the decisions step did %+v, want its one section a decision and the document retired", result)
		}
		if stored := issue.latest(issue.spec); !strings.Contains(stored, "We show "+linked+" above the text.") {
			t.Errorf("the spec's newest version reads\n%s\nwant the decision with its picture's link", stored)
		}
	})
}

// A write that parses a document's text again keeps a field that the document holds and that this
// build does not create: a rebuild from given Markdown, and a decision that the server writes again.
func TestAWriteOfHeldTextKeepsAFieldThatThisBuildDoesNotCreate(t *testing.T) {
	t.Parallel()
	const task = ":::plan_task{#build role=\"builder\"}\nBuild it.\n:::\n"
	if _, err := pmdoc.ParseForWrite(task, nil); err == nil {
		t.Fatal("this build creates a task's role, so the rows below prove nothing")
	}
	t.Run("a rebuild from given Markdown", func(t *testing.T) {
		database := storetest.Open(t)
		service := newTestServiceOn(t, database)
		artifactID := createIssueDocument(t, database, 1, task)
		if _, err := database.Pool.Exec(context.Background(), `
			insert into doc_updates (artifact_id, version, update, content_changed) values ($1, 1, $2, true)
		`, artifactID, refusedDeleteRangeUpdate(7, 1<<53, 2)); err != nil {
			t.Fatalf("store a history that cannot load: %v", err)
		}
		markdown := task + "\nRebuilt.\n"
		if _, _, err := rebuildDocument(t, service, artifactID, &markdown); err != nil {
			t.Fatalf("rebuild the document: %v", err)
		}
		if stored, err := service.Text(context.Background(), artifactID); err != nil || stored != markdown {
			t.Errorf("after the rebuild the document reads %q (%v), want %q", stored, err, markdown)
		}
	})
	t.Run("a decision that the server writes again", func(t *testing.T) {
		held := "::::decision{#d1 replaced=\"false\"}\nWe build it.\n\n" + task + "::::\n"
		tree, err := pmdoc.Parse(held)
		if err != nil {
			t.Fatalf("read the decision: %v", err)
		}
		written, err := parsedTypedBlock(tree.Children[0])
		if err != nil {
			t.Fatalf("write the decision again: %v", err)
		}
		if text, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{written}}); err != nil || text != held {
			t.Errorf("the decision written again reads %q (%v), want %q", text, err, held)
		}
	})
}
