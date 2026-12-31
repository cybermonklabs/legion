//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestAgentEditsPreserveStrictContentRefusals(t *testing.T) {
	t.Parallel()
	const alpha = "Alpha paragraph holds the words the edit rewrites."
	const bravo = "Bravo paragraph stands untouched beside it.\n"
	const refusal = "apply live document operations: outside Proof schema: unsupported Yjs text embed string"
	for _, cold := range []bool{false, true} {
		for _, conditional := range []bool{false, true} {
			for _, remove := range []bool{false, true} {
				t.Run(fmt.Sprintf("cold=%t/conditional=%t/delete=%t", cold, conditional, remove), func(t *testing.T) {
					t.Parallel()
					ctx := context.Background()
					service, artifactID := newTestService(t)
					service.settle = time.Hour
					holdRoomsResident(t, service)
					seedServiceText(t, service, artifactID, alpha+"\n\n"+bravo)
					closeDocumentRoom(t, service, artifactID)
					if err := AppendStoredChangeForTest(ctx, service.store, artifactID, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
						paragraph := fragment.Children()[0].(*crdt.YXmlElement)
						text := paragraph.Children()[0].(*crdt.YXmlText)
						text.InsertEmbed(txn, 0, "an embedded string", nil)
						return nil
					}); err != nil {
						t.Fatalf("store the string embed: %v", err)
					}
					prior, err := service.storedTree(ctx, artifactID)
					if err != nil {
						t.Fatalf("read the string embed's document: %v", err)
					}
					if got := pmdoc.TextContent(prior.Children[0]); got != "an embedded string"+alpha {
						t.Fatalf("the crafted paragraph reads %q, want its embedded string and original text", got)
					}
					if !cold {
						if err := service.warmLiveDocument(ctx, artifactID); err != nil {
							t.Fatalf("load the crafted document's room: %v", err)
						}
					}
					if warm := service.srv.GetDoc(artifactID) != nil; warm == cold {
						t.Fatalf("the crafted document's room is warm=%t, want %t", warm, !cold)
					}
					var precondition *model.EditPrecondition
					if conditional {
						token, err := nodeToken(prior)
						if err != nil {
							t.Fatalf("read the crafted document's token: %v", err)
						}
						precondition = &model.EditPrecondition{Document: token}
					}
					ops := []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands", With: "Bravo paragraph still stands"}}
					if remove {
						ops = []model.EditOp{{Op: "delete", Block: prior.Children[0].ID()}}
					}
					before := liveWritesOf(t, service, artifactID)
					beforeVersion := latestVersionNumber(t, service, artifactID)
					actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
					var outcome EditOutcome
					var version int
					err = joinedWrite(service, func(ctx context.Context) (err error) {
						outcome, err = service.ApplyOps(ctx, artifactID, ops, actor, precondition)
						if err != nil {
							return err
						}
						result, err := service.SnapshotVersion(ctx, artifactID, actor)
						version = result.Version.Number
						return err
					})
					if !remove {
						if !errors.Is(err, pmdoc.ErrSchema) || err.Error() != refusal {
							t.Fatalf("editing the embed's neighbour = %v, want %s", err, refusal)
						}
						if outcome.Changed || outcome.Applied != 0 || outcome.Token != "" || version != 0 {
							t.Fatalf("the refused edit returned outcome %+v and version %d, want no applied edit or version", outcome, version)
						}
						if after := liveWritesOf(t, service, artifactID); after != before {
							t.Fatalf("the refused edit changed stored writes from %+v to %+v", before, after)
						}
						after, err := service.storedTree(ctx, artifactID)
						if err != nil || !after.EqualWithBlockIDs(prior) {
							t.Fatalf("the refused edit changed the stored document: %v", err)
						}
						return
					}
					if err != nil {
						t.Fatalf("delete the embed's paragraph: %v", err)
					}
					if !outcome.Changed || outcome.Applied != 1 || outcome.Token == "" || version != beforeVersion+1 {
						t.Fatalf("deleting the embed returned outcome %+v and version %d, want one applied edit and version %d", outcome, version, beforeVersion+1)
					}
					if got := versionMarkdown(t, service.store, artifactID, version); got != bravo {
						t.Fatalf("the deletion's version renders %q, want %q", got, bravo)
					}
					after, err := service.storedTree(ctx, artifactID)
					if err != nil {
						t.Fatalf("read the document after deleting the embed: %v", err)
					}
					if len(after.Children) != 1 || !after.Children[0].EqualWithBlockIDs(prior.Children[1]) {
						t.Fatalf("deleting the embed did not retain the original Bravo block: %+v", after)
					}
				})
			}
		}
	}
}
