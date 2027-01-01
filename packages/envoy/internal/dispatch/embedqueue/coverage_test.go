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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/kepttriggers"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	configuredIdentity = "azure:example.services.ai.azure.com/embed-v-4-0"
	foreignIdentity    = embed.BedrockModel
)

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

type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const syncVersionCountsSQL = `
	insert into artifact_version_counts as kept (artifact_id, version_count)
	select a.id, (select count(*) from artifact_versions v where v.artifact_id = a.id)
	  from artifacts a
	    on conflict (artifact_id) do update set version_count = excluded.version_count
	 where kept.version_count is distinct from excluded.version_count`

func withTriggersOff(t *testing.T, database *store.Store, fn func(q querier)) {
	t.Helper()
	withTablesTriggersOff(t, database, []string{"issues", "artifacts", "artifact_versions", "embeddings"}, fn)
}

func withTableTriggersOff(t *testing.T, database *store.Store, table string, fn func(q querier)) {
	t.Helper()
	withTablesTriggersOff(t, database, []string{table}, fn)
}

func withTablesTriggersOff(t *testing.T, database *store.Store, tables []string, fn func(q querier)) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that turns triggers off on %v: %v", tables, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, table := range tables {
		mustExec(t, tx, "alter table "+table+" disable trigger user")
	}
	fn(tx)
	if slices.Contains(tables, "artifact_versions") {
		mustExec(t, tx, syncVersionCountsSQL)
	}
	for _, table := range tables {
		mustExec(t, tx, "alter table "+table+" enable trigger user")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the writes to %v with triggers off: %v", tables, err)
	}
}

func mustExec(t testing.TB, q querier, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", strings.TrimSpace(sql), err)
	}
}

func mustMaintain(t *testing.T, pool *store.Pool, sql string) {
	t.Helper()
	if err := testdb.ExecSetupMaintenance(context.Background(), pool, sql); err != nil {
		t.Fatalf("%s: %v", strings.TrimSpace(sql), err)
	}
}

type seededItems struct {
	issueKey                   string
	document, comment, message string
	unanswered, answered       string
}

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

func enqueueWindow(t *testing.T, q querier, kind, ownerKey, suffix, text string, covers ...string) {
	t.Helper()
	mustExec(t, q, `select embeddings_enqueue_window($1, $2, $3, $4)`, kind, ownerKey+"#"+suffix, text, covers)
}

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

func seedWindowsAgain(t *testing.T, database *store.Store) {
	t.Helper()
	mustExec(t, database.Pool, `
		select embeddings_enqueue_window(kind, id, text_snapshot, covers)
		from embeddings where covers is not null`)
}

func drain(t *testing.T, deps Deps) {
	t.Helper()
	for range 1000 {
		succeeded, failed, blocked, throttled, err := testBatch(t, context.Background(), deps)
		if err != nil || failed != 0 || blocked || throttled {
			t.Fatalf("ProcessBatch = %d, %d, %v, %v, %v", succeeded, failed, blocked, throttled, err)
		}
		if succeeded == 0 {
			return
		}
	}
	t.Fatal("drain never emptied the queue")
}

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
	if err := testCover(t, context.Background(), deps); err != nil {
		t.Fatalf("Cover: %v", err)
	}
}

func coverage(t testing.TB, database *store.Store, identity string) (items, current, lacking, failed int64, oldest *int64) {
	t.Helper()
	report, err := Coverage(context.Background(), database, identity)
	if err != nil {
		t.Fatalf("Coverage: %v", err)
	}
	return report.Total.Items, report.Total.Current, report.Total.Lacking, report.Total.Failed, report.Total.OldestLackingSeconds
}

func TestRunEmbedsItemsNoTriggerSawWithNoCommand(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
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

func TestCoverLabelsTheIssueRowItAddsWithTheIssuesProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "PRJK", "PRJK-1", "An issue the queue holds no row of")
	mustExec(t, database.Pool, `delete from embeddings where kind = 'issue' and id = 'PRJK-1'`)
	cover(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})

	var project *string
	if err := database.Pool.QueryRow(context.Background(),
		`select project_key from embedding_queue where kind = 'issue' and id = 'PRJK-1'`).Scan(&project); err != nil {
		t.Fatalf("read the row the pass added for PRJK-1: %v", err)
	}
	if project == nil || *project != "PRJK" {
		t.Errorf("the row the pass added carries project_key %v, want the issue's own, PRJK", project)
	}
}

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

