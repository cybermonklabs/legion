package docs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func asAgentReadsIt(t *testing.T, service *Service, document string) string {
	t.Helper()
	text, err := service.TextWithAsks(context.Background(), document, false)
	if err != nil {
		t.Fatalf("read %s as an agent reads it: %v", document, err)
	}
	requireNoAskServerAttributes(t, document, text.Markdown)
	return text.Markdown + "\nasks:\n" + askLines(text.Asks)
}

func askLines(entries []model.TextAsk) string {
	var lines strings.Builder
	for _, entry := range entries {
		lines.WriteString("#" + entry.BlockID)
		if entry.State != "" {
			lines.WriteString(` state="` + entry.State + `"`)
		}
		if entry.AnsweredBy != "" {
			lines.WriteString(` answered_by="` + entry.AnsweredBy + `"`)
		}
		if entry.AnsweredAt != "" {
			lines.WriteString(` answered_at="` + entry.AnsweredAt + `"`)
		}
		if entry.Selected != nil {
			selected, _ := json.Marshal(*entry.Selected)
			lines.WriteString(" selected=" + string(selected))
		}
		if entry.Answer != nil {
			lines.WriteString(` answer="` + *entry.Answer + `"`)
		}
		if entry.CopiedFrom != "" {
			lines.WriteString(` copied_from="` + entry.CopiedFrom + `"`)
		}
		if entry.CopiedFromDocument != "" {
			lines.WriteString(` copied_from_document="` + entry.CopiedFromDocument + `"`)
		}
		lines.WriteString("\n")
	}
	return lines.String()
}

func requireNoAskServerAttributes(t *testing.T, document, markdown string) {
	t.Helper()
	for _, line := range strings.Split(markdown, "\n") {
		kind, attrs, opens := pmdoc.ParseTypedDirectiveOpen(strings.TrimLeft(line, " \t>"))
		if !opens || kind != "ask" {
			continue
		}
		for _, name := range expectedAskServerAttributes {
			if _, held := attrs[name]; held {
				t.Fatalf("the text of %s an agent reads carries the server-owned ask attribute %s:\n%s", document, name, markdown)
			}
		}
	}
}

func seedAnsweredAskBlock(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	serveTwoBuilds(t, service.store)
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext.\n")
	service.settleRoom(artifactID, 0)
	answer := answerBlockAsk(t, service, artifactID)
	return ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"" +
		answer.At.Format(time.RFC3339Nano) + "\" selected=\"[]\"}\nShip it?\n:::\n\nContext.\n"
}

// While another build serves, settlement keeps the server-owned attributes of an ask block in step
// with its asks row in the live document, for that build's pages (rollWindowAskAttributes), and
// the text routes take them off all the same (TextWithAsks): read through the room that holds the
// document and through the cache once no room does, with its blocks and without, the markdown an
// agent reads holds none of them, the blocks' byte ranges index that markdown, the token is the
// document's own, and the answer reads in the asks member. The kept form a reader of a release
// before reads (KeptText) takes off only the answer's words and selection, keeps the state, the
// answerer and the time as the live document holds them, and answers the same token, blocks that
// index its own markdown, and the same asks.
// If this test fails because it is brittle, delete it.
func TestTheTextAnAgentReadsHoldsNoServerOwnedAskAttributeWhileAnotherBuildServes(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	repaired := seedAnsweredAskBlock(t, service, artifactID)
	service.settleRoom(artifactID, 0)
	live, token, err := service.TextWithToken(ctx, artifactID)
	if err != nil || live != repaired {
		t.Fatalf("the live document reads %q (%v), want the roll window's attributes on its ask block:\n%s", live, err, repaired)
	}
	answeredAt := strings.Split(strings.Split(repaired, `answered_at="`)[1], `"`)[0]
	const served = ":::ask{#ask-block urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n\nContext.\n"
	kept := strings.Replace(repaired, ` selected="[]"`, "", 1)
	if kept == repaired {
		t.Fatalf("the live document holds no selection, so its kept form proves nothing:\n%s", repaired)
	}
	wantAsks := `#ask-block state="answered" answered_by="alice" answered_at="` + answeredAt + `" selected=[]` + "\n"
	forms := []struct {
		name   string
		read   func(context.Context, string, bool) (AskedText, error)
		served string
	}{
		{"the text a reader of asks reads", service.TextWithAsks, served},
		{"the kept form", service.KeptText, kept},
	}
	read := func(what string) {
		t.Helper()
		for _, form := range forms {
			block := form.served[:strings.Index(form.served, "\n\nContext.")]
			for _, withBlocks := range []bool{false, true} {
				text, err := form.read(ctx, artifactID, withBlocks)
				if err != nil {
					t.Fatalf("%s, %s, blocks %t: %v", what, form.name, withBlocks, err)
				}
				if text.Markdown != form.served || text.Token != token {
					t.Fatalf("%s, %s, blocks %t: the text reads %q with token %q, want %q with the document's own token %q", what, form.name, withBlocks, text.Markdown, text.Token, form.served, token)
				}
				if got := askLines(text.Asks); got != wantAsks {
					t.Fatalf("%s, %s, blocks %t: the asks read %q, want %q", what, form.name, withBlocks, got, wantAsks)
				}
				if withBlocks != (len(text.Blocks) > 0) {
					t.Fatalf("%s, %s, blocks %t: %d blocks", what, form.name, withBlocks, len(text.Blocks))
				}
				for _, listed := range text.Blocks {
					if listed.ID == "ask-block" && text.Markdown[listed.From:listed.To] != block {
						t.Fatalf("%s, %s: the ask block's range [%d, %d) reads %q in the text served, want the block as it serves it, %q", what, form.name, listed.From, listed.To, text.Markdown[listed.From:listed.To], block)
					}
				}
			}
		}
	}
	read("the room's read")
	if err := service.Evict(ctx, artifactID); err != nil {
		t.Fatalf("evict the room: %v", err)
	}
	waitForNoLiveDocument(t, service, artifactID)
	read("the cold read")
	read("the cached read")
}
<<<<<<< ours
||||||| base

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
=======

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
// If this test fails because it is brittle, delete it.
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
>>>>>>> theirs
