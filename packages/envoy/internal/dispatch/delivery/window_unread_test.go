package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The preceding release's own statements, which edit unread without unread_causes: a current
// writer edits both, so it would hide a missing database repair while both releases serve.
func precedingReadyForReview(t *testing.T, r *WindowReconcile, number int, head string) {
	t.Helper()
	ctx := t.Context()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, `
		insert into pull_request_window_facts (repo, number, head_sha, unread, updated_at)
		values ($1, $2, $3, $4, clock_timestamp())
		on conflict (repo, number) do update set updated_at = pull_request_window_facts.updated_at where false`,
		"acme/widgets", number, head, []string{"state"}); err != nil {
		t.Fatalf("the earlier build's lock of #%d's facts: %v", number, err)
	}
	if _, err := tx.Exec(ctx, `
			with stamp as materialized (select clock_timestamp() as written_at)
			update pull_request_window_facts f
			set head_sha = case when $3 <> '' then $3 else f.head_sha end,
				draft = coalesce($4, f.draft),
				cross_repository = coalesce($5, f.cross_repository),
				stack_head = case when $6 then $3 else f.stack_head end,
				stack_base = case when $6 then $7 else f.stack_base end,
				stack_number = case when $6 then $8 else f.stack_number end,
				stack_base_ref = case when $6 then $9 else f.stack_base_ref end,
				event_at = greatest(f.event_at, $10),
				closed_head = case when $12 and $10::timestamptz is not null and (f.event_at is null or $10 > f.event_at)
					then null else f.closed_head end,
				updated_at = stamp.written_at,
				unread = array(select distinct u from unnest(f.unread || '{}'::text[]) u where not (u = any($11::text[])) order by u)
			from stamp
			where f.repo = $1 and f.number = $2 and ($10::timestamptz is null or f.event_at is null or $10 >= f.event_at)`,
		"acme/widgets", number, head, new(false), (*bool)(nil), false, "main", (*int)(nil), (*string)(nil), (*time.Time)(nil),
		[]string{"state"}, false); err != nil {
		t.Fatalf("the earlier build's ready_for_review of #%d: %v", number, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func precedingMarkUnread(t *testing.T, r *WindowReconcile, number int, facts ...string) {
	t.Helper()
	ctx := t.Context()
	var started time.Time
	if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&started); err != nil {
		t.Fatal(err)
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var older bool
	if err := tx.QueryRow(ctx, `
		select updated_at < $3 from pull_request_window_facts where repo = $1 and number = $2 for update`,
		"acme/widgets", number, started).Scan(&older); err != nil {
		t.Fatal(err)
	}
	if !older {
		t.Fatalf("the earlier build's mark of #%d was fenced off before its write", number)
	}
	tag, err := tx.Exec(ctx, `
			update pull_request_window_facts set unread = array(select distinct u from unnest(unread || $3::text[]) u where not (u = any($4::text[])) order by u), updated_at = now()
			where repo = $1 and number = $2`, "acme/widgets", number, facts, []string{})
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the earlier build's mark of #%d's %v: %d rows, %v", number, facts, tag.RowsAffected(), err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func precedingChecksAnswer(t *testing.T, r *WindowReconcile, number int, head string) {
	t.Helper()
	ctx := t.Context()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	precedingChecksAnswerIn(t, tx, number, head)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func precedingChecksAnswerIn(t *testing.T, tx pgx.Tx, number int, head string) {
	t.Helper()
	if err := precedingChecksAnswerWrite(t.Context(), tx, number, head); err != nil {
		t.Fatal(err)
	}
}

func precedingChecksAnswerWrite(ctx context.Context, tx pgx.Tx, number int, head string) error {
	return precedingChecksObservationWrite(ctx, tx, number, head, cistore.SummaryOf(windowGreenRecord))
}

// The preceding build names no version or unread_causes column, so only the database can make
// its writes participate in the current build's compare-and-set and reason clearing.
func precedingChecksObservationWrite(ctx context.Context, tx pgx.Tx, number int, head string, in cistore.Summary) error {
	first := reduceWindowChecks(nil, in)
	encoded, err := json.Marshal(first)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks) values ($1, $2, $3, $4, $5)
		on conflict (repo, number, head_sha) do nothing`, "acme/widgets", number, head, encoded, first.FailedChecks())
	if err != nil {
		return fmt.Errorf("the earlier build's insert of #%d's checks at %s: %w", number, head, err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var raw []byte
	var unread bool
	if err := tx.QueryRow(ctx, `
		select settlement, unread from pull_request_window_checks
		where repo = $1 and number = $2 and head_sha = $3 for update`, "acme/widgets", number, head).Scan(&raw, &unread); err != nil {
		return err
	}
	var held cistore.Summary
	if err := json.Unmarshal(raw, &held); err != nil {
		return err
	}
	view := reduceWindowChecks(&held, in)
	if !unread && windowViewsEqual(held, view) {
		return nil
	}
	encoded, err = json.Marshal(view)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		update pull_request_window_checks set settlement = $4, failed_checks = $5, unread = false, updated_at = now()
		where repo = $1 and number = $2 and head_sha = $3`, "acme/widgets", number, head, encoded, view.FailedChecks()); err != nil {
		return fmt.Errorf("the earlier build's answer of #%d's checks at %s: %w", number, head, err)
	}
	return nil
}

// windowChangedSummary is windowGreenRecord's view with one more check passed: a settlement that
// writes a read checks row again writes it for a view like this one.
func windowChangedSummary() cistore.Summary {
	changed := cistore.State{Generation: windowGreenRecord.Generation + 1, Checks: maps.Clone(windowGreenRecord.Checks)}
	changed.Checks["lint"] = cistore.Check{Name: "lint", CheckRunID: 3, Status: "completed", Conclusion: "success"}
	return cistore.SummaryOf(changed)
}

func precedingChecksRewriteIn(ctx context.Context, tx pgx.Tx, number int, head string) error {
	return precedingChecksObservationWrite(ctx, tx, number, head, windowChangedSummary())
}

func precedingChecksMark(t *testing.T, r *WindowReconcile, number int, head string) {
	t.Helper()
	var started time.Time
	if err := r.pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&started); err != nil {
		t.Fatal(err)
	}
	tag, err := r.pool.Exec(t.Context(), `
			update pull_request_window_checks set unread = true
			where repo = $1 and number = $2 and head_sha = $3 and updated_at < $4 and not unread`,
		"acme/widgets", number, head, started)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the earlier build's mark of #%d's checks at %s: %d rows, %v", number, head, tag.RowsAffected(), err)
	}
}