func TestCoverChangesNothingTheTriggersAlreadyEnqueued(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seeded := seedEveryKind(t, database.Pool, "PARI")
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
		insert into embedding_queue (kind, id, text_snapshot, content_hash, project_key, dead,
			dead_model, attempt_count, confirmed_failures, next_attempt_at, pending_since)
		select kind, id, text_snapshot, content_hash, project_key, true, $1, 4, 3,
			now() + interval '1 hour', now() - interval '1 day'
		from embeddings where kind = 'issue' and id = 'STLE-1'`, configuredIdentity)
	recountCounts(t, database)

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
		from embedding_queue where kind = 'issue' and id = 'STLE-1'`, started,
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

func TestARepairThatSettlesAnIssueEmbedsItsTextUnderTheNextIdentity(t *testing.T) {
	t.Parallel()
	for _, schema := range []string{"expand", "contract"} {
		t.Run(schema, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "BACK", "BACK-1", "The title it went back to")
			embedRowAs(t, database.Pool, issueKind, "BACK-1", foreignIdentity)
			mustExec(t, database.Pool, `update embeddings set text_snapshot = 'The title between', content_hash = `+
				contentHash("'The title between'")+` where kind = 'issue' and id = 'BACK-1'`)
			mustExec(t, database.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash, project_key)
				select kind, id, text_snapshot, content_hash, project_key from embeddings where kind = 'issue' and id = 'BACK-1'`)
			if schema == "contract" {
				mustExec(t, database.Pool, kepttriggers.DropSQL)
			}
			activateTestQueue(t, database)
			clearFixtureIssueMarks(t, database)
			held := newPlaceEmbedder(foreignIdentity)
			deps, _ := takeTestQueue(t, Deps{Store: database, Embedder: held})
			if err := Cover(t.Context(), deps); err != nil {
				t.Fatal(err)
			}
			if settled, failed, _, _, err := ProcessBatch(t.Context(), deps); err != nil || settled != 1 || failed != 0 || len(held.calls) != 0 {
				t.Fatalf("after the repair the queue settled %d and failed %d in %d model calls: %v; want the issue settled in none",
					settled, failed, len(held.calls), err)
			}
			if n := pendingCount(t, database); n != 0 {
				t.Fatalf("%d rows wait after the settling, want none: the vector holds the issue's text", n)
			}
			var restored bool
			if err := database.Pool.QueryRow(t.Context(), `select text_snapshot = $1 and content_hash = `+contentHash("$1::text")+`
				from embeddings where kind = 'issue' and id = 'BACK-1'`, "The title it went back to").Scan(&restored); err != nil || !restored {
				t.Fatalf("the repaired issue's row does not hold its current text and hash: %v", err)
			}
			embedder := newPlaceEmbedder(configuredIdentity)
			deps.Embedder = embedder
			if _, err := recheckCoverage(t.Context(), deps); err != nil {
				t.Fatal(err)
			}
			if stored, failed, _, _, err := ProcessBatch(t.Context(), deps); err != nil || stored != 1 || failed != 0 {
				t.Fatalf("the next identity stored %d and failed %d: %v; want the issue stored", stored, failed, err)
			}
			if texts := embeddedTexts(embedder); !texts["The title it went back to"] || texts["The title between"] {
				t.Fatalf("the next identity embedded %v, want the issue's own text", texts)
			}
		})
	}
}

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
	return artifactID
}

func addVersion(t *testing.T, q querier, artifactID string, number int, markdown string) {
	t.Helper()
	mustExec(t, q, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')`,
		artifactID, number, markdown)
}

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

func TestASpecEditRequeuesTheIssueWithItsTitleAndSpec(t *testing.T) {
	t.Parallel()
	database := openBeforeUpkeepSwitch(t)
	const title = "Ünïcödé title — 日本語 ✓"
	seedIssue(t, database, "SPEC", "SPEC-1", title)
	spec := seedSpec(t, database.Pool, "SPEC", "SPEC-1", "")
	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder}
	drain(t, deps)

	const markdown = "## Problem\n\nNaïve café — the spec 🚀\n"
	addVersion(t, database.Pool, spec, 2, markdown)
	want := title + "\n\n" + markdown
	if text, pending := issueRow(t, database, "SPEC-1"); text != want || !pending {
		t.Fatalf("after the spec edit the issue's row holds %q (pending %t), want %q pending", text, pending, want)
	}
	drain(t, deps)
	if !embeddedTexts(embedder)[want] {
		t.Errorf("the embedder never received %q: %v", want, embedder.calls)
	}

	before := snapshotRows(t, database)
	cover(t, deps)
	if after := snapshotRows(t, database); after["issue/SPEC-1"] != before["issue/SPEC-1"] {
		t.Errorf("Cover changed the issue's row the trigger wrote:\n before %+v\n after  %+v", before["issue/SPEC-1"], after["issue/SPEC-1"])
	}

	mustExec(t, database.Pool, `update issues set title = 'Renamed' where key = 'SPEC-1'`)
	if text, _ := issueRow(t, database, "SPEC-1"); text != "Renamed\n\n"+markdown {
		t.Errorf("after the title change the issue's row holds %q, want the new title and the spec", text)
	}
}

