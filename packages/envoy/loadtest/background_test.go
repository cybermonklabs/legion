package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

type backgroundCopy struct {
	database *store.Store
	pgFile   string
	natsURL  string
	stream   natsgo.StreamConfig
	js       natsgo.JetStreamContext
	conn     *natsgo.Conn
	dir      string
}

func openBackgroundCopy(t *testing.T) backgroundCopy {
	t.Helper()
	ctx := context.Background()
	c := backgroundCopy{database: storetest.Open(t), dir: t.TempDir()}
	c.pgFile = filepath.Join(c.dir, "pg-url")
	if err := os.WriteFile(c.pgFile, []byte(isolatedTestDatabaseURL(t, ctx, c.database)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, c.natsURL = testnats.Start(t)
	c.stream = bustest.ProvisionStream(t, []string{c.natsURL}, testnatsstream.Settings{})
	c.conn = testnats.Connect(t, c.natsURL)
	if err := bustest.Provision(c.conn, 1); err != nil {
		t.Fatal(err)
	}
	js, err := c.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	c.js = js
	if err := mergestate.Open(ctx, c, 1); err != nil {
		t.Fatal(err)
	}
	return c
}

// Connection and JS are c's NATS as mergestate.Connection: the client a listener opens the
// merge-state bucket on, and Dispatch's reader reads it through.
func (c backgroundCopy) Connection() *natsgo.Conn    { return c.conn }
func (c backgroundCopy) JS() natsgo.JetStreamContext { return c.js }

func (c backgroundCopy) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := c.database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (c backgroundCopy) run(t *testing.T, phase, multiple string, args ...string) (backgroundFile, map[string]backgroundLoop) {
	t.Helper()
	out := filepath.Join(c.dir, "background-"+phase+"-"+multiple+".json")
	args = append([]string{"-pg-file", c.pgFile, "-nats", c.natsURL, "-phase", phase, "-multiple", multiple, "-out", out}, args...)
	if err := runBackground(args); err != nil {
		t.Fatalf("loadgen background %q: %v", args, err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var f backgroundFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if f.Phase != phase || len(f.Loops) != len(backgroundLoops) || len(f.Out) != len(backgroundOutLoops) {
		t.Fatalf("the file names phase %q, %d loops and %d out, want %q, %d and %d", f.Phase, len(f.Loops), len(f.Out), phase, len(backgroundLoops), len(backgroundOutLoops))
	}
	loops := map[string]backgroundLoop{}
	for _, l := range f.Loops {
		loops[l.Loop] = l
	}
	return f, loops
}

func (c backgroundCopy) file(phase, multiple string) string {
	return filepath.Join(c.dir, "background-"+phase+"-"+multiple+".json")
}

func (c backgroundCopy) provisionCIEvidence(t *testing.T) {
	t.Helper()
	if err := bustest.ProvisionCIEvidence(c.js, 1); err != nil {
		t.Fatal(err)
	}
}

func (c backgroundCopy) bindCIRepairDurable(t *testing.T) {
	t.Helper()
	if _, err := c.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: bus.DispatchCINotificationsDurable, AckPolicy: natsgo.AckExplicitPolicy,
		FilterSubject: contracts.GithubCIRepairFilter()}); err != nil {
		t.Fatal(err)
	}
}

func (c backgroundCopy) phaseRecord(t *testing.T, multiple int) string {
	t.Helper()
	dir := filepath.Join(c.dir, "phase-"+strconv.Itoa(multiple))
	from := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	to := from.Add(10 * time.Minute)
	path := filepath.Join(dir, prewindowFile)
	for file, v := range map[string]any{
		path: prewindowRecord{Multiple: multiple, Duration: "10m", EmbedPending: 1500,
			Pods: []prewindowPod{{Pod: "dispatch-a", Deployment: "dispatch", ScaledAt: to.Add(20 * time.Second), GoneAt: to.Add(40 * time.Second)}}},
		filepath.Join(dir, prewindowWritesDir, "meta.json"): metaFile{Step: "phase", WindowStart: from, WindowEnd: to},
	} {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeIndentedJSON(file, v); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func copyFile(t *testing.T, multiple int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "copy.json")
	if err := writeIndentedJSON(path, copyRecord{Schema: copySchema, Multiple: multiple, ProjectSpans: []copyProjectSpan{{Project: "BGW", Issues: 4}}}); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestBackgroundRaisesEachReMarkLoopByMTimesMaxBRMinusR: on a Dispatch database that owes 3
// embeddings, 5 events to the keyword fill and 5 to the suggestion sweep, 2 queued search items, the
// excerpts of 2 documents and a check states settle of 1 of its 4 issues with check states, loadgen
// background at the window's start with no counts of a pre-window phase and -multiple 1 counts
// those and changes nothing (the control), and its file records multiple 1. Counted before the
// phase (B), then with one owed embedding done (R = 2), -phase start -multiple 3 raises each re-mark
// loop by 3 × max(B, R) − R, to 3 × max(B, R), by marking work it had done owed again: the queue's
// 9 pending rows, the keyword fill's and the sweep's cursors 10 events back (the fill's keyword
// rows and spec marks of those events deleted and its reach lowered), 4 more stored items queued,
// the excerpts of 4 more stored documents cleared and 2 more issues owed a settle. Its file records
// multiple 3. A loop the pre-window phase raises (the outbox's unpublished events) counts the same
// before and after, and so does the task progress reconciliation, out of R20, which owes the 4
// issues whose own triggers owed their counts (one of them twice), each counted once. Control:
// count task_progress_owed's rows rather than its issues, and the loop owes 5. At the window's end
// it only counts.
func TestBackgroundRaisesEachReMarkLoopByMTimesMaxBRMinusR(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	c.exec(t, `insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`)
	c.exec(t, `insert into projects (key, name, next_number, default_assignee) values ('BGW', 'Background fixture', 5, 'alice')`)
	rk := ""
	for n := 1; n <= 4; n++ {
		key := "BGW-" + strconv.Itoa(n)
		rk = rank.Between(rk, "")
		c.exec(t, `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'BGW', $2, $1, 'triage', '{"kind":"user","id":"alice"}'::jsonb, $3)`, key, n, rk)
		c.exec(t, `insert into check_state_sets (issue_key, repo, head_sha, event_seq) values ($1, 'acme/app', repeat('a', 40), 1)`, key)
	}
	c.exec(t, `delete from embeddings`)
	c.exec(t, `delete from search_items_queue`)
	c.exec(t, `delete from check_states_owed`)
	c.exec(t, `select check_states_owe('BGW-1')`)
	c.exec(t, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding)
		select 'comment_block', 'done-' || g, 'text ' || g, 'h' || g, 'h' || g, array_fill(0.1::real, array[1536])::vector
		from generate_series(1, 30) g`)
	c.exec(t, `insert into embeddings (kind, id, text_snapshot, content_hash)
		select 'comment_block', 'owed-' || g, 'owed text ' || g, 'o' || g from generate_series(1, 3) g`)
	c.exec(t, `insert into task_progress_owed (issue_key) values ('BGW-1')`)

	c.exec(t, `insert into events (seq, type, actor, payload, notify)
		select g, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false from generate_series(1, 50) g`)
	var ids []int64
	rows, err := c.database.Pool.Query(ctx, `select id from events where type = 'loadtest.fixture' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 50 {
		t.Fatalf("seeded %d events, want 50", len(ids))
	}
	var above int64
	if err := c.database.Pool.QueryRow(ctx, `select count(*) from events where id > $1`, ids[44]).Scan(&above); err != nil || above != 5 {
		t.Fatalf("%d events above the cursors (%v), want the 5 seeded ones alone", above, err)
	}
	c.exec(t, `insert into search_text_versions_fill (id, event_id, event_at, reach, rules) values (1, $1, now(), now(), 1)
		on conflict (id) do update set event_id = excluded.event_id, event_at = excluded.event_at, reach = excluded.reach`, ids[44])
	c.exec(t, `insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'comment', 'version-' || e.id, 'FIX', e.id, 1, now(), 'body', 'event', to_tsvector('body')
		from events e where e.id = any($1)`, ids[29:45])
	c.exec(t, `insert into search_text_versions_spec (id, event_seq, spec_vector, fill_token) values
		('version-' || $1::bigint, 1, 'row', gen_random_uuid()), ('version-' || $2::bigint, 1, 'row', gen_random_uuid())`, ids[40], ids[30])
	c.exec(t, `update suggestion_outcome_cursor set event_id = $1`, ids[44])

	c.exec(t, `insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
		select 'comment', 'item-' || g, 'FIX', now(), 'comment', 'node-' || g, 'item text', to_tsvector('item text')
		from generate_series(1, 20) g`)
	c.exec(t, `insert into search_items_queue (kind, item_id) values ('comment', 'item-1'), ('comment', 'item-2')`)

	c.exec(t, `insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version)
		select 'artifact', gen_random_uuid()::text, 'issue', 'FIX-' || g, case when g <= 2 then null else 1 end
		from generate_series(1, 12) g`)

	before := map[string]int64{"embedding queue": 3, "keyword fill": 5, "suggestion outcome sweep": 5, "search items worker": 2, "reference excerpt reconciliation": 2, "check states settler": 1}

	oneFile, one := c.run(t, backgroundPhaseStart, "1")
	if oneFile.Multiple != 1 {
		t.Errorf("the file of -multiple 1 records multiple %g", oneFile.Multiple)
	}
	for loop, owed := range before {
		if got := one[loop].Owed; got != owed {
			t.Errorf("at multiple 1 with no pre-window phase, %s owes %d, want the %d the database holds (%s)", loop, got, owed, one[loop].How)
		}
	}
	outbox := one["outbox publisher"].Owed
	if got := one["task progress reconciliation"]; got.Owed != 4 {
		t.Errorf("at multiple 1, the task progress reconciliation owes %d, want the 4 issues task_progress_owed names (%s)", got.Owed, got.How)
	}

	c.run(t, backgroundPhaseBefore, "3", "-copy", copyFile(t, 10))
	c.exec(t, `update embeddings set embedded_hash = content_hash where id = 'owed-1'`)
	held := map[string]int64{}
	for loop, owed := range before {
		held[loop] = owed
	}
	held["embedding queue"] = 2
	c.run(t, backgroundPhaseHeld, "3")

	threeFile, three := c.run(t, backgroundPhaseStart, "3", "-before", c.file(backgroundPhaseBefore, "3"), "-held", c.file(backgroundPhaseHeld, "3"), "-phase-record", c.phaseRecord(t, 3))
	if threeFile.Multiple != 3 {
		t.Errorf("the file of -multiple 3 records multiple %g", threeFile.Multiple)
	}
	if p := threeFile.Prewindow; p == nil || p.Duration != "10m" || len(p.Pods) != 1 || p.Pods[0].Pod != "dispatch-a" || p.Pods[0].SecondsAfterLastWrite != 40 {
		t.Errorf("the start file of a pre-window phase records %+v, want its T of 10m and its pod's stop 40 s after the last write", p)
	}
	if oneFile.Prewindow != nil {
		t.Errorf("the start file of a run with no pre-window phase records one: %+v", oneFile.Prewindow)
	}
	for loop, b := range before {
		want := 3 * max(b, held[loop])
		if got := three[loop].Owed; got != want {
			t.Errorf("at multiple 3, %s owes %d, want 3 × max(%d, %d) = %d (%s)", loop, got, b, held[loop], want, three[loop].How)
		}
	}
	if got := three["outbox publisher"].Owed; got != outbox {
		t.Errorf("the outbox publisher at multiple 3 owes %d, want the %d it owed before: loadgen background raises none of it (%s)", got, outbox, three["outbox publisher"].How)
	}
	if got := three["task progress reconciliation"]; got.Owed != 4 {
		t.Errorf("the task progress reconciliation at multiple 3 owes %d, want the 4 issues it owed before: loadgen background raises none of it (%s)", got.Owed, got.How)
	}

	var cursor, sweep, versions, marks int64
	var reachBelow bool
	if err := c.database.Pool.QueryRow(ctx, `select event_id, reach <= (select created_at from events where id = $1) from search_text_versions_fill where id = 1`, ids[34]).Scan(&cursor, &reachBelow); err != nil {
		t.Fatal(err)
	}
	if cursor != ids[34] || !reachBelow {
		t.Errorf("the keyword fill's cursor stands at %d with its reach lowered %t, want event %d and lowered", cursor, reachBelow, ids[34])
	}
	if err := c.database.Pool.QueryRow(ctx, `select event_id from suggestion_outcome_cursor`).Scan(&sweep); err != nil {
		t.Fatal(err)
	}
	if sweep != ids[34] {
		t.Errorf("the suggestion sweep's cursor stands at %d, want event %d, 10 events back", sweep, ids[34])
	}
	if err := c.database.Pool.QueryRow(ctx, `select (select count(*) from search_text_versions where event_id > $1), (select count(*) from search_text_versions_spec)`, ids[34]).Scan(&versions, &marks); err != nil {
		t.Fatal(err)
	}
	if versions != 0 || marks != 1 {
		t.Errorf("%d keyword rows above the new cursor and %d spec marks are left, want 0 and the one mark of a row below it", versions, marks)
	}

	endFile, end := c.run(t, backgroundPhaseEnd, "3")
	if endFile.Multiple != 3 {
		t.Errorf("the end file of a run of -multiple 3 records multiple %g", endFile.Multiple)
	}
	for loop := range before {
		if got := end[loop].Owed; got != three[loop].Owed {
			t.Errorf("at the window's end %s owes %d, want the %d no server drained", loop, got, three[loop].Owed)
		}
	}
}

// TestTheReferenceExcerptCountAndRaiseReadTheServersPredicate: the reference excerpt
// reconciliation owes each document the server's own drift listing names (refs.DriftedExcerptsAt):
// one whose mention holds no excerpt stamp, and one whose owed version is past its freshness while
// it holds a mention, each once however many of its mentions owe; not one owed a version at its
// freshness, one owed a version with no mention, or a retired one. Its raise takes the documents
// that owe none, lowest first, clears the excerpt stamp of every mention of each and counts
// documents, and stops at the last such document.
func TestTheReferenceExcerptCountAndRaiseReadTheServersPredicate(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	retired := c.documents(t, "RET", 1)[0]
	c.exec(t, `insert into artifact_retirements (artifact_id) values ($1)`, retired)
	stamped, unstamped, owedWhole, owedAtFreshness, unmentioned :=
		"10000000-0000-4000-a000-000000000001", "10000000-0000-4000-a000-000000000002", "10000000-0000-4000-a000-000000000003",
		"10000000-0000-4000-a000-000000000004", "10000000-0000-4000-a000-000000000005"
	c.exec(t, `insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version) values
		('artifact', $1, 'issue', 'FIX-1', 1), ('artifact', $1, 'issue', 'FIX-2', 1),
		('artifact', $2, 'issue', 'FIX-1', null), ('artifact', $2, 'issue', 'FIX-2', null),
		('artifact', $3, 'issue', 'FIX-1', 2), ('artifact', $3, 'issue', 'FIX-2', 2),
		('artifact', $4, 'issue', 'FIX-1', 2),
		('artifact', $5, 'issue', 'FIX-1', null)`, stamped, unstamped, owedWhole, owedAtFreshness, retired)
	c.exec(t, `insert into reference_excerpt_freshness (artifact_id, version) values ($1, 2), ($2, 2)`, owedWhole, owedAtFreshness)
	c.exec(t, `insert into reference_excerpt_owed (artifact_id, version) values ($1, 3), ($2, 2), ($3, 4)`, owedWhole, owedAtFreshness, unmentioned)
	owing := func(want int64) {
		t.Helper()
		future := time.Now().Add(24 * time.Hour)
		drifted, err := refs.DriftedExcerptsAt(ctx, c.database.Pool, 100, &future)
		if err != nil {
			t.Fatal(err)
		}
		_, loops := c.run(t, backgroundPhaseEnd, "1")
		if got := loops["reference excerpt reconciliation"]; got.Owed != want || got.Unit != "documents" || len(drifted) != int(want) {
			t.Errorf("the reconciliation owes %d %s, and the server's drift listing names %d documents (%+v), want %d of each", got.Owed, got.Unit, len(drifted), drifted, want)
		}
	}
	owing(2)
	conn := openBackgroundConn(t, c)
	raise := func(extra, want int64) {
		t.Helper()
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		raised, how, err := raiseReferenceExcerpts(ctx, tx, extra)
		if err != nil || raised != want {
			_ = tx.Rollback(ctx)
			t.Fatalf("a raise of %d took %d documents (%s), %v, want %d", extra, raised, how, err, want)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	raise(1, 1)
	var cleared int64
	if err := c.database.Pool.QueryRow(ctx, `select count(*) from refs where from_id = $1 and excerpt_version is null`, stamped).Scan(&cleared); err != nil || cleared != 2 {
		t.Errorf("the raise cleared %d of the 2 mentions of the document it took (%v), want both", cleared, err)
	}
	owing(3)
	raise(5, 1)
	owing(4)
}

// TestBackgroundStopsARaiseTheCopyHoldsTooLittleDoneWorkFor: a copy whose embedding queue owes 1
// row and holds 2 embedded rows cannot raise the queue by 5 × max(1, 1) − 1 = 4, so loadgen
// background at -multiple 5 fails naming the loop, and the queue still owes its 1 row; at
// -multiple 3 the raise of 2 fits.
func TestBackgroundStopsARaiseTheCopyHoldsTooLittleDoneWorkFor(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	c.exec(t, `delete from embeddings`)
	c.exec(t, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding)
		select 'comment_block', 'done-' || g, 'text ' || g, 'h' || g, 'h' || g, array_fill(0.1::real, array[1536])::vector
		from generate_series(1, 2) g`)
	c.exec(t, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment_block', 'owed-1', 'owed text', 'o1')`)
	c.exec(t, `update suggestion_outcome_cursor set event_id = 0`)
	c.run(t, backgroundPhaseBefore, "5", "-copy", copyFile(t, 10))
	c.run(t, backgroundPhaseHeld, "5")
	err := runBackground([]string{"-pg-file", c.pgFile, "-nats", c.natsURL, "-phase", backgroundPhaseStart, "-multiple", "5",
		"-before", c.file(backgroundPhaseBefore, "5"), "-held", c.file(backgroundPhaseHeld, "5"), "-phase-record", c.phaseRecord(t, 5), "-out", filepath.Join(c.dir, "start-5.json")})
	if err == nil || !strings.HasPrefix(err.Error(), "embedding queue:") {
		t.Fatalf("loadgen background -multiple 5 on 2 embedded rows: %v, want a refusal naming the embedding queue", err)
	}
	var owed int64
	if err := c.database.Pool.QueryRow(context.Background(), `select count(*) from embeddings where embedded_hash is distinct from content_hash`).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if owed != 1 {
		t.Errorf("after the refused raise the queue owes %d rows, want its 1: a raise that cannot finish marks nothing", owed)
	}
	_, three := c.run(t, backgroundPhaseStart, "3", "-before", c.file(backgroundPhaseBefore, "5"), "-held", c.file(backgroundPhaseHeld, "5"), "-phase-record", c.phaseRecord(t, 3))
	if got := three["embedding queue"].Owed; got != 3 {
		t.Errorf("at multiple 3 the queue owes %d, want 3 × max(1, 1) = 3 (%s)", got, three["embedding queue"].How)
	}
}

// TestBackgroundSummarizesTheCheckStatesMarksAtARefusedRaise: a copy whose settler owes 5 issues,
// 2 due now (failures 0 and 1) and 3 due later (failures 0, 1 and 3), holds 1 issue with check
// states and no mark, too few for the raise of 2 × max(5, 5) − 5 = 5. Before the refusal, loadgen
// background logs what the count counted, read after the raise was rolled back: the marks split
// into due now and due later, each by failures, when the later ones fall due, the issues with the
// most failures as samples, and for each issue with failures its heads and the keys the copy's
// CI-record bucket holds of each, as the settler's lookup lists them.
func TestBackgroundSummarizesTheCheckStatesMarksAtARefusedRaise(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	b40, c40, d40 := strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	c.exec(t, `insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`)
	c.exec(t, `insert into projects (key, name, next_number, default_assignee) values ('BGW', 'Background fixture', 7, 'alice')`)
	rk := ""
	for n := 1; n <= 6; n++ {
		key := "BGW-" + strconv.Itoa(n)
		rk = rank.Between(rk, "")
		c.exec(t, `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'BGW', $2, $1, 'triage', '{"kind":"user","id":"alice"}'::jsonb, $3)`, key, n, rk)
	}
	c.exec(t, `insert into pull_request_heads (repo, number, head_sha, state, issue_key, ci_read_sha) values
		('acme/app', 21, $1, 'open', 'BGW-2', $1), ('acme/app', 41, $2, 'open', 'BGW-4', null), ('acme/app', 51, $3, 'open', 'BGW-5', null)`, d40, b40, c40)
	c.exec(t, `insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state, reason, ci_case, event_seq)
		values ('BGW-5', 'acme/app', $1, 'block-1', gen_random_uuid(), 1, 'unknown', 'read_failed', 'read_failed', 1)`, c40)
	c.exec(t, `insert into check_state_sets (issue_key, repo, head_sha, event_seq) values ('BGW-6', 'acme/app', repeat('e', 40), 1)`)
	c.exec(t, `delete from embeddings`)
	c.exec(t, `delete from search_items_queue`)
	c.exec(t, `delete from check_states_owed`)
	c.exec(t, `insert into check_states_owed (issue_key, due_at, failures) values
		('BGW-1', '2020-01-01T00:00:00Z', 0), ('BGW-2', '2020-01-01T00:00:00Z', 1),
		('BGW-3', '2030-01-01T00:00:00Z', 0), ('BGW-4', '2030-01-01T00:10:00Z', 1), ('BGW-5', '2030-01-01T00:20:00Z', 3)`)
	c.exec(t, `update suggestion_outcome_cursor set event_id = 0`)

	kv, err := c.js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range []cistore.State{{Owner: "acme", Repo: "app", Number: "41", SHA: b40}, {Owner: "other", Repo: "app", Number: "51", SHA: c40}} {
		b, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Put(cistore.Key(record.Owner, record.Repo, record.Number, record.SHA), b); err != nil {
			t.Fatal(err)
		}
	}

	c.run(t, backgroundPhaseBefore, "2", "-copy", copyFile(t, 10))
	c.run(t, backgroundPhaseHeld, "2")
	before, err := readBackgroundCounts(c.file(backgroundPhaseBefore, "2"), "-before", backgroundPhaseBefore)
	if err != nil {
		t.Fatal(err)
	}
	held, err := readBackgroundCounts(c.file(backgroundPhaseHeld, "2"), "-held", backgroundPhaseHeld)
	if err != nil {
		t.Fatal(err)
	}
	url, err := os.ReadFile(c.pgFile)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, strings.TrimSpace(string(url)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	var logged strings.Builder
	_, err = countBackground(ctx, conn, c.js, nil, backgroundPhaseStart, 2, before, held, time.Now, newLogger("background", &logged))
	if want := "check states settler: the raise M × max(B, R) − R = 2 × max(5, 5) − 5 = 5 needs 5 done issues to mark owed again, and the copy holds 1"; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("the raise of 5 on 1 issue with check states and no mark: %v, want %q", err, want)
	}
	t.Logf("the summary:\n%s", logged.String())

	var lines []string
	for _, l := range strings.Split(logged.String(), "\n") {
		if _, line, found := strings.Cut(l, "loadgen background: check states settler: "); found {
			lines = append(lines, line)
		}
	}
	want := []string{
		"its count counted 5 issues holding 5 marks in check_states_owed",
		"due now (due_at <= now(), which the settler's next pass takes): 2 issues; by failures 0: 1, 1: 1, 2+: 0",
		"due later (marks only the settler leaves: a read again after a failed read of the CI record, failures 1 and up, or when a CI record leaves the bucket, failures 0): " +
			"3 issues; by failures 0: 1, 1: 1, 2+: 1; falling due from 2030-01-01T00:00:00Z to 2030-01-01T00:20:00Z",
		"sample BGW-5: due_at 2030-01-01T00:20:00Z (later), failures 3, 1 mark",
		"sample BGW-2: due_at 2020-01-01T00:00:00Z (now), failures 1, 1 mark",
		"sample BGW-4: due_at 2030-01-01T00:10:00Z (later), failures 1, 1 mark",
		"sample BGW-1: due_at 2020-01-01T00:00:00Z (now), failures 0, 1 mark",
		"sample BGW-3: due_at 2030-01-01T00:00:00Z (later), failures 0, 1 mark",
		"the settler reads CI from the copy's NATS CI-record bucket (cistore settler lookup), and Dispatch's database keeps no error class of a failed read: only Dispatch's log names one",
		"the copy's NATS CI-record bucket (cistore settler lookup): stream KV_" + bus.CIStateBucket + " holds 2 messages",
		"head of BGW-5: acme/app#51 at " + c40 + ", open, ci_read_sha none, ci_gave_up_sha none, ci_record_expires_at none, a check state published read_failed there: yes; " +
			"the bucket holds 1 key of #51 at that commit, 0 under acme/app in any case, listed in ",
		"head of BGW-2: acme/app#21 at " + d40 + ", open, ci_read_sha " + d40 + ", ci_gave_up_sha none, ci_record_expires_at none, a check state published read_failed there: no; " +
			"the bucket holds 0 keys of #21 at that commit, 0 under acme/app in any case, listed in ",
		"head of BGW-4: acme/app#41 at " + b40 + ", open, ci_read_sha none, ci_gave_up_sha none, ci_record_expires_at none, a check state published read_failed there: no; " +
			"the bucket holds 1 key of #41 at that commit, 1 under acme/app in any case, listed in ",
	}
	if len(lines) != len(want) {
		t.Fatalf("the refusal logged %d lines of the check states settler's summary, want %d:\n%s", len(lines), len(want), strings.Join(lines, "\n"))
	}
	for i, w := range want {
		if !strings.HasPrefix(lines[i], w) {
			t.Errorf("line %d of the summary is\n%s\nwant it to start\n%s", i, lines[i], w)
		}
	}
}

// TestTheCheckStatesRaiseMarksEachIssueATriggerCanMark: the check states settler's raise marks,
// in issue key order up to its limit, each issue that no mark names and that a trigger of
// check_states_owed can mark: one holding a set of checks the settler published, one whose
// Verification document holds a check block, by its role or by the slug a document of no role
// holds it under, one a pull request head is attributed to, one whose link names a pull request
// and the check's issue of a check result. An issue that no trigger reaches is not marked: its
// document of no role holds a check block, its link names no pull request and a result names it
// as the issue it was recorded on, not as its check's. An issue already marked is not marked again.
func TestTheCheckStatesRaiseMarksEachIssueATriggerCanMark(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	c.exec(t, `insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`)
	c.exec(t, `insert into projects (key, name, next_number, default_assignee) values ('BGW', 'Background fixture', 9, 'alice')`)
	rk := ""
	for n := 1; n <= 8; n++ {
		key := "BGW-" + strconv.Itoa(n)
		rk = rank.Between(rk, "")
		c.exec(t, `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'BGW', $2, $1, 'triage', '{"kind":"user","id":"alice"}'::jsonb, $3)`, key, n, rk)
	}
	sha := strings.Repeat("a", 40)
	checkBlock := func(issue, slug string, role any) string {
		t.Helper()
		var id string
		if err := c.database.Pool.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by)
			values ($1, 'BGW', $2, $2, 'doc', $3, '{"kind":"user","id":"alice"}'::jsonb) returning id::text`, issue, slug, role).Scan(&id); err != nil {
			t.Fatal(err)
		}
		c.exec(t, `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1, 'block-1', 'node-1', 'check', 'digest', 'the check', 1, now())`, id)
		return id
	}
	c.exec(t, `insert into check_state_sets (issue_key, repo, head_sha, event_seq) values ('BGW-1', 'acme/app', $1, 1), ('BGW-8', 'acme/app', $1, 1)`, sha)
	checkBlock("BGW-2", "verification-md", "verification")
	checkBlock("BGW-3", "verification-md", nil)
	c.exec(t, `insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ('acme/app', 41, $1, 'closed', 'BGW-4'), ('acme/app', 42, $1, 'open', null)`, sha)
	c.exec(t, `insert into issue_external_links (issue_key, url, kind) values ('BGW-5', 'https://github.com/other/lib/pull/7', 'link'),
		('BGW-7', 'https://github.com/acme/app/issues/9', 'link')`)
	notes := checkBlock("BGW-7", "notes-md", nil)
	c.exec(t, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		values ('BGW-7', 'BGW-6', $1, 'block-1', 1, 'digest', 'tester', $2, 'fail', '{"kind":"user","id":"alice"}'::jsonb)`, notes, sha)
	c.exec(t, `delete from check_states_owed`)
	c.exec(t, `select check_states_owe('BGW-8')`)

	conn := openBackgroundConn(t, c)
	var last int64
	raise := func(extra int64) (int64, []string) {
		t.Helper()
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		raised, _, err := raiseCheckStates(ctx, tx, extra)
		if err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("the raise of %d: %v", extra, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		rows, err := c.database.Pool.Query(ctx, `select issue_key from check_states_owed where id > $1 order by issue_key`, last)
		if err != nil {
			t.Fatal(err)
		}
		marked, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if err := c.database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from check_states_owed`).Scan(&last); err != nil {
			t.Fatal(err)
		}
		return raised, marked
	}
	if err := c.database.Pool.QueryRow(ctx, `select max(id) from check_states_owed`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if raised, marked := raise(3); raised != 3 || !slices.Equal(marked, []string{"BGW-1", "BGW-2", "BGW-3"}) {
		t.Errorf("the raise of 3 marked %v and says %d, want the first 3 issues a trigger can mark that no mark names, by key: BGW-1, BGW-2 and BGW-3", marked, raised)
	}
	if raised, marked := raise(10); raised != 3 || !slices.Equal(marked, []string{"BGW-4", "BGW-5", "BGW-6"}) {
		t.Errorf("the raise of 10 marked %v and says %d, want the 3 left a trigger can mark: BGW-4, BGW-5 and BGW-6, and neither BGW-7, which no trigger reaches, nor BGW-8, marked before", marked, raised)
	}
	var unreached, before int64
	if err := c.database.Pool.QueryRow(ctx, `select count(*) filter (where issue_key = 'BGW-7'), count(*) filter (where issue_key = 'BGW-8') from check_states_owed`).Scan(&unreached, &before); err != nil {
		t.Fatal(err)
	}
	if unreached != 0 || before != 1 {
		t.Errorf("after the raises BGW-7 holds %d marks and BGW-8 %d, want 0 for the issue no trigger reaches and the 1 made before the raises", unreached, before)
	}
}

// TestBackgroundHoldsTheSweepUnmeasuredWhileItsCursorIsNull: on a copy whose suggestion sweep has
// run no pass, its cursor null, the sweep owes one first pass over every pending suggestion, not
// the events: loadgen background writes it unmeasured, not as the copy's 5 events, and a raise
// from that count is refused naming the loop. Once a pass has set the cursor to the newest event,
// as a serving process's first pass does, it is counted, owing 0.
func TestBackgroundHoldsTheSweepUnmeasuredWhileItsCursorIsNull(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	c.exec(t, `insert into events (seq, type, actor, payload, notify)
		select g, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false from generate_series(1, 5) g`)
	c.exec(t, `insert into search_text_versions_fill (id, event_id, event_at, reach, rules) select 1, max(id), now(), now(), 1 from events
		on conflict (id) do update set event_id = excluded.event_id`)
	c.exec(t, `update suggestion_outcome_cursor set event_id = null`)
	_, before := c.run(t, backgroundPhaseBefore, "3", "-copy", copyFile(t, 10))
	if sweep := before["suggestion outcome sweep"]; sweep.Unmeasured == "" {
		t.Errorf("with its cursor null the sweep is counted %d %s (%s), want it unmeasured", sweep.Owed, sweep.Unit, sweep.How)
	}
	if fill := before["keyword fill"]; fill.Unmeasured != "" || fill.Owed != 0 {
		t.Errorf("the keyword fill, its cursor at the newest event, reads %+v, want 0 counted", fill)
	}
	c.run(t, backgroundPhaseHeld, "3")
	err := runBackground([]string{"-pg-file", c.pgFile, "-nats", c.natsURL, "-phase", backgroundPhaseStart, "-multiple", "3",
		"-before", c.file(backgroundPhaseBefore, "3"), "-held", c.file(backgroundPhaseHeld, "3"), "-phase-record", c.phaseRecord(t, 3), "-out", filepath.Join(c.dir, "start-null.json")})
	if err == nil || !strings.Contains(err.Error(), "suggestion outcome sweep") {
		t.Errorf("a raise from an unmeasured sweep: %v, want a refusal naming the sweep", err)
	}
	c.exec(t, `update suggestion_outcome_cursor set event_id = (select max(id) from events)`)
	_, set := c.run(t, backgroundPhaseEnd, "3")
	if sweep := set["suggestion outcome sweep"]; sweep.Unmeasured != "" || sweep.Owed != 0 {
		t.Errorf("with its cursor at the newest event the sweep reads %+v, want 0 counted", sweep)
	}
}

// TestBackgroundCountsTheNATSLoopsOnTheCopysNATS: the intakes' owed work is the messages their
// durable consumers of the notification stream hold unacknowledged, delivered or not, and CI
// verify's is the verify and read requests the CI bucket holds, as Dispatch's own CI record writer
// lists them: a record's key and a deleted request are not counted. With no -nats, each of those
// loops is unmeasured, and each database loop is still counted.
func TestBackgroundCountsTheNATSLoopsOnTheCopysNATS(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	c.exec(t, `update suggestion_outcome_cursor set event_id = 0`)
	ctx := context.Background()
	if len(c.stream.Subjects) == 0 {
		t.Fatalf("the notification stream holds no subject: %+v", c.stream)
	}
	base := strings.NewReplacer(".>", "", ".*", "").Replace(c.stream.Subjects[0])
	consumers := []struct {
		durable, subject string
		messages         int
	}{
		{bus.DispatchDeliveryDurable, base + ".loadtest.github", 3},
		{bus.DispatchJobDurable, base + ".loadtest.jobs", 2},
		{bus.DispatchLegionStateDurable, base + ".loadtest.legion", 4},
	}
	for _, consumer := range consumers {
		if _, err := c.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: consumer.durable, AckPolicy: natsgo.AckExplicitPolicy, FilterSubject: consumer.subject}); err != nil {
			t.Fatalf("add consumer %s: %v", consumer.durable, err)
		}
		for i := range consumer.messages {
			if _, err := c.js.Publish(consumer.subject, []byte(strconv.Itoa(i))); err != nil {
				t.Fatalf("publish to %s: %v", consumer.subject, err)
			}
		}
	}
	sub, err := c.js.PullSubscribe(consumers[0].subject, consumers[0].durable, natsgo.Bind(bus.Stream, consumers[0].durable))
	if err != nil {
		t.Fatal(err)
	}
	if delivered, err := sub.Fetch(1, natsgo.Context(testnats.Context(t))); err != nil || len(delivered) != 1 {
		t.Fatalf("fetch one message of %s unacknowledged: %d, %v", consumers[0].durable, len(delivered), err)
	}

	kv, err := c.js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	put := func(key string, value any) {
		t.Helper()
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Put(key, b); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	request := func(kind string, n int) (string, map[string]any) {
		number, sha := strconv.Itoa(n), strings.Repeat(strconv.Itoa(n%10), 40)
		return kind + "." + cistore.Key("acme", "app", number, sha), map[string]any{"kind": kind, "owner": "acme", "repo": "app", "number": number, "sha": sha, "generation": 1, "claim_id": "claim-" + number}
	}
	for n := 1; n <= 2; n++ {
		put(request("verify", n))
	}
	for n := 3; n <= 5; n++ {
		put(request("read", n))
	}
	gone, value := request("read", 6)
	put(gone, value)
	if err := kv.Delete(gone); err != nil {
		t.Fatal(err)
	}
	put(cistore.Key("acme", "app", "7", strings.Repeat("7", 40)), map[string]any{"owner": "acme"})

	writer, err := cistore.OpenWriter(c.conn, c.js, logging.New("background test"), cistore.NewVerifyWatch(logging.New("background test")))
	if err != nil {
		t.Fatal(err)
	}
	reads, err := writer.ReadRequests(ctx)
	if err != nil {
		t.Fatal(err)
	}
	verifies, err := writer.VerifyRequests(ctx)
	if err != nil {
		t.Fatal(err)
	}
	listed := len(reads) + len(verifies)
	if listed != 5 {
		t.Fatalf("Dispatch's CI record writer lists %d read and %d verify requests, want the 3 and 2 written", len(reads), len(verifies))
	}

	_, loops := c.run(t, backgroundPhaseEnd, "1")
	for loop, want := range map[string]int64{"delivery intakes": 5, "Legion state intake": 4, "CI verify": int64(listed)} {
		if got := loops[loop].Owed; got != want {
			t.Errorf("%s owes %d, want %d (%s)", loop, got, want, loops[loop].How)
		}
	}
	dbOnly := filepath.Join(c.dir, "background-database-only.json")
	if err := runBackground([]string{"-pg-file", c.pgFile, "-phase", backgroundPhaseEnd, "-out", dbOnly}); err != nil {
		t.Fatalf("loadgen background with no -nats: %v", err)
	}
	f, _, err := readStepFile[backgroundFile](dbOnly, "background", "a background file", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range f.Loops {
		nats := l.Inactive == "" && slices.ContainsFunc(backgroundLoops, func(def backgroundLoopDef) bool { return def.name == l.Loop && def.count == "" })
		if nats != (l.Unmeasured != "") {
			t.Errorf("with no -nats, %s is unmeasured %t (%q), want %t: only a loop whose owed work is on NATS, and that its CI lane mode does not stop, is unmeasured", l.Loop, l.Unmeasured != "", l.Unmeasured, nats)
		}
	}
}

// TestBackgroundCountsEachCILaneLoopInItsMode: the CI intake owes what its three consumers hold, the
// copies stream's, the receipts stream's and the notification stream's repairs, and the CI verify
// what the CI state bucket's requests are. With no control serving the CI lane, loadgen background
// counts the verify request and writes the CI intake inactive, owing 0, with why and with no class;
// once a control serves, it counts the intake's 2 copies, 1 receipt and 1 repair, one copy fetched
// and not acknowledged, and writes the CI verify inactive, owing 0, with why and with no class.
func TestBackgroundCountsEachCILaneLoopInItsMode(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	c.provisionCIEvidence(t)
	c.bindCIRepairDurable(t)
	for _, subject := range []string{cievidence.CopiesSubjectPrefix + "acme.app.check_run", cievidence.CopiesSubjectPrefix + "acme.app.check_suite",
		cievidence.ReceiptsSubjectPrefix + "acme.app.check_run", contracts.GithubCIRepairSubject("acme", "app")} {
		if _, err := c.js.Publish(subject, []byte("{}")); err != nil {
			t.Fatalf("publish to %s: %v", subject, err)
		}
	}
	sub, err := c.js.PullSubscribe(cievidence.CopiesSubjects, bus.DispatchCIDurable, natsgo.Bind(cievidence.CopiesStream, bus.DispatchCIDurable))
	if err != nil {
		t.Fatal(err)
	}
	if delivered, err := sub.Fetch(1, natsgo.Context(testnats.Context(t))); err != nil || len(delivered) != 1 {
		t.Fatalf("fetch one copy unacknowledged: %d, %v", len(delivered), err)
	}
	kv, err := c.js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put("verify.acme.app.41."+strings.Repeat("a", 40), []byte("{}")); err != nil {
		t.Fatal(err)
	}
	intake, verify := loopDef(t, "CI intake"), loopDef(t, "CI verify")

	_, legacy := c.run(t, backgroundPhaseEnd, "1")
	if l := legacy["CI intake"]; l.Inactive != intake.lane.why || l.Owed != 0 || l.Unmeasured != "" || l.Class != "" {
		t.Errorf("with no control serving the CI lane, the CI intake is %+v, want it inactive, owing 0, with no class, saying %q", l, intake.lane.why)
	}
	if l := legacy["CI verify"]; l.Inactive != "" || l.Owed != 1 || l.Class != verify.class.String() {
		t.Errorf("with no control serving the CI lane, the CI verify is %+v, want its 1 request counted, classed %q", l, verify.class)
	}
	c.exec(t, ciLaneServingSQL)
	_, serving := c.run(t, backgroundPhaseEnd, "1")
	if l := serving["CI intake"]; l.Inactive != "" || l.Owed != 4 || l.Class != intake.class.String() {
		t.Errorf("with the CI lane serving, the CI intake is %+v, want its 2 copies, 1 receipt and 1 repair counted, classed %q", l, intake.class)
	}
	if l := serving["CI verify"]; l.Inactive != verify.lane.why || l.Owed != 0 || l.Unmeasured != "" || l.Class != "" {
		t.Errorf("with the CI lane serving, the CI verify is %+v, want it inactive, owing 0, with no class, saying %q", l, verify.lane.why)
	}
}

// TestTheRefsFormsReconciliationOwesTheQueueRowsThisBuildsWritesLeave: the refs forms
// reconciliation, a loop the pre-window phase drains and feeds, owes the ask of each ask block a
// document's block index adds or drops, which this build's own triggers owe it (migration
// 20261224033131), and counts each of its queues' rows, a text two queues hold once in each, the
// one source rule's live and seed queues among them.
func TestTheRefsFormsReconciliationOwesTheQueueRowsThisBuildsWritesLeave(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	if def := loopDef(t, "refs forms reconciliation"); !def.class.covered() || !def.class.drained() {
		t.Errorf("the refs forms reconciliation is classed %q, want a covered loop the pre-window phase drains: this build's writes fill its queues", def.class)
	}
	doc := c.documents(t, "FRM", 1)[0]
	var ask string
	if err := c.database.Pool.QueryRow(ctx, `insert into asks (author, question, artifact_id, block_artifact_id, block_id)
		values ('{"kind":"user","id":"alice"}'::jsonb, 'Which?', $1, $1, 'b-ask1') returning id::text`, doc).Scan(&ask); err != nil {
		t.Fatal(err)
	}
	settle := func() {
		t.Helper()
		c.exec(t, `delete from refs_forms_owed`)
		for _, queue := range []string{"refs_decisions_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed", "refs_one_source_owed"} {
			c.exec(t, `delete from `+queue)
		}
	}
	owed := func(want int64, what string) {
		t.Helper()
		_, loops := c.run(t, backgroundPhaseEnd, "1")
		if got := loops["refs forms reconciliation"]; got.Owed != want || got.Unit != "queue rows" {
			t.Errorf("the refs forms reconciliation owes %d %s, want %d queue rows: %s", got.Owed, got.Unit, want, what)
		}
	}
	settle()
	c.exec(t, `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1, 'b-ask1', 'node-ask1', 'ask', 'sha', 'Which?', 1, now())`, doc)
	owed(1, "the ask whose block the document's index added")
	settle()
	c.exec(t, `delete from document_blocks where artifact_id = $1`, doc)
	owed(1, "the ask whose block the document's index dropped")
	c.exec(t, `insert into refs_one_source_owed (kind, id) values ('ask', $1::uuid)`, ask)
	c.exec(t, `insert into refs_one_source_seed_owed (kind, id) values ('comment', gen_random_uuid()), ('artifact', gen_random_uuid())`)
	owed(4, "the ask once in each of two queues, and the seed's two texts")
}

// TestTheBlockIndexReconciliationOwesTheWindowsItsArmLists: the block index reconciliation, a loop
// the pre-window phase drains and feeds, owes the windows of each document and item its window arm
// lists, as the server lists them (refs.DocumentsOwedWindows, refs.ItemsOwedWindows): a document
// whose version write marked it, and a retired one; a marked document owed a block index that
// holds no block is no window the arm writes, and the index part owes it instead.
func TestTheBlockIndexReconciliationOwesTheWindowsItsArmLists(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	if def := loopDef(t, "block index reconciliation"); !def.class.covered() || !def.class.drained() {
		t.Errorf("the block index reconciliation is classed %q, want a covered loop the pre-window phase drains: this build's writes owe it windows", def.class)
	}
	docs := c.documents(t, "BIX", 3)
	written, retired, unindexed := docs[0], docs[1], docs[2]
	c.exec(t, `insert into artifact_retirements (artifact_id) values ($1)`, retired)
	for _, table := range []string{"document_block_versions", "block_grammar_owed", "refs_grammar_owed"} {
		c.exec(t, `delete from `+table)
	}
	for _, table := range []string{"comment_block_state", "message_block_state", "ask_block_state"} {
		c.exec(t, `update `+table+` set owed_at = null, windows_owed_at = null`)
	}
	c.exec(t, `insert into document_block_versions (artifact_id, version, store_version, windows_owed_at)
		values ($1, 1, 1, now()), ($2, null, null, now()), ($3, null, null, now())`, written, retired, unindexed)
	documents, err := refs.DocumentsOwedWindows(ctx, c.database.Pool, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	listed := len(documents)
	for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage, refs.ItemAsk} {
		items, err := refs.ItemsOwedWindows(ctx, c.database.Pool, kind, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		listed += len(items)
	}
	_, loops := c.run(t, backgroundPhaseEnd, "1")
	got := loops["block index reconciliation"]
	parts := map[string]int64{}
	for _, p := range got.Parts {
		parts[p.Name] = p.Owed
	}
	if listed != 2 || parts["windows"] != int64(listed) || parts["index"] != 1 || got.Owed != 3 {
		t.Errorf("the block index reconciliation owes %+v, and the server's window arm lists %d, want 2 windows, as many as it lists, and 1 document owed its index", got, listed)
	}
}

// TestTheDeliveryReconcileIsCountedByPart: the delivery reconcile, out of R20 for the bounded
// batches its passes take, is counted in the report by part: the heads a write left unread and
// those a read stamped below this build's attribution rule, which together are what the server's
// pass lists (delivery.ListStalePullRequestHeads), and the deliveries the intake could not store;
// a head read through a fork and a closed one are neither.
func TestTheDeliveryReconcileIsCountedByPart(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	c.exec(t, `insert into pull_request_heads (repo, number, head_sha, state, checked_at, attribution_rule, read_via) values
		('acme/app', 1, repeat('1', 40), 'open', null, 0, null),
		('acme/app', 2, repeat('2', 40), 'merged', now(), 0, null),
		('acme/app', 3, repeat('3', 40), 'open', now(), $1, null),
		('acme/app', 4, repeat('4', 40), 'open', null, 0, 'acme/fork'),
		('acme/app', 5, repeat('5', 40), 'closed', null, 0, null)`, delivery.AttributionRuleVersion)
	c.exec(t, `insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action) values ('guid-1', 'notifications.github.acme.app.pr', '{}', 'pr', 'opened')`)
	stale, err := delivery.ListStalePullRequestHeads(ctx, c.database.Pool, delivery.PullRequestHeadBatch)
	if err != nil {
		t.Fatal(err)
	}
	_, loops := c.run(t, backgroundPhaseEnd, "1")
	got := loops["delivery reconcile"]
	parts := map[string]int64{}
	for _, p := range got.Parts {
		parts[p.Name] = p.Owed
	}
	if got.Class != classOut.String() || got.Owed != 3 || parts["unread heads"] != 1 || parts["heads below the rule"] != 1 || parts["owed deliveries"] != 1 ||
		int64(len(stale)) != parts["unread heads"]+parts["heads below the rule"] {
		t.Errorf("the delivery reconcile is %+v, and the server's pass lists %d stale heads, want it out of R20 owing 1 unread head, 1 below the rule and 1 delivery, the heads as many as the pass lists", got, len(stale))
	}
}

// TestBackgroundCountsTheMergeStateRecordsWhoseReadIsDue: the merge-state reader's owed work is
// each record of the merge-state bucket whose read is due as mergestate decides it
// (mergestate.Record.Due): a read owed while a subscriber's interest is live or none is recorded, a
// first CONFLICTING read ConfirmWait old, and a topic the listener's scan found, whose discovery
// owes its pull request's read. A read that waits (another reader's claim, an unknown answer's
// ladder, a first read younger than ConfirmWait), a read answered, a lapsed interest, a pull
// request a read found closed, a topic already resolved, a number no query names, a value no reader
// reads, a value under another pull request's key, a deleted record and a key of no record count
// nothing. Dispatch's own reader, on the same bucket, reads the three due pull requests and
// discovers the due topic in one pass, after which the count is the one read that discovery owes,
// and 0 after a second pass. With no merge-state bucket the loop is unmeasured, naming the bucket.
func TestBackgroundCountsTheMergeStateRecordsWhoseReadIsDue(t *testing.T) {
	t.Parallel()
	const loop = "merge-state reader"
	c := openBackgroundCopy(t)
	c.exec(t, `update suggestion_outcome_cursor set event_id = 0`)
	ctx := context.Background()
	kv, err := c.js.KeyValue(bus.MergeStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	put := func(key string, value []byte) {
		t.Helper()
		if _, err := kv.Put(key, value); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	record := func(r mergestate.Record) []byte {
		t.Helper()
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	pull := func(n string) mergestate.PullRequest {
		return mergestate.PullRequest{Owner: "acme", Repo: "app", Number: n}
	}
	topic := func(n string) mergestate.PullRequest {
		p := pull(n)
		p.TopicOnly = true
		return p
	}
	now := time.Now()
	live, lapsed := now.Add(time.Hour).UnixMilli(), now.Add(-time.Minute).UnixMilli()
	due := []mergestate.Record{
		{PullRequest: pull("1"), Owed: true, OwedSeq: 1, InterestUntil: live},
		{PullRequest: pull("2"), Owed: true, OwedSeq: 2},
		{PullRequest: pull("3"), OwedSeq: 1, InterestUntil: live,
			First: &mergestate.FirstRead{Head: "head-3", Base: "main", At: now.Add(-2 * mergestate.ConfirmWait).UnixMilli()}},
		{PullRequest: topic("4"), Owed: true, OwedSeq: 1, InterestUntil: live, Observed: []string{"ses-1"}},
	}
	notDue := []mergestate.Record{
		{PullRequest: pull("5"), Owed: true, OwedSeq: 1, InterestUntil: live, Claim: &mergestate.Claim{Until: live, Seq: 1}},
		{PullRequest: pull("6"), Owed: true, OwedSeq: 1, InterestUntil: live, NextReadAt: live, Unknown: 1},
		{PullRequest: pull("7"), OwedSeq: 1, InterestUntil: live, First: &mergestate.FirstRead{Head: "head-7", Base: "main", At: now.UnixMilli()}},
		{PullRequest: pull("8"), OwedSeq: 1, InterestUntil: live},
		{PullRequest: pull("9"), Owed: true, OwedSeq: 1, InterestUntil: lapsed},
		{PullRequest: pull("10"), Owed: true, OwedSeq: 1, InterestUntil: live, Closed: true},
		{PullRequest: topic("11"), Owed: true, OwedSeq: 1, InterestUntil: live, Resolved: true},
		{PullRequest: pull("012"), Owed: true, OwedSeq: 1, InterestUntil: live},
	}
	for _, r := range slices.Concat(due, notDue) {
		put(mergestate.Key(r.PullRequest), record(r))
	}
	put(mergestate.Key(pull("13")), record(mergestate.Record{PullRequest: pull("14"), Owed: true, OwedSeq: 1}))
	put(mergestate.Key(pull("15")), []byte("{"))
	put(mergestate.Key(pull("16")), record(mergestate.Record{PullRequest: pull("16"), Owed: true, OwedSeq: 1}))
	if err := kv.Delete(mergestate.Key(pull("16"))); err != nil {
		t.Fatal(err)
	}
	put("note.acme.app.pr17", record(mergestate.Record{PullRequest: pull("17"), Owed: true, OwedSeq: 1}))

	if _, loops := c.run(t, backgroundPhaseEnd, "1"); loops[loop].Owed != int64(len(due)) || loops[loop].Unmeasured != "" {
		t.Errorf("%s owes %d, unmeasured %q; want the %d records whose read is due (%s)", loop, loops[loop].Owed, loops[loop].Unmeasured, len(due), loops[loop].How)
	}

	github := &mergeStateGitHub{}
	reader := &mergestate.Reader{
		Bucket: func() (mergestate.Bucket, error) { return &mergestate.Bound{Client: c}, nil },
		GitHub: github, Now: func() time.Time { return now },
		NewResolver: func() mergestate.RepositoryResolver {
			return func(_ context.Context, p mergestate.PullRequest) ([]mergestate.PullRequest, error) {
				return []mergestate.PullRequest{pull(p.Number)}, nil
			}
		},
	}
	reader.Pass(ctx)
	if slices.Sort(github.asked); !slices.Equal(github.asked, []string{"1", "2", "3"}) {
		t.Errorf("Dispatch's reader read %v in its pass, want the due pull requests 1, 2 and 3", github.asked)
	}
	if _, loops := c.run(t, backgroundPhaseEnd, "1"); loops[loop].Owed != 1 {
		t.Errorf("after the reader's pass %s owes %d, want the one read the due topic's discovery owes (%s)", loop, loops[loop].Owed, loops[loop].How)
	}
	reader.Pass(ctx)
	if _, loops := c.run(t, backgroundPhaseEnd, "1"); loops[loop].Owed != 0 || !slices.Contains(github.asked, "4") {
		t.Errorf("after the reader's second pass, which read %v, %s owes %d, want 0", github.asked, loop, loops[loop].Owed)
	}

	if err := c.js.DeleteKeyValue(bus.MergeStateBucket); err != nil {
		t.Fatal(err)
	}
	if _, loops := c.run(t, backgroundPhaseEnd, "1"); !strings.Contains(loops[loop].Unmeasured, bus.MergeStateBucket) {
		t.Errorf("with no merge-state bucket %s is unmeasured %q, owing %d; want it unmeasured, naming %s", loop, loops[loop].Unmeasured, loops[loop].Owed, bus.MergeStateBucket)
	}
}

// TestBackgroundRefusesWhatItCannotCount: a phase it does not know, a multiple below 1, no database
// or output, a raise above multiple 1 with no counts of a pre-window phase, one of the two counts
// alone, the counts with no record of the phase, counts at a phase that raises nothing, and a
// pre-window phase above multiple 1 with no copy record, or above its copy's multiple, are refused
// before it connects to anything, naming the multiples.
func TestBackgroundRefusesWhatItCannotCount(t *testing.T) {
	t.Parallel()
	pgFile := credentialFileAt(t, "pg-url", "postgres://loadgen@127.0.0.1:1/dispatch\n")
	out := filepath.Join(t.TempDir(), "background.json")
	nats := "nats://127.0.0.1:1"
	sevenFold := copyFile(t, 7)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-nats", nats, "-phase", "start", "-out", out}, "-pg or -pg-file is required"},
		{[]string{"-pg-file", pgFile, "-nats", nats, "-phase", "middle", "-out", out}, "-phase must be before, drain, held, start or end"},
		{[]string{"-pg-file", pgFile, "-nats", nats, "-phase", "start", "-multiple", "0.5", "-out", out}, "-multiple must be a number of at least 1"},
		{[]string{"-pg-file", pgFile, "-nats", nats, "-phase", "start", "-multiple", "10", "-out", out}, "-multiple above 1 at -phase start needs -before and -held"},
		{[]string{"-pg-file", pgFile, "-nats", nats, "-phase", "start", "-multiple", "10", "-before", out, "-out", out}, "-before and -held come together"},
		{[]string{"-pg-file", pgFile, "-nats", nats, "-phase", "start", "-multiple", "10", "-before", out, "-held", out, "-out", out}, "-before and -held come with -phase-record"},
		{[]string{"-pg-file", pgFile, "-nats", nats, "-phase", "end", "-before", out, "-held", out, "-out", out}, "belong to -phase start"},
		{[]string{"-pg-file", pgFile, "-nats", nats, "-phase", "start"}, "-out is required"},
		{[]string{"-pg-file", pgFile, "-nats", nats, "-phase", "before", "-multiple", "10", "-out", out}, "-phase before at -multiple 10 needs -copy"},
		{[]string{"-pg-file", pgFile, "-nats", nats, "-phase", "held", "-multiple", "10", "-copy", sevenFold, "-out", out}, "-copy belongs to -phase before"},
		{[]string{"-pg-file", pgFile, "-nats", nats, "-phase", "before", "-multiple", "10", "-copy", sevenFold, "-out", out}, "-multiple 10 is above the copy's multiple 7"},
	} {
		if err := runBackground(c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("loadgen background %q: %v, want %q", c.args, err, c.want)
		}
	}
	before := filepath.Join(t.TempDir(), backgroundBeforeFile)
	if err := writeIndentedJSON(before, backgroundFile{Phase: backgroundPhaseHeld}); err != nil {
		t.Fatal(err)
	}
	err := runBackground([]string{"-pg-file", pgFile, "-nats", nats, "-phase", "start", "-multiple", "10", "-before", before, "-held", before, "-phase-record", out, "-out", out})
	if err == nil || !strings.Contains(err.Error(), `holds the counts of phase "held", not before`) {
		t.Errorf("loadgen background with a held file as -before: %v, want it refused", err)
	}
}
