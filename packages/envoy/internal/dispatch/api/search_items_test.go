package api

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// searchItemsAuthor writes every item below and is the person a visibility row reserves an item's
// node for; searchItemsReader is anybody else.
var (
	searchItemsAuthor = model.Actor{Kind: "user", ID: "alice"}
	searchItemsReader = model.Actor{Kind: "user", ID: "bob"}
)

// searchItemsAuthorJSON is searchItemsAuthor as an item's author column holds it.
const searchItemsAuthorJSON = `{"kind":"user","id":"alice"}`

// searchItemsStatement is one statement of a write, run in the write's transaction.
type searchItemsStatement struct {
	sql  string
	args []any
}

func searchItemsSQL(sql string, args ...any) searchItemsStatement {
	return searchItemsStatement{sql: sql, args: args}
}

// searchItemsRun runs statements, in order, in tx.
func searchItemsRun(ctx context.Context, tx pgx.Tx, statements []searchItemsStatement) error {
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(strings.Fields(statement.sql), " "), err)
		}
	}
	return nil
}

// searchItemsCommit runs statements as one transaction of their own, as a person's write is.
func searchItemsCommit(t *testing.T, database *store.Store, what string, statements []searchItemsStatement) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		return searchItemsRun(context.Background(), tx, statements)
	}); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// seedSearchItemsParent stores the project every item below belongs to and SRCH-1, the issue the
// comments, asks and messages are written on. Neither is an item a row below writes.
func seedSearchItemsParent(t *testing.T, database *store.Store) {
	t.Helper()
	searchItemsCommit(t, database, "seed the project and the posts' issue", []searchItemsStatement{
		searchItemsSQL(`insert into projects (key, name, default_assignee) values ('SRCH', 'Search', 'alice@d.example')`),
		insertSearchIssue("SRCH-1", 1, "The posts' issue"),
	})
}

// The writes of each kind, each the statements an item's write sends.

func insertSearchIssue(key string, number int, title string) searchItemsStatement {
	return searchItemsSQL(`
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'SRCH', $2, $3, $4, $5)`, key, number, title, searchItemsAuthorJSON, fmt.Sprintf("%08d", number))
}

// insertSearchDocument stores a document of the project with one version holding markdown: the
// issue's primary document where issueKey is not empty, a project document otherwise.
func insertSearchDocument(id, issueKey, slug, name, markdown string) []searchItemsStatement {
	var issue *string
	if issueKey != "" {
		issue = &issueKey
	}
	return []searchItemsStatement{
		searchItemsSQL(`
			insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1, $2, 'SRCH', $3, $4, 'doc', $2::text is not null, $5)`, id, issue, slug, name, searchItemsAuthorJSON),
		insertSearchVersion(id, 1, markdown),
	}
}

func insertSearchVersion(artifact string, number int, markdown string) searchItemsStatement {
	return searchItemsSQL(`insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')`,
		artifact, number, markdown)
}

// deleteSearchDocument removes a document as the removal route does (api/artifact_removal.go): its
// versions and its document_search row, then the artifact.
func deleteSearchDocument(id string) []searchItemsStatement {
	return []searchItemsStatement{
		searchItemsSQL(`delete from artifact_versions where artifact_id = $1`, id),
		searchItemsSQL(`delete from document_search where artifact_id = $1`, id),
		searchItemsSQL(`delete from artifacts where id = $1`, id),
	}
}

func insertSearchComment(id, body string) searchItemsStatement {
	return searchItemsSQL(`insert into comments (id, issue_key, author, body) values ($1, 'SRCH-1', $2, $3)`,
		id, searchItemsAuthorJSON, body)
}

func insertSearchAsk(id, question string) searchItemsStatement {
	return searchItemsSQL(`insert into asks (id, issue_key, author, question) values ($1, 'SRCH-1', $2, $3)`,
		id, searchItemsAuthorJSON, question)
}

// settleSearchAsk answers the ask through the one row write asks.Settle sends, which names state,
// answer and resolution.
func settleSearchAsk(id, text string) searchItemsStatement {
	return searchItemsSQL(`update asks set state = 'answered', answer = $2::jsonb, resolution = null where id = $1::uuid`,
		id, fmt.Sprintf(`{"user":"alice","selected":[],"text":%q,"at":"2026-12-01T00:00:00Z"}`, text))
}

func insertSearchMessage(id, body string) searchItemsStatement {
	return searchItemsSQL(`insert into messages (id, issue_key, author, body) values ($1, 'SRCH-1', $2, $3)`,
		id, searchItemsAuthorJSON, body)
}

// searchItemState is the columns of an item's row a reader of the table compares: the node it
// names, its name, its text and its vector.
type searchItemState struct {
	nodeKind, nodeID, name, text, search string
}

// searchItemKey is an item as search_items keys it.
type searchItemKey struct{ kind, id string }

// expectedSearchItems is the row every searchable item should have, by its key, its name made as
// the design makes it: read from the live tables apart from the store's own read
// (searchtest.ExpectedItemsQuery).
func expectedSearchItems(t *testing.T, database *store.Store, where string, args ...any) map[searchItemKey]searchItemState {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select kind, id, node_kind, node_id, first, second, text, search from (`+searchtest.ExpectedItemsQuery+`) e `+where, args...)
	if err != nil {
		t.Fatalf("read the items the design expects: %v", err)
	}
	defer rows.Close()
	expected := map[searchItemKey]searchItemState{}
	for rows.Next() {
		var key searchItemKey
		var first, second string
		var state searchItemState
		if err := rows.Scan(&key.kind, &key.id, &state.nodeKind, &state.nodeID, &first, &second, &state.text, &state.search); err != nil {
			t.Fatalf("read an item the design expects: %v", err)
		}
		switch key.kind {
		case "issue":
			state.name = store.SearchNameOfIssue(first, second)
		case "document":
			state.name = store.SearchNameOfDocument(first, second)
		}
		expected[key] = state
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the items the design expects: %v", err)
	}
	return expected
}

// storedSearchItems is every row search_items holds, by its key, that where admits.
func storedSearchItems(t *testing.T, database *store.Store, where string, args ...any) map[searchItemKey]searchItemState {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select kind, id, node_kind, node_id, name, text, search::text from search_items `+where, args...)
	if err != nil {
		t.Fatalf("read search_items: %v", err)
	}
	defer rows.Close()
	stored := map[searchItemKey]searchItemState{}
	for rows.Next() {
		var key searchItemKey
		var state searchItemState
		if err := rows.Scan(&key.kind, &key.id, &state.nodeKind, &state.nodeID, &state.name, &state.text, &state.search); err != nil {
			t.Fatalf("read a row of search_items: %v", err)
		}
		stored[key] = state
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read search_items: %v", err)
	}
	return stored
}