func TestAVersionOfAnotherDocumentLeavesTheIssuesTextAlone(t *testing.T) {
	t.Parallel()
	database := openBeforeUpkeepSwitch(t)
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
	recountCounts(t, database)
	mustExec(t, database.Pool, `select embeddings_enqueue('issue', 'OLDE-1', 'Old title')`)
	embedRowAs(t, database.Pool, "issue", "OLDE-1", configuredIdentity)
	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder}

	cover(t, deps)
	want := "Old title\n\nWhat the old issue's spec says"
	var text string
	if err := database.Pool.QueryRow(t.Context(), `select text_snapshot from embedding_queue where kind='issue' and id='OLDE-1'`).Scan(&text); err != nil || text != want {
		t.Fatalf("after Cover the queue holds %q (%v), want %q pending", text, err, want)
	}
	drain(t, deps)
	if !embeddedTexts(embedder)[want] {
		t.Errorf("the embedder never received %q: %v", want, embedder.calls)
	}
	if items, current, _, _, _ := coverage(t, database, configuredIdentity); current != items {
		t.Errorf("after the drain %d of %d items are current, want all", current, items)
	}
}

// The coverage loop runs its repair again at its interval until a pass skips no issue whose owner
// lock another transaction held, so a stale issue the holder's first pass skipped is repaired once
// the lock is let go, with no restart of the holder.
func TestTheCoverageLoopRepairsAnIssueItSkippedOnceItsOwnerLockIsLetGo(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	withTriggersOff(t, database, func(q querier) {
		mustExec(t, q, `insert into projects (key, name, default_assignee) values ('SKPD', 'Test', 'alice')`)
		mustExec(t, q, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('SKPD-1', 'SKPD', 1, 'Old title', '{"kind":"user","id":"alice"}', 'A')`)
		seedSpec(t, q, "SKPD", "SKPD-1", "What the skipped issue's spec says")
	})
	recountCounts(t, database)
	mustExec(t, database.Pool, `select embeddings_enqueue('issue', 'SKPD-1', 'Old title')`)
	embedRowAs(t, database.Pool, "issue", "SKPD-1", configuredIdentity)
	mustExec(t, database.Pool, `delete from embedding_queue where kind = 'issue' and id = 'SKPD-1'`)
	owner, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner lock's transaction: %v", err)
	}
	t.Cleanup(func() { _ = owner.Rollback(context.Background()) })
	if err := store.LockOwners(ctx, owner, store.IssueOwner("SKPD-1")); err != nil {
		t.Fatalf("hold SKPD-1's owner lock: %v", err)
	}

	fake := newQueueClock(t, database)
	booted := fake.Now()
	loop := newScanLoop(fake)
	parked := make(chan struct{})
	loop.start(t, ctx, withBeforeCoverageWait(t, Deps{Store: database, Embedder: newSyncEmbedder(configuredIdentity)}, closeOnceSettled(parked)))
	testwait.Receive(t, "the coverage loop to park after its boot pass", parked)
	loop.rest(t, "the scan loop to rest after the boot pass")
	const want = "Old title\n\nWhat the skipped issue's spec says"
	embedded := func() (string, bool) {
		var text string
		var current bool
		if err := database.Pool.QueryRow(ctx, `select text_snapshot, embedding is not null and embedded_hash = content_hash
			from embeddings where kind = 'issue' and id = 'SKPD-1'`).Scan(&text, &current); err != nil {
			t.Fatalf("read SKPD-1's row: %v", err)
		}
		return text, current && text == want
	}
	var queued int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embedding_queue where kind = 'issue' and id = 'SKPD-1'`).Scan(&queued); err != nil {
		t.Fatalf("count SKPD-1's queue rows: %v", err)
	}
	if text, repaired := embedded(); repaired || queued != 0 {
		t.Fatalf("the boot pass repaired SKPD-1 while its owner lock was held: its row holds %q and the queue %d rows of it", text, queued)
	}

	if err := owner.Rollback(ctx); err != nil {
		t.Fatalf("let SKPD-1's owner lock go: %v", err)
	}
	fake.Set(armedRecheck(t, fake, booted))
	loop.until(t, "SKPD-1's repair embedded once its owner lock was let go (its row's text)", embedded)
}

func TestAnIssueWhoseSpecIsBlankEmbedsItsTitleAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "BLNK", "BLNK-1", "Title")
	spec := seedSpec(t, database.Pool, "BLNK", "BLNK-1", "")
	if text, _ := issueRow(t, database, "BLNK-1"); text != "Title" {
		t.Fatalf("with an empty spec the issue's row holds %q, want the title alone", text)
	}
	addVersion(t, database.Pool, spec, 2, "A spec")
	if text, _ := issueRow(t, database, "BLNK-1"); text != "Title\n\nA spec" {
		t.Fatalf("with a spec the issue's row holds %q, want the title and the spec", text)
	}
	addVersion(t, database.Pool, spec, 3, " \n\t\n")
	if text, _ := issueRow(t, database, "BLNK-1"); text != "Title" {
		t.Fatalf("with a blank spec the issue's row holds %q, want the title alone", text)
	}

	deps := Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)}
	drain(t, deps)
	before := snapshotRows(t, database)["issue/BLNK-1"]
	cover(t, deps)
	if after := snapshotRows(t, database)["issue/BLNK-1"]; after != before {
		t.Errorf("Cover changed the issue's row:\n before %+v\n after  %+v", before, after)
	}
}

