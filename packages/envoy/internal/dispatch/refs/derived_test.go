package refs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestDerivedStampSourceSeqIsTheStampingEventsID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const server = "https://dispatch.example"
	const paragraph = "See dispatch://STAMP-1 and dispatch://STAMP-2."
	const markdown = paragraph + " Also dispatch://STAMP-3."
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "STAMP")
	createReferenceIssue(t, tx, "STAMP-1", "STAMP")
	document, _ := createReferenceArtifact(t, tx, "STAMP-1", "STAMP", "spec")
	if _, err := replaceRefs(ctx, tx, "artifact", document, text.Refs(text.ExtractAt(markdown, text.NewOrigins(server))), nil, false); err != nil {
		t.Fatalf("index the document's references: %v", err)
	}
	located := text.ExtractAt(markdown, text.NewOrigins(server))
	blocks := []pmdoc.BlockOffset{{ID: "b-stamp", Type: "paragraph", From: 0, To: len(paragraph)}}
	if _, _, _, err := IndexBlocks(ctx, tx, versions.HeadForm, document, 1, time.Now(), markdown, blocks, located, nil, text.NewOrigins(server), TypedFacts{}); err != nil {
		t.Fatalf("index the document's blocks: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, source_seq)
		values ('artifact', $1::uuid, '', 'mentions', 'issue', 'STAMP-9', now(), 7)`, document); err != nil {
		t.Fatalf("store an edge stamped before: %v", err)
	}
	broker := events.NewBroker()
	alice := model.Actor{Kind: "user", ID: "alice"}
	var stamping, after model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if err := broker.QueueAppend(b, model.Event{IssueKey: new("STAMP-1"), Type: "artifact.version", Actor: alice, Payload: model.ArtifactVersionEventPayload{}}, func(written model.Event) { stamping = written }); err != nil {
			return err
		}
		QueueStamp(b, "artifact", document)
		return broker.QueueAppend(b, model.PlanRecorded.New(model.Event{IssueKey: new("STAMP-1")}, alice, model.PlanRecordedEventPayload{}), func(written model.Event) { after = written })
	}); err != nil {
		t.Fatalf("append and stamp: %v", err)
	}
	if after.ID <= stamping.ID {
		t.Fatalf("the event after has id %d, not after the stamping event's %d", after.ID, stamping.ID)
	}
	var wholeStamped, wholeTotal, blockStamped, blockTotal, keptSeq int64
	if err := tx.QueryRow(ctx, `
		select count(*) filter (where block_id = '' and to_id <> 'STAMP-9' and source_seq = $2),
		       count(*) filter (where block_id = '' and to_id <> 'STAMP-9'),
		       count(*) filter (where block_id <> '' and source_seq = $2),
		       count(*) filter (where block_id <> ''),
		       min(source_seq) filter (where to_id = 'STAMP-9')
		from text_links where from_kind = 'artifact' and from_id = $1::uuid
	`, document, stamping.ID).Scan(&wholeStamped, &wholeTotal, &blockStamped, &blockTotal, &keptSeq); err != nil {
		t.Fatalf("read the stamps: %v", err)
	}
	if wholeTotal != 1 || wholeStamped != wholeTotal {
		t.Errorf("%d of the document's %d new links outside its blocks carry source_seq %d, want the one to STAMP-3", wholeStamped, wholeTotal, stamping.ID)
	}
	if blockTotal != 2 || blockStamped != blockTotal {
		t.Errorf("%d of the document's %d block mentions carry source_seq %d, want both", blockStamped, blockTotal, stamping.ID)
	}
	if keptSeq != 7 {
		t.Errorf("the edge stamped before carries source_seq %d, want its own 7", keptSeq)
	}
}