// awaitSearchItem waits until the table's row of the item, or its having none, is what the live
// tables give it, and answers that row.
func awaitSearchItem(t *testing.T, database *store.Store, key searchItemKey) (searchItemState, bool) {
	t.Helper()
	const where = `where kind = $1 and id = $2`
	type reading struct {
		stored, live searchItemState
		held, wanted bool
	}
	read := testwait.Until(t, fmt.Sprintf("search_items' row of %s %s, or its having none, to be what the live tables give it", key.kind, key.id),
		func() (reading, bool) {
			live, wanted := expectedSearchItems(t, database, where, key.kind, key.id)[key]
			stored, held := storedSearchItems(t, database, where, key.kind, key.id)[key]
			return reading{stored: stored, live: live, held: held, wanted: wanted}, wanted == held && stored == live
		})
	return read.stored, read.held
}

// searchItemVisibleTo answers whether a read that joins the item's row to the node it names, as
// today's arm joins its item's node (refs.VisibleEnd), answers the row to who.
func searchItemVisibleTo(t *testing.T, database *store.Store, key searchItemKey, who model.Actor) bool {
	t.Helper()
	var visible bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from search_items s where s.kind = $1 and s.id = $2 and `+
		refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, "$3")+`)`,
		key.kind, key.id, refs.VisibilityArg(who)).Scan(&visible); err != nil {
		t.Fatalf("read %s %s through its node as %s: %v", key.kind, key.id, who.ID, err)
	}
	return visible
}

// reserveSearchItemNode seeds the node of kind and id reserved for searchItemsAuthor straight into
// the store, as the rows a write that asked for `author` would store
// (graphseedtest.SeedAuthorOnly), since the store's writers take no node reserved for its author
// of the kinds a search row names (graphstore.ErrVisibilityNotAdmitted), as
// refs/author_private_reads_test.go's reserveForAuthor does.
func reserveSearchItemNode(ctx context.Context, tx pgx.Tx, kind, id string) error {
	return graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
		Kind: kind, ID: id, Supertag: kind, State: graphstore.StateLive,
		MadeAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), MadeBy: searchItemsAuthor, SourceEvent: graphstore.NoEvent,
	})
}

// searchItemsWrite is one write of the tests below as a route makes it: its statements, a write
// through the store's own writer (also), the events it appends, and, for a write that appends no
// event, the items it marks for the worker (store.MarkSearchItem), all in one transaction.
type searchItemsWrite struct {
	statements []searchItemsStatement
	also       func(ctx context.Context, tx pgx.Tx) error
	events     []model.Event
	marks      []searchItemKey
}

// searchItemsProjectEvent is an event of the project SRCH of type typ with payload: every event
// of the write test is the project's, so the hand deletes of its issues and documents, which no
// route makes and whose events no route appends, are refused by no event's foreign key. The
// worker reads an event's items from its payload alone (store's searchItemsEventRules).
func searchItemsProjectEvent(typ string, payload map[string]any) model.Event {
	project := "SRCH"
	return model.Event{ProjectKey: &project, Type: typ, Actor: searchItemsAuthor, Payload: payload}
}

// searchItemsAskOpened is the project's ask.opened of ask id on SRCH-1, whose payload the broker
// takes only as the typed payload the ask routes append (model.AskEventPayload).
func searchItemsAskOpened(id string) model.Event {
	issue := "SRCH-1"
	e := searchItemsProjectEvent("ask.opened", nil)
	e.Payload = model.AskEventPayload{Ask: model.Ask{ID: id, IssueKey: &issue}}
	return e
}

// apply makes the write in tx, appending its events through broker.
func (write searchItemsWrite) apply(ctx context.Context, tx pgx.Tx, broker *events.Broker) error {
	if err := searchItemsRun(ctx, tx, write.statements); err != nil {
		return err
	}
	if write.also != nil {
		if err := write.also(ctx, tx); err != nil {
			return err
		}
	}
	for _, e := range write.events {
		if _, err := broker.Append(ctx, tx, e); err != nil {
			return fmt.Errorf("append %s: %w", e.Type, err)
		}
	}
	for _, key := range write.marks {
		if err := store.MarkSearchItem(ctx, tx, key.kind, key.id); err != nil {
			return err
		}
	}
	return nil
}

// commitSearchItemsWrite makes write as one transaction of its own, as a person's write is.
func commitSearchItemsWrite(t *testing.T, database *store.Store, broker *events.Broker, what string, write searchItemsWrite) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		return write.apply(context.Background(), tx, broker)
	}); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// searchItemsLeft is what a write left the worker: the events it appended, and its `keyword`
// marks of the item.
type searchItemsLeft struct{ events, marks int64 }

// writeBesideALockedTable makes a write while another transaction holds search_items in access
// exclusive mode, which every statement that touches the table waits behind, and the writer gives
// up a wait on any lock after 2 s: so a write returns only if nothing in it, no trigger included,
// touches the table. It answers what the write left the worker of key, counted while the lock
// still holds: a worker batch that took it waits on the table too, so it has committed nothing.
func writeBesideALockedTable(t *testing.T, database *store.Store, broker *events.Broker, key searchItemKey, write searchItemsWrite) searchItemsLeft {
	t.Helper()
	ctx := context.Background()
	var lastEvent, lastMark int64
	if err := database.Pool.QueryRow(ctx, `select coalesce((select max(id) from events), 0), coalesce((select max(id) from search_upkeep_marks), 0)`).
		Scan(&lastEvent, &lastMark); err != nil {
		t.Fatalf("read the last event and mark: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds search_items: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `lock table search_items in access exclusive mode`); err != nil {
		t.Fatalf("lock search_items: %v", err)
	}
	writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pgx.BeginFunc(writeCtx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(writeCtx, `set local lock_timeout = '2s'`); err != nil {
			return err
		}
		return write.apply(writeCtx, tx, broker)
	}); err != nil {
		t.Fatalf("the write of %s %s failed while another transaction held search_items, so it waits on the table "+
			"inside the person's transaction: %v", key.kind, key.id, err)
	}
	var left searchItemsLeft
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from events e where e.id > $1),
		       (select count(*) from search_upkeep_marks m
		         where m.id > $2 and m.source = 'keyword' and m.kind = $3 and m.key = $4)`,
		lastEvent, lastMark, key.kind, key.id).Scan(&left.events, &left.marks); err != nil {
		t.Fatalf("count what the write left of %s %s: %v", key.kind, key.id, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let search_items go: %v", err)
	}
	return left
}

