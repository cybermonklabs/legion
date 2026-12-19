package upkeep_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWriteIsAppliedAfterItsCommit(t *testing.T) {
	for _, schema := range []struct {
		name    string
		dropped bool
	}{{"kept triggers", false}, {"dropped triggers", true}} {
		t.Run(schema.name, func(t *testing.T) {
			f := openFixture(t, schema.dropped)
			f.api(t)
			worker, hold := f.worker(t)
			must(t, worker.Activate(t.Context()))
			must(t, hold.Release(t.Context()))
			issue := f.create(t, "A committed issue", "")
			if marks := number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources); marks == 0 {
				t.Fatal("the committed API write left no mark")
			}
			if n := number(t, f, `select (select count(*) from embedding_queue) + (select count(*) from search_upkeep_issues)
				+ (select count(*) from search_upkeep_counts where items <> 0)`); n != 0 {
				t.Fatalf("the request changed %d head queue, count or issue rows before the worker ran", n)
			}
			want := queuedWrite(t, f, issue.Key)
			f.start(t, nil)
			testwait.Eventually(t, "the worker to apply the API write", func() bool {
				return number(t, f, `select count(*) from search_upkeep_enqueues`) == 1 &&
					number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources) == 0
			})
			requireQueue(t, f, issue.Key, "A committed issue")
			requireAudits(t, f, want)
			if n := number(t, f, `select sum(items)::bigint from search_upkeep_counts where kind in ('issue', 'document_version')`); n != 2 {
				t.Fatalf("issue and document version count = %d, want 2", n)
			}
			if n := number(t, f, `select count(*) from embedding_queue q join search_upkeep_enqueues e
				on (q.kind, q.id, q.content_hash) = (e.kind, e.id, e.content_hash)
				where q.id = $1 and q.pending_since = e.written_at`, issue.Key); n != 1 {
				t.Fatal("the queue did not keep the write's pending time")
			}
			requireNoMarkLeft(t, f)
		})
	}
}

func TestEachOwedWriteIsAppliedOnce(t *testing.T) {
	for _, batches := range []string{"one batch", "two batches"} {
		t.Run(batches, func(t *testing.T) {
			f := openFixture(t, true)
			f.api(t)
			w, _ := f.worker(t)
			must(t, w.Activate(t.Context()))
			issue := f.create(t, "Original title", "The spec.")
			drain(t, w, f)
			original := currentText(t, f, issue.Key)
			saveVector(t, f, issue.Key, original)
			drain(t, w, f)
			exec(t, f.Pool, `delete from search_upkeep_enqueues`)

			f.title(t, issue.Key, "A different title")
			b := queuedWrite(t, f, issue.Key)
			if batches == "two batches" {
				drain(t, w, f)
				requireQueue(t, f, issue.Key, currentText(t, f, issue.Key))
			}
			f.title(t, issue.Key, "Original title")
			a := queuedWrite(t, f, issue.Key)
			a.outcome = "satisfied"
			f.title(t, issue.Key, "Original title")
			f.named(t, issue)
			drain(t, w, f)
			requireAudits(t, f, b, a)
			if q := number(t, f, `select count(*) from embedding_queue where kind = 'issue' and id = $1`, issue.Key); q != 0 {
				t.Fatalf("the original vector satisfies the final write, but %d queue rows remain", q)
			}
			if got := textAt(t, f, `select embedded_hash from embeddings where kind = 'issue' and id = $1 and embedding is not null`, issue.Key); got != hash(original) {
				t.Fatalf("stored vector hash = %q, want original %q", got, hash(original))
			}
		})
	}
}

