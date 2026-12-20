package embedqueue

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The identities the coverage tests configure: one place's, and another's a row may carry from
// before a switch or from the other side of a rolling deploy.
const (
	configuredIdentity = "azure:example.services.ai.azure.com/embed-v-4-0"
	foreignIdentity    = embed.BedrockModel
)

// placeEmbedder is a fake embedder of a chosen identity: every text embeds, and every call is
// recorded, so a test can tell which identity a stored vector came from and count calls.
type placeEmbedder struct {
	identity string
	limits   embed.Limits
	calls    [][]string
}

func newPlaceEmbedder(identity string) *placeEmbedder {
	return &placeEmbedder{identity: identity, limits: new(embed.BedrockClient).Limits()}
}

func (e *placeEmbedder) Identity() string     { return e.identity }
func (e *placeEmbedder) Limits() embed.Limits { return e.limits }

func (e *placeEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	e.calls = append(e.calls, append([]string(nil), texts...))
	return fakeVectors(len(texts)), nil
}

// syncVersionCountsSQL stores each artifact's count of versions in artifact_version_counts after
// a write of artifact_versions with its triggers off, which store no count, as a restore or a
// loader closes with.
const syncVersionCountsSQL = `
	insert into artifact_version_counts as kept (artifact_id, version_count)
	select a.id, (select count(*) from artifact_versions v where v.artifact_id = a.id)
	  from artifacts a
	    on conflict (artifact_id) do update set version_count = excluded.version_count
	 where kept.version_count is distinct from excluded.version_count`

// withTriggersOff runs fn on one connection whose session_replication_role is replica, the
// setting a logical-replication apply or a restore runs under: no ordinary trigger fires for what
// fn writes, the embedding triggers included, exactly as for content written before 0073-0077.
func withTriggersOff(t *testing.T, database *store.Store, fn func(q querier)) {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `set session_replication_role = replica`); err != nil {
		t.Fatalf("turn triggers off: %v", err)
	}
	defer func() {
		if _, err := conn.Exec(ctx, `reset session_replication_role`); err != nil {
			t.Fatalf("turn triggers back on: %v", err)
		}
	}()
	fn(conn)
	mustExec(t, conn, syncVersionCountsSQL)
}

// withTableTriggersOff runs fn in one transaction that disables every user trigger of table
// before it and enables them again after it, then commits: what fn writes to table fires none of
// table's triggers, the embedding triggers included, as a restore's or a replication's writes do.
// No other session sees the triggers off, since the two ALTERs commit with the writes. It needs
// only ownership of table, which the test login holds over every table of the database
// storetest.Open makes, where withTriggersOff's session_replication_role needs a superuser or a
// login granted SET on that parameter, as the pod's test login is
// (packages/daemon/docker/legion-testpg).
func withTableTriggersOff(t *testing.T, database *store.Store, table string, fn func(q querier)) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that turns %s's triggers off: %v", table, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	mustExec(t, tx, "alter table "+table+" disable trigger user")
	fn(tx)
	if table == "artifact_versions" {
		mustExec(t, tx, syncVersionCountsSQL)
	}
	mustExec(t, tx, "alter table "+table+" enable trigger user")
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the writes to %s with its triggers off: %v", table, err)
	}
}

func mustExec(t *testing.T, q querier, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", strings.TrimSpace(sql), err)
	}
}

// seededItems is what seedItems wrote, by the owner key its windows go under: the document's
// artifact id, and <kind>/<uuid> for the comment, the two asks and the message.
type seededItems struct {
	issueKey                   string
	document, comment, message string
	unanswered, answered       string
}

// seedItems writes one or more items of every kind meaning search covers under project, the
// texts chosen to catch a coverage text that is not the indexer's: Unicode, a comment longer
// than embed's maxInputChars (32,000 runes, stored whole and cut only when sent), an unanswered
// and an answered ask both with options, and a project document whose latest version is the one
// that counts. It writes no window: every owner's windows are the block-index tick's window
// arm's to write now (refs.WriteDocumentWindows, refs.WriteItemWindows), and seedEveryKind
// writes them as that arm would.
func seedItems(t *testing.T, q querier, project string) seededItems {
	t.Helper()
	ctx := context.Background()
	items := seededItems{issueKey: project + "-1"}
	mustExec(t, q, `insert into projects (key, name, default_assignee) values ($1, 'Test', 'alice') on conflict (key) do nothing`, project)
	mustExec(t, q, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 1, 'Ünïcödé title — 日本語 ✓ 🚀', '{"kind":"user","id":"alice"}', 'A')
	`, items.issueKey, project)
	if err := q.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by, ref_key)
		values ($1, 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}', $1 || '/notes-md')
		returning id::text
	`, project).Scan(&items.document); err != nil {
		t.Fatalf("seed project document: %v", err)
	}
	mustExec(t, q, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, '# First draft', '[]')`, items.document)
	mustExec(t, q, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, '# Latest — naïve café', '[]')`, items.document)
	if err := q.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text
	`, items.issueKey, strings.Repeat("ü long comment ", 2500)).Scan(&items.comment); err != nil {
		t.Fatalf("seed comment: %v", err)
	}
	if err := q.QueryRow(ctx, `
		insert into asks (issue_key, author, question, options)
		values ($1, '{"kind":"session","id":"asker"}', 'Ship it?', '[{"label":"Yes"},{"label":"No"}]')
		returning id::text
	`, items.issueKey).Scan(&items.unanswered); err != nil {
		t.Fatalf("seed unanswered ask: %v", err)
	}
	if err := q.QueryRow(ctx, `
		insert into asks (issue_key, author, question, options, state, answer)
		values ($1, '{"kind":"session","id":"asker"}', 'Which region?', '[{"label":"us"},{"label":"eu"}]', 'answered', '{"text":"eu, for latency","option":"eu"}')
		returning id::text
	`, items.issueKey).Scan(&items.answered); err != nil {
		t.Fatalf("seed answered ask: %v", err)
	}
	if err := q.QueryRow(ctx, `
		insert into messages (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Message — ✉') returning id::text
	`, items.issueKey).Scan(&items.message); err != nil {
		t.Fatalf("seed message: %v", err)
	}
	return items
}

// enqueueWindow writes one window of owner ownerKey, covering covers, as the writer of that
// owner's windows writes it (refs.writeWindows, through embeddings_enqueue_window).
func enqueueWindow(t *testing.T, q querier, kind, ownerKey, suffix, text string, covers ...string) {
	t.Helper()
	mustExec(t, q, `select embeddings_enqueue_window($1, $2, $3, $4)`, kind, ownerKey+"#"+suffix, text, covers)
}

// seedEveryKind writes the items of seedItems and the one window each of their indexers would
// write for them, and returns how many embeddings rows that leaves: the issue's and one window
// for each item.
func seedEveryKind(t *testing.T, q querier, project string) int {
	t.Helper()
	items := seedItems(t, q, project)
	enqueueWindow(t, q, "document_block", items.document, "b1", "notes.md\n\n# Latest — naïve café", "b1")
	enqueueWindow(t, q, "comment_block", "comment/"+items.comment, "b1",
		"Ünïcödé title — 日本語 ✓ 🚀\n\n"+strings.Repeat("ü long comment ", 2500), "b1")
	enqueueWindow(t, q, "ask_part", "ask/"+items.unanswered, "b1", "Ship it?\n\nShip it?\n\nYes\n\nNo", "b1", "b2", "b3")
	enqueueWindow(t, q, "ask_part", "ask/"+items.answered, "b1",
		"Which region?\n\nWhich region?\n\nus\n\neu\n\neu — eu, for latency", "b1", "b2", "b3", "b4")
	enqueueWindow(t, q, "message_block", "message/"+items.message, "b1", "Ünïcödé title — 日本語 ✓ 🚀\n\nMessage — ✉", "b1")
	return 6
}

// seedWindowsAgain rewrites every window the database holds with the text and the covers it
// already holds, as a writer of windows rewrites those of an owner whose blocks a write left
// unchanged: refs.writeWindows writes an owner's whole set, and embeddings_enqueue_window
// writes a row only where the hash of its text moved.
func seedWindowsAgain(t *testing.T, database *store.Store) {
	t.Helper()
	mustExec(t, database.Pool, `
		select embeddings_enqueue_window(kind, id, text_snapshot, covers)
		from embeddings where covers is not null`)
}

// drain runs ProcessBatch until a call finds nothing eligible, failing on any failed row.
func drain(t *testing.T, deps Deps) {
	t.Helper()
	for range 1000 {
		succeeded, failed, blocked, throttled, err := ProcessBatch(context.Background(), deps)
		if err != nil || failed != 0 || blocked || throttled {
			t.Fatalf("ProcessBatch = %d, %d, %v, %v, %v", succeeded, failed, blocked, throttled, err)
		}
		if succeeded == 0 {
			return
		}
	}
	t.Fatal("drain never emptied the queue")
}

// rowState is every column of an embeddings row as text, and xmin, which any update of the row
// moves (even one that writes the values it already holds): two equal snapshots mean no row
// was written in between.
type rowState struct {
	textSnapshot, contentHash, embeddedHash, model, deadModel, embedding string
	attempts, confirmed                                                  int
	dead                                                                 bool
	nextAttemptAt, pendingSince, embeddedAt, xmin                        string
}

func snapshotRows(t *testing.T, database *store.Store) map[string]rowState {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select kind || '/' || id, text_snapshot, content_hash, coalesce(embedded_hash, ''), coalesce(model, ''),
		       coalesce(dead_model, ''), coalesce(embedding::text, ''), attempt_count, confirmed_failures, dead,
		       next_attempt_at::text, pending_since::text, coalesce(embedded_at::text, ''), xmin::text
		from embeddings`)
	if err != nil {
		t.Fatalf("snapshot embeddings: %v", err)
	}
	defer rows.Close()
	states := map[string]rowState{}
	for rows.Next() {
		var key string
		var s rowState
		if err := rows.Scan(&key, &s.textSnapshot, &s.contentHash, &s.embeddedHash, &s.model, &s.deadModel, &s.embedding,
			&s.attempts, &s.confirmed, &s.dead, &s.nextAttemptAt, &s.pendingSince, &s.embeddedAt, &s.xmin); err != nil {
			t.Fatalf("scan embeddings: %v", err)
		}
		states[key] = s
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("snapshot embeddings: %v", err)
	}
	return states
}

