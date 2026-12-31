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
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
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

// A committed write wakes the upkeep on its notification. The worker's tick never comes here, and
// the title is written only once the worker's first batch has read no marks and rolled back, so
// nothing but the wake brings the batch that applies it.
func TestACommittedWriteWakesTheUpkeepOnItsNotification(t *testing.T) {
	t.Parallel()
	f := openFixture(t, false)
	f.api(t)
	gate := storetest.NewStatementGate()
	through, _ := storetest.LinkedStore(t, f.Store, gate)
	worker, hold := (&fixture{Store: through}).worker(t)
	must(t, worker.Activate(t.Context()))
	issue := f.create(t, "Title before the wake", "")
	drain(t, worker, f)
	wake := hubtest.Wakes(t, f.Store, upkeep.Channel)[0]
	testwait.Receive(t, "the wake that follows the hub's LISTEN", wake)

	gate.Arm(storetest.IsRollback, func(context.Context, *pgx.Conn) {})
	ctx, cancel := context.WithCancel(t.Context())
	stopped := async(func() error { return worker.UnderHoldWithNoTick(ctx, hold, wake) })
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the worker to stop", stopped)
	})
	must(t, testwait.Receive(t, "the worker's first batch to roll back with no marks read", gate.RolledBack()))

	f.title(t, issue.Key, "Title after the wake")
	testwait.Until(t, "the worker to apply the title's marks", func() (int, bool) {
		n := number(t, f, ownMarks, upkeep.OwnSources)
		return n, n == 0
	})
	requireQueue(t, f, issue.Key, currentText(t, f, issue.Key))
}

func TestEachOwedWriteIsAppliedOnce(t *testing.T) {
	for _, batches := range []string{"one batch", "two batches"} {
		t.Run(batches, func(t *testing.T) {
			f := openBeforeUpkeepSwitch(t)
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
			exec(t, f.Pool, kepttriggers.DropSQL)
			f.title(t, issue.Key, "Original title")
			a := queuedWrite(t, f, issue.Key)
			a.outcome = "satisfied"
			returnedAt := textAt(t, f, `select written_at::text from search_upkeep_marks where source = 'issue_text' and key = $1
				order by id desc limit 1`, issue.Key)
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
			if n := number(t, f, `select count(*) from embeddings where kind = 'issue' and id = $1
				and text_snapshot = $2 and content_hash = $3 and pending_since = $4::text::timestamptz`,
				issue.Key, original, hash(original), returnedAt); n != 1 {
				t.Fatalf("the vector's row does not hold the text that the issue went back to at %s", returnedAt)
			}
		})
	}
	for _, schema := range []struct {
		name string
		open func(*testing.T) *fixture
	}{
		{"before the switch", openBeforeUpkeepSwitch},
		{"after the switch", func(t *testing.T) *fixture { return openFixture(t, false) }},
	} {
		t.Run("a satisfied edit is superseded "+schema.name, func(t *testing.T) {
			f := schema.open(t)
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
			f.title(t, issue.Key, "Original title")
			a := queuedWrite(t, f, issue.Key)
			a.outcome = "satisfied"
			f.title(t, issue.Key, "The final title")
			c := queuedWrite(t, f, issue.Key)
			current := currentText(t, f, issue.Key)
			const vectorRow = `select concat_ws(' ', content_hash, embedded_hash, pending_since, text_snapshot) from embeddings where kind = 'issue' and id = $1`
			stored := textAt(t, f, vectorRow, issue.Key)
			queuedAt := textAt(t, f, `select written_at::text from search_upkeep_marks
				where source = 'issue_text' and key = $1 order by id desc limit 1`, issue.Key)
			drain(t, w, f)
			requireAudits(t, f, b, a, c)
			if got := textAt(t, f, vectorRow, issue.Key); got != stored {
				t.Errorf("a superseded satisfied edit changed the vector's row from %q to %q", stored, got)
			}
			if n := number(t, f, `select count(*) from embedding_queue where kind = 'issue' and id = $1
				and text_snapshot = $2 and content_hash = $3 and pending_since = $4::text::timestamptz`,
				issue.Key, current, hash(current), queuedAt); n != 1 {
				t.Error("the queue did not keep the final text, hash and pending time")
			}
		})
	}
}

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