// requireWindowUnread checks both the fact rendered for the current head and its stored reason.
func requireWindowUnread(t *testing.T, r *WindowReconcile, number int, fact string, unread bool, cause string) {
	t.Helper()
	pull := windowOpenPullOf(t, r, number)
	if pull.Facts == nil || slices.Contains(pull.Facts.Unread, fact) != unread || pull.Facts.UnreadCauses[fact] != cause {
		t.Fatalf("#%d at %s: facts %+v; want %s unread %t with cause %q", number, pull.Head.HeadSHA, pull.Facts, fact, unread, cause)
	}
	key := fact
	if fact == mergewindow.UnreadChecks {
		key += "@" + pull.Head.HeadSHA
	}
	stored := storedUnreadCause(t, r, number, key)
	if cause == "" && stored != nil || cause != "" && (stored == nil || *stored != cause) {
		t.Fatalf("#%d's stored cause for %s = %v, want %q (no key for no cause)", number, key, windowValue(stored), cause)
	}
}

func requireWindowHeads(t *testing.T, r *WindowReconcile, number int, head, factsHead string) {
	t.Helper()
	pull := windowOpenPullOf(t, r, number)
	if pull.Head.HeadSHA != head || pull.Facts == nil || pull.Facts.HeadSHA != factsHead {
		t.Fatalf("#%d: head %s, facts %+v; want head %s and facts at %s", number, pull.Head.HeadSHA, pull.Facts, head, factsHead)
	}
}