// One batch applies many issues' marks as it applies each issue alone: an enqueue
// record for each owed write under its own transaction, each issue's queue row, the
// counts and the batch's tallies, from starts that queue, find their text stored,
// requeue a dead row, repair a write that left no mark, and clear a deleted issue.
func TestOneBatchAppliesManyIssuesAsEachAlone(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	type issue struct{ key, title, start string }
	starts := []string{"pending row", "stored text and a pending row", "stored text", "dead row", "repair"}
	var issues []issue
	for i := range 50 {
		title := fmt.Sprintf("Issue %d", i)
		issues = append(issues, issue{f.create(t, title, "").Key, title, starts[i%len(starts)]})
	}
	// An issue with no artifacts can be deleted without generating other text marks.
	exec(t, f.Pool, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('UP-10000', 'UP', 10000, 'Deleted issue', '{"kind":"user","id":"alice"}', 'A')`)
	issues = append(issues, issue{"UP-10000", "Deleted issue", "deleted"})
	drain(t, w, f)
	for _, is := range issues {
		switch is.start {
		case "stored text and a pending row":
			saveVector(t, f, is.key, currentText(t, f, is.key))
			f.title(t, is.key, is.title+" edited before")
		case "stored text":
			saveVector(t, f, is.key, currentText(t, f, is.key))
		case "dead row":
			exec(t, f.Pool, `update embedding_queue set dead = true where kind = 'issue' and id = $1`, is.key)
		}
	}
	drain(t, w, f)
	exec(t, f.Pool, `delete from search_upkeep_enqueues`)

	owed := map[string][]audit{}
	tallies := map[string]int64{"issues": int64(len(issues)), "queued": 0, "satisfied": 0, "repairs": 0}
	edit := func(is issue, title, outcome string) {
		f.title(t, is.key, title)
		write := queuedWrite(t, f, is.key)
		write.outcome = outcome
		owed[is.key] = append(owed[is.key], write)
		tallies[outcome]++
	}
	for _, is := range issues {
		switch is.start {
		case "pending row", "dead row", "repair":
			edit(is, is.title+" edited", "queued")
		case "stored text and a pending row":
			edit(is, is.title, "satisfied")
		case "stored text":
			edit(is, is.title+" edited", "queued")
			edit(is, is.title, "satisfied")
		case "deleted":
			exec(t, f.Pool, `delete from issues where key = $1`, is.key)
		}
	}
	// A write while marking is off leaves no mark, so the batch repairs the text it left.
	exec(t, f.Pool, `update search_upkeep_state set marking = false where id`)
	for _, is := range issues {
		if is.start == "repair" {
			f.title(t, is.key, is.title+" edited without a mark")
			owed[is.key] = append(owed[is.key], audit{key: is.key, hash: hash(currentText(t, f, is.key)), outcome: "repair"})
			tallies["repairs"]++
		}
	}
	exec(t, f.Pool, `update search_upkeep_state set marking = true where id`)

	var logged logtest.Recorder
	w.Logger = slog.New(&logged)
	if more, err := w.Batch(t.Context()); err != nil || !more {
		t.Fatalf("batch = (%t, %v), want one batch applied", more, err)
	}
	requireNoMarkLeft(t, f)

	// Each issue's records in the order of its writes: a mark's written_at, then the batch's own.
	rows, err := f.Pool.Query(t.Context(), `select coalesce(write_xid::text, ''), id, content_hash, outcome
		from search_upkeep_enqueues order by written_at, ctid`)
	must(t, err)
	enqueues, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (audit, error) {
		var a audit
		err := row.Scan(&a.xid, &a.key, &a.hash, &a.outcome)
		return a, err
	})
	must(t, err)
	recorded := map[string][]audit{}
	for _, a := range enqueues {
		recorded[a.key] = append(recorded[a.key], a)
	}
	queueRows := 0
	for _, is := range issues {
		if !slices.Equal(recorded[is.key], owed[is.key]) {
			t.Errorf("%s (%s): enqueues = %+v, want %+v", is.key, is.start, recorded[is.key], owed[is.key])
		}
		switch is.start {
		case "pending row", "dead row", "repair":
			requireQueue(t, f, is.key, currentText(t, f, is.key))
			queueRows++
		default:
			if n := number(t, f, `select count(*) from embedding_queue where kind = 'issue' and id = $1`, is.key); n != 0 {
				t.Errorf("%s (%s) kept %d queue rows, want none", is.key, is.start, n)
			}
		}
	}
	if n := number(t, f, `select count(*) from embedding_queue q join search_upkeep_enqueues e
		on (q.kind, q.id, q.content_hash) = (e.kind, e.id, e.content_hash)
		where q.kind = 'issue' and not q.dead and q.pending_since = e.written_at`); n != queueRows {
		t.Errorf("%d live queue rows keep their write's pending time, want %d", n, queueRows)
	}
	requireHeadCounts(t, f)

	var applied []slog.Record
	for _, record := range logged.Records() {
		if record.Message == upkeep.AppliedMessage {
			applied = append(applied, record)
		}
	}
	if len(applied) != 1 {
		t.Fatalf("the worker logged %d applied batches, want 1", len(applied))
	}
	got := map[string]int64{}
	applied[0].Attrs(func(attr slog.Attr) bool {
		if _, ok := tallies[attr.Key]; ok && attr.Value.Kind() == slog.KindInt64 {
			got[attr.Key] = attr.Value.Int64()
		}
		return true
	})
	if !maps.Equal(got, tallies) {
		t.Errorf("the applied batch logged %v, want %v", got, tallies)
	}
}

// The applied line counts the batch's issue_text marks that a later mark of the same issue
// followed in that batch, and the markdown the batch read for them in bytes, not characters:
// both reads of a mark whose kept markdown won over its version's.
func TestTheBatchLogCountsSupersededMarks(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	// The store keeps a document's markdown with a final newline, so each one here ends with one.
	const ySpec = "La spécification de Y — 日本語.\n"
	x, y := f.create(t, "X", "La spécification de X.\n"), f.create(t, "Y", ySpec)
	drain(t, w, f)

	// upload writes a version of X's primary document and checks that it holds markdown as given.
	upload := func(markdown string) {
		t.Helper()
		f.upload(t, x.Key, "spec.md", markdown)
		if got := latestMarkdown(t, f, x.PrimaryArtifactID); got != markdown {
			t.Fatalf("the upload stored the markdown %q, want %q", got, markdown)
		}
	}
	requirePending := func(key string, want int) {
		t.Helper()
		if n := number(t, f, `select count(*) from search_upkeep_marks where source = any($1)
			and source = 'issue_text' and key = $2`, upkeep.OwnSources, key); n != want {
			t.Fatalf("%s has %d issue_text marks waiting, want %d", key, n, want)
		}
	}
	// requireApplied runs one batch, which applies every mark, and checks its applied line.
	requireApplied := func(textMarks, superseded, bytes int) {
		t.Helper()
		var logged logtest.Recorder
		w.Logger = slog.New(&logged)
		if more, err := w.Batch(t.Context()); err != nil || !more {
			t.Fatalf("batch = (%t, %v), want one batch applied", more, err)
		}
		requireNoMarkLeft(t, f)
		var lines []map[string]int64
		for _, record := range logged.Records() {
			if record.Message != upkeep.AppliedMessage {
				continue
			}
			counts := map[string]int64{}
			record.Attrs(func(attr slog.Attr) bool {
				if attr.Value.Kind() == slog.KindInt64 {
					counts[attr.Key] = attr.Value.Int64()
				}
				return true
			})
			lines = append(lines, counts)
		}
		if len(lines) != 1 {
			t.Fatalf("the worker logged %d applied batches, want 1", len(lines))
		}
		want := map[string]int64{"issue_text_marks": int64(textMarks), "superseded_marks": int64(superseded),
			"superseded_markdown_bytes": int64(bytes)}
		for key, value := range want {
			if got, ok := lines[0][key]; !ok || got != value {
				t.Errorf("the applied batch logged %s %d (present: %t), want %d; the line's counts: %v", key, got, ok, value, lines[0])
			}
		}
	}

	// Three versions of X, whose markdowns hold multibyte characters, and one title of Y: X's first
	// two marks are superseded, and the bytes are their markdowns' octets, not their characters.
	versions := []string{"Première version — é.\n", "Deuxième version — 日本語.\n", "Troisième version — ü.\n"}
	for _, markdown := range versions {
		upload(markdown)
	}
	f.title(t, y.Key, "Y edited")
	requirePending(x.Key, 3)
	requirePending(y.Key, 1)
	bytes := len(versions[0]) + len(versions[1])
	if chars := utf8.RuneCountInString(versions[0] + versions[1]); chars == bytes {
		t.Fatalf("the superseded markdowns hold %d characters in %d bytes, want multibyte characters", chars, bytes)
	}
	requireApplied(4, 2, bytes)

	// One mark of each issue: nothing is superseded.
	const xMarkdown = "Quatrième version — ö.\n"
	upload(xMarkdown)
	f.title(t, y.Key, "Y edited again")
	requireApplied(2, 0, 0)

	// Two marks of each of two issues: one superseded mark each, and their bytes add up, each the
	// markdown of its issue's latest version, which a title's mark reads.
	if got := latestMarkdown(t, f, y.PrimaryArtifactID); got != ySpec {
		t.Fatalf("Y's document holds %q, want its spec %q", got, ySpec)
	}
	f.title(t, x.Key, "X once")
	f.title(t, x.Key, "X twice")
	f.title(t, y.Key, "Y once")
	f.title(t, y.Key, "Y twice")
	requireApplied(4, 2, len(xMarkdown)+len(ySpec))

	// A version of 40 bytes leaves X's first mark; an update by SQL replaces its markdown in place
	// with 100 bytes, keeping the 40 for the first mark, and leaves X's second mark. The first mark
	// reads the version's 100 bytes and its kept 40, which win: 140 bytes for one superseded mark.
	upload(strings.Repeat("a", 39) + "\n")
	exec(t, f.Pool, `update artifact_versions set markdown = $2
		where artifact_id = $1 and number = (select max(number) from artifact_versions where artifact_id = $1)`,
		x.PrimaryArtifactID, strings.Repeat("b", 100))
	requirePending(x.Key, 2)
	if n := number(t, f, `select count(*) from search_upkeep_mark_texts t join search_upkeep_marks m on m.id = t.mark_id
		where m.source = any($1) and m.key = $2 and octet_length(t.markdown) = 40`, upkeep.OwnSources, x.Key); n != 1 {
		t.Fatalf("the replacement kept the 40 bytes for %d marks of X, want its first", n)
	}
	requireApplied(2, 1, 140)
}

// latestMarkdown is the markdown of a document's latest version.
func latestMarkdown(t *testing.T, f *fixture, artifactID string) string {
	t.Helper()
	return textAt(t, f, `select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, artifactID)
}