func cover(t *testing.T, deps Deps) {
	t.Helper()
	if err := Cover(context.Background(), deps); err != nil {
		t.Fatalf("Cover: %v", err)
	}
}

func coverage(t *testing.T, database *store.Store, identity string) (items, current, lacking, failed int64, oldest *int64) {
	t.Helper()
	report, err := Coverage(context.Background(), database, identity)
	if err != nil {
		t.Fatalf("Coverage: %v", err)
	}
	return report.Total.Items, report.Total.Current, report.Total.Lacking, report.Total.Failed, report.Total.OldestLackingSeconds
}

// The server embeds content no trigger saw with no command: an issue written with its trigger
// off has no row, and Run's pass at startup and its scan loop give it a vector. The items
// written beside it hold no window, and the pass adds none: a window is the block index's to
// write, not the queue's, so no kind but the issue has an item to cover here. The items are
// written once the counts are filled, under session_replication_role = replica, which fires no
// counting trigger either, and the counts follow such a write at the counts loop's next recount,
// not at once: they are read after one recount
// (CountsDeps.recount). Run's own writes fire their triggers, so the counts follow them at once.
//
// The scan loop holds the scan the pass's row earns to its gap on the queue's clock (Deps.Clock),
// a fake here, which the test moves to each wait the loop arms (scanLoop.until). The row the pass
// adds is due at the database's now(), so nothing waits on the database's clock.
func TestRunEmbedsItemsNoTriggerSawWithNoCommand(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fillCounts(t, database)
	seeded := 1
	withTriggersOff(t, database, func(q querier) { seedItems(t, q, "PRET") })
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from embeddings`).Scan(&rows); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if rows != 0 {
		t.Fatalf("%d embeddings rows after writing with the triggers off, want 0", rows)
	}
	if err := (CountsDeps{Store: database}).recount(context.Background()); err != nil {
		t.Fatalf("recount after writing with the triggers off: %v", err)
	}
	if items, current, lacking, _, oldest := coverage(t, database, configuredIdentity); items != int64(seeded) || current != 0 || lacking != int64(seeded) || oldest == nil {
		t.Fatalf("coverage after one recount, before Run: items %d current %d lacking %d oldest %v, want %d, 0, %d and an age", items, current, lacking, oldest, seeded, seeded)
	}

	loop := newScanLoop(newQueueClock(t, database))
	loop.start(t, context.Background(), Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	loop.until(t, "every item current under Run (items, current, lacking, failed, oldest)", func() (string, bool) {
		items, current, lacking, failed, oldest := coverage(t, database, configuredIdentity)
		return fmt.Sprint(items, current, lacking, failed, oldest), items == int64(seeded) && current == items && lacking == 0 && failed == 0 && oldest == nil
	})
}

// The row the pass adds for an issue that has none carries that issue's project, as the row
// its trigger would have added does (insertMissingIssues, migration 20261109120000). This
// insert is the one write of an embeddings row that does not go through an enqueue function,
// so nothing else would catch it leaving the column null - and a row with a null project_key
// is returned by no project-scoped meaning search (api/search.go).
//
// The issue is written with its trigger on and its row then deleted, which is the state the
// pass is for - an issue the queue holds no row of - reached without the superuser setting
// that turns triggers off (withTriggersOff).
func TestCoverLabelsTheIssueRowItAddsWithTheIssuesProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "PRJK", "PRJK-1", "An issue the queue holds no row of")
	mustExec(t, database.Pool, `delete from embeddings where kind = 'issue' and id = 'PRJK-1'`)
	cover(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})

	var project *string
	if err := database.Pool.QueryRow(context.Background(),
		`select project_key from embeddings where kind = 'issue' and id = 'PRJK-1'`).Scan(&project); err != nil {
		t.Fatalf("read the row the pass added for PRJK-1: %v", err)
	}
	if project == nil || *project != "PRJK" {
		t.Errorf("the row the pass added carries project_key %v, want the issue's own, PRJK", project)
	}
}

// Run with no embedder starts nothing: no pass adds a row.
func TestRunWithNoEmbedderDoesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	withTriggersOff(t, database, func(q querier) { seedItems(t, q, "NOEM") })
	Run(context.Background(), Deps{Store: database})
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from embeddings`).Scan(&rows); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if rows != 0 {
		t.Fatalf("%d embeddings rows after Run with no embedder, want 0", rows)
	}
}

// What the issue's trigger and the indexers' windows already enqueued is left alone: once every
// row is embedded, two passes, an update that fires the issue trigger without changing its text
// and a rewrite of the windows of an owner nothing changed (as every index of unchanged blocks
// makes) write no row, and nothing is embedded again.
func TestCoverChangesNothingTheTriggersAlreadyEnqueued(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seeded := seedEveryKind(t, database.Pool, "PARI")
	fillCounts(t, database)
	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder}
	drain(t, deps)
	if items, current, _, _, _ := coverage(t, database, configuredIdentity); items != int64(seeded) || current != items {
		t.Fatalf("after the drain: items %d current %d, want %d current", items, current, seeded)
	}
	before := snapshotRows(t, database)
	calls := len(embedder.calls)

	cover(t, deps)
	cover(t, deps)
	mustExec(t, database.Pool, `update issues set title = title, status = 'backlog' where key = 'PARI-1'`)
	mustExec(t, database.Pool, `update comments set body = body, resolved = true`)
	mustExec(t, database.Pool, `update asks set question = question, answer = answer, urgency = 'high'`)
	mustExec(t, database.Pool, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select artifact_id, number + 1, markdown, authors from artifact_versions where number = 2`)
	seedWindowsAgain(t, database)
	drain(t, deps)

	after := snapshotRows(t, database)
	if len(after) != len(before) {
		t.Fatalf("%d rows after, %d before", len(after), len(before))
	}
	for key, was := range before {
		if now := after[key]; now != was {
			t.Errorf("%s changed:\n before %+v\n after  %+v", key, was, now)
		}
	}
	if len(embedder.calls) != calls {
		t.Errorf("embedder called %d more times, want 0: %v", len(embedder.calls)-calls, embedder.calls[calls:])
	}
}

// A row whose text changed with the triggers off is repaired to the item's text with fresh
// attempts, and then embedded at it. The repair leaves the row due now and pending from the pass,
// both read on the database's clock: its next_attempt_at at or before the database's now(), and
// its pending_since at or after that clock as read before the pass.
func TestCoverRepairsAStaleRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "STLE", "STLE-1", "Old title")
	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder}
	drain(t, deps)
	withTriggersOff(t, database, func(q querier) {
		mustExec(t, q, `update issues set title = 'Restored title' where key = 'STLE-1'`)
	})
	mustExec(t, database.Pool, `
		update embeddings set dead = true, dead_model = $1, attempt_count = 4, confirmed_failures = 3,
		       next_attempt_at = now() + interval '1 hour', pending_since = now() - interval '1 day'
		where kind = 'issue' and id = 'STLE-1'`, configuredIdentity)
	fillCounts(t, database)

	started := databaseNow(t, database)
	cover(t, deps)
	var text, hash, wantHash string
	var attempts, confirmed int
	var dead, dueNow, pendingSinceThePass bool
	var deadModel *string
	var nextAttempt, pendingSince time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select text_snapshot, content_hash, encode(sha256(convert_to('Restored title', 'UTF8')), 'hex'), attempt_count,
		       confirmed_failures, dead, dead_model, next_attempt_at, pending_since, next_attempt_at <= now(), pending_since >= $1
		from embeddings where kind = 'issue' and id = 'STLE-1'`, started,
	).Scan(&text, &hash, &wantHash, &attempts, &confirmed, &dead, &deadModel, &nextAttempt, &pendingSince, &dueNow, &pendingSinceThePass); err != nil {
		t.Fatalf("read repaired row: %v", err)
	}
	if text != "Restored title" || hash != wantHash || attempts != 0 || confirmed != 0 || dead || deadModel != nil {
		t.Errorf("repaired row: text %q hash %q attempts %d confirmed %d dead %t dead_model %v, want the item's text and hash, fresh counters, alive", text, hash, attempts, confirmed, dead, deadModel)
	}
	if !dueNow || !pendingSinceThePass {
		t.Errorf("next_attempt_at %v (due now %t), pending_since %v (since the pass began at %v: %t); want the repaired row due now and pending from the pass", nextAttempt, dueNow, pendingSince, started, pendingSinceThePass)
	}
	drain(t, deps)
	if last := embedder.calls[len(embedder.calls)-1]; len(last) != 1 || last[0] != "Restored title" {
		t.Errorf("last embed call %v, want the repaired text", last)
	}
	if _, current, _, _, _ := coverage(t, database, configuredIdentity); current != 1 {
		t.Errorf("current = %d after the drain, want 1", current)
	}
}

// seedSpec gives issueKey its primary document, as issue creation does, with spec as its first
// version, and returns the document's id. A version updates a free vectorless row in place
// (20261211140312), otherwise leaving the issue owed its text (20261209213003). enqueueOwedText
// writes that text where it is owed, so every fixture starts with the row waiting at its title
// and spec. A test of the spec trigger itself uses addVersion without that extra enqueue.
func seedSpec(t *testing.T, q querier, project, issueKey, spec string) string {
	t.Helper()
	var artifactID string
	if err := q.QueryRow(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, $2, 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text
	`, issueKey, project).Scan(&artifactID); err != nil {
		t.Fatalf("seed the primary document of %s: %v", issueKey, err)
	}
	addVersion(t, q, artifactID, 1, spec)
	enqueueOwedText(t, q, issueKey)
	return artifactID
}

// enqueueOwedText writes the text issueKey is owed, where embeddings_issue_owed owes it one, to
// the issue's row through embeddings_enqueue, which starts the row's wait at that text and keeps
// the vector it holds, and deletes the owed row: the issue's row as it waits for the queue's
// embed of that text. A write with the triggers off owes nothing, and leaves nothing to write.
func enqueueOwedText(t *testing.T, q querier, issueKey string) {
	t.Helper()
	mustExec(t, q, `
		select embeddings_enqueue('issue', i.key, `+issueText+`)
		from embeddings_issue_owed o join issues i on i.key = o.issue_key
		where o.issue_key = $1`, issueKey)
	mustExec(t, q, `delete from embeddings_issue_owed where issue_key = $1`, issueKey)
}

func addVersion(t *testing.T, q querier, artifactID string, number int, markdown string) {
	t.Helper()
	mustExec(t, q, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')`,
		artifactID, number, markdown)
}