func TestTheBatchLogCountsSupersededMarks(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	const ySpec = "La spécification de Y — 日本語.\n"
	x, y := f.create(t, "X", "La spécification de X.\n"), f.create(t, "Y", ySpec)
	drain(t, w, f)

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

	const xMarkdown = "Quatrième version — ö.\n"
	upload(xMarkdown)
	f.title(t, y.Key, "Y edited again")
	requireApplied(2, 0, 0)

	if got := latestMarkdown(t, f, y.PrimaryArtifactID); got != ySpec {
		t.Fatalf("Y's document holds %q, want its spec %q", got, ySpec)
	}
	f.title(t, x.Key, "X once")
	f.title(t, x.Key, "X twice")
	f.title(t, y.Key, "Y once")
	f.title(t, y.Key, "Y twice")
	requireApplied(4, 2, len(xMarkdown)+len(ySpec))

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

// A batch that meets an issue whose owner lock another transaction holds leaves that issue's marks
// and applies the others without waiting for the held lock, so a write to another issue of the
// batch never queues behind the batch. The held issue is applied once the lock is let go.
func TestABatchLeavesAHeldIssueMarkedAndAppliesTheRest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := openFixture(t, false)
	f.api(t)
	worker, hold := f.worker(t)
	must(t, worker.Activate(ctx))
	must(t, hold.Release(ctx))
	first := f.create(t, "A first committed issue", "")
	second := f.create(t, "A second committed issue", "")
	var held, other string
	must(t, f.Pool.QueryRow(ctx, `select (array_agg(k order by hashtext(l) desc))[1], (array_agg(k order by hashtext(l)))[1]
		from unnest($1::text[], $2::text[]) as o(k, l)`, []string{first.Key, second.Key},
		[]string{store.IssueOwner(first.Key).LockKey(), store.IssueOwner(second.Key).LockKey()}).Scan(&held, &other))
	owner, err := f.Pool.Begin(ctx)
	must(t, err)
	t.Cleanup(func() { _ = owner.Rollback(context.Background()) })
	must(t, store.LockOwners(ctx, owner, store.IssueOwner(held)))

	f.start(t, nil)
	otherWrite := make(chan error, 1)
	go func() {
		tx, err := f.Pool.Begin(context.Background())
		if err == nil {
			_, err = tx.Exec(context.Background(), `select pg_advisory_xact_lock($1, hashtext($2))`, store.OwnerLockNamespace, store.IssueOwner(other).LockKey())
			_ = tx.Rollback(context.Background())
		}
		otherWrite <- err
	}()
	must(t, testwait.Receive(t, "a write to "+other+" to take its owner lock while the batch meets "+held+"'s held one", otherWrite))
	marked := func(key string) int {
		return number(t, f, `select count(*) from search_upkeep_marks where source = any($1) and key = $2`, upkeep.OwnSources, key)
	}
	queued := func(key string) int {
		return number(t, f, `select count(*) from embedding_queue where kind = 'issue' and id = $1`, key)
	}
	testwait.Eventually(t, "the worker to apply "+other+" while "+held+"'s owner lock is held", func() bool {
		return marked(other) == 0 && queued(other) == 1
	})
	if marked(held) == 0 || queued(held) != 0 {
		t.Fatalf("%s has %d marks and %d queue rows while its owner lock is held, want its marks kept and no queue row", held, marked(held), queued(held))
	}

	must(t, owner.Commit(ctx))
	testwait.Eventually(t, "the worker to apply "+held+" once its owner lock was let go", func() bool {
		return marked(held) == 0 && queued(held) == 1
	})
	requireNoMarkLeft(t, f)
}