func TestWritesCommittingOutOfIdOrderAreEachAppliedOnce(t *testing.T) {
	for _, dropped := range []bool{false, true} {
		t.Run(fmt.Sprintf("dropped=%t", dropped), func(t *testing.T) {
			f := openFixture(t, dropped)
			f.api(t)
			w, _ := f.worker(t)
			must(t, w.Activate(t.Context()))
			a, b := f.create(t, "First", ""), f.create(t, "Second", "")
			drain(t, w, f)
			exec(t, f.Pool, `delete from search_upkeep_enqueues`)
			barrier := holdEvent(t, f, a.Key)
			answerA := f.asyncRequest(t, http.MethodPatch, "/api/v1/issues/"+a.Key, map[string]any{"title": "A draws its mark first"})
			storetest.WaitForLockWaiters(t, barrier, 1)
			f.title(t, b.Key, "B commits before A")
			writeB := queuedWrite(t, f, b.Key)
			idB := number(t, f, `select id from search_upkeep_marks where source = any($1) and source = 'issue_text' and key = $2`, upkeep.OwnSources, b.Key)
			eventB := number(t, f, `select max(id) from events where issue_key = $1`, b.Key)
			drain(t, w, f)
			requireAudits(t, f, writeB)
			must(t, barrier.Rollback(t.Context()))
			answered(t, testwait.Receive(t, "the earlier mark's write to commit", answerA), http.StatusOK)
			writeA := queuedWrite(t, f, a.Key)
			idA := number(t, f, `select id from search_upkeep_marks where source = any($1) and source = 'issue_text' and key = $2`, upkeep.OwnSources, a.Key)
			eventA := number(t, f, `select max(id) from events where issue_key = $1`, a.Key)
			if idA >= idB || eventA >= eventB {
				t.Fatalf("the writes did not commit in reverse id order: marks %d and %d, events %d and %d", idA, idB, eventA, eventB)
			}
			drain(t, w, f)
			requireAudits(t, f, writeB, writeA)
			requireQueue(t, f, a.Key, currentText(t, f, a.Key))
			requireQueue(t, f, b.Key, currentText(t, f, b.Key))
			requireItemState(t, f, nil)
			requireHeadCounts(t, f)
			requireNoMarkLeft(t, f)
		})
	}
}