func TestCoverKeepsATriggerWriteThatLandsBetweenItsReadAndItsUpdate(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedIssue(t, database, "CASW", "CASW-1", "First title")
	withTriggersOff(t, database, func(q querier) {
		mustExec(t, q, `update issues set title = 'Restored title' where key = 'CASW-1'`)
	})
	// The pass's issue repair locks the queue's tables (lockItems), then the rows it picked
	// (lockQueueItems), then rewrites them (enqueueIssueRepair). Each names embedding_queue, and
	// the first to meet the live write's locks waits for it on the pass's backend.
	pass := storetest.NewRunningStatementsWhere(func(sql string, _ []any) bool {
		return strings.Contains(sql, "embedding_queue")
	})
	second := storetest.TracedStore(t, database, pass)
	deps, _ := takeTestQueue(t, legacyQueueDeps(t, Deps{Store: second, Embedder: newPlaceEmbedder(configuredIdentity)}))
	clearFixtureIssueMarks(t, database)
	retryAt := time.Now().Add(time.Hour).Truncate(time.Microsecond)
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer: %v", err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, `update issues set title = 'Live title' where key = 'CASW-1'`); err != nil {
		t.Fatalf("live write: %v", err)
	}
	enqueueIssueFixture(t, writer, "CASW-1")
	if _, err := writer.Exec(ctx, `
		update embedding_queue set attempt_count = 2, confirmed_failures = 1, next_attempt_at = $1
		where kind = 'issue' and id = 'CASW-1'`, retryAt); err != nil {
		t.Fatalf("write the live row's queue state: %v", err)
	}
	mustExec(t, writer, holdEmbedderWrites)

	passDone := make(chan error, 1)
	go func() {
		passDone <- Cover(ctx, deps)
	}()
	if _, err, early := storetest.WaitForRunningQueuedBehind(t, writer, pass, passDone); early {
		t.Fatalf("Cover returned (%v) before it queued behind the live write", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the live write: %v", err)
	}
	if err := testwait.Receive(t, "Cover to return once the live write committed", passDone); err != nil {
		t.Fatalf("Cover: %v", err)
	}

	var text, hash, liveHash string
	var attempts, confirmed int
	var nextAttempt time.Time
	if err := database.Pool.QueryRow(ctx, `
		select text_snapshot, content_hash, encode(sha256(convert_to('Live title', 'UTF8')), 'hex'), attempt_count, confirmed_failures, next_attempt_at
		from embedding_queue where kind = 'issue' and id = 'CASW-1'`,
	).Scan(&text, &hash, &liveHash, &attempts, &confirmed, &nextAttempt); err != nil {
		t.Fatalf("read the row: %v", err)
	}
	if text != "Live title" || hash != liveHash || attempts != 2 || confirmed != 1 || !nextAttempt.Equal(retryAt) {
		t.Errorf("row after the pass: text %q hash %q attempts %d confirmed %d next %v; want the live write's 'Live title', its hash, 2, 1, %v",
			text, hash, attempts, confirmed, nextAttempt, retryAt)
	}
}