// A batch whose page of marks is all a held issue's walks past that page to the marks behind it, so
// an issue whose owner lock another transaction holds never stops the issues after it. A later walk
// applies the held issue once the lock is let go.
func TestABatchWalksPastAPageOfAHeldIssuesMarks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := openFixture(t, false)
	f.api(t)
	worker, _ := f.worker(t)
	must(t, worker.Activate(ctx))
	held := f.create(t, "An issue whose marks come first", "").Key
	other := f.create(t, "An issue whose marks come after", "").Key
	marked := func(key string) int {
		return number(t, f, `select count(*) from search_upkeep_marks where source = any($1) and key = $2`, upkeep.OwnSources, key)
	}
	queued := func(key string) int {
		return number(t, f, `select count(*) from embedding_queue where kind = 'issue' and id = $1`, key)
	}
	if n := number(t, f, `select count(*) from search_upkeep_marks h, search_upkeep_marks o
		where h.source = any($1) and o.source = any($1) and h.key = $2 and o.key = $3 and h.id > o.id`,
		upkeep.OwnSources, held, other); marked(held) == 0 || marked(other) == 0 || n != 0 {
		t.Fatalf("%s has %d marks and %s %d, %d of them out of order; want both marked, %s's first", held, marked(held), other, marked(other), n, held)
	}
	owner, err := f.Pool.Begin(ctx)
	must(t, err)
	t.Cleanup(func() { _ = owner.Rollback(context.Background()) })
	must(t, store.LockOwners(ctx, owner, store.IssueOwner(held)))

	worker.MarkBatchSize(1)
	walk := func() {
		t.Helper()
		for {
			more, err := worker.Batch(ctx)
			must(t, err)
			if !more {
				return
			}
		}
	}
	walk()
	if marked(other) != 0 || queued(other) != 1 {
		t.Fatalf("after a walk while %s's owner lock is held %s has %d marks and %d queue rows, want it applied: the walk passes the held issue's pages", held, other, marked(other), queued(other))
	}
	if marked(held) == 0 || queued(held) != 0 {
		t.Fatalf("%s has %d marks and %d queue rows while its owner lock is held, want its marks kept and no queue row", held, marked(held), queued(held))
	}

	must(t, owner.Commit(ctx))
	walk()
	if marked(held) != 0 || queued(held) != 1 {
		t.Fatalf("after a walk once its owner lock was let go %s has %d marks and %d queue rows, want it applied", held, marked(held), queued(held))
	}
	requireNoMarkLeft(t, f)
}

// A write that changes two issues takes a slot for each, one after the other. The batch here has an
// issue in both slots and could take the second one first. It leaves the issue whose slot the write
// holds, so the write never waits for a worker that waits for it.
func TestABatchLeavesAnIssueWhoseSlotAWriterOfTwoIssuesHolds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := openFixture(t, false)
	f.api(t)
	w, _ := f.worker(t)
	must(t, w.Activate(ctx))
	besideSecond := f.create(t, "An issue in the slot the write takes second", "").Key
	besideFirst := f.create(t, "An issue in the slot the write takes first", "").Key
	first := f.create(t, "An issue the write changes first", "").Key
	second := f.create(t, "An issue the write changes second", "").Key
	exec(t, f.Pool, fmt.Sprintf(`create or replace function public.search_upkeep_slot(p_kind text, p_owner text) returns int
		language sql immutable strict parallel safe
		return case when p_owner in ('%s', '%s') then 1 when p_owner in ('%s', '%s') then 2
			else pg_catalog.hashtext(p_kind || ':' || p_owner) & 65535 end`, second, besideSecond, first, besideFirst))
	drain(t, w, f)
	for _, key := range []string{besideSecond, besideFirst} {
		exec(t, f.Pool, `update issues set title = title || ', changed' where key = $1`, key)
	}

	write := begin(t, f, pgx.ReadCommitted)
	must(t, store.LockOwners(ctx, write, store.IssueOwner(first), store.IssueOwner(second)))
	change := func(key string) {
		t.Helper()
		exec(t, write, `update issues set title = title || ', written' where key = $1`, key)
	}
	change(first)
	var left atomic.Bool
	ran := async(func() error {
		defer left.Store(true)
		_, err := w.Batch(ctx)
		return err
	})
	testwait.Until(t, "the batch to leave the held issue (the sessions that wait for the write counted last)", func() (int, bool) {
		waiting, err := storetest.LockWaiters(ctx, write)
		must(t, err)
		return waiting, waiting > 0 || left.Load()
	})
	change(second)
	must(t, write.Commit(ctx))
	must(t, testwait.Receive(t, "the batch to end", ran))
	drain(t, w, f)
	for _, key := range []string{besideSecond, besideFirst, first, second} {
		requireQueue(t, f, key, currentText(t, f, key))
	}
}