// issueRow reads an issue's embeddings row: its text and whether it waits for a vector.
func issueRow(t *testing.T, database *store.Store, issueKey string) (text string, pending bool) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select text_snapshot, embedded_hash is distinct from content_hash from embeddings where kind = 'issue' and id = $1
	`, issueKey).Scan(&text, &pending); err != nil {
		t.Fatalf("read the embeddings row of %s: %v", issueKey, err)
	}
	return text, pending
}

func embeddedTexts(e *placeEmbedder) map[string]bool {
	texts := map[string]bool{}
	for _, call := range e.calls {
		for _, text := range call {
			texts[text] = true
		}
	}
	return texts
}

// An issue embeds its title and its spec: a new version of its primary document leaves the issue's
// row as it was and the issue owed its text, the queue embeds the title, a blank line and that
// version's markdown, a title change keeps the spec and owes the issue too, and the coverage pass
// builds the same text, so it changes nothing the queue wrote.
func TestASpecEditRequeuesTheIssueWithItsTitleAndSpec(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const title = "Ünïcödé title — 日本語 ✓"
	seedIssue(t, database, "SPEC", "SPEC-1", title)
	spec := seedSpec(t, database.Pool, "SPEC", "SPEC-1", "")
	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder}
	drain(t, deps)

	const markdown = "## Problem\n\nNaïve café — the spec 🚀\n"
	embedded := snapshotRows(t, database)["issue/SPEC-1"]
	addVersion(t, database.Pool, spec, 2, markdown)
	want := title + "\n\n" + markdown
	if row := snapshotRows(t, database)["issue/SPEC-1"]; row != embedded || !issueOwed(t, database, "SPEC-1") {
		t.Fatalf("after the spec edit the issue's row is %+v and the issue owed %t, want the row as it was, %+v, and the issue owed",
			row, issueOwed(t, database, "SPEC-1"), embedded)
	}
	drain(t, deps)
	if !embeddedTexts(embedder)[want] {
		t.Errorf("the embedder never received %q: %v", want, embedder.calls)
	}
	if text, pending := issueRow(t, database, "SPEC-1"); text != want || pending || issueOwed(t, database, "SPEC-1") {
		t.Fatalf("after the drain the issue's row holds %q (pending %t) and the issue is owed %t, want %q embedded and nothing owed",
			text, pending, issueOwed(t, database, "SPEC-1"), want)
	}

	before := snapshotRows(t, database)
	cover(t, deps)
	if after := snapshotRows(t, database); after["issue/SPEC-1"] != before["issue/SPEC-1"] {
		t.Errorf("Cover changed the issue's row the queue wrote:\n before %+v\n after  %+v", before["issue/SPEC-1"], after["issue/SPEC-1"])
	}

	embedded = snapshotRows(t, database)["issue/SPEC-1"]
	mustExec(t, database.Pool, `update issues set title = 'Renamed' where key = 'SPEC-1'`)
	if row := snapshotRows(t, database)["issue/SPEC-1"]; row != embedded || !issueOwed(t, database, "SPEC-1") {
		t.Fatalf("after the title change the issue's row is %+v and the issue owed %t, want the row as it was, %+v, and the issue owed",
			row, issueOwed(t, database, "SPEC-1"), embedded)
	}
	drain(t, deps)
	if text, pending := issueRow(t, database, "SPEC-1"); text != "Renamed\n\n"+markdown || pending {
		t.Errorf("after the title change and a drain the issue's row holds %q (pending %t), want the new title and the spec embedded", text, pending)
	}
}

// Only the issue's primary document is its spec: a version of another document on the issue
// leaves the issue's row as it was.
func TestAVersionOfAnotherDocumentLeavesTheIssuesTextAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "NPRI", "NPRI-1", "Title")
	seedSpec(t, database.Pool, "NPRI", "NPRI-1", "The spec")
	var notes string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('NPRI-1', 'NPRI', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&notes); err != nil {
		t.Fatalf("seed another document: %v", err)
	}
	addVersion(t, database.Pool, notes, 1, "Notes, first")
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	if text, _ := issueRow(t, database, "NPRI-1"); text != "Title\n\nThe spec" {
		t.Fatalf("the issue's row holds %q, want its title and its primary document's text", text)
	}

	before := snapshotRows(t, database)["issue/NPRI-1"]
	addVersion(t, database.Pool, notes, 2, "Notes, second")
	if after := snapshotRows(t, database)["issue/NPRI-1"]; after != before {
		t.Errorf("a version of another document wrote the issue's row:\n before %+v\n after  %+v", before, after)
	}
}

// An issue whose row a release before 0140 embedded at its title alone is queued again by the
// coverage pass at its title and spec, and then embedded at that text.
func TestCoverRequeuesAnIssueEmbeddedWithItsTitleAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	withTriggersOff(t, database, func(q querier) {
		mustExec(t, q, `insert into projects (key, name, default_assignee) values ('OLDE', 'Test', 'alice')`)
		mustExec(t, q, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('OLDE-1', 'OLDE', 1, 'Old title', '{"kind":"user","id":"alice"}', 'A')`)
		seedSpec(t, q, "OLDE", "OLDE-1", "What the old issue's spec says")
	})
	fillCounts(t, database)
	mustExec(t, database.Pool, `select embeddings_enqueue('issue', 'OLDE-1', 'Old title')`)
	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder}
	drain(t, deps)

	cover(t, deps)
	want := "Old title\n\nWhat the old issue's spec says"
	if text, pending := issueRow(t, database, "OLDE-1"); text != want || !pending {
		t.Fatalf("after Cover the issue's row holds %q (pending %t), want %q pending", text, pending, want)
	}
	drain(t, deps)
	if !embeddedTexts(embedder)[want] {
		t.Errorf("the embedder never received %q: %v", want, embedder.calls)
	}
	if items, current, _, _, _ := coverage(t, database, configuredIdentity); current != items {
		t.Errorf("after the drain %d of %d items are current, want all", current, items)
	}
}

// A spec that is empty or holds only white space adds nothing to the issue's text: the issue
// embeds its title alone, whether the blank spec is its first version or a later one the queue
// builds the text of, and the coverage pass agrees.
func TestAnIssueWhoseSpecIsBlankEmbedsItsTitleAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "BLNK", "BLNK-1", "Title")
	spec := seedSpec(t, database.Pool, "BLNK", "BLNK-1", "")
	if text, _ := issueRow(t, database, "BLNK-1"); text != "Title" {
		t.Fatalf("with an empty spec the issue's row holds %q, want the title alone", text)
	}
	deps := Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)}
	addVersion(t, database.Pool, spec, 2, "A spec")
	drain(t, deps)
	if text, _ := issueRow(t, database, "BLNK-1"); text != "Title\n\nA spec" {
		t.Fatalf("with a spec the issue's row holds %q, want the title and the spec", text)
	}
	addVersion(t, database.Pool, spec, 3, " \n\t\n")
	drain(t, deps)
	if text, _ := issueRow(t, database, "BLNK-1"); text != "Title" {
		t.Fatalf("with a blank spec the issue's row holds %q, want the title alone", text)
	}

	before := snapshotRows(t, database)["issue/BLNK-1"]
	cover(t, deps)
	if after := snapshotRows(t, database)["issue/BLNK-1"]; after != before {
		t.Errorf("Cover changed the issue's row:\n before %+v\n after  %+v", before, after)
	}
}

