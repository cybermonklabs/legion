//go:build testhooks

package docs

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func closeRoom(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("close the room of %s: %v", artifactID, err)
	}
	waitForNoLiveDocument(t, service, artifactID)
}

func typeIntoNow(t *testing.T, service *Service, artifactID, paragraph string) {
	t.Helper()
	editLiveTree(t, service, artifactID, appendBlocks(t, paragraph))
}

func versionsOf(t *testing.T, service *Service, documents ...string) map[string]int {
	t.Helper()
	count := make(map[string]int, len(documents))
	for _, document := range documents {
		var number int
		if err := service.store.Pool.QueryRow(context.Background(),
			`select count(*) from artifact_versions where artifact_id = $1`, document).Scan(&number); err != nil {
			t.Fatalf("count the versions of %s: %v", document, err)
		}
		count[document] = number
	}
	return count
}

func execOn(t *testing.T, service *Service, artifactID, statement string, args ...any) {
	t.Helper()
	if _, err := service.store.Pool.Exec(context.Background(), statement, append([]any{artifactID}, args...)...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func TestTextsNowAnswersEachDocumentOfOneCall(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 10)
	typed, settled, emptied, undecodable, outside, unknown, respelled := documents[0], documents[1], documents[2], documents[3], documents[4], documents[5], documents[6]
	versionOnly, unstamped, file := documents[7], documents[8], documents[9]
	const earlierSpelling, spelling = "x\\\n<div>\n", "x\\\n    <div>\n"
	seedSettled(t, service, "Context.\n", typed, settled, emptied, undecodable, outside, unknown)
	seedSettled(t, service, spelling, respelled)

	typeIntoNow(t, service, typed, "Typed.")
	editLiveTree(t, service, emptied, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = []*pmdoc.Node{{Type: "paragraph"}}
		return tree
	})
	closeRoom(t, service, undecodable)
	execOn(t, service, undecodable, `
		insert into doc_updates (artifact_id, version, update, content_changed)
		select $1, max(version) + 1, '\xff'::bytea, true from doc_updates where artifact_id = $1`)
	closeRoom(t, service, outside)
	if err := OutsideSchemaCorruptionsForTest[0].Corrupt(ctx, service.store, outside); err != nil {
		t.Fatalf("store a tree outside the schema: %v", err)
	}
	if err := service.InjectUnknownElementForTest(ctx, unknown); err != nil {
		t.Fatalf("write an element that this build does not know: %v", err)
	}
	execOn(t, service, respelled, `update artifact_versions set markdown = $2, renderer_version = 4
		where artifact_id = $1 and number = 2`, earlierSpelling)
	execOn(t, service, versionOnly, `update artifact_versions set renderer_version = $2 where artifact_id = $1`, pmdoc.RendererVersion)
	execOn(t, service, file, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, 2, 'a file'::bytea, 'text/plain', 6, encode(sha256('a file'::bytea), 'hex'), '[{"kind":"user","id":"alice"}]')`)
	before := versionsOf(t, service, documents...)

	texts, err := service.TextsNow(ctx, append(documents, uuid.NewString()))
	if err != nil {
		t.Fatalf("read the documents: %v", err)
	}
	type answer struct {
		number int
		text   string
	}
	got := make(map[string]answer, len(texts))
	for id, text := range texts {
		got[id] = answer{number: text.Number, text: text.Text}
	}
	for _, want := range []struct {
		name, document string
		answer         answer
	}{
		{"with a typed word", typed, answer{text: "Context.\n\nTyped.\n"}},
		{"without newer typing", settled, answer{number: 2, text: "Context.\n"}},
		{"that somebody emptied", emptied, answer{}},
		{"with a version and no stored edit", versionOnly, answer{number: 1, text: "# Settled\n"}},
		{"with a version that no renderer stamped and no stored edit", unstamped, answer{number: 1, text: "# Settled\n"}},
		{"whose stored edits do not decode", undecodable, answer{number: 2, text: "Context.\n"}},
		{"outside the schema", outside, answer{number: 2, text: "Context.\n"}},
		{"with an element that this build does not know", unknown, answer{number: 2, text: "Context.\n"}},
		{"whose version an older renderer wrote", respelled, answer{text: spelling}},
	} {
		if text, answered := got[want.document]; !answered || text != want.answer {
			t.Errorf("the document %s answers %+v (answered %t), want %+v", want.name, text, answered, want.answer)
		}
		delete(got, want.document)
	}
	if len(got) != 0 {
		t.Errorf("the call also answers %v, want nothing for a file and for an id of no document", got)
	}
	if after := versionsOf(t, service, documents...); !maps.Equal(before, after) {
		t.Errorf("the read left the documents with %v versions, want %v", after, before)
	}
}

func TestTextsNowGivesTypingOfAClosedRoom(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	document := createIssueDocuments(t, service, 1)[0]
	seedSettled(t, service, "Context.\n", document)
	typeIntoNow(t, service, document, "Typed.")
	closeRoom(t, service, document)
	if versions := versionsOf(t, service, document)[document]; versions != 2 {
		t.Fatalf("the document has %d versions, want 2: none may hold the typed word", versions)
	}
	texts, err := service.TextsNow(context.Background(), []string{document})
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	if want := (versions.Stored{Text: "Context.\n\nTyped.\n"}); texts[document] != want {
		t.Fatalf("the closed document answers %+v, want %+v", texts[document], want)
	}
}

func TestTextsNowKeepsAFailureOfTheService(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 2)
	late, settled := documents[0], documents[1]
	seedSettled(t, service, "Context.\n", documents...)
	typeIntoNow(t, service, late, "Typed.")
	closeRoom(t, service, late)
	deps := testServiceDeps(service.store)
	deps.Settle = time.Hour
	deps.Persistence = &answeredReads{VersionedStore: NewPgVersioned(service.store),
		answers: map[string]readAnswer{late: {err: context.DeadlineExceeded}}, reads: map[string]int{}}
	reader := newSeamService(t, deps)
	texts, err := reader.TextsNow(context.Background(), []string{settled, late})
	if !errors.Is(err, context.DeadlineExceeded) || len(texts) != 0 {
		t.Fatalf("a load that ran out of time answers %v, %v; want the error and no text", texts, err)
	}
}

func TestOwesVersionSeesAnEditThatIsNotStoredYet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service := newIssuePassService(t, nil)
	document := createIssueDocuments(t, service, 1)[0]
	seedSettled(t, service, "Context.\n", document)
	requireOwesVersion := func(when string, want bool) {
		t.Helper()
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer tx.Rollback(ctx)
		if err := LockDocumentRoom(ctx, tx, document); err != nil {
			t.Fatalf("lock the document's room: %v", err)
		}
		if owes, err := service.OwesVersion(ctx, tx, document); err != nil || owes != want {
			t.Errorf("%s the document owes a version: %t, %v; want %t", when, owes, err, want)
		}
	}
	requireOwesVersion("before the edit", false)
	store := holdEdit(t, service, document, "Typed.")
	requireOwesVersion("before the edit is stored", true)
	store()
	requireOwesVersion("once the edit is stored", true)
}

func TestTextsNowRefusesATransaction(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	document := createIssueDocuments(t, service, 1)[0]
	seedSettled(t, service, "Context.\n", document)
	_, ledger := joinProbe(t, service)
	if texts, err := service.TextsNow(ledger.ReadContext(context.Background()), []string{document}); err == nil {
		t.Fatalf("a read inside a transaction answers %v, want an error", texts)
	}
}

func TestTextsNowKeepsAnEditStoredWhileItReads(t *testing.T) {
	t.Parallel()
	var store func()
	var once sync.Once
	service := newIssuePassService(t, &queryHook{
		matches: func(sql string) bool {
			return strings.Contains(sql, "unnest") && strings.Contains(sql, "doc_updates")
		},
		end: func() {
			if store != nil {
				once.Do(store)
			}
		},
	})
	document := createIssueDocuments(t, service, 1)[0]
	seedSettled(t, service, "Context.\n", document)
	release := holdEdit(t, service, document, "Typed.")
	stored := false
	store = func() {
		release()
		stored = true
	}
	texts, err := service.TextsNow(context.Background(), []string{document})
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	if !stored {
		t.Fatal("the edit was not stored while the call read the versions, so this test shows nothing")
	}
	if want := (versions.Stored{Text: "Context.\n\nTyped.\n"}); texts[document] != want {
		t.Fatalf("the document answers %+v, want %+v", texts[document], want)
	}
}