func TestARolledBackWriteIsNotApplied(t *testing.T) {
	for _, dropped := range []bool{false, true} {
		t.Run(fmt.Sprintf("dropped=%t", dropped), func(t *testing.T) {
			f := openFixture(t, dropped)
			f.api(t)
			w, _ := f.worker(t)
			must(t, w.Activate(t.Context()))
			issue := f.create(t, "Committing title", "")
			drain(t, w, f)
			exec(t, f.Pool, `delete from search_upkeep_enqueues`)
			barrier := holdTitle(t, f, "Refused title", true)
			answer := f.asyncRequest(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"title": "Refused title"})
			storetest.WaitForLockWaiters(t, barrier, 1)
			drain(t, w, f)
			must(t, barrier.Rollback(t.Context()))
			answered(t, testwait.Receive(t, "the API write to roll back", answer), http.StatusInternalServerError)
			drain(t, w, f)
			requireAudits(t, f)
			requireQueue(t, f, issue.Key, "Committing title")
			requireItemState(t, f, nil)
			requireHeadCounts(t, f)
			requireNoMarkLeft(t, f)
		})
	}
}

func TestAStoppedWorkerResumesWithoutLossOrDouble(t *testing.T) {
	for _, dropped := range []bool{false, true} {
		t.Run(fmt.Sprintf("dropped=%t", dropped), func(t *testing.T) {
			f := openFixture(t, dropped)
			f.api(t)
			w, hold := f.worker(t)
			must(t, w.Activate(t.Context()))
			issue := f.create(t, "Original", "")
			drain(t, w, f)
			exec(t, f.Pool, `delete from search_upkeep_enqueues`)
			f.title(t, issue.Key, "Before batch commit")
			first := queuedWrite(t, f, issue.Key)
			entered := make(chan struct{})
			w.BeforeBatchCommit(func(ctx context.Context) error {
				close(entered)
				<-ctx.Done()
				return ctx.Err()
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			interrupted := async(func() error { _, err := w.Batch(ctx); return err })
			testwait.Receive(t, "the first worker to apply the batch without committing it", entered)
			cancel()
			if err := testwait.Receive(t, "the canceled batch to return", interrupted); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled batch: %v", err)
			}
			requireAudits(t, f)
			requireQueue(t, f, issue.Key, "Original")
			must(t, hold.Release(t.Context()))
			next, nextHold := f.worker(t)
			if _, err := w.Batch(t.Context()); !errors.Is(err, duty.ErrHoldLost) {
				t.Fatalf("former holder applied or returned a different error: %v", err)
			}
			drain(t, next, f)
			requireAudits(t, f, first)
			must(t, nextHold.Release(t.Context()))
			f.title(t, issue.Key, "After batch commit")
			second := queuedWrite(t, f, issue.Key)
			f.start(t, nil)
			testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the restarted worker to apply exactly one new write", func() bool {
				return number(t, f, `select count(*) from search_upkeep_enqueues`) == 2 &&
					number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources) == 0
			})
			requireAudits(t, f, first, second)
			requireQueue(t, f, issue.Key, "After batch commit")
			requireItemState(t, f, nil)
			requireHeadCounts(t, f)
			requireNoMarkLeft(t, f)
		})
	}
}

