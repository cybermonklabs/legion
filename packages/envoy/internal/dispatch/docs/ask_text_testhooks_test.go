//go:build testhooks

package docs

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A batched read of many documents' text (TextsWithAsks, a list's page) answers each as
// TextWithAsks answers it alone, one text per document. Here the first document's room stands at
// its latest version when the read weighs that version's stored text, which holds an ask block's
// opener (storedText), and behind the head once the read takes the room (heldDocument): another
// process stored an update between the two, which the commit armed on the read of the stored
// text lands as (storetest.CommitBetweenReads), on a pool the service does not trace. The read
// then takes the stored document (storedWithUpdates), whose history that update leaves undecodable
// (ErrDocumentUnloadable), and answers the version's stored text read back instead of the error
// (storedAskedText). The batch reads on past it to the second document, a cold read, rather than
// ending its texts there with no error, which would leave a list a text short of its rows.
func TestTextsWithAsksReadsPastADocumentServedFromItsStoredTextOverAnUnloadableHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	between := storetest.NewCommitBetweenReads("v.head_version, v.doc_update_row")
	service := newTestServiceOn(t, storetest.TracedStore(t, database, between))
	service.settle = time.Hour
	holdRoomsResident(t, service)
	asked := createDocument(t, database, "# First")
	ordinary := createDocument(t, database, "# Second")
	seedSettledDocument(t, service, asked, ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n")
	seedSettledDocument(t, service, ordinary, "Plain words.\n")
	if err := service.Evict(ctx, ordinary); err != nil {
		t.Fatalf("evict the second document's room: %v", err)
	}
	waitForNoLiveDocument(t, service, ordinary)

	// behindAnUnloadableHead runs read with an update no load decodes stored at the first
	// document's head the moment the read has weighed its stored text, and takes that update away
	// once read returns, so the room stands at the head again for the next read.
	behindAnUnloadableHead := func(what string, read func()) {
		t.Helper()
		if stored, _, served, err := service.storedText(ctx, asked); err != nil || !served || !pmdoc.HoldsWaitingOpener(stored.Text) {
			t.Fatalf("%s: the stored text reads %q, served %t (%v), want the version's text, which holds an ask block's opener", what, stored.Text, served, err)
		}
		head := storedHead(t, database, asked)
		between.Arm(func() {
			if _, err := database.Pool.Exec(ctx, `
				insert into doc_updates (artifact_id, version, update, content_changed) values ($1, $2, '\xff'::bytea, true)
			`, asked, head+1); err != nil {
				t.Errorf("%s: store an undecodable update at the head: %v", what, err)
			}
		})
		defer func() {
			if _, err := database.Pool.Exec(ctx, `delete from doc_updates where artifact_id = $1 and version = $2`, asked, head+1); err != nil {
				t.Fatalf("%s: take the undecodable update away: %v", what, err)
			}
		}()
		read()
		if !between.Fired() {
			t.Fatalf("%s: the read weighed no stored text, so no update landed between it and the room's read", what)
		}
		if !roomBehind(t, service, asked) {
			t.Fatalf("%s: the room stands at the head, so the read took no stored document", what)
		}
		if _, err := NewPgVersioned(database).LoadDocument(ctx, asked); !errors.Is(err, ErrDocumentUnloadable) {
			t.Fatalf("%s: load the stored history = %v, want ErrDocumentUnloadable", what, err)
		}
	}

	var alone AskedText
	behindAnUnloadableHead("the first document read alone", func() {
		var err error
		if alone, err = service.TextWithAsks(ctx, asked, false); err != nil {
			t.Fatalf("read the first document alone: %v", err)
		}
	})
	if !strings.Contains(alone.Markdown, "Ship it?") || len(alone.Asks) != 1 || alone.Asks[0].BlockID != "a1" {
		t.Fatalf("the first document read alone = %q with the asks %q, want its ask block and the ask a1", alone.Markdown, askLines(alone.Asks))
	}
	ordinaryAlone, err := service.TextWithAsks(ctx, ordinary, false)
	if err != nil || ordinaryAlone.Markdown != "Plain words.\n" {
		t.Fatalf("the second document read alone = %q (%v), want %q", ordinaryAlone.Markdown, err, "Plain words.\n")
	}

	var texts []AskedText
	behindAnUnloadableHead("the documents read together", func() {
		if texts, err = service.TextsWithAsks(ctx, []string{asked, ordinary}, false); err != nil {
			t.Fatalf("read the documents together: %v", err)
		}
	})
	if len(texts) != 2 {
		t.Fatalf("the documents read together answered %d texts and no error, want one for each of the 2 documents", len(texts))
	}
	if !reflect.DeepEqual(texts[0], alone) {
		t.Errorf("the first document read together = %+v, want it as read alone, %+v", texts[0], alone)
	}
	if !reflect.DeepEqual(texts[1], ordinaryAlone) {
		t.Errorf("the second document read together = %+v, want it as read alone, %+v", texts[1], ordinaryAlone)
	}
}