// The repair is a compare-and-swap: a trigger write that lands after the pass read the row and
// before it updated it wins, keeping the trigger's text, hash, claim and counters. A write that
// commits after the change's snapshot and before its update meets the row is caught by the
// update's guard, which it checks again on the row's newest version: a function of the test
// (pause_cover_change) holds the change there while the write commits, and its wait sets no
// lock_timeout of its own, since what it stands for, the time between the two, is no lock wait. A
// write whose transaction still holds the row when the change reaches it is waited for by
// nothing: the change's 1 ms lock try refuses it, the pass leaves the row to the next pass and
// returns, and the write then commits.
func TestCoverKeepsATriggerWriteThatLandsBetweenItsReadAndItsUpdate(t *testing.T) {
	t.Parallel()
	// openLiveWrite seeds an issue whose row's text is stale, and opens the trigger write: the
	// issue's live title, written with its trigger on, and a claim with counters on its row.
	openLiveWrite := func(t *testing.T) (*store.Store, pgx.Tx, time.Time) {
		database := storetest.Open(t)
		ctx := context.Background()
		seedIssue(t, database, "CASW", "CASW-1", "First title")
		withTriggersOff(t, database, func(q querier) {
			mustExec(t, q, `update issues set title = 'Restored title' where key = 'CASW-1'`)
		})
		claimedUntil := time.Now().Add(time.Hour).Truncate(time.Microsecond)
		writer, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the writer: %v", err)
		}
		t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
		if _, err := writer.Exec(ctx, `update issues set title = 'Live title' where key = 'CASW-1'`); err != nil {
			t.Fatalf("live write: %v", err)
		}
		if _, err := writer.Exec(ctx, `
			update embeddings set attempt_count = 2, confirmed_failures = 1, next_attempt_at = $1
			where kind = 'issue' and id = 'CASW-1'`, claimedUntil); err != nil {
			t.Fatalf("claim the live row: %v", err)
		}
		return database, writer, claimedUntil
	}
	requireLiveWrite := func(t *testing.T, database *store.Store, claimedUntil time.Time) {
		t.Helper()
		var text, hash, liveHash string
		var attempts, confirmed int
		var nextAttempt time.Time
		if err := database.Pool.QueryRow(context.Background(), `
			select text_snapshot, content_hash, encode(sha256(convert_to('Live title', 'UTF8')), 'hex'), attempt_count, confirmed_failures, next_attempt_at
			from embeddings where kind = 'issue' and id = 'CASW-1'`,
		).Scan(&text, &hash, &liveHash, &attempts, &confirmed, &nextAttempt); err != nil {
			t.Fatalf("read the row: %v", err)
		}
		if text != "Live title" || hash != liveHash || attempts != 2 || confirmed != 1 || !nextAttempt.Equal(claimedUntil) {
			t.Errorf("row after the pass: text %q hash %q attempts %d confirmed %d next %v; want the live write's 'Live title', its hash, 2, 1, %v",
				text, hash, attempts, confirmed, nextAttempt, claimedUntil)
		}
	}
	t.Run("committed during the change", func(t *testing.T) {
		t.Parallel()
		database, writer, claimedUntil := openLiveWrite(t)
		ctx := context.Background()
		mustExec(t, database.Pool, `create function pause_cover_change(vector boolean) returns boolean language plpgsql set lock_timeout = 0 as $$
			begin perform pg_advisory_xact_lock(712880); return vector; end $$`)
		paused := repairStaleIssues
		paused.change = strings.Replace(repairStaleIssues.change, "e.embedding is not null as vector", "pause_cover_change(e.embedding is not null) as vector", 1)
		if paused.change == repairStaleIssues.change {
			t.Fatal("the repair's change no longer reads its rows' vector flags where the pause goes")
		}
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the holder: %v", err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		mustExec(t, holder, `select pg_advisory_xact_lock(712880)`)
		second := storetest.SecondProcess(t, database)
		var repaired int64
		walked := make(chan error, 1)
		go func() {
			walked <- coverStep{&repaired, paused, []any{issueKind}, coverageStatementRows}.walk(ctx, second.Pool, func() {}, issueKind)
		}()
		storetest.WaitForLockWaiters(t, holder, 1)
		if err := writer.Commit(ctx); err != nil {
			t.Fatalf("commit the live write: %v", err)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("let the change go: %v", err)
		}
		if err := testwait.Receive(t, "the repair once its change was let go", walked); err != nil {
			t.Fatalf("repair: %v", err)
		}
		if repaired != 0 {
			t.Errorf("the repair wrote %d rows over the live write, want none", repaired)
		}
		requireLiveWrite(t, database, claimedUntil)
	})
	t.Run("held through the pass", func(t *testing.T) {
		t.Parallel()
		database, writer, claimedUntil := openLiveWrite(t)
		ctx := context.Background()
		if err := Cover(ctx, Deps{Store: storetest.SecondProcess(t, database), Embedder: newPlaceEmbedder(configuredIdentity)}); err != nil {
			t.Fatalf("Cover beside the held live write: %v", err)
		}
		if err := writer.Commit(ctx); err != nil {
			t.Fatalf("commit the live write: %v", err)
		}
		requireLiveWrite(t, database, claimedUntil)
	})
}

// A vector another identity made leaves the index's rows: a row embedded at its current text goes
// pending now and is embedded again under the configured identity, a row already pending keeps its
// claim, backoff and pending_since, and a second pass changes nothing. "Pending now" is read on
// the database's clock, which stamps the pass's writes: due at or before the database's now(), and
// pending since that clock as read before the pass, or later.
func TestCoverDropsAnotherIdentitysVectors(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedIssue(t, database, "FRGN", "FRGN-1", "Embedded elsewhere")
	seedIssue(t, database, "FRGN", "FRGN-2", "Pending elsewhere")
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(foreignIdentity)})
	// A title write leaves a row holding a vector as it was (embeddings_enqueue_issue), so the test
	// writes the row pending at the issue's new text as the queue's enqueue does.
	withTableTriggersOff(t, database, "issues", func(q querier) {
		mustExec(t, q, `update issues set title = 'Pending elsewhere, edited' where key = 'FRGN-2'`)
	})
	mustExec(t, database.Pool, `select embeddings_enqueue('issue', key, issue_embedding_text(title, issue_embedding_spec(key))) from issues where key = 'FRGN-2'`)
	claimedUntil := time.Now().Add(time.Hour).Truncate(time.Microsecond)
	waitingSince := time.Now().Add(-3 * time.Hour).Truncate(time.Microsecond)
	mustExec(t, database.Pool, `
		update embeddings set attempt_count = 3, next_attempt_at = $1, pending_since = $2
		where kind = 'issue' and id = 'FRGN-2'`, claimedUntil, waitingSince)

	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder}
	started := databaseNow(t, database)
	cover(t, deps)
	read := func(id string) (hasVector bool, model, embeddedHash *string, attempts int, next, pending time.Time, dueNow, pendingSinceThePass bool) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			select embedding is not null, model, embedded_hash, attempt_count, next_attempt_at, pending_since,
			       next_attempt_at <= now(), pending_since >= $2
			from embeddings where kind = 'issue' and id = $1`, id, started,
		).Scan(&hasVector, &model, &embeddedHash, &attempts, &next, &pending, &dueNow, &pendingSinceThePass); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		return
	}
	if hasVector, model, embeddedHash, attempts, next, pending, dueNow, pendingSinceThePass := read("FRGN-1"); hasVector || model != nil || embeddedHash != nil || attempts != 0 || !dueNow || !pendingSinceThePass {
		t.Errorf("FRGN-1: vector %t model %v embedded_hash %v attempts %d next %v (due now %t) pending %v (since the pass began at %v: %t); want no vector and pending from now",
			hasVector, model, embeddedHash, attempts, next, dueNow, pending, started, pendingSinceThePass)
	}
	if hasVector, model, _, attempts, next, pending, _, _ := read("FRGN-2"); hasVector || model != nil || attempts != 3 || !next.Equal(claimedUntil) || !pending.Equal(waitingSince) {
		t.Errorf("FRGN-2: vector %t model %v attempts %d next %v pending %v; want no vector and its claim, backoff and pending_since kept (3, %v, %v)", hasVector, model, attempts, next, pending, claimedUntil, waitingSince)
	}

	before := snapshotRows(t, database)
	cover(t, deps)
	if after := snapshotRows(t, database); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("a second pass changed rows:\n before %v\n after  %v", before, after)
	}

	drain(t, deps)
	var model string
	if err := database.Pool.QueryRow(ctx, `select model from embeddings where kind = 'issue' and id = 'FRGN-1'`).Scan(&model); err != nil {
		t.Fatalf("read FRGN-1's model: %v", err)
	}
	if model != configuredIdentity {
		t.Errorf("FRGN-1 model = %q after the drain, want %q", model, configuredIdentity)
	}
}

// A row confirmed dead under another identity, or under none (a row the release before 0118
// confirmed dead during the roll), gets the configured identity's attempts once; a row dead under
// the configured identity stays dead, and so does a re-admitted row once it dies again here.
func TestCoverReadmitsARowDeadUnderAnotherIdentityOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, id := range []string{"DEDA-1", "DEDA-2", "DEDA-3"} {
		seedIssue(t, database, "DEDA", id, "Title of "+id)
	}
	mustExec(t, database.Pool, `update embeddings set dead = true, confirmed_failures = 10, attempt_count = 12, dead_model = $1 where id = 'DEDA-1'`, foreignIdentity)
	mustExec(t, database.Pool, `update embeddings set dead = true, confirmed_failures = 10, attempt_count = 12, dead_model = $1 where id = 'DEDA-2'`, configuredIdentity)
	mustExec(t, database.Pool, `update embeddings set dead = true, confirmed_failures = 10, attempt_count = 12, dead_model = null where id = 'DEDA-3'`)

	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder}
	cover(t, deps)
	read := func(id string) (dead bool, deadModel *string, confirmed, attempts int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select dead, dead_model, confirmed_failures, attempt_count from embeddings where kind = 'issue' and id = $1`, id).
			Scan(&dead, &deadModel, &confirmed, &attempts); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		return
	}
	for _, id := range []string{"DEDA-1", "DEDA-3"} {
		if dead, deadModel, confirmed, attempts := read(id); dead || deadModel != nil || confirmed != 0 || attempts != 0 {
			t.Errorf("%s: dead %t dead_model %v confirmed %d attempts %d, want re-admitted with fresh counters", id, dead, deadModel, confirmed, attempts)
		}
	}
	if dead, deadModel, _, _ := read("DEDA-2"); !dead || deadModel == nil || *deadModel != configuredIdentity {
		t.Errorf("DEDA-2: dead %t dead_model %v, want still dead under the configured identity", dead, deadModel)
	}

	row := pendingRow{kind: "issue", id: "DEDA-1", contentHash: contentHashOf(t, database, "issue", "DEDA-1")}
	for row.confirmedFailures < retry.DeadLetterAttempts {
		retryRows(ctx, deps, []pendingRow{row}, true)
		row.attempts++
		row.confirmedFailures++
	}
	cover(t, deps)
	if dead, deadModel, _, _ := read("DEDA-1"); !dead || deadModel == nil || *deadModel != configuredIdentity {
		t.Errorf("DEDA-1 after dying again here: dead %t dead_model %v, want it to stay dead", dead, deadModel)
	}
}