// TestRunStopsWithinItsBoundsWhenTheDatabaseStopsAtARollback ends search upkeep's context at the
// entry of its read-only batch's rollback, before pgx sends it (storetest.StatementGate), with
// each connection of its lease pool crossing a link frozen there, as a database that stops
// answering while the process stops. Run must return within the rollback's bound and its hold
// release's bound. A rollback on a context nothing ends waits at the freeze until the test ends,
// so a worker that rolls back so fails at the wait for Run.
func TestRunStopsWithinItsBoundsWhenTheDatabaseStopsAtARollback(t *testing.T) {
	t.Parallel()
	f := openFixture(t, true)
	f.api(t)
	w, hold := f.worker(t)
	must(t, w.Activate(t.Context()))
	drain(t, w, f)
	must(t, hold.Release(t.Context()))

	gate := storetest.NewStatementGate()
	through, link := storetest.LinkedStore(t, f.Store, gate)
	cfg := upkeep.Config{Leases: storetest.RawLeases(t, through.Pool), ReleaseTimeout: 100 * time.Millisecond}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Written on the worker's goroutine at its rollback, and read once reached is closed.
	var endedAt time.Time
	reached := make(chan struct{})
	gate.Arm(storetest.IsRollback, func(context.Context, *pgx.Conn) {
		link.Freeze()
		endedAt = time.Now()
		cancel()
		close(reached)
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		upkeep.Run(ctx, cfg)
	}()
	// Before the pools close (cleanups run last registered first): the restore lets a rollback
	// still waiting at the freeze reach the database, so a Run that never returned returns.
	t.Cleanup(func() {
		link.Restore()
		testwait.Receive(t, "search upkeep to stop once the link was restored", done)
	})
	testwait.Receive(t, "search upkeep's read-only batch to reach its rollback", reached)
	testwait.Receive(t, "search upkeep to stop once its context ended at a rollback the database does not answer", done)
	bound := upkeep.RollbackTimeout + upkeep.ReleaseBound(cfg) + 3*time.Second
	if took := time.Since(endedAt); took > bound {
		t.Fatalf("search upkeep stopped %v after its context ended at the rollback; want within %v", took, bound)
	}
}
