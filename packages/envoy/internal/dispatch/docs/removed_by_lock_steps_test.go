package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestAPersonsRemovalOfAnAnsweredAskTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newDocsWriterRig(t)
	writer := rig.personsRemoval()
	requireTheDocsOrderAdmits(t, writer)
	requireEachDocsStepIsWaitedAtInTurn(t, ctx, rig, writer)
}

func (r *docsWriterRig) personsRemoval() docsWriter {
	return docsWriter{
		name: "removalsOf after a person's edit",
		steps: []docsStep{
			r.ownerStep(),
			{
				name: "the revision fence", order: docsFenceStep, hold: holdFenceRow, at: "with head as (select ",
				takes: []docsTableLock{{"document_block_versions", docsRowExclusiveMode}},
			},
			r.docsBlockNodesStep(),
			{
				name: "the person's node", order: docsNodeStep, fenced: true,
				hold: holdDocsNewNode, at: docsNodeStatement,
				takes: []docsTableLock{{"graph_nodes", docsRowExclusiveMode}},
			},
			{
				name: "the block rows", order: docsProjectionStep, names: "the block nodes", fenced: true,
				hold: holdDocsTableWrites(r, "document_blocks"), at: "delete from document_blocks",
				takes: []docsTableLock{{"document_blocks", docsRowExclusiveMode}},
			},
			{
				name: "the tie rows", order: docsProjectionStep, names: "the block nodes", fenced: true,
				hold: holdDocsTableWrites(r, "block_refs"), at: docsTieRowDropStatement,
				takes: []docsTableLock{{"block_refs", docsRowExclusiveMode}},
			},
			r.docsEventAppendStep(),
			{
				name: "the block index's tuples and the removal", order: docsTupleStep, caused: true, fenced: true,
				hold: holdDocsTableWrites(r, "graph_tuples"), at: docsTupleStatement,
				takes: []docsTableLock{{"graph_tuples", docsRowExclusiveMode}},
			},
		},
		ready: func(t *testing.T, ctx context.Context) docsRun {
			block := r.fresh("lock-removed")
			r.editAsVersion(t, ctx, r.asked, model.Actor{Kind: "session", ID: r.fresh("lock-steps-asker")}, strings.Replace(askBlockMarkdown(block), " take?", " take for dispatch://CORE-1?", 1))
			r.awaitDurable(t, r.asked)
			if err := r.settle(ctx, r.asked); err != nil {
				t.Fatalf("settle the ask block %s: %v", block, err)
			}
			answerIndexedAsk(t, r.service, r.asked, block)
			r.awaitDurable(t, r.asked)
			login := r.fresh("lock-remover")
			person := model.Actor{Kind: "user", ID: login}
			return docsRun{
				document: r.asked,
				made:     graphstore.PersonNode(login, person, time.Now().UTC(), graphstore.NoEvent),
				write: func() error {
					return r.removeAsPerson(ctx, person, block)
				},
			}
		},
	}
}

func (r *docsWriterRig) removeAsPerson(ctx context.Context, person model.Actor, block string) error {
	tx, err := r.service.store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	joined, ledger := r.service.Join(ctx, tx)
	defer ledger.Discard()
	if edit, err := r.service.ApplyOps(joined, r.asked, []model.EditOp{{Op: "delete", Block: block}}, person, nil); err != nil || !edit.Changed {
		return fmt.Errorf("the person's delete of %s (changed %v): %w", block, edit.Changed, err)
	}
	written, err := r.service.SnapshotVersion(joined, r.asked, person)
	if err != nil || !written.Wrote {
		return fmt.Errorf("version the delete of %s (wrote %v): %w", block, written.Wrote, err)
	}
	issue := "CORE-1"
	var event int64
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		if err := r.service.events.QueueAppend(b, model.Event{
			IssueKey: &issue, Type: "artifact.version", Actor: person,
			Payload: model.ArtifactVersionEventPayload{ArtifactID: r.asked, Version: written.Version},
		}, func(appended model.Event) { event = appended.ID }); err != nil {
			return err
		}
		graphstore.QueueCaused(b, written.Blocks, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return err
	}
	if err := ledger.Commit(ctx); err != nil {
		return err
	}
	var removals int
	if err := r.database.Pool.QueryRow(ctx, `
		select count(*) from graph_tuples t join asks k on t.from_id = k.id::text
		where k.block_artifact_id = $1 and k.block_id = $2 and t.from_kind = $3 and t.kind = $4
		  and t.to_kind = $5 and t.to_id = $6 and t.asserted and t.source_event = $7
	`, r.asked, block, graphstore.KindAsk, graphstore.TupleRemovedBy, graphstore.KindPerson, model.CanonicalLogin(person.ID), event).Scan(&removals); err != nil {
		return err
	}
	if removals != 1 {
		return fmt.Errorf("the ask of %s holds %d removals by %s under the version's event, want one", block, removals, person.ID)
	}
	return nil
}