// startSearchItemsWorker runs the worker as the boot runs it (RunSearchItemsIndex), woken by a
// listener hub's wake on EventsChannel, as the server's is, and on the wall clock, until the test
// ends.
func startSearchItemsWorker(t *testing.T, database *store.Store) *indexWorker {
	t.Helper()
	wake := listenForEvents(t, database)
	return startIndexWorker(t, database, func(config *SearchItemsIndexConfig) { config.Events = wake })
}

// Every write of a searched item stays off search_items, and the worker brings the table to it
// from the event log and the `keyword` marks alone: the six triggers that fill
// search_items_queue are dropped from the test's database, as the contract step will drop them,
// and each write appends the events its route appends, or, where no event says what it changed
// (a hand delete of an issue or of an ask, and a change of who may see an item), marks the item.
// For each of the five kinds: an insert, a change of its text or name, a deletion, and a change of
// who may see it.
//
// Each write runs while another transaction holds the table in access exclusive mode, under a
// 2 s lock_timeout, so a write that touched the table would fail rather than return; each leaves
// an event naming its item or a mark of it, and the visibility write a mark alone. Then, with the
// real worker loop running, each insert, change and deletion reaches the table as the design
// gives the row, read from the live tables apart from the store's own read
// (searchtest.ExpectedItemsQuery). After the change of who may see an item its row is as it was,
// it names the item's node, and a read that joins it to that node through refs.VisibleEnd answers
// it to its author alone.
//
// Last, the latency the worker is held to: 210 writes one after another, cycling through the
// five kinds and through an insert, a change of text and a deletion of each item, each timed
// from its commit to the moment a read of the table every 10 ms shows it. The 95th percentile,
// nearest rank, is at most 2 s.
//
// Negative controls: a kind's events left out of searchItemsEventRules (comment.created) fails
// that kind's rows, with a row that never comes; a node the row does not name (a document row
// naming its uuid) fails the visibility row; and a worker whose tick is 5 s fails the latency of
// the writes a mark carries. Each seen failing so.
func TestSearchTableFollowsWritesOffTheWritePath(t *testing.T) {
	// Not parallel: the latency below is the two seconds at p95 the worker is held to, and a parallel test's load would be in it.
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	dropSearchItemsQueueTriggers(t, database)
	broker := events.NewBroker()
	startSearchItemsWorker(t, database)

	issue := searchItemKey{"issue", "SRCH-2"}
	spec := uuid.NewString()
	document := searchItemKey{"document", uuid.NewString()}
	comment := searchItemKey{"comment", uuid.NewString()}
	ask := searchItemKey{"ask", uuid.NewString()}
	message := searchItemKey{"message", uuid.NewString()}
	statements := func(statements ...searchItemsStatement) []searchItemsStatement { return statements }
	byID := func(typ, id string) model.Event { return searchItemsProjectEvent(typ, map[string]any{"id": id}) }
	byArtifact := func(typ, id string) model.Event {
		return searchItemsProjectEvent(typ, map[string]any{"artifact": map[string]any{"id": id}})
	}
	onIssue := func(typ, id string) model.Event {
		return searchItemsProjectEvent(typ, map[string]any{"id": id, "issue_key": "SRCH-1"})
	}

	// Each item's writes in the order they are made, a kind's rows one after another. A row with
	// no write is the change of who may see the item; holds is a word its text holds after the
	// write, and name its name where the write changed it.
	rows := []struct {
		key          searchItemKey
		write, holds string
		name         string
		apply        searchItemsWrite
	}{
		{key: issue, write: "insert", holds: "zephyr", apply: searchItemsWrite{
			statements: append(statements(insertSearchIssue(issue.id, 2, "Issue zephyr")),
				insertSearchDocument(spec, issue.id, "spec", "spec.md", "The first spec.")...),
			events: []model.Event{searchItemsProjectEvent("issue.created", map[string]any{"key": issue.id, "primary_artifact_id": spec})},
		}},
		{key: issue, write: "title", holds: "quokka", name: "srch 2 issue quokka", apply: searchItemsWrite{
			statements: statements(searchItemsSQL(`update issues set title = 'Issue quokka' where key = $1`, issue.id)),
			events:     []model.Event{searchItemsProjectEvent("issue.updated", map[string]any{"key": issue.id})},
		}},
		{key: issue, write: "spec version", holds: "narwhal", apply: searchItemsWrite{
			statements: statements(insertSearchVersion(spec, 2, "The spec now names the narwhal.")),
			events:     []model.Event{searchItemsProjectEvent("artifact.version", map[string]any{"artifact_id": spec})},
		}},
		{key: issue, write: "visibility"},
		{key: issue, write: "delete", apply: searchItemsWrite{
			statements: append(deleteSearchDocument(spec), searchItemsSQL(`delete from issues where key = $1`, issue.id)),
			marks:      []searchItemKey{issue, {"document", spec}},
		}},

		{key: document, write: "insert", holds: "walrus", apply: searchItemsWrite{
			statements: insertSearchDocument(document.id, "", "design-notes-md", "design-notes.md", "Notes on the walrus."),
			events:     []model.Event{byArtifact("artifact.created", document.id)},
		}},
		{key: document, write: "rename", holds: "Infra_Controller", name: "infra controller", apply: searchItemsWrite{
			statements: statements(searchItemsSQL(`update artifacts set name = 'Infra_Controller.md', slug = 'infra-controller-md' where id = $1`, document.id)),
			events:     []model.Event{byArtifact("artifact.renamed", document.id)},
		}},
		{key: document, write: "version", holds: "axolotl", apply: searchItemsWrite{
			statements: statements(insertSearchVersion(document.id, 2, "The second version names the axolotl.")),
			events:     []model.Event{searchItemsProjectEvent("artifact.version", map[string]any{"artifact_id": document.id})},
		}},
		{key: document, write: "visibility"},
		{key: document, write: "delete", apply: searchItemsWrite{
			statements: deleteSearchDocument(document.id),
			events:     []model.Event{byArtifact("artifact.removed", document.id)},
		}},

		{key: comment, write: "insert", holds: "pangolin", apply: searchItemsWrite{
			statements: statements(insertSearchComment(comment.id, "A comment about the pangolin.")),
			events:     []model.Event{byID("comment.created", comment.id)},
		}},
		{key: comment, write: "body", holds: "okapi", apply: searchItemsWrite{
			statements: statements(searchItemsSQL(`update comments set body = 'The okapi, edited.', edited_at = now() where id = $1`, comment.id)),
			events:     []model.Event{byID("comment.edited", comment.id)},
		}},
		{key: comment, write: "visibility"},
		{key: comment, write: "delete", apply: searchItemsWrite{
			statements: statements(searchItemsSQL(`delete from comments where id = $1`, comment.id)),
			events:     []model.Event{byID("comment.deleted", comment.id)},
		}},

		{key: ask, write: "insert", holds: "tapir", apply: searchItemsWrite{
			statements: statements(insertSearchAsk(ask.id, "Which index holds the tapir?")),
			events:     []model.Event{searchItemsAskOpened(ask.id)},
		}},
		{key: ask, write: "answer", holds: "capybara", apply: searchItemsWrite{
			statements: statements(settleSearchAsk(ask.id, "The capybara's index.")),
			events:     []model.Event{byID("ask.answered", ask.id)},
		}},
		{key: ask, write: "visibility"},
		{key: ask, write: "delete", apply: searchItemsWrite{
			statements: statements(searchItemsSQL(`delete from asks where id = $1`, ask.id)),
			marks:      []searchItemKey{ask},
		}},

		{key: message, write: "insert", holds: "wombat", apply: searchItemsWrite{
			statements: statements(insertSearchMessage(message.id, "A message about the wombat.")),
			events:     []model.Event{onIssue("message.created", message.id)},
		}},
		{key: message, write: "body", holds: "gecko", apply: searchItemsWrite{
			statements: statements(searchItemsSQL(`update messages set body = 'The gecko, edited.', edited_at = now() where id = $1`, message.id)),
			events:     []model.Event{onIssue("message.edited", message.id)},
		}},
		{key: message, write: "visibility"},
		{key: message, write: "delete", apply: searchItemsWrite{
			statements: statements(searchItemsSQL(`delete from messages where id = $1`, message.id)),
			events:     []model.Event{onIssue("message.deleted", message.id)},
		}},
	}
	failed := map[string]bool{}
	for _, row := range rows {
		if failed[row.key.kind] {
			continue
		}
		passed := t.Run(row.key.kind+" "+row.write, func(t *testing.T) {
			if row.write == "visibility" {
				followVisibilityOffTheTable(t, database, broker, row.key)
				return
			}
			if left := writeBesideALockedTable(t, database, broker, row.key, row.apply); left.events+left.marks == 0 {
				t.Errorf("the write left no event and no mark naming %s %s, so no worker batch would write it", row.key.kind, row.key.id)
			}
			state, held := awaitSearchItem(t, database, row.key)
			switch {
			case row.write == "delete":
				if held {
					t.Errorf("search_items still holds %s %s after its deletion", row.key.kind, row.key.id)
				}
			case !held:
				t.Errorf("search_items holds no row for %s %s after its %s", row.key.kind, row.key.id, row.write)
			case !strings.Contains(state.text, row.holds):
				t.Errorf("%s %s's text after its %s is %q, which does not hold %q", row.key.kind, row.key.id, row.write, state.text, row.holds)
			case row.name != "" && state.name != row.name:
				t.Errorf("%s %s's name after its %s is %q, want %q", row.key.kind, row.key.id, row.write, state.name, row.name)
			}
		})
		if !passed {
			failed[row.key.kind] = true
		}
	}

	followWritesWithinTheLatency(t, database, broker)
}