func TestCoverDropsAnotherIdentitysVectors(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedIssue(t, database, "FRGN", "FRGN-1", "Embedded elsewhere")
	seedIssue(t, database, "FRGN", "FRGN-2", "Pending elsewhere")
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(foreignIdentity)})
	mustExec(t, database.Pool, `update issues set title = 'Pending elsewhere, edited' where key = 'FRGN-2'`)
	enqueueIssueFixture(t, database.Pool, "FRGN-2")
	retryAt := time.Now().Add(time.Hour).Truncate(time.Microsecond)
	waitingSince := time.Now().Add(-3 * time.Hour).Truncate(time.Microsecond)
	mustExec(t, database.Pool, `
		update embedding_queue set attempt_count = 3, next_attempt_at = $1, pending_since = $2
		where kind = 'issue' and id = 'FRGN-2'`, retryAt, waitingSince)

	embedder := newPlaceEmbedder(configuredIdentity)
	deps := Deps{Store: database, Embedder: embedder}
	started := databaseNow(t, database)
	cover(t, deps)
	read := func(id string) (hasVector bool, model, embeddedHash *string, attempts int, next, pending time.Time, dueNow, pendingSinceThePass bool) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			select e.embedding is not null, e.model, e.embedded_hash, q.attempt_count, q.next_attempt_at, q.pending_since,
			       q.next_attempt_at <= now(), q.pending_since >= $2
			from embeddings e join embedding_queue q using(kind,id) where e.kind = 'issue' and e.id = $1`, id, started,
		).Scan(&hasVector, &model, &embeddedHash, &attempts, &next, &pending, &dueNow, &pendingSinceThePass); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		return
	}
	if hasVector, model, embeddedHash, attempts, next, pending, dueNow, pendingSinceThePass := read("FRGN-1"); hasVector || model != nil || embeddedHash != nil || attempts != 0 || !dueNow || !pendingSinceThePass {
		t.Errorf("FRGN-1: vector %t model %v embedded_hash %v attempts %d next %v (due now %t) pending %v (since the pass began at %v: %t); want no vector and pending from now",
			hasVector, model, embeddedHash, attempts, next, dueNow, pending, started, pendingSinceThePass)
	}
	if hasVector, model, _, attempts, next, pending, _, _ := read("FRGN-2"); hasVector || model != nil || attempts != 3 || !next.Equal(retryAt) || !pending.Equal(waitingSince) {
		t.Errorf("FRGN-2: vector %t model %v attempts %d next %v pending %v; want no vector and its retry time, backoff and pending_since kept (3, %v, %v)", hasVector, model, attempts, next, pending, retryAt, waitingSince)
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
		if err := database.Pool.QueryRow(ctx, `select dead, dead_model, confirmed_failures, attempt_count from embedding_queue where kind = 'issue' and id = $1`, id).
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

	held, hold := takeTestQueue(t, deps)
	row := pendingRow{kind: "issue", id: "DEDA-1", contentHash: contentHashOf(t, database, "issue", "DEDA-1")}
	for row.confirmedFailures < retry.DeadLetterAttempts {
		if _, failed := retryRows(ctx, held, []pendingRow{row}, true); failed {
			t.Fatal("could not record a confirmed failure")
		}
		row.attempts++
		row.confirmedFailures++
	}
	releaseTestQueue(t, hold)
	cover(t, deps)
	if dead, deadModel, _, _ := read("DEDA-1"); !dead || deadModel == nil || *deadModel != configuredIdentity {
		t.Errorf("DEDA-1 after dying again here: dead %t dead_model %v, want it to stay dead", dead, deadModel)
	}
}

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
		if err := database.Pool.QueryRow(ctx, `select dead, dead_model, confirmed_failures, attempt_count from embedding_queue where kind = 'issue' and id = 'BDRK-1'`).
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

func seedForeignRows(t *testing.T, database *store.Store, project string) {
	t.Helper()
	seedIssue(t, database, project, project+"-1", "Embedded elsewhere")
	seedIssue(t, database, project, project+"-2", "Died elsewhere")
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(foreignIdentity)})
	mustExec(t, database.Pool, `
		update embeddings set embedding = null, model = null, embedded_hash = null, embedded_at = null,
		       dead = true, confirmed_failures = 10, attempt_count = 12, dead_model = $1
		where kind = 'issue' and id = $2`, foreignIdentity, project+"-2")
	enqueueLegacyFixtures(t, database)
}

func TestCoverLeavesAnotherIdentitysRowsUntilTheEmbedderAnswers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedForeignRows(t, database, "MISN")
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

	reported := make(chan bool, 1)
	running := withBeforeCoverageWait(t, deps, func(awaitingAnswer bool) {
		select {
		case reported <- awaitingAnswer:
		default:
		}
	})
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
		       (select dead from embedding_queue where kind = 'issue' and id = 'MISN-2')`).Scan(&hasVector, &dead); err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	if hasVector || dead {
		t.Errorf("once the deployment answers: MISN-1 vector %t, MISN-2 dead %t; want the vector dropped and the row re-admitted", hasVector, dead)
	}
	if items, current, lacking, failed, _ := coverage(t, database, identity); items != 2 || current != 0 || lacking != 2 || failed != 0 {
		t.Errorf("coverage once the deployment answers: items %d current %d lacking %d failed %d, want 2, 0, 2 lacking, 0 failed", items, current, lacking, failed)
	}
}

