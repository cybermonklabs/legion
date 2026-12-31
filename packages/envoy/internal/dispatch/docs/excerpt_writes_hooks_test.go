//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func TestAVersionAndItsDrainsWriteOnlyTheMentionRowsWhoseExcerptChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	service.blockIndexBound = smallBlockIndexBound
	installRefsUpdateTrigger(t, database)

	buildFifty := func(uncited string, editedIdx int, editedBody string) string {
		var b strings.Builder
		b.WriteString(uncited)
		b.WriteString("\n\n")
		for i := 1; i <= 50; i++ {
			if i == editedIdx {
				fmt.Fprintf(&b, "%s dispatch://CORE-%d.\n\n", editedBody, i)
			} else {
				fmt.Fprintf(&b, "Paragraph %d mentions dispatch://CORE-%d.\n\n", i, i)
			}
		}
		return b.String()
	}
	seq := latestRefsUpdateSeq(t, database)
	fiftyDoc := writeIndexedDocument(t, database, service, "fifty", buildFifty("Uncited paragraph one.", 0, ""))
	settle(t, database, fiftyDoc)
	creationUpdates, seq := refsUpdatesSince(t, database, seq)
	if len(creationUpdates) != 0 {
		t.Fatalf("ready creation updated %d refs rows, want 0: computed excerpts belong in the insert: %+v", len(creationUpdates), creationUpdates)
	}
	assertStoredExcerptsEqualCut(t, database, service, fiftyDoc, 1, 1)
	if freshness := excerptFreshnessOf(t, database, fiftyDoc); freshness == nil || *freshness != 1 {
		t.Fatalf("ready creation freshness = %v, want 1", freshness)
	}

	uploadDocumentVersion(t, database, service, fiftyDoc, buildFifty("Uncited paragraph two.", 0, ""))
	if version := blockIndexAt(t, database, fiftyDoc); version == nil || *version != 2 {
		t.Fatalf("version 2 block index = %v, want rendered at 2", version)
	}
	updates, seq := refsUpdatesSince(t, database, seq)
	if len(updates) != 0 {
		t.Fatalf("version 2 (uncited edit) updated %d refs rows, want 0: %+v", len(updates), updates)
	}
	if freshness := excerptFreshnessOf(t, database, fiftyDoc); freshness == nil || *freshness != 2 {
		t.Fatalf("version 2 freshness = %v, want 2", freshness)
	}

	uploadDocumentVersion(t, database, service, fiftyDoc, buildFifty("Uncited paragraph two.", 25, "Edited paragraph 25 now cites"))
	updates, _ = refsUpdatesSince(t, database, seq)
	if len(updates) != 1 {
		t.Fatalf("version 3 (one cited block edited) updated %d refs rows, want 1: %+v", len(updates), updates)
	}
	u := updates[0]
	if u.FromKind != "artifact" || u.FromID != fiftyDoc || u.ToKind != "issue" || u.ToID != "CORE-25" {
		t.Fatalf("version 3 updated (%s, %s, %s, %s), want (artifact, %s, issue, CORE-25)", u.FromKind, u.FromID, u.ToKind, u.ToID, fiftyDoc)
	}
	assertOnlyExcerptColumnsChanged(t, "version 3 cited edit", u.ChangedColumns, true)
	storedFifty := readStoredRefs(t, database, fiftyDoc)
	for i := 1; i <= 50; i++ {
		target := refs.Target{Kind: "issue", ID: fmt.Sprintf("CORE-%d", i)}
		row, ok := storedFifty[target]
		if !ok {
			t.Fatalf("fiftyDoc missing target %v", target)
		}
		wantStamp := 1
		if i == 25 {
			wantStamp = 3
		}
		if row.ExcerptVersion == nil || *row.ExcerptVersion != wantStamp {
			t.Fatalf("fiftyDoc target %v excerpt_version = %v, want %d", target, row.ExcerptVersion, wantStamp)
		}
	}
	assertStoredExcerptsEqualCut(t, database, service, fiftyDoc, 3, 0)
	if freshness := excerptFreshnessOf(t, database, fiftyDoc); freshness == nil || *freshness != 3 {
		t.Fatalf("version 3 freshness = %v, want 3", freshness)
	}

	largeV1 := "Unchanged block cites dispatch://CORE-101.\n\n" +
		"Original block cites dispatch://CORE-102.\n\n" +
		"Removed block cites dispatch://CORE-103.\n"
	largeV2 := "Unchanged block cites dispatch://CORE-101.\n\n" +
		"Updated block now cites dispatch://CORE-102.\n\n" +
		"Brand new block cites dispatch://CORE-104.\n\n" +
		largeListSuffix(smallBlockIndexBound)

	type drainOrder struct {
		name      string
		slug      string
		blockPass bool
	}
	for _, order := range []drainOrder{
		{name: "Order A (reconcile excerpts then block index)", slug: "large-a", blockPass: false},
		{name: "Order B (block index then reconcile excerpts)", slug: "large-b", blockPass: true},
	} {
		doc := writeIndexedDocument(t, database, service, order.slug, largeV1)
		settle(t, database, doc)
		seq = latestRefsUpdateSeq(t, database)

		uploadDocumentVersion(t, database, service, doc, largeV2)
		if version := blockIndexAt(t, database, doc); version != nil {
			t.Fatalf("%s: large version block index = %d, want nil (deferred past %d blocks)", order.name, *version, smallBlockIndexBound)
		}
		uploadUpdates, nextSeq := refsUpdatesSince(t, database, seq)
		seq = nextSeq
		if len(uploadUpdates) != 0 {
			t.Fatalf("%s: large upload updated %d rows, want none: it owes the document in one row: %+v", order.name, len(uploadUpdates), uploadUpdates)
		}
		if owed := owedVersionOfDocument(t, database, doc); owed != 2 {
			t.Fatalf("%s: large upload left the owed row at %d, want 2", order.name, owed)
		}

		if order.blockPass {
			tick := reconcileBlockIndex(t, service, "")
			if tick.Documents != 1 {
				t.Fatalf("%s: block-index pass indexed %d documents, want 1", order.name, tick.Documents)
			}
			docsRec, _, err := service.ReconcileReferenceExcerpts(ctx)
			if err != nil {
				t.Fatalf("%s: excerpt reconciliation after block index: %v", order.name, err)
			}
			if docsRec != 0 {
				t.Fatalf("%s: excerpt reconciliation recorded %d documents after block index already recorded it, want 0", order.name, docsRec)
			}
		} else {
			docsRec, _, err := service.ReconcileReferenceExcerpts(ctx)
			if err != nil {
				t.Fatalf("%s: excerpt reconciliation: %v", order.name, err)
			}
			if docsRec != 1 {
				t.Fatalf("%s: excerpt reconciliation recorded %d documents, want 1", order.name, docsRec)
			}
			tick := reconcileBlockIndex(t, service, "")
			if tick.Documents != 1 {
				t.Fatalf("%s: block-index pass indexed %d documents, want 1", order.name, tick.Documents)
			}
		}

		drainUpdates, nextSeq := refsUpdatesSince(t, database, seq)
		seq = nextSeq
		var excerptUpdates []refsUpdate
		published := map[string]bool{}
		for _, update := range drainUpdates {
			if slices.Equal(update.ChangedColumns, []string{"source_seq"}) {
				if update.FromKind != "artifact" || update.FromID != doc ||
					update.ToKind != "issue" || published[update.ToID] {
					t.Fatalf("%s: unexpected publication update %+v", order.name, update)
				}
				published[update.ToID] = true
			} else {
				excerptUpdates = append(excerptUpdates, update)
			}
		}
		for _, target := range []string{"CORE-101", "CORE-102", "CORE-104"} {
			if !published[target] {
				t.Fatalf("%s: drain did not publish %s: %v", order.name, target, published)
			}
		}
		if len(published) != 3 {
			t.Fatalf("%s: published targets = %v, want exactly three", order.name, published)
		}
		drainUpdates = excerptUpdates
		byTarget := map[string][]refsUpdate{}
		for _, upd := range drainUpdates {
			if upd.FromKind != "artifact" || upd.FromID != doc || upd.ToKind != "issue" {
				t.Fatalf("%s: unexpected drain update %+v", order.name, upd)
			}
			byTarget[upd.ToID] = append(byTarget[upd.ToID], upd)
		}
		if len(byTarget) != 2 {
			t.Fatalf("%s: drains updated targets %v, want CORE-102 and CORE-104", order.name, byTarget)
		}
		for _, id := range []string{"CORE-102", "CORE-104"} {
			if len(byTarget[id]) != 1 {
				t.Fatalf("%s: target %s updated %d times across both drains, want 1: %+v", order.name, id, len(byTarget[id]), byTarget[id])
			}
		}
		assertOnlyExcerptColumnsChanged(t, order.name+" CORE-102 (changed)", byTarget["CORE-102"][0].ChangedColumns, true)
		assertOnlyExcerptColumnsChanged(t, order.name+" CORE-104 (new)", byTarget["CORE-104"][0].ChangedColumns, true)
		assertStoredExcerptsEqualCut(t, database, service, doc, 2, 0)
		if row := readStoredRefs(t, database, doc)[refs.Target{Kind: "issue", ID: "CORE-101"}]; row.ExcerptVersion == nil || *row.ExcerptVersion != 1 {
			t.Fatalf("%s: the unchanged CORE-101 is stamped %v after the drains, want 1, the version that wrote it", order.name, row.ExcerptVersion)
		}
		if freshness := excerptFreshnessOf(t, database, doc); freshness == nil || *freshness != 2 {
			t.Fatalf("%s: freshness after drains = %v, want 2", order.name, freshness)
		}
		if owed := owedVersionOfDocument(t, database, doc); owed != 0 {
			t.Fatalf("%s: owed row after drains = %d, want none", order.name, owed)
		}

		if _, err := database.Pool.Exec(ctx, `
			insert into refs_forms_owed (kind, id) values ('artifact', $1::uuid)
			on conflict (kind, id) do update set enqueued_at = now()
		`, doc); err != nil {
			t.Fatalf("%s: owe document to forms queue: %v", order.name, err)
		}
		formsTick := reconcileRefsForms(t, service)
		if formsTick.Documents < 1 {
			t.Fatalf("%s: forms drain indexed %d documents, want >= 1", order.name, formsTick.Documents)
		}
		if _, stillOwed := formsOwedRows(t, database)["artifact "+doc]; stillOwed {
			t.Fatalf("%s: document %s still in refs_forms_owed after forms drain", order.name, doc)
		}
		replayUpdates, _ := refsUpdatesSince(t, database, seq)
		if len(replayUpdates) != 0 {
			t.Fatalf("%s: forms replay updated %d refs rows, want 0: %+v", order.name, len(replayUpdates), replayUpdates)
		}
		assertStoredExcerptsEqualCut(t, database, service, doc, 2, 0)
	}

	unrenderedV1 := "Alpha cites dispatch://CORE-201.\n\nBeta cites dispatch://CORE-202.\n\nGamma cites dispatch://CORE-203.\n"
	unrenderedDoc := writeIndexedDocument(t, database, service, "unrendered", unrenderedV1)
	settle(t, database, unrenderedDoc)
	storedV1 := storedVersionMarkdown(t, database, unrenderedDoc, 1)
	seq = latestRefsUpdateSeq(t, database)

	uploadDocumentVersion(t, database, service, unrenderedDoc, storedV1)
	if version := blockIndexAt(t, database, unrenderedDoc); version != nil {
		t.Fatalf("unrendered upload block index = %d, want nil", *version)
	}
	oweUpdates, seq := refsUpdatesSince(t, database, seq)
	if len(oweUpdates) != 0 {
		t.Fatalf("unrendered upload updated %d rows, want none: it owes the document in one row: %+v", len(oweUpdates), oweUpdates)
	}
	if owed := owedVersionOfDocument(t, database, unrenderedDoc); owed != 2 {
		t.Fatalf("unrendered upload left the owed row at %d, want 2", owed)
	}
	for _, target := range []string{"CORE-201", "CORE-202", "CORE-203"} {
		stored, err := refs.StoredExcerptsOf(ctx, database.Pool, model.Actor{}, "issue", target, []string{unrenderedDoc})
		if err != nil {
			t.Fatalf("read the stored excerpts of %s: %v", target, err)
		}
		if excerpt, ok := stored[unrenderedDoc]; ok {
			t.Fatalf("while the unrendered upload is owed %s is served %+v, want the document's name", target, excerpt)
		}
	}

	docsRec, _, err := service.ReconcileReferenceExcerpts(ctx)
	if err != nil {
		t.Fatalf("reconcile unrendered doc excerpts: %v", err)
	}
	if docsRec != 1 {
		t.Fatalf("reconcile unrendered doc recorded %d documents, want 1", docsRec)
	}
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
		t.Fatalf("block-index pass for unrendered doc indexed %d documents, want 1", tick.Documents)
	}
	recordUpdates, _ := refsUpdatesSince(t, database, seq)
	if len(recordUpdates) != 3 {
		t.Fatalf("the unrendered upload's drains updated %d rows, want three publications: %+v", len(recordUpdates), recordUpdates)
	}
	publishedTargets := make([]string, 0, len(recordUpdates))
	for _, update := range recordUpdates {
		if update.FromKind != "artifact" || update.FromID != unrenderedDoc || update.ToKind != "issue" ||
			!slices.Equal(update.ChangedColumns, []string{"source_seq"}) {
			t.Fatalf("unrendered drain changed more than a mention's publication position: %+v", update)
		}
		publishedTargets = append(publishedTargets, update.ToID)
	}
	slices.Sort(publishedTargets)
	if !slices.Equal(publishedTargets, []string{"CORE-201", "CORE-202", "CORE-203"}) {
		t.Fatalf("unrendered drain published targets %v, want CORE-201, CORE-202 and CORE-203", publishedTargets)
	}
	assertStoredExcerptsEqualCut(t, database, service, unrenderedDoc, 2, 1)
	if freshness := excerptFreshnessOf(t, database, unrenderedDoc); freshness == nil || *freshness != 2 {
		t.Fatalf("unrendered doc freshness after drains = %v, want 2", freshness)
	}
	if owed := owedVersionOfDocument(t, database, unrenderedDoc); owed != 0 {
		t.Fatalf("unrendered doc owed row after drains = %d, want none", owed)
	}
}