// followVisibilityOffTheTable reserves the item's node for its author and holds the table to
// it: the write appends no event and leaves one `keyword` mark of the item, which the worker takes,
// and then the row is as it was, and the read through the node it names answers the row to the
// author alone.
func followVisibilityOffTheTable(t *testing.T, database *store.Store, broker *events.Broker, key searchItemKey) {
	t.Helper()
	before, held := awaitSearchItem(t, database, key)
	if !held {
		t.Fatalf("search_items holds no row for %s %s to read through its node", key.kind, key.id)
	}
	if !searchItemVisibleTo(t, database, key, searchItemsReader) {
		t.Fatalf("%s %s's row is hidden from %s before its node is reserved, so the reads below prove nothing", key.kind, key.id, searchItemsReader.ID)
	}
	left := writeBesideALockedTable(t, database, broker, key, searchItemsWrite{
		also: func(ctx context.Context, tx pgx.Tx) error {
			return reserveSearchItemNode(ctx, tx, before.nodeKind, before.nodeID)
		},
		marks: []searchItemKey{key},
	})
	if left.events != 0 || left.marks != 1 {
		t.Errorf("marking %s %s for a change of who may see it left %d events and %d marks; want one mark and no event", key.kind, key.id, left.events, left.marks)
	}
	testwait.Until(t, fmt.Sprintf("the worker to take the mark of %s %s", key.kind, key.id), func() (int64, bool) {
		var marks int64
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from search_upkeep_marks where source = 'keyword' and kind = $1 and key = $2`, key.kind, key.id).Scan(&marks); err != nil {
			t.Fatalf("count the marks of %s %s: %v", key.kind, key.id, err)
		}
		return marks, marks == 0
	})
	after, held := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]
	if !held || after != before {
		t.Errorf("%s %s's row after its node was reserved is %v (a row: %v), want it as it was: %v", key.kind, key.id, after, held, before)
	}
	if !searchItemVisibleTo(t, database, key, searchItemsAuthor) {
		t.Errorf("a read through %s %s's node does not answer its row to its author", key.kind, key.id)
	}
	if searchItemVisibleTo(t, database, key, searchItemsReader) {
		t.Errorf("a read through %s %s's node answers its row to %s, whom the node is reserved from: the row names %s %s",
			key.kind, key.id, searchItemsReader.ID, after.nodeKind, after.nodeID)
	}
}

// searchItemsLatencyItem is one item of the latency run: the kind and id it is keyed by, and
// the writes of its insert, its change of text and its deletion, the first two each leaving a
// word of its own in its text.
type searchItemsLatencyItem struct {
	key                      searchItemKey
	inserted, changed        string
	insert, change, deletion searchItemsWrite
}

// searchItemsLatencyItems is n items, the five kinds in turn, each write with the events its
// route appends, or the mark of the hand delete no event says.
func searchItemsLatencyItems(n int) []searchItemsLatencyItem {
	items := make([]searchItemsLatencyItem, 0, n)
	one := func(statement searchItemsStatement, e model.Event) searchItemsWrite {
		return searchItemsWrite{statements: []searchItemsStatement{statement}, events: []model.Event{e}}
	}
	for i := range n {
		item := searchItemsLatencyItem{inserted: fmt.Sprintf("inserted%03d", i), changed: fmt.Sprintf("changed%03d", i)}
		switch i % 5 {
		case 0:
			number := 100 + i
			item.key = searchItemKey{"issue", fmt.Sprintf("SRCH-%d", number)}
			byKey := searchItemsProjectEvent
			item.insert = one(insertSearchIssue(item.key.id, number, "Issue "+item.inserted), byKey("issue.created", map[string]any{"key": item.key.id}))
			item.change = one(searchItemsSQL(`update issues set title = $2 where key = $1`, item.key.id, "Issue "+item.changed),
				byKey("issue.updated", map[string]any{"key": item.key.id}))
			item.deletion = searchItemsWrite{statements: []searchItemsStatement{searchItemsSQL(`delete from issues where key = $1`, item.key.id)},
				marks: []searchItemKey{item.key}}
		case 1:
			item.key = searchItemKey{"document", uuid.NewString()}
			slug := fmt.Sprintf("latency-%03d", i)
			artifact := map[string]any{"artifact": map[string]any{"id": item.key.id}}
			item.insert = searchItemsWrite{statements: insertSearchDocument(item.key.id, "", slug, slug+".md", "Notes, "+item.inserted+"."),
				events: []model.Event{searchItemsProjectEvent("artifact.created", artifact)}}
			item.change = one(insertSearchVersion(item.key.id, 2, "Notes, "+item.changed+"."),
				searchItemsProjectEvent("artifact.version", map[string]any{"artifact_id": item.key.id}))
			item.deletion = searchItemsWrite{statements: deleteSearchDocument(item.key.id),
				events: []model.Event{searchItemsProjectEvent("artifact.removed", artifact)}}
		case 2:
			item.key = searchItemKey{"comment", uuid.NewString()}
			byID := map[string]any{"id": item.key.id}
			item.insert = one(insertSearchComment(item.key.id, "A comment, "+item.inserted+"."), searchItemsProjectEvent("comment.created", byID))
			item.change = one(searchItemsSQL(`update comments set body = $2, edited_at = now() where id = $1`, item.key.id, "A comment, "+item.changed+"."),
				searchItemsProjectEvent("comment.edited", byID))
			item.deletion = one(searchItemsSQL(`delete from comments where id = $1`, item.key.id), searchItemsProjectEvent("comment.deleted", byID))
		case 3:
			item.key = searchItemKey{"ask", uuid.NewString()}
			byID := map[string]any{"id": item.key.id}
			item.insert = one(insertSearchAsk(item.key.id, "An ask, "+item.inserted+"?"), searchItemsAskOpened(item.key.id))
			item.change = one(settleSearchAsk(item.key.id, "An answer, "+item.changed+"."), searchItemsProjectEvent("ask.answered", byID))
			item.deletion = searchItemsWrite{statements: []searchItemsStatement{searchItemsSQL(`delete from asks where id = $1`, item.key.id)},
				marks: []searchItemKey{item.key}}
		case 4:
			item.key = searchItemKey{"message", uuid.NewString()}
			byID := map[string]any{"id": item.key.id, "issue_key": "SRCH-1"}
			item.insert = one(insertSearchMessage(item.key.id, "A message, "+item.inserted+"."), searchItemsProjectEvent("message.created", byID))
			item.change = one(searchItemsSQL(`update messages set body = $2, edited_at = now() where id = $1`, item.key.id, "A message, "+item.changed+"."),
				searchItemsProjectEvent("message.edited", byID))
			item.deletion = one(searchItemsSQL(`delete from messages where id = $1`, item.key.id), searchItemsProjectEvent("message.deleted", byID))
		}
		items = append(items, item)
	}
	return items
}

// followWritesWithinTheLatency makes the latency run: every item's insert, then every item's
// change, then every item's deletion, one write after another with a read of the table every
// 10 ms between them, so a write of an item comes only once the table shows its write before.
// Each write is timed from its commit to the first read that shows it. The reads are the
// measurement, so they keep their own pace, and the loop has no bound of its own: a write the
// table has not shown once the moment every testwait wait gives up has passed (testwait.GiveUpAt)
// fails the test, and a write that is only slow is timed as it is.
func followWritesWithinTheLatency(t *testing.T, database *store.Store, broker *events.Broker) {
	t.Helper()
	const items, poll = 70, 10 * time.Millisecond
	giveUpAt, bounded := testwait.GiveUpAt(t)
	run := searchItemsLatencyItems(items)
	ids := make([]string, 0, len(run))
	for _, item := range run {
		ids = append(ids, item.key.id)
	}
	type pending struct {
		item      searchItemsLatencyItem
		committed time.Time
	}
	var latencies []time.Duration
	for _, stage := range []struct {
		name  string
		write func(searchItemsLatencyItem) searchItemsWrite
		shows func(item searchItemsLatencyItem, state searchItemState, held bool) bool
	}{
		{"insert", func(item searchItemsLatencyItem) searchItemsWrite { return item.insert },
			func(item searchItemsLatencyItem, state searchItemState, held bool) bool {
				return held && strings.Contains(state.text, item.inserted)
			}},
		{"change", func(item searchItemsLatencyItem) searchItemsWrite { return item.change },
			func(item searchItemsLatencyItem, state searchItemState, held bool) bool {
				return held && strings.Contains(state.text, item.changed)
			}},
		{"deletion", func(item searchItemsLatencyItem) searchItemsWrite { return item.deletion },
			func(_ searchItemsLatencyItem, _ searchItemState, held bool) bool { return !held }},
	} {
		var waiting []pending
		for next := 0; next < len(run) || len(waiting) > 0; {
			if next < len(run) {
				item := run[next]
				next++
				commitSearchItemsWrite(t, database, broker, fmt.Sprintf("the %s of %s %s", stage.name, item.key.kind, item.key.id), stage.write(item))
				waiting = append(waiting, pending{item: item, committed: time.Now()})
			}
			time.Sleep(poll)
			stored := storedSearchItems(t, database, `where id = any($1)`, ids)
			read := time.Now()
			kept := waiting[:0]
			for _, write := range waiting {
				state, held := stored[write.item.key]
				switch {
				case stage.shows(write.item, state, held):
					latencies = append(latencies, read.Sub(write.committed))
				case bounded && read.After(giveUpAt):
					t.Fatalf("the %s of %s %s is not in search_items %v after its commit, and the test binary's deadline is near",
						stage.name, write.item.key.kind, write.item.key.id, read.Sub(write.committed).Round(time.Millisecond))
				default:
					kept = append(kept, write)
				}
			}
			waiting = kept
		}
	}
	if len(latencies) != 3*items {
		t.Fatalf("timed %d writes, want %d", len(latencies), 3*items)
	}
	slices.Sort(latencies)
	rank := func(p float64) time.Duration { return latencies[int(math.Ceil(p*float64(len(latencies))))-1] }
	p50, p95, worst := rank(0.50), rank(0.95), latencies[len(latencies)-1]
	t.Logf("%d writes from commit to search_items, the worker woken by each event and ticking every %v: p50 %v, p95 %v, max %v",
		len(latencies), searchItemsIndexTick, p50, p95, worst)
	if p95 > 2*time.Second {
		t.Errorf("the 95th percentile of a write's way to search_items is %v, past the bound of 2 s", p95)
	}
}

// The fill is one pass over every searchable item, and the two processes of a roll must not both
// make it: it holds a connection of the lease pool for the whole of it, and the second would walk
// the same keyset behind the first. So this is two server processes on one database, each with a
// lease pool of its own. With items of every kind stored and the fill's record not done, the other
// process takes the lease search-items-fill, as the server takes it, and stands inside its pass.
// While it stands there this process writes no row of search_items and leaves the cursor where it
// was, however many times it tries. Once the holder lets go, this process takes the lease at its
// next try, writes the row of every item as the design gives it, records the fill done, and the
// fill returns. It runs on a clock the test moves try by try, so twenty tries cost no wall clock.
//
// Negative control: a fill that took no lease (database.FillSearchItems called without
// duty.Exclusive) fills under the held lease and fails the first check; seen failing so.
func TestSearchTableFillHoldsItsLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	spec := uuid.NewString()
	searchItemsCommit(t, database, "seed an issue with its spec", append([]searchItemsStatement{insertSearchIssue("SRCH-2", 2, "A leased fill")},
		insertSearchDocument(spec, "SRCH-2", "spec", "spec.md", "The spec of the fill.")...))
	searchItemsCommit(t, database, "seed a project document",
		insertSearchDocument(uuid.NewString(), "", "notes-md", "notes.md", "Notes to fill."))
	searchItemsCommit(t, database, "seed a comment, an ask and a message", []searchItemsStatement{
		insertSearchComment(uuid.NewString(), "A comment to fill."),
		insertSearchAsk(uuid.NewString(), "An ask to fill?"),
		insertSearchMessage(uuid.NewString(), "A message to fill."),
	})
	// The items were stored before the triggers, as far as the fill can tell: no worker runs here,
	// the queue the triggers filled is emptied, and the record says no batch has moved.
	searchItemsCommit(t, database, "set the fill back to a pass not begun", []searchItemsStatement{
		searchItemsSQL(`delete from search_items`),
		searchItemsSQL(`delete from search_items_queue`),
		searchItemsSQL(`update search_items_fill set kind = '', id = '', done = false, completed_at = null`),
	})
	want := expectedSearchItems(t, database, "")
	kinds := map[string]bool{}
	for key := range want {
		kinds[key.kind] = true
	}
	if held := slices.Sorted(maps.Keys(kinds)); !slices.Equal(held, []string{"ask", "comment", "document", "issue", "message"}) {
		t.Fatalf("the fixture holds items of the kinds %v, want all five", held)
	}
	fake := clocktest.New(fillClockStart)

	// The other process, with a pool of its own on the same database, takes the lease through the
	// machinery the server takes it through and stands inside its pass.
	other := storetest.SecondProcess(t, database)
	otherCallers, err := other.Pool.Leases()
	if err != nil {
		t.Fatalf("open the other process's lease pool: %v", err)
	}
	otherLeases, err := otherCallers.For("search items fill test hold")
	if err != nil {
		t.Fatalf("reserve a caller of the other process's lease pool: %v", err)
	}
	taken, release := make(chan struct{}), make(chan struct{})
	// A failure above the release calls it too, so the holder's goroutine does not outlive the test.
	releaseHolder := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseHolder)
	held := make(chan bool, 1)
	go func() {
		held <- duty.Exclusive(ctx, nil, otherLeases, searchItemsFillLease, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	testwait.Receive(t, "the other process's take of the search-items-fill lease", taken)

	// This process, as the boot starts it, on a clock the test moves try by try.
	leases := sweepLeases(t, database)
	fillCtx, stopFill := context.WithCancel(ctx)
	defer stopFill()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runSearchItemsFillOn(fillCtx, fake, database, leases)
	}()

	// Its first try is made as the loop starts, with no move of the clock. A try that finds the
	// lease held arms its wait for the next; a fill that took the lease it should not have returns
	// there instead, arming nothing, and the test goes straight to the checks below, which read
	// the rows it wrote, since a wait for its next try would wait for an arm that never comes.
	firstTryReturned := testwait.Until(t, "the fill's first try to arm its wait before the next, or to return (whether it returned)", func() (bool, bool) {
		select {
		case <-returned:
			return true, true
		default:
			return false, len(fake.Armed()) > 0
		}
	})

	// Twenty of its retries pass while the lease is held elsewhere, and it writes nothing in any
	// of them. Each move is made once the try before it has armed its wait, so that try found the
	// lease held. The last move starts a twenty-first try, and the absence below is read only once
	// that try has armed its own wait in turn (afterTheLastSkip): every try the loop made by then
	// found the lease held and is over, and the next one waits for the test to move the clock.
	// That try has to find the lease held before the holder lets go, too: let go while that try
	// was still on its way to the lease, the holder would hand the lease to it rather than to the
	// next one, the fill would finish and return there, and no wait would ever be armed again for
	// the move after the release to find.
	var afterTheLastSkip []time.Time
	if !firstTryReturned {
		for range 20 {
			anotherFillTry(t, fake)
		}
		afterTheLastSkip = fake.AwaitArmed(t, "the fill's wait after the last try the held lease turned away", 1)
	}
	if written := countRows(t, database, `select count(*) from search_items`); written != 0 {
		t.Errorf("the fill wrote %d rows of search_items under a lease held elsewhere; want none", written)
	}
	var kind, id string
	var done bool
	if err := database.Pool.QueryRow(ctx, `select kind, id, done from search_items_fill`).Scan(&kind, &id, &done); err != nil {
		t.Fatalf("read the fill's record: %v", err)
	}
	if kind != "" || id != "" || done {
		t.Errorf("the skipped fill left the cursor at (%q, %q) done=%v; want it where it was and the pass not done", kind, id, done)
	}
	select {
	case <-returned:
		t.Fatal("the fill gave up while another process held the lease")
	default:
	}

	releaseHolder()
	if !testwait.Receive(t, "the other process's pass to return once the test released it", held) {
		t.Fatal("the other process never held the lease, so the tries above were free to fill and this test proves nothing")
	}

	// Its next try takes the lease the other process let go.
	fake.Set(afterTheLastSkip[0])
	testwait.Receive(t, "the fill to take the lease the other process let go, fill every item and return", returned)
	got := storedSearchItems(t, database, "")
	for key, wanted := range want {
		if row, filled := got[key]; !filled {
			t.Errorf("the fill wrote no row for %s %s", key.kind, key.id)
		} else if row != wanted {
			t.Errorf("the fill wrote %s %s as %v, want %v", key.kind, key.id, row, wanted)
		}
	}
	for key := range got {
		if _, wanted := want[key]; !wanted {
			t.Errorf("the fill wrote a row for %s %s, which no arm searches", key.kind, key.id)
		}
	}
	if err := database.Pool.QueryRow(ctx, `select done from search_items_fill`).Scan(&done); err != nil {
		t.Fatalf("read the fill's record: %v", err)
	}
	if !done {
		t.Error("the fill that took the lease did not record itself done, so every process would keep trying for the lease")
	}
}

// The fill's loop stops on the one row that says the fill is over (store.SearchItemsFillDone),
// and a database without that row answers neither the pass nor the loop's own check: nothing in
// this release deletes it - 20261201082431 creates the table and inserts the row - so such a
// database was repaired by hand or restored from a dump taken before that migration, and the loop
// says so once and stops, as the embeddings fill's does
// (TestTheEmbeddingProjectKeyFillStopsWhenItsProgressRowIsGone).
//
// Negative control: a loop that does not read store.ErrSearchItemsFillGone as the record gone
// (runSearchItemsFillOn's gone set to nil) arms its wait for another try; seen failing so.
func TestSearchTableFillStopsWhenItsRecordRowIsGone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault, searchItemsFillStopsWhenItsRecordIsGone).
	searchItemsFillStopsWhenItsRecordIsGone(t, "delete from search_items_fill")
}

// The same stop for the same reason, the table gone rather than the row in it: Postgres answers
// the whole statement 42P01 there where it answers no row here, and the store names both with one
// sentinel (store.ErrSearchItemsFillGone).
//
// Negative control: as the row's above; seen failing so.
func TestSearchTableFillStopsWhenItsRecordTableIsGone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault, searchItemsFillStopsWhenItsRecordIsGone).
	searchItemsFillStopsWhenItsRecordIsGone(t, "drop table search_items_fill")
}

// searchItemsFillStopsWhenItsRecordIsGone runs the fill's loop on a database the statement gone
// has taken the fill's record from, and holds it to the two properties above: it returns, and it
// writes one error line. Its wait between tries runs on a fake clock the test never moves, so the
// loop either returns or arms that wait to try again, and the test waits for whichever comes
// first: an armed wait is the fact that it went on. Once it has returned it writes nothing more,
// so the lines it wrote by then are every line it writes.
func searchItemsFillStopsWhenItsRecordIsGone(t *testing.T, gone string) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, gone); err != nil {
		t.Fatalf("take the fill's record away with %q: %v", gone, err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)

	leases := sweepLeases(t, database)
	fake := clocktest.New(fillClockStart)
	// Cancelled when the test ends, so a loop that did not stop stops with it rather than logging
	// on against a closed pool for the rest of the package's run.
	fillCtx, stopFill := context.WithCancel(ctx)
	defer stopFill()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runSearchItemsFillOn(fillCtx, fake, database, leases)
	}()
	errorLines := func() []string {
		var failures []string
		for _, record := range records.Records() {
			if record.Level >= slog.LevelError {
				failures = append(failures, record.Message)
			}
		}
		return failures
	}
	stopped := testwait.Until(t, fmt.Sprintf("the fill to return after %q, or to arm its wait before another try (whether it returned)", gone), func() (bool, bool) {
		select {
		case <-returned:
			return true, true
		default:
			return false, len(fake.Armed()) > 0
		}
	})
	if !stopped {
		t.Fatalf("the fill wrote the error lines %v after %q and armed its wait for another try at %v rather than return, so it takes the lease every interval for the life of the process",
			errorLines(), gone, fake.Armed())
	}

	// The loop has returned, so no later interval brings another line of it.
	if failures := errorLines(); len(failures) != 1 {
		t.Errorf("the fill logged %d errors after %q, want the one line that says so: %v", len(failures), gone, failures)
	}
}

// searchTermNdoc is the ndoc search_items_terms holds for project SRCH of the lexeme word makes
// (search_vector over search_text, as an item's vector is made), 0 where it holds no row.
func searchTermNdoc(t *testing.T, database *store.Store, word string) int64 {
	t.Helper()
	var ndoc int64
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(sum(t.ndoc), 0)::bigint from search_items_terms t
		 where t.project_key = 'SRCH' and t.lexeme = any(tsvector_to_array(search_vector('', search_text($1))))`, word).Scan(&ndoc); err != nil {
		t.Fatalf("read the ndoc of %q: %v", word, err)
	}
	return ndoc
}

// searchTermItems is how many items search_items_term_totals counts of project SRCH.
func searchTermItems(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var items int64
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce((select items from search_items_term_totals where project_key = 'SRCH'), -1)`).Scan(&items); err != nil {
		t.Fatalf("read project SRCH's totals: %v", err)
	}
	return items
}

// The term statistics count no item reserved for its author: a comment whose node is reserved
// for its author when the worker writes it adds no lexeme and no item, beside a readable comment
// that adds its own. Reserving the readable comment's node for its author, with the write's
// `keyword` mark, takes it out of the statistics once the worker takes the mark, and making it
// readable again, with its mark, puts it back. At each step the statistics equal their rebuild.
//
// Negative control: a count that reads no node's visibility (countSearchItemsQuery's
// graph_nodes test taken out) counts the author-only comment's word; seen failing so.
func TestTheTermStatisticsCountNoAuthorOnlyItem(t *testing.T) {
	t.Parallel()
	database := indexDatabase(t, false)
	broker := events.NewBroker()
	w := startIndexWorker(t, database, nil)
	readable, _ := commitComment(t, database, broker, "The quokkaword comment, readable to every reader.")
	hidden := searchItemKey{"comment", uuid.NewString()}
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		if err := searchItemsRun(context.Background(), tx, []searchItemsStatement{
			insertSearchComment(hidden.id, "The pangolinword comment, its author's alone."),
		}); err != nil {
			return err
		}
		if err := reserveSearchItemNode(context.Background(), tx, "comment", hidden.id); err != nil {
			return err
		}
		_, err := broker.Append(context.Background(), tx, indexEvent("comment.created", hidden.id))
		return err
	}); err != nil {
		t.Fatalf("write the comment reserved for its author: %v", err)
	}
	awaitIndexed(t, w, readable)
	awaitIndexed(t, w, hidden)
	awaitNdoc := func(word string, want int64) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the statistics to count %q in %d items", word, want), func() (int64, bool) {
			w.Wake()
			ndoc := searchTermNdoc(t, database, word)
			return ndoc, ndoc == want
		})
	}
	awaitNdoc("quokkaword", 1)
	if ndoc := searchTermNdoc(t, database, "pangolinword"); ndoc != 0 {
		t.Errorf("the statistics count the author-only comment's word in %d items", ndoc)
	}
	counted := searchTermItems(t, database)
	if held := readSearchTerms(t, database).counted["comment "+hidden.id]; held != "" {
		t.Errorf("the statistics count the author-only comment: %s", held)
	}
	requireTermsEqualTheirRebuild(t, database, "with one comment reserved for its author")

	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		if err := reserveSearchItemNode(context.Background(), tx, "comment", readable.id); err != nil {
			return err
		}
		return store.MarkSearchItem(context.Background(), tx, readable.kind, readable.id)
	}); err != nil {
		t.Fatalf("reserve the readable comment's node for its author: %v", err)
	}
	awaitNdoc("quokkaword", 0)
	if items := searchTermItems(t, database); items != counted-1 {
		t.Errorf("the statistics count %d items once a counted comment is reserved for its author, want %d", items, counted-1)
	}
	requireTermsEqualTheirRebuild(t, database, "once the counted comment was reserved for its author")

	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(),
			`update graph_nodes set visibility = 'project' where kind = 'comment' and id = $1`, readable.id); err != nil {
			return err
		}
		return store.MarkSearchItem(context.Background(), tx, readable.kind, readable.id)
	}); err != nil {
		t.Fatalf("make the comment readable again: %v", err)
	}
	awaitNdoc("quokkaword", 1)
	if items := searchTermItems(t, database); items != counted {
		t.Errorf("the statistics count %d items once the comment is readable again, want %d", items, counted)
	}
	requireTermsEqualTheirRebuild(t, database, "once the comment was readable again")
}