func TestASuccessfulEmbedProvesTheEmbedderForThePass(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedForeignRows(t, database, "PRVN")
	seedIssue(t, database, "PRVN", "PRVN-3", "Pending here")
	enqueueIssueFixture(t, database.Pool, "PRVN-3")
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
		       (select dead from embedding_queue where kind = 'issue' and id = 'PRVN-2')`).Scan(&hasVector, &dead); err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	if hasVector || dead {
		t.Errorf("PRVN-1 vector %t, PRVN-2 dead %t; want the vector dropped and the row re-admitted", hasVector, dead)
	}
}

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

func TestACoveragePassWithoutTheHoldChangesNothing(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedCoverageWork(t, db)
	deps, _ := takeTestQueue(t, legacyQueueDeps(t, Deps{Store: db, Embedder: newPlaceEmbedder(configuredIdentity)}))
	clearFixtureIssueMarks(t, db)
	other := Deps{Store: storetest.SecondProcess(t, db), Embedder: newPlaceEmbedder(configuredIdentity)}
	before := pendingCount(t, db)
	if err := Cover(t.Context(), other); !errors.Is(err, duty.ErrHoldLost) || pendingCount(t, db) != before {
		t.Fatalf("coverage without the hold changed a queue of %d rows: %v", before, err)
	}
	if err := Cover(t.Context(), deps); err != nil {
		t.Fatal(err)
	}
	if got := pendingCount(t, db); got != 1240 {
		t.Fatalf("coverage with the hold left %d queued rows, want 1240", got)
	}
}

func modelOf(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	var model string
	if err := database.Pool.QueryRow(context.Background(), `
		select case when embedding is null then '' else coalesce(model, '') end from embeddings where kind = 'issue' and id = $1`, id).Scan(&model); err != nil {
		t.Fatalf("read %s's model: %v", id, err)
	}
	return model
}

func commitForeignVector(t *testing.T, database *store.Store, id string) {
	t.Helper()
	mustExec(t, database.Pool, `
		update embeddings set embedding = $1::vector, model = $2, embedded_hash = content_hash, embedded_at = now()
		where kind = 'issue' and id = $3`, embed.Literal(oneVector()), foreignIdentity, id)
}

func TestTheIdentityRecheckDropsAVectorTheOldConfigurationCommitsAfterTheBootPass(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "ROLL", "ROLL-1", "Rolling title")
	seedIssue(t, database, "ROLL", "ROLL-2", "Embedded before the roll")
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(foreignIdentity)})
	mustExec(t, database.Pool, `update embeddings set embedding = null, model = null, embedded_hash = null where id = 'ROLL-1'`)
	enqueueLegacyFixtures(t, database)
	forceEligible(t, database, "issue", "ROLL-1")
	fake := newQueueClock(t, database)
	booted := fake.Now()
	loop := newScanLoop(fake)
	parked := make(chan struct{})
	loop.start(t, context.Background(), withBeforeCoverageWait(t, Deps{Store: database, Embedder: newSyncEmbedder(configuredIdentity)}, closeOnceSettled(parked)))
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

func TestTheIdentityRecheckDropsAVectorCommittedAfterAPassThatFoundNone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "CLEAN", "CLEAN-1", "Embedded here at boot")
	fake := newQueueClock(t, database)
	booted := fake.Now()
	loop := newScanLoop(fake)
	parked := make(chan struct{})
	loop.start(t, context.Background(), withBeforeCoverageWait(t, Deps{Store: database, Embedder: newSyncEmbedder(configuredIdentity)}, closeOnceSettled(parked)))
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

type coveragePark struct {
	awaitingAnswer bool
	now            time.Time
}

func TestTheIdentityStepsRunOnceTheQueueFirstEmbeds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedIssue(t, database, "ANSR", "ANSR-1", "Pending here")
	seedIssue(t, database, "ANSR", "ANSR-2", "Embedded elsewhere")
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(foreignIdentity)})
	mustExec(t, database.Pool, `update embeddings set embedding = null, model = null, embedded_hash = null where id = 'ANSR-1'`)
	enqueueLegacyFixtures(t, database)
	forceEligible(t, database, "issue", "ANSR-1")
	embedder := newSyncEmbedder(configuredIdentity)
	embedder.setErr(errors.New("simulated: the deployment does not answer yet"))
	fake := clocktest.New(databaseNow(t, database).Add(-retry.Delay(1)))
	booted := fake.Now()
	loop := newScanLoop(fake)
	parks := make(chan coveragePark, 4)
	loop.start(t, ctx, withBeforeCoverageWait(t, Deps{Store: database, Embedder: embedder}, func(awaitingAnswer bool) {
		select {
		case parks <- coveragePark{awaitingAnswer: awaitingAnswer, now: fake.Now()}:
		default:
		}
	}))

	if park := testwait.Receive(t, "the coverage loop to park after its boot pass", parks); !park.awaitingAnswer {
		t.Fatal("the coverage loop settled with nothing owed while the embedder does not answer: its boot pass did not skip the identity steps")
	}
	retried := loop.next(t, "the scan loop's wait for ANSR-1's retry")
	var attempts int
	var retryAt time.Time
	var dueOnTheDatabase bool
	if err := database.Pool.QueryRow(ctx, `
		select attempt_count, next_attempt_at, next_attempt_at <= now() from embedding_queue where kind = 'issue' and id = 'ANSR-1'`,
	).Scan(&attempts, &retryAt, &dueOnTheDatabase); err != nil {
		t.Fatalf("read ANSR-1's retry: %v", err)
	}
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

func issueWritten(t *testing.T, database *store.Store, key string) time.Time {
	t.Helper()
	var written time.Time
	if err := database.Pool.QueryRow(context.Background(), `select created_at from issues where key = $1`, key).Scan(&written); err != nil {
		t.Fatalf("read when %s was written: %v", key, err)
	}
	return written
}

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
		embedRowAs(t, database.Pool, "issue", fmt.Sprintf("CVRG-%d", i+2), configuredIdentity)
	}
	withTriggersOff(t, database, func(q querier) {
		mustExec(t, q, `update issues set title = 'Stale, restored' where key = 'CVRG-3'`)
	})
	recountCounts(t, database)
	mustExec(t, database.Pool, `update embeddings set model = $1 where id = 'CVRG-4'`, foreignIdentity)
	mustExec(t, database.Pool, `update embeddings set embedding = null where id = 'CVRG-5'`)
	mustExec(t, database.Pool, `update embeddings set embedding = null, embedded_hash = null, dead = true, dead_model = $1 where id = 'CVRG-6'`, configuredIdentity)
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

func TestCoverageWaitsForARefillAfterAnOfflineReset(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "RFIL", "RFIL-1", "An issue waiting through an offline reset")
	activateTestQueue(t, database)
	enqueueLegacyFixtures(t, database)
	mustExec(t, database.Pool, `update search_upkeep_state set activated_at=null,ages_filled_at=null where id`)
	if _, err := Coverage(t.Context(), database, configuredIdentity); !errors.Is(err, ErrCoverageNotFilled) {
		t.Fatalf("Coverage after an offline reset = %v, want %v", err, ErrCoverageNotFilled)
	}
	var kept bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from search_upkeep_switched)
		and exists (select from embedding_queue where kind='issue' and id='RFIL-1')
		and (select marking from search_upkeep_state where id)
		and not search_upkeep_kept_triggers_stand()`).Scan(&kept); err != nil || !kept {
		t.Fatalf("the offline reset kept the switch, queued issue and marking without legacy authority = %t, %v", kept, err)
	}
	stop := headCoverageWorker(t, database, nil)()
	waitForHeadCoverage(t, database)
	stop()
	if report, err := Coverage(t.Context(), database, configuredIdentity); err != nil || report.Total.Items != 1 || report.Total.Lacking != 1 {
		t.Fatalf("Coverage after the refill = %+v, %v, want the one waiting issue", report.Total, err)
	}
}