// A row dead under embed.BedrockModel, as 0118 records every row dead before it, stays dead with
// its counters, and costs no call, on a deployment that keeps Bedrock: its other rows' vectors are
// Bedrock's too, so the pass finds nothing foreign. A switch to Azure re-admits it once.
func TestCoverLeavesARowDeadUnderBedrockDeadUntilAnotherIdentity(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, id := range []string{"BDRK-1", "BDRK-2", "BDRK-3"} {
		seedIssue(t, database, "BDRK", id, "Title of "+id)
	}
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(embed.BedrockModel)})
	mustExec(t, database.Pool, `
		update embeddings set embedding = null, model = null, embedded_hash = null, embedded_at = null,
		       dead = true, confirmed_failures = 10, attempt_count = 12, dead_model = $1
		where kind = 'issue' and id = 'BDRK-1'`, embed.BedrockModel)
	read := func() (dead bool, deadModel *string, confirmed, attempts int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select dead, dead_model, confirmed_failures, attempt_count from embeddings where kind = 'issue' and id = 'BDRK-1'`).
			Scan(&dead, &deadModel, &confirmed, &attempts); err != nil {
			t.Fatalf("read BDRK-1: %v", err)
		}
		return
	}

	bedrock := newPlaceEmbedder(embed.BedrockModel)
	cover(t, Deps{Store: database, Embedder: bedrock})
	if dead, deadModel, confirmed, attempts := read(); !dead || deadModel == nil || *deadModel != embed.BedrockModel || confirmed != 10 || attempts != 12 {
		t.Errorf("under Bedrock: dead %t dead_model %v confirmed %d attempts %d, want still dead under %s with 10 and 12", dead, deadModel, confirmed, attempts, embed.BedrockModel)
	}
	if len(bedrock.calls) != 0 {
		t.Errorf("under Bedrock the pass made %d calls, want none", len(bedrock.calls))
	}

	cover(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	if dead, deadModel, confirmed, attempts := read(); dead || deadModel != nil || confirmed != 0 || attempts != 0 {
		t.Errorf("under Azure: dead %t dead_model %v confirmed %d attempts %d, want re-admitted with fresh counters", dead, deadModel, confirmed, attempts)
	}
}

// seedForeignRows gives the database one issue embedded by another identity and one dead under
// another identity, the two rows the pass's identity steps change, and nothing pending.
func seedForeignRows(t *testing.T, database *store.Store, project string) {
	t.Helper()
	seedIssue(t, database, project, project+"-1", "Embedded elsewhere")
	seedIssue(t, database, project, project+"-2", "Died elsewhere")
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(foreignIdentity)})
	mustExec(t, database.Pool, `
		update embeddings set embedding = null, model = null, embedded_hash = null, embedded_at = null,
		       dead = true, confirmed_failures = 10, attempt_count = 12, dead_model = $1
		where kind = 'issue' and id = $2`, foreignIdentity, project+"-2")
}

// A misnamed Azure deployment answers every call 404 DeploymentNotFound, through the real
// AzureClient. Until the configured embedder has answered, the pass leaves another identity's
// vector and dead row exactly as they were, after one canary per pass and after a Run whose
// boot pass sent its canary, and the coverage report counts them lacking and failed as before;
// a throttled canary proves nothing either. Once the deployment answers, a fresh process's
// first pass drops the vector and re-admits the dead row, with one canary call.
func TestCoverLeavesAnotherIdentitysRowsUntilTheEmbedderAnswers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedForeignRows(t, database, "MISN")
	fillCounts(t, database)
	fake := &azureFake{missing: true}
	server := httptest.NewServer(fake)
	defer server.Close()
	client, err := embed.NewAzure(embed.AzureConfig{
		Endpoint:        server.URL + "/models",
		Deployment:      "embed-v-4-o",
		TokensPerMinute: 300_000,
		APIKey:          "test-key",
		HTTPClient:      server.Client(),
	})
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	deps := Deps{Store: database, Embedder: client}
	identity := client.Identity()
	before := snapshotRows(t, database)
	if items, current, lacking, failed, _ := coverage(t, database, identity); items != 2 || current != 0 || lacking != 1 || failed != 1 {
		t.Fatalf("coverage before the pass: items %d current %d lacking %d failed %d, want 2, 0, 1 lacking, 1 failed", items, current, lacking, failed)
	}
	requireUnchanged := func(when string) {
		t.Helper()
		if after := snapshotRows(t, database); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Errorf("%s changed rows:\n before %v\n after  %v", when, before, after)
		}
		if items, current, lacking, failed, _ := coverage(t, database, identity); items != 2 || current != 0 || lacking != 1 || failed != 1 {
			t.Errorf("coverage %s: items %d current %d lacking %d failed %d, want it as before: 2, 0, 1 lacking, 1 failed", when, items, current, lacking, failed)
		}
	}
	requireOneCanary := func(when string) {
		t.Helper()
		if requests := fake.take(); len(requests) != 1 || len(requests[0]) != 1 || requests[0][0] != embedCanary {
			t.Errorf("%s: Azure saw %v, want one request carrying only the canary", when, requests)
		}
	}

	cover(t, deps)
	requireUnchanged("a pass while the deployment is missing")
	requireOneCanary("a pass while the deployment is missing")

	// Run's boot pass sends its canary from a goroutine of its own, and the row reads what Run
	// left behind only once that pass has read the 404 and its loop has parked on the embedder's
	// first answer with that answer still to come (Deps.coverageParked, awaitingAnswer true). A
	// loop that took a failed canary for proof never parks there: it runs the identity steps
	// again at once and settles with nothing owed (awaitingAnswer false), which fails the row.
	reported := make(chan bool, 1)
	running := deps
	running.coverageParked = func(awaitingAnswer bool) {
		select {
		case reported <- awaitingAnswer:
		default:
		}
	}
	stop := runQueue(t, running)
	if !testwait.Receive(t, "Run's coverage loop to park after its boot pass", reported) {
		t.Fatal("Run's coverage loop settled with nothing owed while the deployment is missing: it took the failed canary for proof")
	}
	stop()
	requireUnchanged("Run while the deployment is missing")
	requireOneCanary("Run while the deployment is missing")

	fake.mu.Lock()
	fake.missing, fake.throttling = false, true
	fake.mu.Unlock()
	cover(t, deps)
	requireUnchanged("a pass whose canary is throttled")
	requireOneCanary("a pass whose canary is throttled")

	fake.mu.Lock()
	fake.throttling = false
	fake.mu.Unlock()
	cover(t, deps)
	requireOneCanary("the first pass once the deployment answers")
	var hasVector, dead bool
	if err := database.Pool.QueryRow(context.Background(), `
		select (select embedding is not null from embeddings where kind = 'issue' and id = 'MISN-1'),
		       (select dead from embeddings where kind = 'issue' and id = 'MISN-2')`).Scan(&hasVector, &dead); err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	if hasVector || dead {
		t.Errorf("once the deployment answers: MISN-1 vector %t, MISN-2 dead %t; want the vector dropped and the row re-admitted", hasVector, dead)
	}
	if items, current, lacking, failed, _ := coverage(t, database, identity); items != 2 || current != 0 || lacking != 2 || failed != 0 {
		t.Errorf("coverage once the deployment answers: items %d current %d lacking %d failed %d, want 2, 0, 2 lacking, 0 failed", items, current, lacking, failed)
	}
}

// An Embed this process's queue made that succeeded proves the configured embedder: the pass
// then drops another identity's vector and re-admits its dead row with no canary call.
func TestASuccessfulEmbedProvesTheEmbedderForThePass(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedForeignRows(t, database, "PRVN")
	seedIssue(t, database, "PRVN", "PRVN-3", "Pending here")
	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder, proven: newProof()}
	drain(t, deps)
	if !deps.embedderProven() {
		t.Fatal("a drain that embedded PRVN-3 did not record the embedder as proven")
	}
	calls := len(embedder.calls)

	cover(t, deps)
	if len(embedder.calls) != calls {
		t.Errorf("the pass called the embedder %d more times, want 0: %v", len(embedder.calls)-calls, embedder.calls[calls:])
	}
	var hasVector, dead bool
	if err := database.Pool.QueryRow(context.Background(), `
		select (select embedding is not null from embeddings where kind = 'issue' and id = 'PRVN-1'),
		       (select dead from embeddings where kind = 'issue' and id = 'PRVN-2')`).Scan(&hasVector, &dead); err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	if hasVector || dead {
		t.Errorf("PRVN-1 vector %t, PRVN-2 dead %t; want the vector dropped and the row re-admitted", hasVector, dead)
	}
}

// seedCoverageWork gives a database every kind of work the pass does, the same in any database it
// is called on: 1,200 issues no trigger saw (more than two statements' worth), and among 40 the
// triggers did see, 10 stale, 10 embedded by another identity and 10 dead under one.
func seedCoverageWork(t *testing.T, database *store.Store) {
	t.Helper()
	withTriggersOff(t, database, func(q querier) {
		mustExec(t, q, `insert into projects (key, name, default_assignee) values ('CONC', 'Test', 'alice')`)
		mustExec(t, q, `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'CONC-' || n, 'CONC', n, 'Unseen ' || n, '{"kind":"user","id":"alice"}', 'A' from generate_series(1, 1200) n`)
	})
	seedManyIssues(t, database, "CONC", 40, func(i int) string { return fmt.Sprintf("Seen %d", i) })
	withTriggersOff(t, database, func(q querier) {
		mustExec(t, q, `update issues set title = title || ', restored' where number between 1201 and 1210`)
	})
	mustExec(t, database.Pool, `
		update embeddings set embedding = $1::vector, model = $2, embedded_hash = content_hash, embedded_at = now()
		where id in (select key from issues where number between 1211 and 1220)`, embed.Literal(oneVector()), foreignIdentity)
	mustExec(t, database.Pool, `
		update embeddings set dead = true, confirmed_failures = 10, dead_model = $1
		where id in (select key from issues where number between 1221 and 1230)`, foreignIdentity)
}

// normalizedRows is every embeddings row without its timestamps or xmin, which differ between
// two databases however equal their work was.
func normalizedRows(t *testing.T, database *store.Store) map[string]rowState {
	t.Helper()
	rows := snapshotRows(t, database)
	for key, row := range rows {
		row.nextAttemptAt, row.pendingSince, row.embeddedAt, row.xmin = "", "", "", ""
		rows[key] = row
	}
	return rows
}

// Two passes at once, in two processes, finish and leave the state one pass leaves.
func TestTwoConcurrentPassesLeaveTheStateOnePassLeaves(t *testing.T) {
	t.Parallel()
	single := storetest.Open(t)
	seedCoverageWork(t, single)
	cover(t, Deps{Store: single, Embedder: newPlaceEmbedder(configuredIdentity)})

	concurrent := storetest.Open(t)
	seedCoverageWork(t, concurrent)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, database := range []*store.Store{concurrent, storetest.SecondProcess(t, concurrent)} {
		wg.Go(func() {
			errs[i] = Cover(context.Background(), Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
		})
	}
	testwait.Returns(t, "both processes' coverage passes to return", wg.Wait)
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent pass %d: %v", i, err)
		}
	}

	want, got := normalizedRows(t, single), normalizedRows(t, concurrent)
	if len(want) != 1240 || len(got) != len(want) {
		t.Fatalf("%d rows after two concurrent passes, %d after one; want 1,240 each", len(got), len(want))
	}
	for key, row := range want {
		if got[key] != row {
			t.Errorf("%s: two passes left %+v, one left %+v", key, got[key], row)
		}
	}
}

// modelOf is the identity of the vector the row holds, empty when it holds none.
func modelOf(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	var model string
	if err := database.Pool.QueryRow(context.Background(), `
		select case when embedding is null then '' else coalesce(model, '') end from embeddings where kind = 'issue' and id = $1`, id).Scan(&model); err != nil {
		t.Fatalf("read %s's model: %v", id, err)
	}
	return model
}

// commitForeignVector writes id a vector of foreignIdentity at its current text, as an
// old-configuration process's commitEmbeddings does during a rolling deploy.
func commitForeignVector(t *testing.T, database *store.Store, id string) {
	t.Helper()
	mustExec(t, database.Pool, `
		update embeddings set embedding = $1::vector, model = $2, embedded_hash = content_hash, embedded_at = now()
		where kind = 'issue' and id = $3`, embed.Literal(oneVector()), foreignIdentity, id)
}

// A rolling deploy that changes the identity converges: the boot pass found another identity's
// rows, so the coverage loop runs the identity steps again after identityRecheckInterval, and a
// vector the old configuration's process commits after the boot pass is dropped by that run and
// embedded again under the new identity.
//
// The recheck waits identityRecheckInterval, plus its jitter, on the queue's clock (Deps.Clock),
// a fake here. Once the boot pass has ended and the scan loop rests, that clock holds the
// recheck's timer and no other, at a moment the test reads and holds to the interval
// (armedRecheck); the test moves the clock there, and nothing else drops the vector the old
// configuration commits once the boot pass has ended.
func TestTheIdentityRecheckDropsAVectorTheOldConfigurationCommitsAfterTheBootPass(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "ROLL", "ROLL-1", "Rolling title")
	seedIssue(t, database, "ROLL", "ROLL-2", "Embedded before the roll")
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(foreignIdentity)})
	mustExec(t, database.Pool, `update embeddings set embedding = null, model = null, embedded_hash = null, next_attempt_at = now() where id = 'ROLL-1'`)
	fake := newQueueClock(t, database)
	booted := fake.Now()
	loop := newScanLoop(fake)
	parked := make(chan struct{})
	loop.start(t, context.Background(), Deps{Store: database, Embedder: newSyncEmbedder(configuredIdentity), coverageParked: closeOnceSettled(parked)})
	// The boot pass has ended (its loop parked), so no step of it can be what drops the vector
	// below. It dropped ROLL-2's vector, and once the scan loop rests the queue has embedded both
	// rows here: the scan that drop earned is held to its gap, which the test moves the clock to.
	testwait.Receive(t, "the coverage loop to park after its boot pass", parked)
	loop.rest(t, "the scan loop to rest once the boot pass's rows are embedded")
	if one, two := modelOf(t, database, "ROLL-1"), modelOf(t, database, "ROLL-2"); one != configuredIdentity || two != configuredIdentity {
		t.Fatalf("after the boot pass and the boot drain ROLL-1's vector is %q's and ROLL-2's %q's, want both embedded here, under %q", one, two, configuredIdentity)
	}
	commitForeignVector(t, database, "ROLL-1")
	fake.Set(armedRecheck(t, fake, booted))
	loop.until(t, "ROLL-1 dropped by the recheck and embedded again here (the identity of its vector)", func() (string, bool) {
		model := modelOf(t, database, "ROLL-1")
		return model, model == configuredIdentity
	})
}

// A vector another identity commits is dropped whenever it lands, not only while an earlier pass
// had already found rows of that identity: here the boot pass finds none, and the vector lands
// after it. Nothing but the identity steps would take it back - the scan selects only rows whose
// embedded_hash is distinct from content_hash, which this row's is not, and search compares a
// stored vector only with a query vector of its own identity - so without them the issue would
// be matched by no meaning search for the life of the process. The recheck is reached as in the
// test above: the test reads its moment on the queue's clock and moves the clock there.
func TestTheIdentityRecheckDropsAVectorCommittedAfterAPassThatFoundNone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "CLEAN", "CLEAN-1", "Embedded here at boot")
	fake := newQueueClock(t, database)
	booted := fake.Now()
	loop := newScanLoop(fake)
	parked := make(chan struct{})
	loop.start(t, context.Background(), Deps{Store: database, Embedder: newSyncEmbedder(configuredIdentity), coverageParked: closeOnceSettled(parked)})
	// The boot drain embeds the issue here, so the boot pass's look for rows of another identity
	// finds none: the database holds one row and this process made its vector. The boot pass has
	// also ended (its loop parked), so only a recheck can drop the vector committed below.
	testwait.Receive(t, "the coverage loop to park after its boot pass", parked)
	loop.rest(t, "the scan loop to rest once the boot drain is done")
	if model := modelOf(t, database, "CLEAN-1"); model != configuredIdentity {
		t.Fatalf("after the boot pass and the boot drain CLEAN-1's vector is %q's, want it embedded here, under %q", model, configuredIdentity)
	}
	commitForeignVector(t, database, "CLEAN-1")
	fake.Set(armedRecheck(t, fake, booted))
	loop.until(t, "CLEAN-1's foreign vector dropped and embedded again here (the identity of its vector)", func() (string, bool) {
		model := modelOf(t, database, "CLEAN-1")
		return model, model == configuredIdentity
	})
}

// coveragePark is one wait Run's coverage loop settled into (Deps.coverageParked): whether it
// waits on the embedder's first answer, and the queue's clock as it settled.
type coveragePark struct {
	awaitingAnswer bool
	now            time.Time
}

// A boot pass that skipped the identity steps because the embedder had not answered its canary
// runs them as soon as the queue's first embed succeeds, not identityRecheckInterval later.
//
// The queue's clock (Deps.Clock) is a fake that starts retry.Delay(1) behind the database's: the
// retry the queue stamps ANSR-1 with, that delay past its own clock at the failure (retryRows), is
// then due on the database's clock as it is written, so the scan that retries it waits on the
// queue's clock alone. The test reads that stamp and the moment the scan loop arms for the retry,
// the later of it and the scan's floor, and moves the clock to the scan loop's waits and to
// nothing else: never to the coverage loop's recheck, which stays armed identityRecheckInterval
// or more after the boot pass began. So the identity steps that drop ANSR-2's vector are the ones
// the first answer woke, and the coverage loop settles after them at a moment of that clock
// before the recheck's, less than identityRecheckInterval after the first answer.
func TestTheIdentityStepsRunOnceTheQueueFirstEmbeds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedIssue(t, database, "ANSR", "ANSR-1", "Pending here")
	seedIssue(t, database, "ANSR", "ANSR-2", "Embedded elsewhere")
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(foreignIdentity)})
	mustExec(t, database.Pool, `update embeddings set embedding = null, model = null, embedded_hash = null, next_attempt_at = now() where id = 'ANSR-1'`)
	embedder := newSyncEmbedder(configuredIdentity)
	embedder.setErr(errors.New("simulated: the deployment does not answer yet"))
	fake := clocktest.New(databaseNow(t, database).Add(-retry.Delay(1)))
	booted := fake.Now()
	loop := newScanLoop(fake)
	parks := make(chan coveragePark, 4)
	loop.start(t, ctx, Deps{Store: database, Embedder: embedder, coverageParked: func(awaitingAnswer bool) {
		select {
		case parks <- coveragePark{awaitingAnswer: awaitingAnswer, now: fake.Now()}:
		default:
		}
	}})

	// Two canaries fail: the boot pass's, after which its loop parks on the embedder's first
	// answer, and the one confirming ANSR-1's own failed embed, after which the row is retried.
	if park := testwait.Receive(t, "the coverage loop to park after its boot pass", parks); !park.awaitingAnswer {
		t.Fatal("the coverage loop settled with nothing owed while the embedder does not answer: its boot pass did not skip the identity steps")
	}
	retried := loop.next(t, "the scan loop's wait for ANSR-1's retry")
	claim, found := claimOf(t, database, "issue", "ANSR-1")
	if !found {
		t.Fatal("ANSR-1 holds no claim after its failed embed, want the retry written to it")
	}
	attempts, retryAt, dueOnTheDatabase := claim.attempts, claim.until, !claim.live
	if want := booted.Add(retry.Delay(1)); attempts != 1 || !retryAt.Equal(want) || !dueOnTheDatabase {
		t.Fatalf("ANSR-1 after its failed embed: attempt %d, retried at %v (due on the database's clock: %t); want attempt 1 retried at %v, retry.Delay(1) (%v) past the queue's clock at the failure, a moment the database's clock has reached",
			attempts, retryAt, dueOnTheDatabase, want, retry.Delay(1))
	}
	want := booted.Add(retryInterval)
	if retryAt.After(want) {
		want = retryAt
	}
	if !retried.armed || !retried.at.Equal(want) {
		t.Fatalf("after ANSR-1's failed embed the scan loop reports %v, want its timer armed for %v: the later of the retry (%v) and the scan's floor, retryInterval after the pass on the queue's clock", retried, want, retryAt)
	}
	armed := fake.Armed()
	if len(armed) != 2 || !armed[0].Equal(retried.at) {
		t.Fatalf("the queue's clock holds the timers %v, want the scan loop's for the retry (%v) and the coverage loop's next recheck after it", armed, retried.at)
	}
	recheck := armed[1]
	requireRecheck(t, recheck, booted)
	if got := embedder.canaryCalls(); got < 2 {
		t.Fatalf("the embedder saw %d canaries, want the boot pass's and the one confirming ANSR-1's failed embed", got)
	}
	if got := modelOf(t, database, "ANSR-2"); got != foreignIdentity {
		t.Fatalf("ANSR-2 holds %q before the embedder answered, want the foreign vector left in place", got)
	}

	// The first answer: the pass the retry's timer starts embeds ANSR-1.
	embedder.setErr(nil)
	answered := retried.at
	loop.fire(retried)
	loop.until(t, "ANSR-2's foreign vector dropped and embedded again here (the identity of its vector)", func() (string, bool) {
		model := modelOf(t, database, "ANSR-2")
		return model, model == configuredIdentity
	})
	park := testwait.Receive(t, "the coverage loop to park after the identity steps the first answer woke", parks)
	if park.awaitingAnswer || !park.now.Before(recheck) || park.now.Sub(answered) >= identityRecheckInterval {
		t.Errorf("after the first answer at %v the coverage loop settled at %v (awaiting an answer: %t); want it settled with nothing owed before its recheck at %v, less than identityRecheckInterval (%v) after the first answer",
			answered, park.now, park.awaitingAnswer, recheck, identityRecheckInterval)
	}
	if now := fake.Now(); !now.Before(recheck) {
		t.Errorf("the queue's clock stands at %v, at or past the recheck armed for %v: the test moved it to a timer that is not the scan loop's", now, recheck)
	}
}

// issueWritten is the created_at of issue key: the moment a lacking issue ages from when it has no
// embeddings row, or a row that has waited since before the issue was written (Coverage).
func issueWritten(t *testing.T, database *store.Store, key string) time.Time {
	t.Helper()
	var written time.Time
	if err := database.Pool.QueryRow(context.Background(), `select created_at from issues where key = $1`, key).Scan(&written); err != nil {
		t.Fatalf("read when %s was written: %v", key, err)
	}
	return written
}

// requireAgedFrom fails t unless oldest is the age, in whole seconds, of a wait that began at
// from, as a Coverage that ran between before and after on the database's clock (databaseNow)
// reads it: Coverage floors its statement's now() less the oldest wait's start, and that now()
// lies between the two readings. The ages a test stages are hours, and the bounds are those hours
// plus the time the call took and no more, so a slow call widens them without putting a correct
// age outside them, and an age read from another column or another clock falls outside them.
func requireAgedFrom(t *testing.T, what string, oldest *int64, from, before, after time.Time) {
	t.Helper()
	low, high := int64(before.Sub(from)/time.Second), int64(after.Sub(from)/time.Second)
	if oldest == nil || *oldest < low || *oldest > high {
		age := "none"
		if oldest != nil {
			age = fmt.Sprintf("%d s", *oldest)
		}
		t.Errorf("%s = %s, want %d to %d s: the wait from %s, read between %s and %s on the database's clock", what, age, low, high,
			from.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano), after.Format(time.RFC3339Nano))
	}
}

// Coverage over every state an item can be in: no row (aging from when it was written), stale
// hash, another identity's vector, no vector, dead, current; then with no embedder; then an empty
// backlog. Each oldest age is held between the ages the wait had on the database's clock just
// before the report and just after it (requireAgedFrom).
func TestCoverageCountsEveryStateAnItemCanBeIn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	withTriggersOff(t, database, func(q querier) {
		mustExec(t, q, `insert into projects (key, name, default_assignee) values ('CVRG', 'Test', 'alice')`)
		mustExec(t, q, `
			insert into issues (key, project_key, number, title, created_by, rank, created_at)
			values ('CVRG-1', 'CVRG', 1, 'No row', '{"kind":"user","id":"alice"}', 'A', now() - interval '2 hours')`)
	})
	for i, title := range []string{"Current", "Stale", "Foreign", "No vector", "Dead"} {
		seedIssue(t, database, "CVRG", fmt.Sprintf("CVRG-%d", i+2), title)
	}
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	withTriggersOff(t, database, func(q querier) {
		mustExec(t, q, `update issues set title = 'Stale, restored' where key = 'CVRG-3'`)
	})
	fillCounts(t, database)
	mustExec(t, database.Pool, `update embeddings set model = $1 where id = 'CVRG-4'`, foreignIdentity)
	mustExec(t, database.Pool, `update embeddings set embedding = null where id = 'CVRG-5'`)
	mustExec(t, database.Pool, `update embeddings set embedding = null, embedded_hash = null, dead = true, dead_model = $1 where id = 'CVRG-6'`, configuredIdentity)
	// Foreign's row waited longer than the item has existed: its age counts from the item's
	// write. No vector's row became pending after it: its age counts from pending_since.
	mustExec(t, database.Pool, `update embeddings set pending_since = now() - interval '5 hours' where id = 'CVRG-4'`)
	mustExec(t, database.Pool, `update issues set created_at = now() - interval '3 hours' where key in ('CVRG-4', 'CVRG-5')`)
	mustExec(t, database.Pool, `update embeddings set pending_since = now() - interval '30 minutes' where id = 'CVRG-5'`)

	before := databaseNow(t, database)
	report, err := Coverage(ctx, database, configuredIdentity)
	after := databaseNow(t, database)
	if err != nil {
		t.Fatalf("Coverage: %v", err)
	}
	if report.Identity == nil || *report.Identity != configuredIdentity || report.Place == nil || *report.Place != "azure" || report.Model == nil || *report.Model != "embed-v-4-0" {
		t.Errorf("identity %v place %v model %v, want %q, azure, embed-v-4-0", report.Identity, report.Place, report.Model, configuredIdentity)
	}
	issues := report.Kinds.Issue
	if issues.Items != 6 || issues.Current != 1 || issues.Lacking != 4 || issues.Failed != 1 {
		t.Errorf("issue counts %+v, want 6 items, 1 current, 4 lacking, 1 failed", issues)
	}
	requireAgedFrom(t, "oldest lacking (Foreign, aged from its write)", issues.OldestLackingSeconds, issueWritten(t, database, "CVRG-4"), before, after)
	if report.Total != issues {
		t.Errorf("total %+v, want the issue counts %+v (no other kind has items)", report.Total, issues)
	}

	// No row's own age counts from its write.
	mustExec(t, database.Pool, `update issues set created_at = now() where key in ('CVRG-4', 'CVRG-5')`)
	before = databaseNow(t, database)
	_, _, _, _, oldest := coverage(t, database, configuredIdentity)
	after = databaseNow(t, database)
	requireAgedFrom(t, "oldest lacking (No row, aged from its write)", oldest, issueWritten(t, database, "CVRG-1"), before, after)

	unconfigured, err := Coverage(ctx, database, "")
	if err != nil {
		t.Fatalf("Coverage with no embedder: %v", err)
	}
	if unconfigured.Identity != nil || unconfigured.Place != nil || unconfigured.Model != nil {
		t.Errorf("no embedder: identity %v place %v model %v, want all null", unconfigured.Identity, unconfigured.Place, unconfigured.Model)
	}
	if got := unconfigured.Total; got.Items != 6 || got.Current != 0 || got.Failed != 1 || got.Lacking != 5 {
		t.Errorf("no embedder: total %+v, want 6 items, 0 current, 1 failed, 5 lacking", got)
	}
}

func TestCoverageOfAnEmptyBacklogHasNoOldestAge(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seeded := seedEveryKind(t, database.Pool, "EMPT")
	fillCounts(t, database)
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(foreignIdentity)})
	report, err := Coverage(context.Background(), database, foreignIdentity)
	if err != nil {
		t.Fatalf("Coverage: %v", err)
	}
	if report.Place == nil || *report.Place != "bedrock" || report.Model == nil || *report.Model != foreignIdentity {
		t.Errorf("place %v model %v, want bedrock and %q", report.Place, report.Model, foreignIdentity)
	}
	if got := report.Total; got.Items != int64(seeded) || got.Current != got.Items || got.Lacking != 0 || got.Failed != 0 || got.OldestLackingSeconds != nil {
		t.Errorf("total %+v, want %d items all current and no oldest age", got, seeded)
	}
	for kind, counts := range map[string]int64{
		"issue": report.Kinds.Issue.Items, "document_block": report.Kinds.DocumentBlock.Items,
		"comment_block": report.Kinds.CommentBlock.Items, "ask_part": report.Kinds.AskPart.Items,
		"message_block": report.Kinds.MessageBlock.Items,
	} {
		want := int64(1)
		if kind == "ask_part" {
			want = 2
		}
		if counts != want {
			t.Errorf("%s items = %d, want %d", kind, counts, want)
		}
	}
}

// notIndexedCountsOf is the report's uncovered kinds as kind to items, holding the list to
// notIndexedKinds: every one of them, once, in the order the report declares.
func notIndexedCountsOf(t *testing.T, report model.SearchCoverage) map[string]int64 {
	t.Helper()
	if len(report.NotIndexed) != len(notIndexedKinds) {
		t.Fatalf("not_indexed = %+v, want one row for each of the %d kinds the report covers nothing of",
			report.NotIndexed, len(notIndexedKinds))
	}
	counts := make(map[string]int64, len(report.NotIndexed))
	for position, row := range report.NotIndexed {
		if want := notIndexedKinds[position].kind; row.Kind != want {
			t.Fatalf("not_indexed[%d] names %q, want %q: %+v", position, row.Kind, want, report.NotIndexed)
		}
		counts[row.Kind] = row.Items
	}
	return counts
}

// The report names every kind of node it covers nothing of - a component, a session, a document
// version, a result and a handoff - with how many of that kind the database holds, read from
// the table that holds it. A kind the database holds none of is named at 0 rather than left
// out: on a database where every covered kind is complete, as this one is, a reader of a report
// carrying the covered kinds alone cannot tell a kind nothing indexes from a covered kind with
// nothing left to embed. None of them is in a total, and none changes a covered kind's counts.
func TestCoverageNamesEveryKindItCoversNothingOfWithItsCount(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seeded := seedEveryKind(t, database.Pool, "NIDX")
	fillCounts(t, database)
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	ctx := context.Background()

	report, err := Coverage(ctx, database, configuredIdentity)
	if err != nil {
		t.Fatalf("Coverage: %v", err)
	}
	if got := report.Total; got.Items != int64(seeded) || got.Current != got.Items || got.Lacking != 0 || got.Failed != 0 {
		t.Fatalf("total %+v, want the %d seeded items all current, so an uncovered kind is the only gap", got, seeded)
	}
	empty := notIndexedCountsOf(t, report)
	for _, kind := range []string{"component", "session", "result", "handoff"} {
		if empty[kind] != 0 {
			t.Errorf("not_indexed %s = %d before one is written, want it named at 0 rather than left out", kind, empty[kind])
		}
	}
	// The seeded project document holds two versions, and neither is an item of a covered kind:
	// the index holds windows of a document's current blocks alone.
	if empty["document_version"] != 2 {
		t.Errorf("not_indexed document_version = %d, want the 2 versions the seeded document holds", empty["document_version"])
	}

	var document string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where project_key = 'NIDX'`).Scan(&document); err != nil {
		t.Fatalf("read the seeded document: %v", err)
	}
	mustExec(t, database.Pool, `insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
		values ('NIDX', 1, 'ship/arch', 'main', 1, '{"kind":"system","id":"test"}')`)
	mustExec(t, database.Pool, `insert into architecture_snapshots (id, project_key, commit, files) values (900, 'NIDX', 'c1', '{}')`)
	mustExec(t, database.Pool, `insert into components (project_key, id, title, prose, snapshot_id, source_id)
		values ('NIDX', 'navigation', 'Navigation', 'The instruments the ship steers by.', 900, 1)`)
	mustExec(t, database.Pool, `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"session_id":"s-navigator"},{"session_id":"s-helm"}]'::jsonb, now(), now() + interval '5 seconds')`)
	mustExec(t, database.Pool, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
			check_version, check_sha256, role, commit_sha, verdict, actor)
		values ('NIDX-1', 'NIDX-1', $1::uuid, 'k1', 1, 'a-check-sha', 'tester', repeat('a', 40), 'pass',
		        '{"kind":"user","id":"alice"}'::jsonb)`, document)
	mustExec(t, database.Pool, `insert into handoffs (issue_key, phase, version, body, author)
		values ('NIDX-1', 'implement', 1, '{}', '{"kind":"user","id":"alice"}'::jsonb)`)

	after, err := Coverage(ctx, database, configuredIdentity)
	if err != nil {
		t.Fatalf("Coverage after the writes: %v", err)
	}
	for kind, want := range map[string]int64{
		"component": 1, "session": 2, "document_version": 2, "result": 1, "handoff": 1,
	} {
		if got := notIndexedCountsOf(t, after)[kind]; got != want {
			t.Errorf("not_indexed %s = %d, want the %d its own table holds", kind, got, want)
		}
	}
	if after.Total != report.Total {
		t.Errorf("total %+v, want the %+v it was: a kind the report covers nothing of is in no total", after.Total, report.Total)
	}
	if after.Kinds != report.Kinds {
		t.Errorf("kinds %+v, want the %+v they were", after.Kinds, report.Kinds)
	}
}

// The pass never brings back a whole-text row the block index retired: the kinds the windows
// replaced have no source table, so no statement of the pass inserts one, and a database whose
// items all hold windows reads as covered with the whole-text rows gone. Without this the pass
// would re-insert every retired row at every boot and pay an embedder for each.
func TestTheCoveragePassDoesNotRestoreRetiredWholeTextRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seeded := seedEveryKind(t, database.Pool, "RTRD")
	fillCounts(t, database)
	// The rows the release before this one's triggers wrote, which its block index has retired
	// now that every owner holds a window.
	items := snapshotRows(t, database)
	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder}
	drain(t, deps)

	cover(t, deps)
	cover(t, deps)
	drain(t, deps)
	after := snapshotRows(t, database)
	if len(after) != len(items) {
		t.Fatalf("%d rows after two passes, %d before: %v", len(after), len(items), slices.Sorted(maps.Keys(after)))
	}
	for key := range after {
		if _, seededRow := items[key]; !seededRow {
			t.Errorf("the pass added %s, a row no indexer wrote", key)
		}
	}
	if got, current, _, _, _ := coverage(t, database, configuredIdentity); got != int64(seeded) || current != got {
		t.Errorf("coverage = %d items, %d current; want the %d windows and the issue, all current", got, current, seeded)
	}
}

// pausingProxy forwards one Postgres connection's bytes between the client and the server, and
// the first time the server sends a DataRow message longer than pauseOver bytes, forwards that
// message and stops forwarding the server's messages on that connection until release is closed.
// The client then holds an open cursor (it has its first row and waits for the rest) for as long
// as the test wants: Postgres computes an UPDATE ... RETURNING whole before it sends any row, so
// only the client's side of a transfer can be held open.
type pausingProxy struct {
	listener  net.Listener
	server    string
	pauseOver int
	paused    chan struct{}
	release   chan struct{}
	once      sync.Once
}

func startPausingProxy(t *testing.T, server string, pauseOver int) *pausingProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the proxy: %v", err)
	}
	p := &pausingProxy{listener: listener, server: server, pauseOver: pauseOver, paused: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go p.serve(client)
		}
	}()
	return p
}

func (p *pausingProxy) serve(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp", p.server)
	if err != nil {
		return
	}
	defer server.Close()
	go func() { _, _ = io.Copy(server, client) }()
	// Every message the server sends is a type byte and a length that counts itself.
	header := make([]byte, 5)
	for {
		if _, err := io.ReadFull(server, header); err != nil {
			return
		}
		length := int(binary.BigEndian.Uint32(header[1:]))
		body := make([]byte, length-4)
		if _, err := io.ReadFull(server, body); err != nil {
			return
		}
		if _, err := client.Write(append(header, body...)); err != nil {
			return
		}
		if header[0] == 'D' && length > p.pauseOver {
			first := false
			p.once.Do(func() { first = true })
			if first {
				close(p.paused)
				<-p.release
			}
		}
	}
}

// Run's coverage pass and its scan loop run side by side, so each must hold a connection of its
// own: the pass is never refused as a second connection of one caller (poolguard.ErrNestedAcquire)
// because the scan loop has a cursor open at that moment, which ends the pass until the next tick,
// 10 minutes later, and leaves content no trigger saw with no vector of its own. Here the scan
// loop's claim has received its first row (a long title) and waits for the rest, cursor open,
// while the pass's insert of the issue row it would add waits on an uncommitted insert of that
// same row. The insert commits, the pass's next statement - the repair of the issue whose title
// changed with the triggers off - starts while the claim's cursor is still open, and the pass
// must still reach that issue, which the scan then embeds.
//
// The order is read, not timed: the test lets the claim's rows go only once the repaired row
// holds the title the triggers never saw, so the repair ran while the cursor was open. The queue
// runs on a fake clock (Deps.Clock), which the test moves to the gap the scan loop holds the
// pass's rows to (scanLoop.until).
func TestRunsCoveragePassIsNotRefusedWhileTheScanLoopHoldsACursor(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const blockedTitle = "Issue whose row an open transaction is inserting"
	longTitle := strings.Repeat("long pending title ", 1600)
	withTriggersOff(t, database, func(q querier) {
		mustExec(t, q, `insert into projects (key, name, default_assignee) values ('SIDE', 'Test', 'alice')`)
		mustExec(t, q, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('SIDE-1', 'SIDE', 1, $1, '{"kind":"user","id":"alice"}', 'A')`, blockedTitle)
	})
	// SIDE-3 is the content no trigger saw: its row is embedded at the title a trigger did see,
	// and its title then changes with the triggers off, so only the pass's repair statement
	// reaches the title it holds now. It is seeded and embedded before SIDE-2, so the scan
	// loop's first claim holds the long title alone.
	seedIssue(t, database, "SIDE", "SIDE-3", "Title the trigger saw")
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	withTriggersOff(t, database, func(q querier) {
		mustExec(t, q, `update issues set title = 'Title changed with the triggers off' where key = 'SIDE-3'`)
	})
	seedIssue(t, database, "SIDE", "SIDE-2", longTitle)
	fillCounts(t, database)

	// Run reaches the database through the proxy, which holds the scan loop's claim open once
	// the claim's row, the only message longer than the long title, reaches the client.
	config := database.Pool.Config().Copy()
	proxy := startPausingProxy(t, net.JoinHostPort(config.ConnConfig.Host, strconv.Itoa(int(config.ConnConfig.Port))), len(longTitle))
	released := false
	releaseProxy := func() {
		if !released {
			released = true
			close(proxy.release)
		}
	}
	defer releaseProxy()
	proxyHost, proxyPort, _ := net.SplitHostPort(proxy.listener.Addr().String())
	port, _ := strconv.Atoi(proxyPort)
	config.ConnConfig.Host, config.ConnConfig.Port = proxyHost, uint16(port)
	config.ConnConfig.TLSConfig, config.ConnConfig.Fallbacks = nil, nil
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool through the proxy: %v", err)
	}
	proxied := &store.Store{Pool: store.NewPool(opened)}
	defer testwait.Returns(t, "every connection of the pool through the proxy to come back, so the pool closes", proxied.Pool.Close)

	// The pass's insert of the issue kind's missing rows waits on this one.
	insert, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the inserting transaction: %v", err)
	}
	defer func() { _ = insert.Rollback(ctx) }()
	if _, err := insert.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash)
		values ('issue', 'SIDE-1', $1::text, encode(sha256(convert_to($1::text, 'UTF8')), 'hex'))`, blockedTitle); err != nil {
		t.Fatalf("insert SIDE-1's row uncommitted: %v", err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	loop := newScanLoop(newQueueClock(t, database))
	stop := loop.start(t, runCtx, Deps{Store: proxied, Embedder: newPlaceEmbedder(configuredIdentity)})
	defer func() {
		cancel()
		releaseProxy()
		stop()
	}()

	testwait.Receive(t, "the scan loop's claim of SIDE-2 to reach the client", proxy.paused)
	// The pass's insert of the issue kind's missing rows queues behind the test's uncommitted one.
	storetest.WaitForLockWaiters(t, insert, 1)
	if err := insert.Commit(ctx); err != nil {
		t.Fatalf("commit SIDE-1's row: %v", err)
	}
	// The pass's insert goes through on that commit, and its next statement, the repair of SIDE-3,
	// runs while the claim's cursor is still open: the proxy lets the claim's rows go only below.
	testwait.Until(t, "the pass to repair SIDE-3 while the scan loop's claim holds its cursor open (the text SIDE-3's row holds)", func() (string, bool) {
		text, _ := issueRow(t, database, "SIDE-3")
		return text, text == "Title changed with the triggers off"
	})
	releaseProxy()

	loop.until(t, "all 3 items current after Run's pass: the coverage pass reached the issue no trigger saw (items, current, lacking, failed)", func() (string, bool) {
		items, current, lacking, failed, _ := coverage(t, database, configuredIdentity)
		return fmt.Sprint(items, current, lacking, failed), items == 3 && current == 3
	})
}
