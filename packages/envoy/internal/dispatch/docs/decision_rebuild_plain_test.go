//go:build !race && testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"runtime/metrics"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it holds a history of about a million CRDT items, as the upload regression does.
func TestTheDecisionsStepRebuildsASpecWhoseNextWritePassesTheDecodeCap(t *testing.T) {
	last := time.Now()
	samples := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}, {Name: "/cpu/classes/gc/total:cpu-seconds"}}
	metrics.Read(samples)
	cycles, gcCPU := samples[0].Value.Uint64(), samples[1].Value.Float64()
	phase := func(name string) {
		now := time.Now()
		metrics.Read(samples)
		currentCycles, currentGC := samples[0].Value.Uint64(), samples[1].Value.Float64()
		t.Logf("decisions phase %s: %s, GC cycles %d, GC CPU %.3f s", name, now.Sub(last), currentCycles-cycles, currentGC-gcCPU)
		last, cycles, gcCPU = now, currentCycles, currentGC
	}
	t.Cleanup(func() { phase("cleanup") })
	defer phase("check committed state")
	const (
		kept      = "Kept paragraph."
		seed      = "# Spec\n\n" + kept + "\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n"
		commentID = "00000000-0000-4000-8000-000000000049"
		paragraph = "Each reading stays in the database."
		other     = "We write no file beside the database."

		historyParagraphs    = 12288
		conversionParagraphs = 256
	)
	issue := newRestoreIssue(t, seed+"\nThe first saved version keeps this sentence.\n")
	issue.replaceAsPerson(issue.spec, seed)
	service := issue.service
	ctx := context.Background()
	resume := service.compactions.pause(ctx)
	defer resume()
	versioned := NewPgVersioned(service.store)
	if service.srv.GetDoc(issue.spec) != nil {
		if err := closeRoomJoined(t, service, issue.spec, true); err != nil {
			t.Fatalf("close the spec's room: %v", err)
		}
		waitForNoLiveDocument(t, service, issue.spec)
	}

	loaded := loadDocument(t, versioned, issue.spec)
	writer := crdt.New(crdt.WithClientID(7))
	if err := crdt.ApplyUpdateV1(writer, crdt.EncodeStateAsUpdateV1(loaded.Doc, nil), nil); err != nil {
		t.Fatalf("copy the spec's loadable history: %v", err)
	}
	base := writer.StateVector()
	loaded = LoadedDocument{}
	tree, err := treeOf(writer)
	if err != nil {
		t.Fatalf("read the spec before growing its history: %v", err)
	}
	fragment := writer.GetXmlFragment(fragmentName)
	phase("open issue, seed spec, and close the room")
	var parsed, applied, appended, counted, built time.Duration
	var writes, bytes int
	writeTree := func(next *pmdoc.Node) {
		t.Helper()
		started := time.Now()
		var update []byte
		stop := writer.OnUpdate(func(changed []byte, _ any) { update = append([]byte(nil), changed...) })
		err := writer.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, next) })
		stop()
		applied += time.Since(started)
		if err != nil {
			t.Fatalf("write a version over the spec's preceding tree: %v", err)
		}
		started = time.Now()
		appendUpdates(t, versioned, issue.spec, update)
		appended += time.Since(started)
		writes++
		bytes += len(update)
		tree = next
	}
	write := func(markdown string) {
		t.Helper()
		started := time.Now()
		next, err := pmdoc.ParseForWrite(markdown, tree)
		parsed += time.Since(started)
		if err != nil {
			t.Fatalf("parse a version over the spec's preceding tree: %v", err)
		}
		writeTree(next)
	}
	items := func() uint64 {
		t.Helper()
		started := time.Now()
		count, ok := updateItems(crdt.EncodeStateAsUpdateV1(writer, base))
		counted += time.Since(started)
		if !ok {
			t.Fatal("the spec's added history names more than its writer's one client")
		}
		return count
	}
	version := func(index, paragraphs int) string {
		return seed + "\n" + strings.Repeat(string(rune('a'+index%26))+"\n\n", paragraphs)
	}
	const margin = 256
	write(version(0, historyParagraphs))
	first := items()
	write(version(1, historyParagraphs))
	second := items()
	if second <= first || (second-first)%historyParagraphs != 0 {
		t.Fatalf("the first two history versions hold %d and %d added items, want positive whole-item growth per paragraph", first, second)
	}
	added := second - first
	itemsPerParagraph := added / historyParagraphs
	versions := 1 + int((maxUpdateItems-margin-first)/added)
	for index := 2; index < versions; index++ {
		started := time.Now()
		next := *tree
		next.Children = slices.Clone(tree.Children)
		start := len(next.Children) - historyParagraphs
		letter := string(rune('a' + index%26))
		for i := range next.Children[start:] {
			next.Children[start+i] = &pmdoc.Node{
				Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: letter}},
			}
		}
		pmdoc.EnsureBlockIDs(&next)
		if index == 2 {
			reference, err := pmdoc.ParseForWrite(version(index, historyParagraphs), tree)
			if err != nil || !next.Equal(reference) {
				t.Fatalf("constructing the full history version changed its parsed tree: %v", err)
			}
			previous := heldBlockIDs(tree)
			for i, node := range reference.Children[start:] {
				currentID := next.Children[start+i].ID()
				_, reusedByParser := previous[node.ID()]
				_, reusedByFixture := previous[currentID]
				if node.ID() == "" || currentID == "" || reusedByParser || reusedByFixture {
					t.Fatalf("the parser or fixture retained a block ID on changed history paragraph %d", i)
				}
				node.Attrs.BlockID = next.Children[start+i].Attrs.BlockID
			}
			if !next.EqualWithBlockIDs(reference) {
				t.Fatal("constructing the full history version changed a preserved block ID")
			}
		}
		built += time.Since(started)
		writeTree(&next)
	}
	count := items()
	if count > maxUpdateItems-margin || count+added <= maxUpdateItems-margin {
		t.Fatalf("%d versions left %d added items, %d each, want less than one version below %d", versions, count, added, maxUpdateItems-margin)
	}
	partialParagraphs := int((maxUpdateItems - margin - count) / itemsPerParagraph)
	write(version(versions, partialParagraphs))
	write(seed)
	if count := items(); count > maxUpdateItems-margin || count+itemsPerParagraph <= maxUpdateItems-margin {
		t.Fatalf("the history after %d full versions and %d partial paragraphs holds %d added items, want within one paragraph's %d items below %d", versions, partialParagraphs, count, itemsPerParagraph, maxUpdateItems-margin)
	}
	writer, tree, fragment = nil, nil, nil
	phase("build and store the full history")
	t.Logf("decisions history %d writes, %d bytes: parser %s, direct trees and parser comparison %s, CRDT edits %s, appends %s, wire counts %s", writes, bytes, parsed, built, applied, appended, counted)

	alice := model.Actor{Kind: "user", ID: "alice"}
	anchor, err := json.Marshal(model.Anchor{ArtifactID: issue.spec, MarkID: commentID, Version: 2, Quote: kept})
	if err != nil {
		t.Fatalf("encode the spec's comment anchor: %v", err)
	}
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.MarkQuote(ctx, issue.spec, MarkSpec{Kind: MarkComment, ID: commentID, By: alice}, kept, nil); err != nil {
			return err
		}
		tx, _ := txFromContext(ctx)
		if _, err := tx.Exec(ctx, `
			insert into comments (id, issue_key, author, body, anchor)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2)
		`, commentID, anchor); err != nil {
			return err
		}
		return service.ProjectMark(ctx, issue.spec, commentID, MarkRecord{Kind: "comment", By: "user:alice", Text: "Anchored comment"}, alice)
	}); err != nil {
		t.Fatalf("write the spec's comment anchor, row and margin record: %v", err)
	}
	phase("write the comment and margin")

	loaded = loadDocument(t, versioned, issue.spec)
	if refusal := refuseUndecodable(loaded.Doc); refusal != nil {
		t.Fatalf("the spec's history is refused before the decisions step writes anything: %v", refusal)
	}
	if count := loaded.Doc.StructCount(); count < maxUpdateItems-margin || count >= maxUpdateItems {
		t.Fatalf("the loadable spec holds %d items, want at least %d and strictly below the unchanged decode cap of %d", count, maxUpdateItems-margin, maxUpdateItems)
	}
	before, err := treeOf(loaded.Doc)
	if err != nil {
		t.Fatalf("read the spec's tree before the conversion: %v", err)
	}
	if markdown, err := documentMarkdown(before); err != nil || markdown != issue.latest(issue.spec) {
		t.Fatalf("the history ends on %q (%v), want the spec's own saved text %q", markdown, err, issue.latest(issue.spec))
	}
	beforeIDs := heldBlockIDs(before)
	marginBefore := loaded.Doc.GetMap(marksMapName).Entries()
	before, loaded = nil, LoadedDocument{}
	phase("load the history and verify the starting state")

	body := strings.Repeat(paragraph+"\n\n", conversionParagraphs)
	decisions := issue.document("decisions-md", "decisions.md", false, "decisions",
		"## Keep each reading\n\n"+body+"## Keep files out\n\n"+other+"\n")
	drainBlockIndex(t, service, "the complete decisions document before conversion")
	phase("write and drain the decisions index")
	versionsOf := func(document string) map[int]string {
		t.Helper()
		rows, err := issue.database.Pool.Query(ctx, `select number, to_jsonb(v)::text from artifact_versions v where artifact_id = $1 order by number`, document)
		if err != nil {
			t.Fatalf("read the saved versions of %s: %v", document, err)
		}
		defer rows.Close()
		versions := map[int]string{}
		for rows.Next() {
			var number int
			var row string
			if err := rows.Scan(&number, &row); err != nil {
				t.Fatalf("read a saved version of %s: %v", document, err)
			}
			versions[number] = row
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("finish reading saved versions of %s: %v", document, err)
		}
		return versions
	}
	saved := versionsOf(issue.spec)
	decisionsSaved := versionsOf(decisions)
	historyBefore := historyCountOf(t, service, issue.spec)
	decisionsHistory := historyCountOf(t, service, decisions)
	owedBefore, err := countDecisionStepOwed(ctx, issue.database.Pool)
	if err != nil || owedBefore.DecisionsDocuments != 1 || owedBefore.Total == 0 {
		t.Fatalf("the step initially owes %+v (%v), want this decisions document", owedBefore, err)
	}

	t.Run("an ordinary live writer has no rebuild permission", func(t *testing.T) {
		err := joinedWrite(service, func(ctx context.Context) error {
			return service.applyLive(ctx, issue.spec, DecisionStepActor, func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
				next, err := pmdoc.ParseForWrite(seed+"\n"+body, current.Node())
				if err != nil {
					return err
				}
				fragment := doc.GetXmlFragment(fragmentName)
				return doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, next) })
			})
		})
		if !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), "this change would leave the document's live state past the 1048576 items ygo decodes in one update") {
			t.Fatalf("the ordinary live writer answered %v, want the unchanged decode-cap refusal even with the step's actor", err)
		}
		if history := historyCountOf(t, service, issue.spec); history != historyBefore {
			t.Fatalf("the refused ordinary live writer left history %+v, want unchanged %+v", history, historyBefore)
		}
	})
	phase("refuse the ordinary writer")

	t.Run("a room that may be open rolls back the pass and keeps its debt", func(t *testing.T) {
		service.afterForkRead = onFirst(issue.spec, func() {
			registerProcess(t, service.store, service.buildCommit+"-next")
		})
		defer func() { service.afterForkRead = nil }()
		step := NewDecisionStep(issue.database, "", nil)
		step.UseDocuments(service)
		pass, err := step.RestoreAndConvert(ctx, "DOC", true, false)
		if err != nil || len(pass.Done) != 0 || len(pass.Left) != 0 || len(pass.Failed) != 1 || pass.Failed[0].Issue != "DOC-1" {
			t.Fatalf("the pass beside a silent process answered %+v (%v), want DOC-1 alone failed and no conversion committed", pass, err)
		}
		if isRetired := readRetired(t, issue.database, decisions); isRetired {
			t.Error("the refused pass retired the decisions document, want it still live")
		}
		if owed, err := countDecisionStepOwed(ctx, issue.database.Pool); err != nil || owed != owedBefore {
			t.Errorf("the refused pass leaves debt %+v (%v), want unchanged %+v", owed, err, owedBefore)
		}
		if after := versionsOf(issue.spec); !reflect.DeepEqual(after, saved) {
			t.Errorf("the refused pass leaves spec versions %v, want unchanged %v", after, saved)
		}
		if after := versionsOf(decisions); !reflect.DeepEqual(after, decisionsSaved) {
			t.Errorf("the refused pass leaves decisions versions %v, want unchanged %v", after, decisionsSaved)
		}
		if after := historyCountOf(t, service, decisions); after != decisionsHistory {
			t.Errorf("the refused pass leaves decisions history %+v, want unchanged %+v", after, decisionsHistory)
		}
		if after := historyCountOf(t, service, issue.spec); after != historyBefore {
			t.Errorf("the refused pass leaves spec history %+v, want unchanged %+v", after, historyBefore)
		}
		rebuildRefused(t, service, issue.spec, "the decisions step beside another build", pass.Failed[0].Err,
			roomOtherBuild, "The decisions step will try again on its next tick", historyBefore)
	})
	phase("refuse conversion beside another build")

	result := issue.run(true)
	phase("convert and rebuild")
	if len(result.Restored) != 0 || result.Decisions != 2 || result.Dropped != 0 || result.Readings != 0 || result.Left != 0 || !result.Retired {
		t.Fatalf("the conversion did %+v, want both sections converted to decisions, none left and the document retired", result)
	}
	if len(result.Rebuilt) != 1 || result.Rebuilt[0].Artifact != issue.spec || result.Rebuilt[0].RemovedUpdates <= 0 {
		t.Errorf("the committed pass reports the rebuilds %+v, want the spec's alone, with its removed updates", result.Rebuilt)
	}
	issue.requireRetiredAndOwedNothing(decisions)
	markdown := issue.latest(issue.spec)
	if count := strings.Count(markdown, paragraph); count != conversionParagraphs || !strings.Contains(markdown, other) {
		t.Fatalf("the spec's newest version holds %d of %d reading paragraphs and the other decision %v, want every section's words", count, conversionParagraphs, strings.Contains(markdown, other))
	}
	if after := versionsOf(issue.spec); len(after) != len(saved)+1 {
		t.Fatalf("the spec now has %d saved versions, want its %d earlier versions and the conversion's", len(after), len(saved))
	} else {
		for number, want := range saved {
			if got, exists := after[number]; !exists || got != want {
				t.Errorf("saved spec version %d exists %v and reads %q, want unchanged %q", number, exists, got, want)
			}
		}
	}
	decisionsAfter := versionsOf(decisions)
	for number, want := range decisionsSaved {
		if got, exists := decisionsAfter[number]; !exists || got != want {
			t.Errorf("saved decisions version %d exists %v and reads %.400q, want unchanged %.400q", number, exists, got, want)
		}
	}
	history := historyCountOf(t, service, issue.spec)
	if history.rows != 1 || history.head != historyBefore.head+1 {
		t.Fatalf("the rebuilt spec history is %+v, want one seed at the old head %d plus one", history, historyBefore.head)
	}
	var cursor int64
	if err := issue.database.Pool.QueryRow(ctx, `select doc_update_version from artifact_versions where artifact_id = $1 and number = $2`, issue.spec, result.SpecVersion).Scan(&cursor); err != nil || cursor != history.head {
		t.Fatalf("the conversion's spec version stands at update %d (%v), want the rebuilt head %d", cursor, err, history.head)
	}
	loaded = loadDocument(t, versioned, issue.spec)
	after, err := treeOf(loaded.Doc)
	if err != nil {
		t.Fatalf("read the rebuilt spec tree: %v", err)
	}
	if text, err := documentMarkdown(after); err != nil || text != markdown {
		t.Errorf("the rebuilt spec tree renders %d bytes (%v), want the conversion's saved %d bytes unchanged", len(text), err, len(markdown))
	}
	afterIDs := heldBlockIDs(after)
	for id := range beforeIDs {
		if _, held := afterIDs[id]; !held {
			t.Errorf("the rebuilt spec lost its existing block id %s, want every recorded id kept", id)
		}
	}
	if !holdsMark(after, MarkComment, commentID) {
		t.Error("the rebuilt spec holds no mark of its open comment")
	}
	if marginAfter := loaded.Doc.GetMap(marksMapName).Entries(); !reflect.DeepEqual(marginAfter, marginBefore) {
		t.Errorf("the rebuilt spec's margin is %#v, want unchanged %#v", marginAfter, marginBefore)
	}
	if storedAnchor := loadCommentAnchor(t, service, commentID); storedAnchor.Orphaned || storedAnchor.MarkID != commentID || storedAnchor.Quote != kept {
		t.Errorf("the rebuilt spec's comment anchor is %+v, want its mark over %q", storedAnchor, kept)
	}
	if refusal := refuseUndecodable(loaded.Doc); refusal != nil {
		t.Errorf("the rebuilt spec's result is still undecodable: %v", refusal)
	}
	retired, err := readRetiredClients(ctx, issue.database.Pool, issue.spec)
	if err != nil {
		t.Fatalf("read the spec's retired history clients: %v", err)
	}
	if _, listed := retired[7]; !listed {
		t.Errorf("the spec's retired clients are %v, want the replaced history's client 7 among them", retired)
	}
}

func heldBlockIDs(tree *pmdoc.Node) map[string]struct{} {
	ids := map[string]struct{}{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" {
			ids[id] = struct{}{}
		}
		return true
	})
	return ids
}