func TestCoverageOfAnEmptyBacklogHasNoOldestAge(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seeded := seedEveryKind(t, database.Pool, "EMPT")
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

func notIndexedCountsOf(t *testing.T, report model.SearchCoverage) map[string]int64 {
	t.Helper()
	counts := make(map[string]int64, len(report.NotIndexed))
	for _, row := range report.NotIndexed {
		counts[row.Kind] = row.Items
	}
	return counts
}

func TestCoverageNamesEveryKindItCoversNothingOfWithItsCount(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seeded := seedEveryKind(t, database.Pool, "NIDX")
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

func TestTheCoveragePassDoesNotRestoreRetiredWholeTextRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seeded := seedEveryKind(t, database.Pool, "RTRD")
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
	seedIssue(t, database, "SIDE", "SIDE-3", "Title the trigger saw")
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	withTriggersOff(t, database, func(q querier) {
		mustExec(t, q, `update issues set title = 'Title changed with the triggers off' where key = 'SIDE-3'`)
	})
	seedIssue(t, database, "SIDE", "SIDE-2", longTitle)
	enqueueIssueFixture(t, database.Pool, "SIDE-2")
	recountCounts(t, database)

	config := database.Pool.Config().Copy()
	specReads := storetest.NewRunningStatementsWhere(func(sql string, _ []any) bool {
		return strings.Contains(sql, "issue_embedding_spec(") || strings.Contains(sql, "artifact_versions")
	})
	config.ConnConfig.Tracer = specReads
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
	mustExec(t, insert, `lock table artifact_versions in access exclusive mode`)

	runCtx, cancel := context.WithCancel(ctx)
	loop := newScanLoop(newQueueClock(t, database))
	stop := loop.start(t, runCtx, Deps{Store: proxied, Embedder: newPlaceEmbedder(configuredIdentity)})
	defer func() {
		cancel()
		releaseProxy()
		stop()
	}()

	testwait.Receive(t, "the scan loop's row of SIDE-2 to reach the client", proxy.paused)
	// The pass's read of an issue's spec queues behind the test's lock of artifact_versions.
	storetest.WaitForRunningQueuedBehind[struct{}](t, insert, specReads, nil)
	if err := insert.Commit(ctx); err != nil {
		t.Fatalf("commit SIDE-1's row: %v", err)
	}
	testwait.Until(t, "the pass to repair SIDE-3 while the scan cursor is still open", func() (string, bool) {
		var text string
		err := database.Pool.QueryRow(ctx, `select text_snapshot from embedding_queue where id='SIDE-3'`).Scan(&text)
		return text, err == nil && text == "Title changed with the triggers off"
	})
	releaseProxy()

	loop.until(t, "all 3 items current after Run's pass: the coverage pass reached the issue no trigger saw (items, current, lacking, failed)", func() (string, bool) {
		items, current, lacking, failed, _ := coverage(t, database, configuredIdentity)
		return fmt.Sprint(items, current, lacking, failed), items == 3 && current == 3
	})
}
