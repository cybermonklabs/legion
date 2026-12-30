package docs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestARefusedWritesAnsweredAskRemovalsStandWhereTheBaseHeldThem(t *testing.T) {
	t.Parallel()
	const head = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n\n"
	alice := model.Actor{Kind: "user", ID: "alice"}
	agent := model.Actor{Kind: "session", ID: "session-refused-removal"}
	edited := strings.Replace(head, "holds the corpus", "holds the whole corpus", 1)
	for _, row := range []struct {
		name         string
		browser      bool
		write        func(ctx context.Context, issue *specIssue) error
		refused      bool
		edit         bool
		beforeMarker bool
	}{
		{
			name: "a person's batch drop refused after its write", refused: true, edit: true, beforeMarker: true,
			write: func(ctx context.Context, issue *specIssue) error {
				_, err := issue.service.ApplyOps(ctx, issue.spec, []model.EditOp{{Op: "delete", Block: "q-own"}, insertRefusedAfterItsText}, alice, nil)
				return err
			},
		},
		{
			name: "a person's upload drop refused after its write", refused: true, edit: true, beforeMarker: true,
			write: func(ctx context.Context, issue *specIssue) error {
				_, err := issue.service.ReplaceText(ctx, issue.spec, head+insertRefusedAfterItsText.Markdown, alice, nil)
				return err
			},
		},
		{
			name: "an upload refused after deciding the room's removal", browser: true, refused: true,
			write: func(ctx context.Context, issue *specIssue) error {
				_, err := issue.service.ReplaceText(ctx, issue.spec, head+insertRefusedAfterItsText.Markdown, agent, nil)
				return err
			},
		},
		{
			name: "an upload taken after deciding the room's removal", browser: true, beforeMarker: true,
			write: func(ctx context.Context, issue *specIssue) error {
				_, err := issue.service.ReplaceText(ctx, issue.spec, edited, agent, nil)
				return err
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := newSpecIssue(t, head+specAskBlock("q-own", "Which store holds the corpus?"))
			ask := issue.answer(issue.spec, "q-own", "The database we run.")
			if row.browser {
				browserReplaceText(t, issue.service, issue.spec, head, alice)
			}
			var between time.Time
			if err := joinedWrite(issue.service, func(ctx context.Context) error {
				err := row.write(ctx, issue)
				if refused := errors.As(err, new(*ErrInvalidCICheck)); refused != row.refused || !refused && err != nil {
					t.Fatalf("the write answered %v, want the written tree's ci_check refusal %t", err, row.refused)
				}
				between = time.Now()
				versionActor := agent
				if row.edit {
					if _, err := issue.service.ApplyOps(ctx, issue.spec, []model.EditOp{{Op: "replace", Find: "The store holds the corpus.", With: "The store holds the whole corpus."}}, alice, nil); err != nil {
						return err
					}
					versionActor = alice
				}
				written, err := issue.service.SnapshotVersion(ctx, issue.spec, versionActor)
				if err != nil {
					return err
				}
				if !written.Wrote {
					t.Fatal("the write's snapshot wrote no version, so no removal is stated")
				}
				tx, _ := txFromContext(ctx)
				return causeInWritePhase(ctx, tx, written.Blocks, graphstore.NoEvent)
			}); err != nil {
				t.Fatalf("the write: %v", err)
			}
			held := heldRemovalsOf(t, issue.database, ask)
			if len(held) != 1 || !held[0].Asserted || held[0].ToID != "alice" || held[0].At.Before(between) != row.beforeMarker {
				t.Errorf("the ask %s holds the removals %+v, want one asserted to alice decided before %s %t", ask, held, between, row.beforeMarker)
			}
		})
	}
}
