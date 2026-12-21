package docs

import (
	"context"
	"strings"
	"testing"
	"time"
)

// An edit's rebuild (rebuildUpload) refuses wherever a room of the document may be open, as an
// upload's does (TestAnUploadsRebuildRefusesWhereARoomMayBeOpen), in the edit's own words: the
// refusal says "edit" and names the step that cause calls for for an edit, and the stored history
// stays as it was. With no room anywhere it stores the seed as the document's whole history and the
// replaced history's clients as retired, and drops the write's record of the text it inserted,
// which names the replaced history's client and clocks. Each attempt calls rebuildUpload on a small
// document inside a joined write; it does not weigh the live state against the cap, its caller
// does.
func TestAnEditsRebuildRefusesInTheEditsOwnWords(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "Text.\n")
	ctx := context.Background()
	history := historyCountOf(t, service, artifactID)
	refused := func(name string, err error, cause, next string) {
		t.Helper()
		rebuildRefused(t, service, artifactID, name, err, cause, next, history)
		if text := err.Error(); !strings.Contains(text, "this edit would leave") || !strings.Contains(text, "An edit removes those items") || strings.Contains(text, "upload") {
			t.Fatalf("%s: the rebuild answered %q, want the refusal in the words of an edit alone", name, text)
		}
	}

	gone := registerProcess(t, service.store, service.buildCommit)
	_, err := attemptEditRebuild(service, artifactID, func() {})
	refused("a live process that is no member", err, roomUnanswered, editAfterAnswer)
	gone()
	gone = registerProcess(t, service.store, service.buildCommit+"-next")
	_, err = attemptEditRebuild(service, artifactID, func() {})
	refused("a live process of another build", err, roomOtherBuild, editAfterDeploy)
	gone()

	// A rebuild that starts after the write's read: one that starts before it refuses the read
	// itself (refuseIfRebuilding).
	_, err = attemptEditRebuild(service, artifactID, func() { service.rebuilding.Store(artifactID, struct{}{}) })
	refused("another rebuild of the document", err, roomRebuilding, readThenEdit)
	service.rebuilding.Delete(artifactID)

	kept, err := attemptEditRebuild(service, artifactID, func() {})
	if err != nil {
		t.Fatalf("with no room anywhere the rebuild answered %v, want it stored", err)
	}
	if kept != nil {
		t.Fatalf("the rebuilt write keeps the record %+v of the text it inserted into the replaced history, want none", kept)
	}
	if after := historyCountOf(t, service, artifactID); after.rows != 1 || after.head != history.head+1 {
		t.Fatalf("the rebuild left the stored history %+v, want one update at head %d", after, history.head+1)
	}
	retired, err := readRetiredClients(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's retired clients: %v", err)
	}
	if len(retired) == 0 {
		t.Fatal("the rebuild stored no retired client, want the replaced history's")
	}
}

// attemptEditRebuild calls rebuildUpload, for an edit, on artifactID's document inside a joined
// write of service, after a cold read of it, and runs meanwhile between that read and the
// rebuild. The write carries a record of inserted text, as an edit's batch leaves one
// (recordInsertedText); kept is what it carries once the rebuild has returned.
func attemptEditRebuild(service *Service, artifactID string, meanwhile func()) (kept *lossCheck, err error) {
	err = joinedWrite(service, func(ctx context.Context) error {
		op, err := service.openLiveOperation(ctx, artifactID)
		if err != nil {
			return err
		}
		defer op.abandon()
		meanwhile()
		valid, err := service.readForkTree(op.fork)
		if err != nil {
			return err
		}
		op.write.loss = &lossCheck{client: op.write.clientID}
		op.capRebuild = capRebuildEdit
		_, _, err = service.rebuildUpload(ctx, &op, valid.Node())
		kept = op.write.loss
		return err
	})
	return kept, err
}
