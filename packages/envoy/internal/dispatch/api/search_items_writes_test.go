package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The writes of the searchable kinds, each through its real path, on a server whose database holds
// none of the six triggers that fill search_items_queue (dropSearchItemsQueueTriggers), as after
// the contract step, so the event log and the `keyword` marks alone carry each write to the search
// table's worker. No worker runs beside the server: the test runs the worker's batches itself
// (store.IndexToHorizon) once each write and the settlements it leaves have committed.

// searchableProject is the project every item of the writes below belongs to.
const searchableProject = "SRW"

// searchableSession is the live session of the world's listener (sessionListener), which takes
// the deliveries the replies answer and the direct and broadcast messages.
const searchableSession = "s1"

// searchableDecisionCommit is the commit the decisions step of the catch-up row serves.
const searchableDecisionCommit = "7302730273027302730273027302730273027302"

// searchableWorld is the server the writes run on and what each write left that a later one names.
type searchableWorld struct {
	handler   http.Handler
	database  *store.Store
	deps      Deps
	documents *docs.Service
	broken    *invalidLoadOnceStore
	horizon   *events.Horizon

	// The issues: A carries the spec rows, the asks and the close; B the rebuild, the role
	// document, the posts, the approval and the restorations; C is the external create's; E
	// holds the block ask.
	issueA, specA, issueB, specB, issueE, specE string
	// notes is the project document the document rows write, and its slug.
	notes, notesSlug string
	// The posts and asks a later row writes again.
	comment, mentioned, message, delivered, ask, approval, blockAsk string
	// The items a row's preparation writes for the row to write.
	suggestion, insertDocument, insertComment, removed, roleFile, resolved, declined, withdrawn string
	decided, caughtUp                                                                           string
	// peer is the browser a row's preparation leaves editing, which its write closes.
	peer *syncedPeer
}

// searchableItem is an item one write wrote, as its row checks it once the worker has taken it:
// word is a word only the write's new content holds, which the item's row then answers, and gone
// a word the item's row answered before the write and no longer answers, its text taken out or
// the item deleted; either is empty where the write moved no word of the item. marked is that the
// write appends no event of the item's, so it leaves the item's `keyword` mark; unsearched that
// search_items holds no row of the item, before the write or after it; named a word the row's name
// holds once the write has renamed the item; uncounted that the term statistics no longer count
// the item once the worker has taken the write; recounted that a historical author-only item
// is counted again after its restoration; and deleted that the write deleted an item whose row
// search_items held, which then holds none. An entry with no key (anyItem) is a write whose items
// no search reads, whose word no row of the table may answer.
type searchableItem struct {
	key        searchItemKey
	word, gone string
	named      string
	marked     bool
	unsearched bool
	uncounted  bool
	recounted  bool
	deleted    bool
	anyItem    bool
}

// searchableWrite is one row: what it makes ready, unindexed by the worker until it is taken
// with everything before it (prepare), the write itself through its real path (write), which
// answers the items it wrote, and whether the write is a hand write that RefillSearchItems takes
// in place of the worker (refill). A preparation that leaves a browser's edit unsettled for the
// write to meet (keepUnsettled) is not settled before the write.
type searchableWrite struct {
	name          string
	prepare       func(t *testing.T, w *searchableWorld)
	keepUnsettled bool
	write         func(t *testing.T, w *searchableWorld) []searchableItem
	refill        bool
}

// newSearchableWorld is the server of the writes: its documents settle only when a row settles
// them (Settle an hour, and settleSearchableDocuments), a browser may edit them through their
// socket, a load newBrokenTestServer's store fails stands in for a history that does not decode,
// so a person's rebuild is taken, and its listener holds the live session the posts are
// delivered to. Its database holds no search_items_queue trigger, and the worker's cursor stands
// at the log's horizon once the project is written.
func newSearchableWorld(t *testing.T) *searchableWorld {
	t.Helper()
	live := true
	sent := []map[string]any{}
	listener := sessionListener(t, &live, &sent)
	t.Cleanup(listener.Close)
	w := &searchableWorld{}
	handler, database, deps := newTestServer(t, testServerOptions{
		settle: time.Hour, documentSocket: true, envoyURL: listener.URL,
		persistence: func(database *store.Store) docs.VersionedStore {
			w.broken = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: make(map[string]bool)}
			return w.broken
		},
	})
	w.handler, w.database, w.deps = handler, database, deps
	w.documents = deps.Docs.(*docs.Service)
	w.horizon = events.NewHorizon(database.Pool)
	dropSearchItemsQueueTriggers(t, database)
	wantStatus(t, "create the project", dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": searchableProject, "name": "Searchable writes"}, "alice"), http.StatusCreated)
	w.index(t, false)
	return w
}

// settle runs, at once, the settlement every document of an open issue or of a project owes
// (docs.Service.SettleNow) until none owes one, and then waits for the database to fall quiet: a
// closed issue's documents owe theirs until it reopens.
func (w *searchableWorld) settle(t *testing.T) {
	t.Helper()
	testwait.Until(t, "every document of an open issue or of a project to settle", func() ([]string, bool) {
		rows, err := w.database.Pool.Query(context.Background(), `
			select p.artifact_id::text from doc_settlements_pending p
			  join artifacts a on a.id = p.artifact_id
			  left join issues i on i.key = a.issue_key
			 where a.issue_key is null or i.closed_at is null
			 order by 1`)
		if err != nil {
			t.Fatalf("read the documents that owe a settlement: %v", err)
		}
		owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the documents that owe a settlement: %v", err)
		}
		for _, artifactID := range owed {
			w.documents.SettleNow(artifactID)
		}
		return owed, len(owed) == 0
	})
	awaitQuietDatabase(t, w.database, false)
}

// index brings search_items to every committed write: the worker's batches to the horizon
// (store.IndexToHorizon), or, for a hand write, the fill from nothing (store.RefillSearchItems).
func (w *searchableWorld) index(t *testing.T, refill bool) {
	t.Helper()
	ctx := context.Background()
	if refill {
		if err := w.database.RefillSearchItems(ctx, w.horizon); err != nil {
			t.Fatalf("refill the search table: %v", err)
		}
		return
	}
	if err := w.database.IndexToHorizon(ctx, w.horizon); err != nil {
		t.Fatalf("take the writes into the search table: %v", err)
	}
}