func TestWindowReconcileRecordsAndLogsEachUnreadCause(t *testing.T) {
	t.Parallel()
	for _, way := range windowUnreadWays() {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			r, fake, ci, logs := way.start(t)
			way.leave(t, r)
			facts := windowOpenFactsOf(t, r, way.number)
			if facts == nil {
				t.Fatalf("#%d has no facts after the read", way.number)
			}
			for fact, answer := range way.facts {
				requireWindowUnread(t, r, way.number, fact, true, cmp.Or(way.stored[fact], answer))
			}
			if way.number == 44 {
				requireWindowHeads(t, r, 44, "head-44", "head-44b")
			}
			for fact := range facts.UnreadCauses {
				if _, ok := way.facts[fact]; !ok {
					t.Errorf("#%d holds an answer for %s, which the read did not leave unread: %v", way.number, fact, facts.UnreadCauses)
				}
			}
			lines := windowUnreadLines(t, logs, way.number)
			if len(lines) != 1 {
				t.Fatalf("the read logged #%d %d times, want once: %s", way.number, len(lines), logs.String())
			}
			unread, _ := lines[0]["unread"].(map[string]any)
			if len(unread) != len(way.facts) {
				t.Errorf("#%d's log names %v, want only %v", way.number, unread, way.facts)
			}
			for fact, answer := range way.facts {
				if unread[fact] != answer {
					t.Errorf("the log's answer for #%d's %s = %v, want %q", way.number, fact, unread[fact], answer)
				}
			}

			// The same read failing later for another reason replaces each reason, and failing so
			// once more, with another request id where GitHub's answer quotes one, leaves the
			// reason as it was; each read writes its own WARN line with the whole answer.
			left := maps.Clone(way.facts)
			for i, id := range []string{"REQUEST-A", "REQUEST-B"} {
				fake.mu.Lock()
				answers := way.again(t, r, fake, ci, id)
				fake.mu.Unlock()
				way.leave(t, r)
				for fact, answer := range answers {
					want := cmp.Or(way.againStored[fact], answer)
					if first := cmp.Or(way.stored[fact], way.facts[fact]); want == first {
						t.Fatalf("the way's later failure of #%d's %s is no other reason than its first, %q", way.number, fact, first)
					}
					requireWindowUnread(t, r, way.number, fact, true, want)
					left[fact] = answer
				}
				lines := windowUnreadLines(t, logs, way.number)
				if len(lines) != i+2 {
					t.Fatalf("%d reads logged #%d %d times, want once each: %s", i+2, way.number, len(lines), logs.String())
				}
				unread, _ := lines[i+1]["unread"].(map[string]any)
				if len(unread) != len(answers) {
					t.Errorf("later read %d's log of #%d names %v, want only %v", i+1, way.number, unread, answers)
				}
				for fact, answer := range answers {
					if unread[fact] != answer {
						t.Errorf("later read %d's log answer for #%d's %s = %v, want %q", i+1, way.number, fact, unread[fact], answer)
					}
				}
			}

			fake.mu.Lock()
			way.answer(fake, ci)
			fake.mu.Unlock()
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("the pass whose reads GitHub answers: %v", err)
			}
			for fact := range left {
				requireWindowUnread(t, r, way.number, fact, false, "")
			}
			if lines := windowUnreadLines(t, logs, way.number); len(lines) != 3 {
				t.Errorf("the clean pass added an unread warning for #%d: %s", way.number, logs.String())
			}
		})
	}
	t.Run("a CI failure belongs only to the head read", func(t *testing.T) {
		t.Parallel()
		ci := &windowTestCI{present: false, err: errors.New("an older head's CI read failed")}
		r, fake := newWindowTestReconcile(t, ci)
		if err := r.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		const failure = "the read of its head's CI record failed: an older head's CI read failed"
		requireWindowHeads(t, r, 7, "head-7", "head-7")
		requireWindowUnread(t, r, 7, mergewindow.UnreadChecks, true, failure)
		if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: 7, HeadSHA: "head-7b", HeadRef: "branch-7", BaseRef: "main", State: "open",
		}); err != nil {
			t.Fatal(err)
		}
		requireWindowHeads(t, r, 7, "head-7b", "head-7")
		requireWindowUnread(t, r, 7, mergewindow.UnreadChecks, true, "")
		if cause := storedUnreadCause(t, r, 7, "checks@head-7"); cause == nil || *cause != failure {
			t.Errorf("the head move changed the old head's stored CI failure to %v, want %q", windowValue(cause), failure)
		}
		fake.mu.Lock()
		fake.pulls = []map[string]any{windowTestPullAt(7, "main", "head-7b")}
		fake.mu.Unlock()
		ci.set(cistore.State{}, true, nil)
		if err := r.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireWindowHeads(t, r, 7, "head-7b", "head-7b")
		requireWindowUnread(t, r, 7, mergewindow.UnreadChecks, false, "")
		if facts := windowOpenFactsOf(t, r, 7); facts.ChecksHead != "head-7b" {
			t.Errorf("the successful CI read did not store a settlement at the new head: %+v", facts)
		}
		var stored map[string]string
		if err := r.pool.QueryRow(t.Context(), `select unread_causes from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if len(stored) != 0 {
			t.Errorf("the successful read kept an older head's failure: %v", stored)
		}
	})
	t.Run("an answering event ends the state failure's lifetime", func(t *testing.T) {
		t.Parallel()
		way := windowDirectNotFoundWay(21)
		r, _, _, _ := way.start(t)
		way.leave(t, r)
		requireWindowUnread(t, r, 21, mergewindow.UnreadState, true, way.facts[mergewindow.UnreadState])
		recordWindowPayload(t, t.Context(), r.pool, map[string]any{
			"kind": "pr", "action": "ready_for_review", "number": "21", "head_sha": "head-21", "base_ref": "main",
		})
		requireWindowUnread(t, r, 21, mergewindow.UnreadState, false, "")
		if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: 21, HeadSHA: "head-21b", HeadRef: "branch-21", BaseRef: "main", State: "open",
		}); err != nil {
			t.Fatal(err)
		}
		requireWindowHeads(t, r, 21, "head-21b", "head-21")
		requireWindowUnread(t, r, 21, mergewindow.UnreadState, false, "")
	})
	t.Run("an earlier build's answer, a head move and its mark again show no earlier answer", func(t *testing.T) {
		t.Parallel()
		way := windowDirectNotFoundWay(21)
		r, fake, _, _ := way.start(t)
		// Give #21 an unrelated stack failure before the direct read fails to answer its state.
		fake.mu.Lock()
		fake.pulls, fake.stackRefused = []map[string]any{windowTestPull(21, "main")}, true
		fake.mu.Unlock()
		if err := r.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		const stackRefused = "GitHub answered FORBIDDEN: Resource not accessible by integration"
		requireWindowUnread(t, r, 21, mergewindow.UnreadStack, true, stackRefused)
		fake.mu.Lock()
		fake.pulls, fake.stackRefused = []map[string]any{windowTestPull(7, "main")}, false
		fake.mu.Unlock()
		way.leave(t, r)
		requireWindowUnread(t, r, 21, mergewindow.UnreadState, true, way.facts[mergewindow.UnreadState])
		precedingReadyForReview(t, r, 21, "head-21")
		requireWindowUnread(t, r, 21, mergewindow.UnreadState, false, "")
		requireWindowUnread(t, r, 21, mergewindow.UnreadStack, true, stackRefused)
		if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: 21, HeadSHA: "head-21b", HeadRef: "branch-21", BaseRef: "main", State: "open",
		}); err != nil {
			t.Fatal(err)
		}
		requireWindowHeads(t, r, 21, "head-21b", "head-21")
		requireWindowUnread(t, r, 21, mergewindow.UnreadState, false, "")
		precedingMarkUnread(t, r, 21, mergewindow.UnreadState, mergewindow.UnreadStack)
		requireWindowHeads(t, r, 21, "head-21b", "head-21")
		requireWindowUnread(t, r, 21, mergewindow.UnreadState, true, "")
		requireWindowUnread(t, r, 21, mergewindow.UnreadStack, true, stackRefused)
		precedingReadyForReview(t, r, 24, "head-24")
		precedingMarkUnread(t, r, 24, mergewindow.UnreadState)
		var none bool
		if err := r.pool.QueryRow(t.Context(), `select unread_causes is null from pull_request_window_facts where repo = 'acme/widgets' and number = 24`).Scan(&none); err != nil {
			t.Fatal(err)
		}
		if !none {
			t.Error("the earlier build's writes of a facts row it made recorded answers, want none")
		}
	})
	for _, hasRow := range []bool{false, true} {
		way := windowCIRecordWay(hasRow, windowCIRecordUnread)
		t.Run("an earlier build's answer of the checks after "+way.name+" and its mark again show no earlier reason", func(t *testing.T) {
			t.Parallel()
			r, _, _, _ := way.start(t)
			way.leave(t, r)
			requireWindowUnread(t, r, 7, mergewindow.UnreadChecks, true, failedWindowChecksRead)
			precedingChecksAnswer(t, r, 7, "head-7b")
			requireWindowUnread(t, r, 7, mergewindow.UnreadChecks, true, failedWindowChecksRead)
			precedingChecksAnswer(t, r, 7, "head-7")
			requireWindowUnread(t, r, 7, mergewindow.UnreadChecks, false, "")
			precedingChecksMark(t, r, 7, "head-7")
			requireWindowUnread(t, r, 7, mergewindow.UnreadChecks, true, "")
		})
	}
	testWindowChecksOrders(t)
	testWindowHeadRepairReasons(t)
	t.Run("a failed CI record read of a head a push leaves behind keeps its reason at that head alone", func(t *testing.T) {
		t.Parallel()
		ci := &windowTestCI{present: true}
		r, _ := newWindowTestReconcile(t, ci)
		if err := r.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		ci.set(cistore.State{}, false, windowCIRecordUnread)
		var push sync.Once
		ci.during = func() {
			push.Do(func() {
				if err := UpsertPullRequestHead(context.Background(), r.pool, nil, PullRequestHead{
					Repo: "acme/widgets", Number: 7, HeadSHA: "head-7b", HeadRef: "branch-7", BaseRef: "main", State: "open",
				}); err != nil {
					t.Error(err)
				}
			})
		}
		if err := r.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if cause := storedUnreadCause(t, r, 7, "checks@head-7"); cause == nil || *cause != failedWindowChecksRead {
			t.Errorf("head-7's stored reason after its failed read = %v, want %q", windowValue(cause), failedWindowChecksRead)
		}
		requireWindowHeads(t, r, 7, "head-7b", "head-7")
		requireWindowUnread(t, r, 7, mergewindow.UnreadChecks, true, "")
	})
	t.Run("a push clears an earlier head's stack failure but a same-head event keeps it", func(t *testing.T) {
		t.Parallel()
		way := windowStackRefusedWay()
		r, _, _, _ := way.start(t)
		way.leave(t, r)
		n := way.number
		requireWindowUnread(t, r, n, mergewindow.UnreadStack, true, way.facts[mergewindow.UnreadStack])
		recordWindowPayload(t, t.Context(), r.pool, map[string]any{
			"kind": "pr", "action": "labeled", "number": strconv.Itoa(n), "head_sha": fmt.Sprintf("head-%d", n), "base_ref": "main",
		})
		requireWindowUnread(t, r, n, mergewindow.UnreadStack, true, way.facts[mergewindow.UnreadStack])
		pushed := fmt.Sprintf("head-%db", n)
		recordWindowPayload(t, t.Context(), r.pool, map[string]any{
			"kind": "pr", "action": "synchronize", "number": strconv.Itoa(n), "head_sha": pushed, "base_ref": "main",
		})
		if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: n, HeadSHA: pushed, HeadRef: fmt.Sprintf("branch-%d", n), BaseRef: "main", State: "open",
		}); err != nil {
			t.Fatal(err)
		}
		requireWindowHeads(t, r, n, pushed, pushed)
		requireWindowUnread(t, r, n, mergewindow.UnreadStack, true, "")
	})
	for _, queue := range []struct {
		name    string
		entries []any
	}{
		{"names #25", []any{queueEntryOf(25, "group-25")}},
		{"has an entry that names no pull request", []any{queueEntryOf(0, "group-unnamed")}},
	} {
		t.Run("a queue move a later read that "+queue.name+" leaves waiting names no earlier failure", func(t *testing.T) {
			t.Parallel()
			way := windowQueueRefusedWay()
			r, fake, _, _ := way.start(t)
			way.leave(t, r)
			if cause := storedUnreadCause(t, r, 25, mergewindow.UnreadQueue); cause == nil {
				t.Fatal("#25's queue place holds no reason after the refused read")
			}
			fake.mu.Lock()
			fake.queueRefused, fake.queue = false, queue.entries
			// A move an event records once the read has begun waits for the next read.
			fake.beforeQueue = sync.OnceFunc(func() {
				if _, err := RecordWindowEnvelope(context.Background(), r.pool, []string{"acme/widgets"},
					`{"kind":"pr","action":"dequeued","repo":"acme/widgets","number":"25","head_sha":"head-25","base_ref":"main"}`); err != nil {
					t.Error(err)
				}
			})
			fake.mu.Unlock()
			if err := r.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			facts := windowOpenFactsOf(t, r, 25)
			if !slices.Contains(facts.Unread, mergewindow.UnreadQueue) {
				t.Fatalf("#25 after the read = %+v, want its queue place waiting for the move recorded during it", facts)
			}
			if cause := storedUnreadCause(t, r, 25, mergewindow.UnreadQueue); cause != nil || facts.UnreadCauses[mergewindow.UnreadQueue] != "" {
				t.Errorf("#25's queue place, waiting for a read, names %v (stored %v); want no reason", facts.UnreadCauses, windowValue(cause))
			}
		})
	}
	t.Run("a fenced alias failure is not stored or logged but its neighbour's is", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		fake.mu.Lock()
		seedObservedWindowPulls(t, r, fake, "APPROVED", 19, 20)
		fake.pulls = []map[string]any{windowTestPull(19, "main"), windowTestPull(20, "main")}
		fake.mu.Unlock()
		if err := r.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireWindowUnread(t, r, 19, mergewindow.UnreadState, false, "")
		requireWindowUnread(t, r, 20, mergewindow.UnreadState, false, "")
		logs := &logtest.Buffer{}
		r.logger = slog.New(slog.NewJSONHandler(logs, nil))
		fake.mu.Lock()
		fake.pulls = []map[string]any{windowTestPull(7, "main")}
		clear(fake.initialReads)
		fake.nodeRefused = map[int]string{19: "mergeable", 20: "mergeable"}
		fake.beforeDirect = sync.OnceFunc(func() {
			if _, err := RecordWindowEnvelope(context.Background(), r.pool, []string{"acme/widgets"},
				`{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"19","head_sha":"head-19","base_ref":"main"}`); err != nil {
				t.Error(err)
			}
		})
		fake.mu.Unlock()
		if err := r.Pass(t.Context()); err == nil {
			t.Fatal("the pass accepted the refused aliases")
		}
		fake.mu.Lock()
		fencedReads, neighbourReads := fake.initialReads[19], fake.initialReads[20]
		fake.mu.Unlock()
		if fencedReads != 1 || neighbourReads != 1 {
			t.Fatalf("the pass read fenced #19 %d times and neighbouring #20 %d times, want once each", fencedReads, neighbourReads)
		}
		const refused = "GitHub answered FORBIDDEN: Resource not accessible by integration"
		requireWindowUnread(t, r, 19, mergewindow.UnreadState, false, "")
		requireWindowUnread(t, r, 20, mergewindow.UnreadState, true, refused)
		if lines := windowUnreadLines(t, logs, 19); len(lines) != 0 {
			t.Errorf("the fenced alias logged #19 %d times, want none: %s", len(lines), logs.String())
		}
		lines := windowUnreadLines(t, logs, 20)
		if len(lines) != 1 {
			t.Fatalf("the pass logged #20 %d times, want once: %s", len(lines), logs.String())
		}
		if unread, _ := lines[0]["unread"].(map[string]any); len(unread) != 1 || unread[mergewindow.UnreadState] != refused {
			t.Errorf("the log's unread facts of #20 = %v, want its state alone, for %q", unread, refused)
		}
	})
	t.Run("GitHub's parts of an answer that change on each request leave the stored reason as it was", func(t *testing.T) {
		t.Parallel()
		secondaryLimit := func(retry, id, at string) error {
			sentence := "please include the request ID " + id
			if at != "" {
				sentence += " and timestamp " + at + " UTC"
			}
			return fmt.Errorf("window GraphQL: %w", githubapp.RateLimit(http.StatusForbidden, http.Header{"Retry-After": {retry}},
				[]byte(`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again. If you reach out to GitHub Support for help, `+sentence+`.","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api#about-secondary-rate-limits","status":"403"}`)))
		}
		const secondaryStored = `the read of the merge queue failed: window GraphQL: rate-limited by GitHub (status 403): {"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again.","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api#about-secondary-rate-limits","status":"403"}`
		spent := func(reset time.Time) error {
			limited, _ := githubapp.GraphQLRateLimit(http.StatusOK, http.Header{
				"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(reset.Unix(), 10)},
			}, []byte(`{"data":{"repository":null}}`))
			return fmt.Errorf("window GraphQL: %w", limited)
		}
		reset := func(port int) error {
			return &url.Error{Op: "Post", URL: "https://api.github.com/graphql", Err: &net.OpError{Op: "read", Net: "tcp",
				Source: &net.TCPAddr{IP: net.IPv4(10, 4, 0, 7), Port: port}, Addr: &net.TCPAddr{IP: net.IPv4(140, 82, 112, 6), Port: 443},
				Err: &os.SyscallError{Syscall: "read", Err: syscall.ECONNRESET}}}
		}
		dial := func(ip net.IP) error {
			return &url.Error{Op: "Post", URL: "https://api.github.com/graphql", Err: &net.OpError{Op: "dial", Net: "tcp",
				Addr: &net.TCPAddr{IP: ip, Port: 443}, Err: &os.SyscallError{Syscall: "connect", Err: syscall.ETIMEDOUT}}}
		}
		for _, row := range []struct {
			name    string
			answers [2]error
			want    string
		}{
			{"an INTERNAL refusal's request id",
				[2]error{errors.New("window GraphQL INTERNAL: " + windowInternalAnswer("A")), errors.New("window GraphQL INTERNAL: " + windowInternalAnswer("B"))},
				"the read of the merge queue failed: window GraphQL INTERNAL: " + windowInternalStored},
			{"a secondary limit's request id and timestamp",
				[2]error{secondaryLimit("60", "C001:1348C8:50091BA:50B102D:67196A24", "2024-10-23 21:27:00"), secondaryLimit("120", "D002:2459D9:61102CB:61C213E:78207B35", "2024-10-23 21:32:00")},
				secondaryStored},
			{"a secondary limit's request id",
				[2]error{secondaryLimit("60", "A14C:2EE03D:258F6:4BB8F:681E5DFA", ""), secondaryLimit("90", "B25D:3FF14E:369A7:5CC9A:792F6EAB", "")},
				secondaryStored},
			{"a spent budget's reset time",
				[2]error{spent(time.Now().Add(time.Hour)), spent(time.Now().Add(2 * time.Hour))},
				"the read of the merge queue failed: window GraphQL: rate-limited by GitHub (status 200): X-RateLimit-Remaining: 0"},
			{"a connection's local port",
				[2]error{reset(54321), reset(60412)},
				`the read of the merge queue failed: Post "https://api.github.com/graphql": read tcp: read: connection reset by peer`},
			{"a connection's remote address",
				[2]error{dial(net.IPv4(140, 82, 112, 6)), dial(net.IPv4(140, 82, 113, 5))},
				`the read of the merge queue failed: Post "https://api.github.com/graphql": dial tcp: connect: connection timed out`},
		} {
			for i, answer := range row.answers {
				if got := windowStoredCause(fmt.Sprintf("the read of the merge queue failed: %v", answer)); got != row.want {
					t.Errorf("%s: request %d's answer %q is stored as %q, want %q", row.name, i+1, answer, got, row.want)
				}
			}
		}
	})
}