// lastMark is the id of the newest mark search_upkeep_marks holds, 0 for none.
func (w *searchableWorld) lastMark(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := w.database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from search_upkeep_marks`).Scan(&id); err != nil {
		t.Fatalf("read the newest mark: %v", err)
	}
	return id
}

// keywordMarksOf counts the `keyword` marks above after naming key as MarkSearchItem names an
// item: its kind in kind, its id in key, and items, title, spec_version and version_id null.
func (w *searchableWorld) keywordMarksOf(t *testing.T, after int64, key searchItemKey) int {
	t.Helper()
	var marks int
	if err := w.database.Pool.QueryRow(context.Background(), `
		select count(*) from search_upkeep_marks
		 where id > $1 and source = 'keyword' and kind = $2 and key = $3
		   and items is null and title is null and spec_version is null and version_id is null`,
		after, key.kind, key.id).Scan(&marks); err != nil {
		t.Fatalf("count the marks of %s %s: %v", key.kind, key.id, err)
	}
	return marks
}

// answers is whether the search table's row of key matches word, as a present search's keyword
// arm matches a vector (websearch_to_tsquery over the english configuration).
func (w *searchableWorld) answers(t *testing.T, key searchItemKey, word string) bool {
	t.Helper()
	var answered bool
	if err := w.database.Pool.QueryRow(context.Background(), `
		select exists (select from search_items where kind = $1 and id = $2 and search @@ websearch_to_tsquery('english', $3))`,
		key.kind, key.id, word).Scan(&answered); err != nil {
		t.Fatalf("search %s %s for %q: %v", key.kind, key.id, word, err)
	}
	return answered
}

// answeredByAny is how many rows of the search table match word.
func (w *searchableWorld) answeredByAny(t *testing.T, word string) int {
	t.Helper()
	var rows int
	if err := w.database.Pool.QueryRow(context.Background(),
		`select count(*) from search_items where search @@ websearch_to_tsquery('english', $1)`, word).Scan(&rows); err != nil {
		t.Fatalf("search the table for %q: %v", word, err)
	}
	return rows
}

// counted is whether the term statistics count key (search_items_counted).
func (w *searchableWorld) counted(t *testing.T, key searchItemKey) bool {
	t.Helper()
	var held bool
	if err := w.database.Pool.QueryRow(context.Background(),
		`select exists (select from search_items_counted where kind = $1 and id = $2)`, key.kind, key.id).Scan(&held); err != nil {
		t.Fatalf("read whether the statistics count %s %s: %v", key.kind, key.id, err)
	}
	return held
}

// The helpers of the rows: each fails the row on an answer its write does not expect.

func (w *searchableWorld) send(t *testing.T, what, method, target string, body any, login string, status int) *searchableAnswer {
	t.Helper()
	response := dispatchRequest(t, w.handler, method, target, body, login)
	if response.Code != status {
		t.Fatalf("%s: %s %s as %s: status=%d body=%s, want %d", what, method, target, login, response.Code, response.Body.String(), status)
	}
	return &searchableAnswer{body: response.Body.Bytes()}
}

func (w *searchableWorld) sendAsSession(t *testing.T, what, method, target string, body map[string]any, status int) *searchableAnswer {
	t.Helper()
	body["actor"] = sessionActor()
	response := sessionRequest(t, w.handler, method, target, body)
	if response.Code != status {
		t.Fatalf("%s: %s %s as the session: status=%d body=%s, want %d", what, method, target, response.Code, response.Body.String(), status)
	}
	return &searchableAnswer{body: response.Body.Bytes()}
}

func (w *searchableWorld) sendAsListenerSession(t *testing.T, what, target string, body map[string]any) *searchableAnswer {
	t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": searchableSession}
	response := bearerRequest(t, w.handler, http.MethodPost, target, body)
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: POST %s as session %s: status=%d body=%s, want 201", what, target, searchableSession, response.Code, response.Body.String())
	}
	return &searchableAnswer{body: response.Body.Bytes()}
}

// searchableAnswer is a write's answer, read as the member a row needs.
type searchableAnswer struct{ body []byte }

func (a *searchableAnswer) decode(t *testing.T, into any) {
	t.Helper()
	if err := json.Unmarshal(a.body, into); err != nil {
		t.Fatalf("decode %s: %v", a.body, err)
	}
}

// id is the answer's top-level id, or its member's.
func (a *searchableAnswer) id(t *testing.T, member ...string) string {
	t.Helper()
	var decoded map[string]json.RawMessage
	a.decode(t, &decoded)
	for _, name := range member {
		var inner map[string]json.RawMessage
		if err := json.Unmarshal(decoded[name], &inner); err != nil {
			t.Fatalf("read %s of %s: %v", name, a.body, err)
		}
		decoded = inner
	}
	var id string
	if err := json.Unmarshal(decoded["id"], &id); err != nil || id == "" {
		t.Fatalf("read the id of %s: %v", a.body, err)
	}
	return id
}

// createIssue creates a native issue of the project with spec through route, forced past the
// near-copy gate, and answers its key and its spec's id.
func (w *searchableWorld) createIssue(t *testing.T, route, title, spec string) (string, string) {
	t.Helper()
	var created struct {
		Key string `json:"key"`
	}
	w.send(t, "create an issue", http.MethodPost, route, map[string]any{
		"project": searchableProject, "title": title, "spec": spec, "force": true,
	}, "alice", http.StatusCreated).decode(t, &created)
	return created.Key, w.specOf(t, created.Key)
}

// specOf is the id of the issue's primary document.
func (w *searchableWorld) specOf(t *testing.T, issueKey string) string {
	t.Helper()
	var issue model.Issue
	w.send(t, "read the issue", http.MethodGet, "/api/v1/issues/"+issueKey, nil, "alice", http.StatusOK).decode(t, &issue)
	if issue.PrimaryArtifactID == "" {
		t.Fatalf("issue %s has no primary document", issueKey)
	}
	return issue.PrimaryArtifactID
}

// upload writes name under owner (an issue's or the project's artifacts path) with content, the
// next version of a document the owner holds under name, and answers the artifact.
func (w *searchableWorld) upload(t *testing.T, owner, name, content string) model.Artifact {
	t.Helper()
	body := map[string]any{"name": name, "content": content}
	if base := uploadBaseNamed(t, w.handler, owner, name); base != nil {
		body["precondition"] = base
	}
	var uploaded uploadedArtifact
	w.send(t, "upload "+name, http.MethodPost, owner, body, "alice", http.StatusCreated).decode(t, &uploaded)
	return uploaded.Artifact
}

// edit applies ops to the document through the edits route as alice, in a version of its own.
func (w *searchableWorld) edit(t *testing.T, artifactID string, ops ...map[string]string) {
	t.Helper()
	w.send(t, "edit the document", http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{"ops": ops}, "alice", http.StatusOK)
}

// editAsSession is edit as the asking agent.
func (w *searchableWorld) editAsSession(t *testing.T, artifactID string, ops ...map[string]string) {
	t.Helper()
	w.sendAsSession(t, "edit the document as the agent", http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{"ops": ops}, http.StatusOK)
}

// appendAfterEnd is an edit operation adding markdown at the document's end.
func appendAfterEnd(markdown string) map[string]string {
	return map[string]string{"op": "insert", "after": "end", "markdown": markdown}
}

// openAsk opens a question of the session on issue, with Yes and No, and answers its id.
func (w *searchableWorld) openAsk(t *testing.T, issueKey, question string) string {
	t.Helper()
	return w.sendAsSession(t, "open an ask", http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
		"question": question, "options": []map[string]string{{"label": "Yes", "description": "Ship it."}, {"label": "No", "description": "Later."}},
	}, http.StatusCreated).id(t)
}

// answerAsk answers the ask as alice, naming its revision.
func (w *searchableWorld) answerAsk(t *testing.T, askID string, selected []string, text string) {
	t.Helper()
	body := map[string]any{"selected": selected, "expected_edited_at": readBlockAsk(t, w.handler, askID).EditedAt}
	if text != "" {
		body["text"] = text
	}
	w.send(t, "answer the ask", http.MethodPost, "/api/v1/asks/"+askID+"/answer", body, "alice", http.StatusOK)
}

// rewordAsAnEarlierRelease writes question into the decided ask's row, with the options No and
// the word of the new wording, and appends to owner's log the ask.edited that records the
// wording it replaced, as a task of the release before LEGION-651 did when its settlement found
// the ask's block reworded (docs' decided_wording.go): the decided-wording restore's input. That
// release wrote no scope_artifact_id, so the payload names none ("" is left out of its JSON).
func (w *searchableWorld) rewordAsAnEarlierRelease(t *testing.T, issueKey, askID, question, option string) {
	t.Helper()
	decided := readBlockAsk(t, w.handler, askID)
	reworded := decided
	reworded.Question = question
	reworded.Options = []model.AskOption{{Label: option, Description: "Ship it."}, {Label: "No", Description: "Later."}}
	options, err := json.Marshal(reworded.Options)
	if err != nil {
		t.Fatalf("encode the rewording's options: %v", err)
	}
	seedExec(t, w.database, "reword the decided ask's row", `
		update asks set question = $2, options = $3, edited_at = now() where id = $1::uuid`, askID, question, options)
	appendAskEventAsAnEarlierRelease(t, w.database, issueKey, "ask.edited", model.NewAskEditEventPayload(
		reworded, model.NewAskEditPrevious(decided), model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, model.ReferenceChanges{}, ""))
}

// answerAsTheReleaseBefore answers the ask on issue as the answer route of the release before
// does: its row and its ask.answered, under the issue's owner lock, and nothing on the ask's node,
// which that release's writers do not know (docs' decision_step_catch_up_test.go
// answerAsThePreviousBuild). Its ask.answered names no scope_artifact_id, as that test's does.
func (w *searchableWorld) answerAsTheReleaseBefore(t *testing.T, issueKey, askID, text string) {
	t.Helper()
	ctx := context.Background()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the release before's answer: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issueKey)); err != nil {
		t.Fatalf("take issue %s's owner lock: %v", issueKey, err)
	}
	answer, err := json.Marshal(model.AskAnswer{User: "alice", Selected: []string{"Yes"}, Text: &text, At: time.Now().UTC()})
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	if _, err := tx.Exec(ctx, `update asks set state = 'answered', answer = $2 where id = $1::uuid`, askID, answer); err != nil {
		t.Fatalf("answer the ask's row: %v", err)
	}
	answered, err := docs.ScanAsk(tx.QueryRow(ctx, `select `+docs.AskColumns+` from asks a where a.id = $1::uuid`, askID))
	if err != nil {
		t.Fatalf("read the answered ask: %v", err)
	}
	if _, err := w.deps.Events.Append(ctx, tx, model.Event{
		IssueKey: &issueKey, Type: "ask.answered", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.AskAnsweredEventPayload{AskEventPayload: model.NewAskEventPayload(answered, model.ReferenceChanges{}, "")},
	}); err != nil {
		t.Fatalf("append the release before's ask.answered: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the release before's answer: %v", err)
	}
}

// searchableBlock is the decision block the block-ask rows write into issue E's spec, asking
// question.
func searchableBlock(question string) string {
	return ":::ask{#srwdecision urgency=\"high\" multiple=\"false\"}\n" + question + "\n\n" +
		"- REST: Matches the platform\n- gRPC: Adds streaming\n:::\n"
}

// searchableSpecB is issue B's spec as its rebuild writes it: the approval rows edit its first
// paragraph away from and back to this text.
const searchableSpecB = "# Plan\n\nThe gerenuk service ships behind a flag.\n\n- Announce the dates.\n- Pick the regions.\n"

// The items of the rows, as search_items keys them.
func issueItem(key string) searchItemKey   { return searchItemKey{"issue", key} }
func documentItem(id string) searchItemKey { return searchItemKey{"document", id} }
func commentItem(id string) searchItemKey  { return searchItemKey{"comment", id} }
func askItem(id string) searchItemKey      { return searchItemKey{"ask", id} }
func messageItem(id string) searchItemKey  { return searchItemKey{"message", id} }

// slugOf is the document's slug as it stands.
func (w *searchableWorld) slugOf(t *testing.T, artifactID string) string {
	t.Helper()
	var artifact model.Artifact
	w.send(t, "read the document", http.MethodGet, "/api/v1/artifacts/"+artifactID, nil, "alice", http.StatusOK).decode(t, &artifact)
	return artifact.Slug
}

// searchableWrites lists every write of a searchable kind, in an order where each row's items
// stand as the rows before left them.
func searchableWrites() []searchableWrite {
	var visibility fiveKindsFixture
	visibilityItems := func() []searchableItem {
		return []searchableItem{
			{key: issueItem(visibility.issueKey), word: "numbat"},
			{key: documentItem(visibility.documentID), word: "numbat"},
			{key: commentItem(visibility.commentID), word: "numbat"},
			{key: askItem(visibility.askID), word: "numbat"},
			{key: messageItem(visibility.messageID), word: "numbat"},
		}
	}
	visibilityNode := func(t *testing.T, w *searchableWorld, key searchItemKey) graphstore.Node {
		t.Helper()
		kind, id := key.kind, key.id
		if kind == "document" {
			kind, id = graphstore.KindArtifact, artifactRefKey(t, w.database, id)
		}
		node, found, err := graphstore.ReadNode(t.Context(), w.database.Pool, kind, id)
		if err != nil || !found {
			t.Fatalf("read the visibility fixture's %s %s: found %t, error %v", kind, id, found, err)
		}
		return node
	}
	return []searchableWrite{
		// The issue's writes.
		{name: "an issue's create on /api/v1", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.issueA, w.specA = w.createIssue(t, "/api/v1/issues", "The aardwolf survey", "# Spec\n\nThe aardwolf survey spec.\n")
			return []searchableItem{{key: issueItem(w.issueA), word: "aardwolf"}, {key: documentItem(w.specA), word: "aardwolf"}}
		}},
		{name: "an issue's create on /api/v2", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.issueB, w.specB = w.createIssue(t, "/api/v2/issues", "The bandicoot survey", "# Spec\n\nThe bandicoot survey spec.\n")
			return []searchableItem{{key: issueItem(w.issueB), word: "bandicoot"}, {key: documentItem(w.specB), word: "bandicoot"}}
		}},
		// A person's rebuild takes a history that does not load, so the store fails the
		// spec's next load (invalidLoadOnceStore).
		{name: "an issue's rebuild", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			// The create's settlement left the spec's room resident, which a rebuild refuses
			// (DOCUMENT_LIVE), so the room goes first, as rebuild_test.go's rows evict theirs.
			if err := w.documents.Evict(context.Background(), w.specB); err != nil {
				t.Fatalf("evict the spec's room: %v", err)
			}
			w.broken.failNextLoad(w.specB)
			w.send(t, "rebuild the spec", http.MethodPost, "/api/v1/artifacts/"+w.specB+"/rebuild",
				map[string]any{"markdown": searchableSpecB}, "alice", http.StatusOK)
			return []searchableItem{
				{key: issueItem(w.issueB), word: "gerenuk", gone: "bandicoot spec"},
				{key: documentItem(w.specB), word: "gerenuk", gone: "bandicoot"},
			}
		}},
		{name: "an issue's external create (an import from GitHub)", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			var created struct {
				Key   string `json:"key"`
				Title string `json:"title"`
			}
			w.send(t, "import the external issue", http.MethodPost, "/api/v1/issues",
				map[string]string{"external": "srwowner/srwrepo#7", "project": searchableProject}, "alice", http.StatusCreated).decode(t, &created)
			return []searchableItem{{key: issueItem(created.Key), word: created.Title}}
		}},
		{name: "an issue's retitle", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.send(t, "retitle the issue", http.MethodPatch, "/api/v1/issues/"+w.issueA,
				map[string]any{"title": "The caracal survey"}, "alice", http.StatusOK)
			return []searchableItem{{key: issueItem(w.issueA), word: "caracal"}}
		}},
		{name: "a new version of an issue's spec (an upload)", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.upload(t, "/api/v1/issues/"+w.issueA+"/artifacts", "spec.md", "# Spec\n\nThe dugong survey spec.\n")
			return []searchableItem{
				{key: issueItem(w.issueA), word: "dugong", gone: "aardwolf"},
				{key: documentItem(w.specA), word: "dugong", gone: "aardwolf"},
			}
		}},
		{name: "an issue's spec edit", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.edit(t, w.specA, appendAfterEnd("The echidna paragraph.\n"))
			return []searchableItem{{key: issueItem(w.issueA), word: "echidna"}, {key: documentItem(w.specA), word: "echidna"}}
		}},
		// The browser's edit is versioned by the settlement its departure runs as the room's
		// last peer (closeAndWait).
		{name: "an issue's spec settlement through the editor", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			peer := connectBrowserPeer(t, w.documents, w.specA)
			peer.appendParagraph(t, "The fossa paragraph.")
			peer.barrier(t)
			peer.closeAndWait(t)
			return []searchableItem{{key: issueItem(w.issueA), word: "fossa"}, {key: documentItem(w.specA), word: "fossa"}}
		}},

		// The document's writes, of a project document.
		{name: "a document's create (an upload)", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			notes := w.upload(t, "/api/v1/projects/"+searchableProject+"/artifacts", "notes.md", "# Notes\n\nThe hoatzin notes.\n")
			w.notes, w.notesSlug = notes.ID, notes.Slug
			return []searchableItem{{key: documentItem(w.notes), word: "hoatzin"}}
		}},
		{name: "a new version of a document (an upload)", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.upload(t, "/api/v1/projects/"+searchableProject+"/artifacts", "notes.md", "# Notes\n\nThe ibis notes.\n")
			return []searchableItem{{key: documentItem(w.notes), word: "ibis", gone: "hoatzin"}}
		}},
		{name: "a document's edit", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.edit(t, w.notes, appendAfterEnd("The jacana paragraph.\n"))
			return []searchableItem{{key: documentItem(w.notes), word: "jacana"}}
		}},
		// A named version of a text that has not changed moves the row's written time alone,
		// which the row's equality with the live tables reads.
		{name: "a document's named version", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.send(t, "name a version", http.MethodPost, "/api/v1/artifacts/"+w.notes+"/versions",
				map[string]string{"summary": "The named version"}, "alice", http.StatusCreated)
			return []searchableItem{{key: documentItem(w.notes), word: "jacana"}}
		}},
		{name: "a document's settlement", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			peer := connectBrowserPeer(t, w.documents, w.notes)
			peer.appendParagraph(t, "The kakapo paragraph.")
			peer.barrier(t)
			peer.closeAndWait(t)
			return []searchableItem{{key: documentItem(w.notes), word: "kakapo"}}
		}},
		{name: "a document's rename", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.send(t, "rename the document", http.MethodPatch, "/api/v1/artifacts/"+w.notes,
				map[string]string{"name": "lemur-notes.md"}, "alice", http.StatusOK)
			w.notesSlug = w.slugOf(t, w.notes)
			return []searchableItem{{key: documentItem(w.notes), named: "lemur"}}
		}},
		// An anchored comment over text a browser wrote and nothing has versioned yet pins a
		// version of its own (api/anchors.go, docs.Service.SnapshotVersion).
		{name: "a document's anchor snapshot (an anchored comment over unversioned text)", keepUnsettled: true,
			prepare: func(t *testing.T, w *searchableWorld) {
				w.peer = connectBrowserPeer(t, w.documents, w.notes)
				t.Cleanup(w.peer.close)
				w.peer.appendParagraph(t, "The margay paragraph.")
				w.peer.barrier(t)
				waitForLiveTextHolding(t, w.documents, w.notes, "margay")
			},
			write: func(t *testing.T, w *searchableWorld) []searchableItem {
				comment := w.send(t, "comment on the unversioned words", http.MethodPost, "/api/v1/artifacts/"+w.notes+"/comments", map[string]any{
					"body": "Why the margay?", "anchor": map[string]any{"artifact": w.notesSlug, "quote": "margay"},
				}, "alice", http.StatusCreated).id(t)
				w.peer.closeAndWait(t)
				return []searchableItem{{key: documentItem(w.notes), word: "margay"}, {key: commentItem(comment), word: "margay"}}
			}},
		{name: "a suggestion accepted", prepare: func(t *testing.T, w *searchableWorld) {
			w.suggestion = w.sendAsSession(t, "suggest a replacement", http.MethodPost, "/api/v1/artifacts/"+w.notes+"/comments", map[string]any{
				"body": "Say narwhal.", "anchor": map[string]any{"artifact": w.notesSlug, "quote": "kakapo"},
				"suggestion": map[string]string{"replace_with": "narwhal"},
			}, http.StatusCreated).id(t)
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.send(t, "accept the suggestion", http.MethodPost, "/api/v1/comments/"+w.suggestion+"/accept", map[string]any{}, "alice", http.StatusOK)
			return []searchableItem{{key: documentItem(w.notes), word: "narwhal", gone: "kakapo"}, {key: commentItem(w.suggestion)}}
		}},
		// The delete of a comment whose pending insert suggestion it rejects writes the
		// document's next version, without the insert's words, in its own transaction
		// (api/comment_delete.go, docs.Service.SettleVersion).
		{name: "a comment's delete that settles a version", prepare: func(t *testing.T, w *searchableWorld) {
			inserts := createProjectDocument(t, w.handler, searchableProject, "Insert notes", "The okapi brown fox jumps\n")
			w.insertDocument = inserts.ID
			writeBrowserMark(t, w.database, w.documents, inserts.ID, docs.MarkSpec{
				Kind: docs.MarkSuggestion, ID: "m-srw-insert", Attrs: browserSuggestionAttrs("m-srw-insert", "user:alice", "insert"),
			}, "okapi ")
			w.insertComment = w.send(t, "suggest the insert", http.MethodPost, "/api/v1/artifacts/"+inserts.ID+"/comments", map[string]any{
				"body": "Add the okapi.", "anchor": map[string]any{"artifact": inserts.Slug, "mark_id": "m-srw-insert"},
				"suggestion": map[string]string{"replace_with": "okapi "},
			}, "alice", http.StatusCreated).id(t)
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			deleteThreadComment(t, w.handler, w.insertComment, "alice")
			return []searchableItem{
				{key: documentItem(w.insertDocument), word: "brown", gone: "okapi"},
				{key: commentItem(w.insertComment), gone: "okapi"},
			}
		}},
		// A Markdown upload under the name of an issue's role document that an earlier release
		// stored as a file makes it that document (api/artifacts.go, the file turned document).
		{name: "a file turned document", prepare: func(t *testing.T, w *searchableWorld) {
			w.roleFile = apitest.SeedRoleDocumentAsFile(t, w.database.Pool, w.issueB, "plan.md", "file", "text/plain; charset=utf-8",
				[]byte("The plan, typed in an editor and saved as a text file.\n"))
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			// A file has no token to name, so the upload names none (role_document_kind_test.go).
			var uploaded uploadedArtifact
			w.send(t, "upload plan.md over the file", http.MethodPost, "/api/v1/issues/"+w.issueB+"/artifacts",
				map[string]string{"name": "plan.md", "content": "# Plan\n\nThe ocelot plan.\n"}, "alice", http.StatusCreated).decode(t, &uploaded)
			converted := uploaded.Artifact
			if converted.ID != w.roleFile || converted.Kind != "doc" {
				t.Fatalf("the upload answered %s of kind %s, want the file %s as a document", converted.ID, converted.Kind, w.roleFile)
			}
			return []searchableItem{{key: documentItem(w.roleFile), word: "ocelot"}}
		}},
		// A document is removed only while it is what typing a title made (artifact_removal.go):
		// a blank document of an issue, whose row of search_items holds its name and no word.
		{name: "a document's removal", prepare: func(t *testing.T, w *searchableWorld) {
			var created uploadedArtifact
			w.send(t, "type a document's title", http.MethodPost, "/api/v1/issues/"+w.issueB+"/artifacts",
				map[string]string{"name": "Pangolin scratch"}, "alice", http.StatusCreated).decode(t, &created)
			w.removed = created.Artifact.ID
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			removedDocument(t, w.handler, w.removed)
			return []searchableItem{{key: documentItem(w.removed), deleted: true}}
		}},

		// The comment's writes, on issue B.
		{name: "a comment's create", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.comment = createThreadComment(t, w.handler, w.issueB, map[string]any{"body": "The quokka comment."}, "alice").ID
			return []searchableItem{{key: commentItem(w.comment), word: "quokka"}}
		}},
		{name: "a comment's delivery reply", prepare: func(t *testing.T, w *searchableWorld) {
			w.mentioned = decodeMentionedComment(t, postMentionedComment(t, w.handler, w.issueB, map[string]any{
				"body": "Can the survey ship tonight?", "mentions": []map[string]any{{"target": "session:" + searchableSession}},
			})).ID
			settledCommentDeliveries(t, w.database, w.mentioned)
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			reply := w.sendAsListenerSession(t, "reply through the delivery callback", "/api/v1/comments/"+w.mentioned+"/reply",
				map[string]any{"attempt": 1, "body": "The serval reply ships at nine."}).id(t)
			return []searchableItem{{key: commentItem(reply), word: "serval"}}
		}},
		{name: "a comment's edit", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			requireEdit(t, "edit the comment", editCommentAs(t, w.handler, w.comment, "The tamarin comment.", nil, nil))
			return []searchableItem{{key: commentItem(w.comment), word: "tamarin", gone: "quokka"}}
		}},
		{name: "a comment's delete", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			deleteThreadComment(t, w.handler, w.comment, "alice")
			return []searchableItem{{key: commentItem(w.comment), gone: "tamarin"}}
		}},

		// The ask's writes, on issue A, whose close and reopen withdraw and restore its open one.
		{name: "an ask's open", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.ask = w.openAsk(t, w.issueA, "Does the urial survey ship?")
			return []searchableItem{{key: askItem(w.ask), word: "urial"}}
		}},
		{name: "an ask's reword", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.sendAsSession(t, "reword the ask", http.MethodPatch, "/api/v1/asks/"+w.ask,
				map[string]any{"question": "Does the vicuna survey ship?"}, http.StatusOK)
			return []searchableItem{{key: askItem(w.ask), word: "vicuna", gone: "urial"}}
		}},
		{name: "an ask's answer", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.answerAsk(t, w.ask, []string{"Yes"}, "The wallaby answer.")
			return []searchableItem{{key: askItem(w.ask), word: "wallaby"}}
		}},
		{name: "an ask's resolve", prepare: func(t *testing.T, w *searchableWorld) {
			w.resolved = w.openAsk(t, w.issueA, "Does the xerus survey ship?")
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.sendAsSession(t, "resolve the ask", http.MethodPost, "/api/v1/asks/"+w.resolved+"/resolve",
				map[string]any{"kind": "resolved", "reason": "Settled in the thread."}, http.StatusOK)
			return []searchableItem{{key: askItem(w.resolved), word: "xerus"}}
		}},
		{name: "an ask's decline", prepare: func(t *testing.T, w *searchableWorld) {
			w.declined = w.openAsk(t, w.issueA, "Does the yapok survey ship?")
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.send(t, "decline the ask", http.MethodPost, "/api/v1/asks/"+w.declined+"/decline",
				map[string]any{"note": "Not mine to say."}, "alice", http.StatusOK)
			return []searchableItem{{key: askItem(w.declined), word: "yapok"}}
		}},
		{name: "an ask's withdrawal on its issue's close", prepare: func(t *testing.T, w *searchableWorld) {
			w.withdrawn = w.openAsk(t, w.issueA, "Does the zorilla survey ship?")
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.send(t, "close the issue", http.MethodPatch, "/api/v1/issues/"+w.issueA, map[string]any{"status": "done"}, "alice", http.StatusOK)
			return []searchableItem{{key: askItem(w.withdrawn), word: "zorilla"}, {key: issueItem(w.issueA), word: "caracal"}}
		}},
		{name: "an ask's restore on its issue's reopen", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.send(t, "reopen the issue", http.MethodPatch, "/api/v1/issues/"+w.issueA, map[string]any{"status": "todo"}, "alice", http.StatusOK)
			return []searchableItem{{key: askItem(w.withdrawn), word: "zorilla"}, {key: issueItem(w.issueA), word: "caracal"}}
		}},

		// The approval request on issue B's spec: alice approves the rebuild's version, the
		// agent changes it, opens the request, changes it again, and then writes the approved
		// text back, which carries her approval to the request (docs' carryApproval).
		{name: "an approval ask's open", prepare: func(t *testing.T, w *searchableWorld) {
			reviewDocument(t, w.handler, w.specB, "alice", "approved", "")
			w.editAsSession(t, w.specB, replaceOp("behind a flag.", "behind a flag and a canary."))
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.approval = requestApproval(t, w.handler, w.specB).ID
			return []searchableItem{{key: askItem(w.approval), word: "approve"}}
		}},
		{name: "an approval ask's rewrite (its request follows a new version)", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.editAsSession(t, w.specB, replaceOp("and a canary.", "and two canaries."))
			return []searchableItem{{key: askItem(w.approval), word: "approve"}, {key: documentItem(w.specB), word: "canaries"}}
		}},
		{name: "an approval ask's carried answer", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.editAsSession(t, w.specB, replaceOp("behind a flag and two canaries.", "behind a flag."))
			if answered := readBlockAsk(t, w.handler, w.approval); answered.State != "answered" {
				t.Fatalf("the approval request reads %s once the approved text is back, want it answered by the carry", answered.State)
			}
			return []searchableItem{{key: askItem(w.approval), word: "carried"}, {key: documentItem(w.specB), gone: "canaries"}}
		}},

		// The block ask, a decision block of issue E's spec, which settlement indexes. A document's
		// and an issue's vector hold none of an ask block's words (search_document_text), so of
		// the spec and its issue these rows hold the rows to what the live tables give them alone.
		{name: "a block ask's create", prepare: func(t *testing.T, w *searchableWorld) {
			w.issueE, w.specE = w.createIssue(t, "/api/v1/issues", "The block survey", "# Spec\n\nThe block survey's context.\n")
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.editAsSession(t, w.specE, appendAfterEnd(searchableBlock("Which anoa transport?")))
			w.settle(t)
			w.blockAsk = blockAskID(t, w.handler, w.issueE, "srwdecision")
			return []searchableItem{
				{key: askItem(w.blockAsk), word: "anoa"}, {key: documentItem(w.specE)}, {key: issueItem(w.issueE)},
			}
		}},
		{name: "a block ask's reword", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.sendAsSession(t, "reword the block ask", http.MethodPatch, "/api/v1/asks/"+w.blockAsk,
				map[string]any{"question": "Which bongo transport?"}, http.StatusOK)
			return []searchableItem{{key: askItem(w.blockAsk), word: "bongo", gone: "anoa"}, {key: documentItem(w.specE)}}
		}},
		// An edit through the route refuses to remove an open decision block (INVALID_ASK_BLOCK),
		// so a browser removes it in the editor, as a person does.
		{name: "a block ask's retract (its block deleted in the editor)", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			peer := connectBrowserPeer(t, w.documents, w.specE)
			peer.edit(t, func(tree *pmdoc.Node) error {
				tree.Children = slices.DeleteFunc(tree.Children, func(node *pmdoc.Node) bool { return node.Type == "ask" })
				return nil
			})
			peer.barrier(t)
			peer.closeAndWait(t)
			w.settle(t)
			if retracted := readBlockAsk(t, w.handler, w.blockAsk); retracted.State != "resolved" {
				t.Fatalf("the block ask reads %s once its block left the document, want it retracted", retracted.State)
			}
			return []searchableItem{{key: askItem(w.blockAsk), word: "bongo"}, {key: documentItem(w.specE)}}
		}},
		{name: "a block ask's restore by settlement (its block written back)", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.edit(t, w.specE, appendAfterEnd(searchableBlock("Which bongo transport?")))
			w.settle(t)
			if restored := readBlockAsk(t, w.handler, w.blockAsk); restored.State != "open" {
				t.Fatalf("the block ask reads %s once its block is back, want it open again", restored.State)
			}
			return []searchableItem{{key: askItem(w.blockAsk), word: "bongo"}, {key: documentItem(w.specE)}}
		}},

		// The decided-wording restore gives an answered ask the wording its answer was given
		// on, where a task of an earlier release reworded its row (LEGION-651), and appends no
		// event: at boot, every such ask (docs.Service.RestoreDecidedWordings), and in a
		// settlement, the asks of the document's blocks (restoreDocumentDecidedWordings).
		{name: "the decided-wording restore at boot (no event)", prepare: func(t *testing.T, w *searchableWorld) {
			w.decided = w.openAsk(t, w.issueB, "Ship the cuscus on Monday?")
			w.answerAsk(t, w.decided, []string{"Yes"}, "")
			w.rewordAsAnEarlierRelease(t, w.issueB, w.decided, "Ship the cuscus on Tuesday?", "Tuesday")
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			if restored, _, err := w.documents.RestoreDecidedWordings(context.Background()); err != nil || restored != 1 {
				t.Fatalf("the boot's restoration restored %d asks (%v), want the one", restored, err)
			}
			return []searchableItem{{key: askItem(w.decided), word: "monday", gone: "tuesday", marked: true}}
		}},
		{name: "the decided-wording restore at settlement (no event of the ask's)", prepare: func(t *testing.T, w *searchableWorld) {
			w.answerAsk(t, w.blockAsk, []string{"REST"}, "")
			w.settle(t)
			w.rewordAsAnEarlierRelease(t, w.issueE, w.blockAsk, "Which dhole transport?", "REST")
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.edit(t, w.specE, appendAfterEnd("The eland paragraph.\n"))
			w.settle(t)
			if restored := readBlockAsk(t, w.handler, w.blockAsk); restored.Question != "Which bongo transport?" {
				t.Fatalf("the block ask asks %q once its document settled, want the wording it was decided on", restored.Question)
			}
			return []searchableItem{
				{key: askItem(w.blockAsk), word: "bongo", gone: "dhole", marked: true}, {key: documentItem(w.specE), word: "eland"},
			}
		}},
		// The decisions step's catch-up writes the answer an earlier release's ask.answered
		// recorded onto the ask's row and node (docs' applyCaughtUpEvent), appending no event:
		// here over a row that release wrote open again with no event of its own, so the answer's
		// words are the catch-up's alone.
		{name: "the decisions step's catch-up (no event)", prepare: func(t *testing.T, w *searchableWorld) {
			w.caughtUp = w.openAsk(t, w.issueB, "Does the fennec survey ship?")
			w.answerAsTheReleaseBefore(t, w.issueB, w.caughtUp, "The gerbil answer.")
			seedExec(t, w.database, "write the ask open again as the release before", `
				update asks set state = 'open', answer = null where id = $1::uuid`, w.caughtUp)
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			if err := docs.NewDecisionStep(w.database, searchableDecisionCommit, nil).Tick(context.Background()); err != nil {
				t.Fatalf("run the decisions step: %v", err)
			}
			if caught := readBlockAsk(t, w.handler, w.caughtUp); caught.State != "answered" {
				t.Fatalf("the ask reads %s after the catch-up, want the release before's answer", caught.State)
			}
			return []searchableItem{{key: askItem(w.caughtUp), word: "gerbil", marked: true}}
		}},

		// The message's writes, on issue B.
		{name: "an issue message's create", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.message = createIssueMessage(t, w.handler, w.issueB, map[string]any{"body": "The genet message."}, "alice").ID
			return []searchableItem{{key: messageItem(w.message), word: "genet"}}
		}},
		{name: "a session's reply to an issue message", prepare: func(t *testing.T, w *searchableWorld) {
			delivered := createIssueMessage(t, w.handler, w.issueB, map[string]any{
				"body": "Please check the survey.", "target": "session:" + searchableSession, "delivery": "btw",
			}, "alice")
			if len(delivered.Deliveries) != 1 || delivered.Deliveries[0].State != "sent" {
				t.Fatalf("the targeted message's deliveries = %+v, want one sent attempt", delivered.Deliveries)
			}
			w.delivered = delivered.ID
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			reply := w.sendAsListenerSession(t, "reply to the message", "/api/v1/messages/"+w.delivered+"/reply",
				map[string]any{"attempt": 1, "body": "The impala reply: checked."}).id(t)
			return []searchableItem{{key: messageItem(reply), word: "impala"}}
		}},
		{name: "an issue message's edit", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			editIssueMessage(t, w.handler, w.message, "The jerboa message.", "alice")
			return []searchableItem{{key: messageItem(w.message), word: "jerboa", gone: "genet"}}
		}},
		{name: "an issue message's delete", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			deleteIssueMessage(t, w.handler, w.message, "alice")
			return []searchableItem{{key: messageItem(w.message), gone: "jerboa"}}
		}},
		{name: "a direct message, which writes no row", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			direct := w.send(t, "message the session", http.MethodPost, "/api/v1/agents/"+searchableSession+"/messages",
				map[string]any{"body": "The kiang message.", "delivery": "btw"}, "alice", http.StatusCreated).id(t)
			return []searchableItem{{key: messageItem(direct), word: "kiang", unsearched: true}}
		}},
		{name: "a broadcast's copy, which writes no row", write: func(t *testing.T, w *searchableWorld) []searchableItem {
			w.send(t, "broadcast to the session", http.MethodPost, "/api/v1/broadcasts", map[string]any{
				"body": "The loris broadcast.", "delivery": "btw", "session_ids": []string{searchableSession},
			}, "alice", http.StatusCreated)
			return []searchableItem{{word: "loris", anyItem: true}}
		}},

		// A hand write no event or mark tells the worker of, which the fill from nothing takes
		// (store.RefillSearchItems): the fixture writes an issue row by SQL, and then deletes it.
		{name: "a hand write (an issue row deleted by SQL)", refill: true, prepare: func(t *testing.T, w *searchableWorld) {
			seedExec(t, w.database, "write an issue by hand", `
				insert into issues (key, project_key, number, title, created_by, rank)
				values ('SRW-900', $1, 900, 'The mandrill issue', '{"kind":"user","id":"alice"}', '00000900')`, searchableProject)
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			seedExec(t, w.database, "delete the issue by hand", `delete from issues where key = 'SRW-900'`)
			return []searchableItem{{key: issueItem("SRW-900"), gone: "mandrill", deleted: true}}
		}},

		// Each searchable kind follows production admission. A refused move changes no row,
		// statistics or keyword mark. If a searchable kind is admitted later, its real forward
		// writer must leave a mark, and the worker must stop counting it.
		{name: "a change of visibility alone of an item's node (no event)", prepare: func(t *testing.T, w *searchableWorld) {
			visibility = seedFiveKinds(t, w.handler, w.database, searchableProject, w.issueB, "The numbat visibility fixture", false)
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			items := visibilityItems()
			admitted := graphstore.AuthorOnlyKinds()
			for index := range items {
				item := &items[index]
				if !w.counted(t, item.key) {
					t.Fatalf("the statistics count no %s %s before the visibility write", item.key.kind, item.key.id)
				}
				before := visibilityNode(t, w, item.key)
				if before.Visibility != graphstore.VisibilityProject {
					t.Fatalf("%s %s starts at %s, want project", before.Kind, before.ID, before.Visibility)
				}
				stats := readSearchTerms(t, w.database)
				mark := w.lastMark(t)
				node := before
				requested, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(node.MadeBy))
				if err != nil {
					t.Fatalf("request author-only visibility for %s %s: %v", node.Kind, node.ID, err)
				}
				node.Visibility = requested
				err = pgx.BeginFunc(t.Context(), w.database.Pool, func(tx pgx.Tx) error {
					return graphstore.Write(t.Context(), tx, []graphstore.Node{node}, nil)
				})
				if slices.Contains(admitted, node.Kind) {
					if err != nil {
						t.Fatalf("the admitted %s %s was refused author-only visibility: %v", node.Kind, node.ID, err)
					}
					if got := visibilityNode(t, w, item.key); got.Visibility != graphstore.VisibilityAuthor {
						t.Errorf("%s %s stayed at %s, want author", got.Kind, got.ID, got.Visibility)
					}
					item.marked, item.uncounted = true, true
				} else {
					var refused *graphstore.VisibilityNotAdmittedError
					if !errors.Is(err, graphstore.ErrVisibilityNotAdmitted) || !errors.As(err, &refused) || refused.Kind != node.Kind {
						t.Fatalf("%s %s answered %v, want typed VISIBILITY_NOT_ADMITTED naming %s", node.Kind, node.ID, err, node.Kind)
					}
					if got := visibilityNode(t, w, item.key); !reflect.DeepEqual(before, got) {
						t.Errorf("the refused visibility write changed %s %s: before %+v, after %+v", node.Kind, node.ID, before, got)
					}
					if marks := w.keywordMarksOf(t, mark, item.key); marks != 0 {
						t.Errorf("the refused visibility write left %d marks of %s %s, want none", marks, item.key.kind, item.key.id)
					}
				}
				after := readSearchTerms(t, w.database)
				if !maps.Equal(stats.terms, after.terms) || !maps.Equal(stats.totals, after.totals) || !maps.Equal(stats.counted, after.counted) {
					t.Errorf("the visibility write changed term statistics before the worker ran for %s %s", node.Kind, node.ID)
				}
			}
			return items
		}},
		// Seed historical author-only nodes, with explicit fixture marks consumed during
		// preparation. The write under test then uses only the real production writer to
		// restore project visibility. Its automatic marks must put every item back in the
		// statistics. Removing queueVisibilityMarks must fail this row.
		{name: "historical author-only items made project-visible (automatic marks)", prepare: func(t *testing.T, w *searchableWorld) {
			world := &hiddenStepsWorld{database: w.database}
			for _, item := range visibilityItems() {
				node := visibilityNode(t, w, item.key)
				world.writeVisibility(t, node.Kind, node.ID, graphstore.VisibilityAuthor, item.key.kind, item.key.id)
			}
		}, write: func(t *testing.T, w *searchableWorld) []searchableItem {
			items := visibilityItems()
			for index := range items {
				item := &items[index]
				if w.counted(t, item.key) {
					t.Fatalf("the statistics still count historical author-only %s %s before its restoration", item.key.kind, item.key.id)
				}
				node := visibilityNode(t, w, item.key)
				if node.Visibility != graphstore.VisibilityAuthor {
					t.Fatalf("%s %s starts at %s, want historical author-only", node.Kind, node.ID, node.Visibility)
				}
				node.Visibility = graphstore.VisibilityProject
				if err := pgx.BeginFunc(t.Context(), w.database.Pool, func(tx pgx.Tx) error {
					return graphstore.Write(t.Context(), tx, []graphstore.Node{node}, nil)
				}); err != nil {
					t.Fatalf("restore %s %s to project visibility: %v", node.Kind, node.ID, err)
				}
				if w.counted(t, item.key) {
					t.Errorf("the production visibility write counted %s %s before the worker ran", item.key.kind, item.key.id)
				}
				item.marked, item.recounted = true, true
			}
			return items
		}},
	}
}

// runSearchableWrites runs each row on a world of its own test's, in order: its preparation, taken
// into the table with everything before it, then its write through its real path with the
// settlements it leaves, then the worker's batches to the horizon (or the fill from nothing, for a
// hand write). Before the write and before the batches it reads the whole search table (taken and
// held), and before the batches, which take and delete every `keyword` mark, the marks the write
// left of each item it wrote (marks); once the batches have run it hands the row to check. A row
// that fails ends the run, since the rows after it stand on what it wrote.
func runSearchableWrites(t *testing.T, check func(t *testing.T, w *searchableWorld, row searchableWrite, items []searchableItem, taken, held map[searchItemKey]searchItemState, marks map[searchItemKey]int)) {
	t.Helper()
	w := newSearchableWorld(t)
	everything := `where true`
	for _, row := range searchableWrites() {
		passed := t.Run(row.name, func(t *testing.T) {
			if row.prepare != nil {
				row.prepare(t, w)
				if !row.keepUnsettled {
					w.settle(t)
				}
				w.index(t, row.refill)
			}
			taken := storedSearchItems(t, w.database, everything)
			mark := w.lastMark(t)
			items := row.write(t, w)
			w.settle(t)
			held := storedSearchItems(t, w.database, everything)
			marks := map[searchItemKey]int{}
			for _, item := range items {
				if !item.anyItem {
					marks[item.key] = w.keywordMarksOf(t, mark, item.key)
				}
			}
			w.index(t, row.refill)
			check(t, w, row, items, taken, held, marks)
		})
		if !passed {
			return
		}
	}
}

// TestEveryWriteOfASearchableKindReachesTheSearchTable makes every write of an issue, a document,
// a comment, an ask and a message through its real path - its route, or the store's or the
// service's function for a write no route makes - on a database whose six search_items_queue
// triggers are dropped, so the event log and the `keyword` marks alone carry each write to the
// search table's worker (store.SearchItemsIndex), as once the contract step drops them. No worker
// runs while a write is made. For each write:
//
//   - a write that appends no event naming its item leaves the item's `keyword` mark, as
//     MarkSearchItem writes it: source keyword, the item's kind in kind and its id in key, and
//     items, title, spec_version and version_id null;
//   - search_items is as it was before the write, whatever the write and the settlements it left
//     wrote: no write touches the table;
//   - once the worker's batches have run to the horizon (store.IndexToHorizon; for a hand write
//     the fill from nothing, store.RefillSearchItems), each item's row is the one the live tables
//     give it (searchtest.ExpectedItemsQuery), a word only the write's new content holds matches
//     the row, a word the write took out no longer does, an item search does not read (a direct
//     message, a broadcast's copy) has no row, and no `keyword` mark is left.
//
// The match reads the item's search_items vector with websearch_to_tsquery, as present search
// does. Each searchable kind must obey current author-only admission. A refused move changes
// no node, mark or statistics. An admitted move must mark the item automatically.
// A separate row restores seeded historical author-only nodes through the production writer:
// their automatic marks must make the worker count them again.
//
// Negative controls: removing the decided-wording restore's mark (store.QueueSearchItemMarks
// in docs' restoreWordings) must fail its boot row. Removing queueVisibilityMarks must fail the
// historical restoration row for missing marks and items not recounted.
func TestEveryWriteOfASearchableKindReachesTheSearchTable(t *testing.T) {
	t.Parallel()
	runSearchableWrites(t, func(t *testing.T, w *searchableWorld, row searchableWrite, items []searchableItem, taken, held map[searchItemKey]searchItemState, marks map[searchItemKey]int) {
		if !maps.Equal(taken, held) {
			var moved []string
			for _, key := range slices.SortedFunc(maps.Keys(held), compareSearchItemKeys) {
				if before, was := taken[key]; !was || before != held[key] {
					moved = append(moved, key.kind+" "+key.id)
				}
			}
			for _, key := range slices.SortedFunc(maps.Keys(taken), compareSearchItemKeys) {
				if _, still := held[key]; !still {
					moved = append(moved, key.kind+" "+key.id+" (deleted)")
				}
			}
			t.Errorf("the write changed search_items with no worker running: %s", strings.Join(moved, ", "))
		}
		var countedAfter []bool
		markOrRecount := false
		for index, item := range items {
			if item.anyItem {
				if rows := w.answeredByAny(t, item.word); rows != 0 {
					t.Errorf("%d rows of search_items answer %q, which only a message no search reads holds", rows, item.word)
				}
				continue
			}
			where := `where kind = $1 and id = $2`
			stored, isStored := storedSearchItems(t, w.database, where, item.key.kind, item.key.id)[item.key]
			live, isLive := expectedSearchItems(t, w.database, where, item.key.kind, item.key.id)[item.key]
			if _, wasHeld := taken[item.key]; item.deleted && !wasHeld {
				t.Errorf("search_items held no row of %s %s before its deletion, so the row proves nothing", item.key.kind, item.key.id)
			}
			switch {
			case (item.unsearched || item.deleted) && (isStored || isLive):
				t.Errorf("%s %s has a row of search_items (%v) or one the live tables give it (%v), want neither", item.key.kind, item.key.id, isStored, isLive)
			case isStored != isLive:
				t.Errorf("%s %s: search_items holds a row %v, the live tables give one %v", item.key.kind, item.key.id, isStored, isLive)
			case stored != live:
				t.Errorf("%s %s's row of search_items is %+v, the live tables give %+v", item.key.kind, item.key.id, stored, live)
			}
			switch {
			case item.unsearched:
				if rows := w.answeredByAny(t, item.word); rows != 0 {
					t.Errorf("%d rows of search_items answer %q, which only %s %s holds", rows, item.word, item.key.kind, item.key.id)
				}
			case item.word != "" && !w.answers(t, item.key, item.word):
				t.Errorf("a search for %q, which only the write's new content holds, does not answer %s %s", item.word, item.key.kind, item.key.id)
			}
			if item.gone != "" && w.answers(t, item.key, item.gone) {
				t.Errorf("a search for %q, which the write took out, still answers %s %s", item.gone, item.key.kind, item.key.id)
			}
			if item.named != "" && !strings.Contains(stored.name, item.named) {
				t.Errorf("%s %s's row is named %q, want the new name's %q", item.key.kind, item.key.id, stored.name, item.named)
			}
			if item.uncounted && w.counted(t, item.key) {
				t.Errorf("the statistics still count %s %s once the worker took the write that reserved it for its author", item.key.kind, item.key.id)
			}
			markOrRecount = markOrRecount || item.marked || item.recounted
			if item.recounted {
				if countedAfter == nil {
					countedAfter = make([]bool, len(items))
				}
				countedAfter[index] = w.counted(t, item.key)
			}
		}
		if keyword, _ := keywordMarks(t, w.database); keyword != 0 {
			t.Errorf("%d keyword marks are left once the worker's batches ran to the horizon, want none", keyword)
		}
		if !markOrRecount {
			return
		}
		// All database observations are complete before this assertion-only leaf starts.
		t.Run("keyword_marks_and_recount", func(t *testing.T) {
			for index, item := range items {
				if item.anyItem {
					continue
				}
				if item.marked {
					if marks[item.key] == 0 {
						t.Errorf("the write of %s %s appends no event of it and left no keyword mark of it", item.key.kind, item.key.id)
					}
				}
				if item.recounted && !countedAfter[index] {
					t.Errorf("the statistics count no %s %s once the worker took its restoration to project visibility", item.key.kind, item.key.id)
				}
			}
		})
	})
}

// TestTheSearchTableTermsEqualARebuildAfterEveryWrite runs the writes of
// TestEveryWriteOfASearchableKindReachesTheSearchTable, on a world of its own, and after each row
// holds the term statistics the worker's deltas left (search_items_terms, search_items_term_totals
// and each item's row of search_items_counted) to what store.RebuildSearchItemsTerms makes of the
// table for every project (requireTermsEqualTheirRebuild). A delta that a write moved wrong, a
// mark the worker counted twice or an author-only item it counted fails the row it happens in.
//
// Negative control: the count's subtraction of what was counted taken out of
// countSearchItemsQuery (an edit's delta adding the new lexemes without taking the old ones away)
// fails the first row that rewrites a text; seen failing so.
func TestTheSearchTableTermsEqualARebuildAfterEveryWrite(t *testing.T) {
	t.Parallel()
	runSearchableWrites(t, func(t *testing.T, w *searchableWorld, row searchableWrite, _ []searchableItem, _, _ map[searchItemKey]searchItemState, _ map[searchItemKey]int) {
		requireTermsEqualTheirRebuild(t, w.database, "after "+row.name)
	})
}

// compareSearchItemKeys orders search_items' keys by kind and then id.
func compareSearchItemKeys(a, b searchItemKey) int {
	if c := strings.Compare(a.kind, b.kind); c != 0 {
		return c
	}
	return strings.Compare(a.id, b.id)
}

// waitForLiveTextHolding waits until the document's live text holds word.
func waitForLiveTextHolding(t *testing.T, documentService *docs.Service, artifactID, word string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("document %s's live text to hold %q", artifactID, word), func() (string, bool) {
		text, err := documentService.Text(context.Background(), artifactID)
		if err != nil {
			t.Fatalf("read document %s's live text: %v", artifactID, err)
		}
		return text, strings.Contains(text, word)
	})
}
