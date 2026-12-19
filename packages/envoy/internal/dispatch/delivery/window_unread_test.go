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
	"strings"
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
				if stored := cmp.Or(way.stored[fact], answer); !slices.Contains(facts.Unread, fact) || facts.UnreadCauses[fact] != stored {
					t.Errorf("#%d's %s after the read: unread %v, answer %q; want it unread for %q", way.number, fact, facts.Unread, facts.UnreadCauses[fact], stored)
				}
			}
			if way.number == 44 {
				pull := windowFactsOf(t, r, 44)
				if pull.Head.HeadSHA != "head-44" || pull.Facts.HeadSHA != "head-44b" {
					t.Fatalf("the refused repair did not leave the two heads apart: head=%s, facts=%s", pull.Head.HeadSHA, pull.Facts.HeadSHA)
				}
			}
			if cause, ok := way.facts[mergewindow.UnreadState]; ok {
				if ready := windowReadinessOf(t, r, way.number); ready.Cause != cause {
					t.Errorf("state readiness lost its failure: %+v, want %q", ready, cause)
				}
			}
			if cause, ok := way.facts[mergewindow.UnreadChecks]; ok {
				if ready := windowReadinessOf(t, r, way.number); ready.Unread != "the checks of #7 at head-7" || ready.Cause != cause {
					t.Errorf("checks readiness = %+v, want the unread checks and %q", ready, cause)
				}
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
				later := windowOpenFactsOf(t, r, way.number)
				for fact, answer := range answers {
					want := cmp.Or(way.againStored[fact], answer)
					if first := cmp.Or(way.stored[fact], way.facts[fact]); want == first {
						t.Fatalf("the way's later failure of #%d's %s is no other reason than its first, %q", way.number, fact, first)
					}
					if !slices.Contains(later.Unread, fact) || later.UnreadCauses[fact] != want {
						t.Errorf("#%d's %s after later read %d (request %s): unread %v, answer %q; want it unread for %q",
							way.number, fact, i+1, id, later.Unread, later.UnreadCauses[fact], want)
					}
					left[fact] = answer
				}
				lines := windowUnreadLines(t, logs, way.number)
				if len(lines) != i+2 {
					t.Fatalf("%d reads logged #%d %d times, want once each: %s", i+2, way.number, len(lines), logs.String())
				}
				unread, _ := lines[i+1]["unread"].(map[string]any)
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
			after := windowOpenFactsOf(t, r, way.number)
			for fact := range left {
				if slices.Contains(after.Unread, fact) || after.UnreadCauses[fact] != "" {
					t.Errorf("#%d's %s after the pass that answers it: unread %v, answers %v; want it read with no answer", way.number, fact, after.Unread, after.UnreadCauses)
				}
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
		if ready := windowReadinessOf(t, r, 7); ready.Cause != "the read of its head's CI record failed: an older head's CI read failed" {
			t.Fatalf("readiness at the failed head = %+v", ready)
		}
		if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: 7, HeadSHA: "head-7b", HeadRef: "branch-7", BaseRef: "main", State: "open",
		}); err != nil {
			t.Fatal(err)
		}
		if facts := windowOpenFactsOf(t, r, 7); facts.UnreadCauses[mergewindow.UnreadChecks] != "" {
			t.Errorf("a new head inherited the older head's CI failure: %+v", facts)
		}
		fake.mu.Lock()
		fake.pulls = []map[string]any{windowTestPullAt(7, "main", "head-7b")}
		fake.mu.Unlock()
		ci.set(cistore.State{}, true, nil)
		if err := r.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if ready := windowReadinessOf(t, r, 7); !ready.Ready || ready.Cause != "" {
			t.Errorf("readiness after the successful new-head read = %+v", ready)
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
		if ready := windowReadinessOf(t, r, 21); ready.Cause != way.facts[mergewindow.UnreadState] {
			t.Fatalf("state readiness after the failed read = %+v", ready)
		}
		recordWindowPayload(t, t.Context(), r.pool, map[string]any{
			"kind": "pr", "action": "ready_for_review", "number": "21", "head_sha": "head-21", "base_ref": "main",
		})
		facts := windowOpenFactsOf(t, r, 21)
		if slices.Contains(facts.Unread, mergewindow.UnreadState) || facts.UnreadCauses[mergewindow.UnreadState] != "" {
			t.Fatalf("the event did not answer the state: %+v", facts)
		}
		if cause := storedUnreadCause(t, r, 21, mergewindow.UnreadState); cause != nil {
			t.Errorf("the answering event kept the stored state failure: %q", *cause)
		}
		if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: 21, HeadSHA: "head-21b", HeadRef: "branch-21", BaseRef: "main", State: "open",
		}); err != nil {
			t.Fatal(err)
		}
		if ready := windowReadinessOf(t, r, 21); ready.Unread != "the state of #21 at head-21" || ready.Cause != "" {
			t.Errorf("readiness after the later head move = %+v, want unread state with no earlier failure", ready)
		}
	})
	t.Run("an earlier build's answer, a head move and its mark again show no earlier answer", func(t *testing.T) {
		t.Parallel()
		way := windowDirectNotFoundWay(21)
		r, _, _, _ := way.start(t)
		way.leave(t, r)
		notFound := way.facts[mergewindow.UnreadState]
		if ready := windowReadinessOf(t, r, 21); ready.Cause != notFound {
			t.Fatalf("state readiness before the earlier build's answer = %+v, want %q", ready, notFound)
		}
		precedingReadyForReview(t, r, 21, "head-21")
		if cause := storedUnreadCause(t, r, 21, mergewindow.UnreadState); cause != nil {
			t.Errorf("the earlier build's answer of the state kept its failure: %q", *cause)
		}
		if facts := windowOpenFactsOf(t, r, 21); slices.Contains(facts.Unread, mergewindow.UnreadState) || facts.UnreadCauses[mergewindow.UnreadReviews] != notFound {
			t.Errorf("after the earlier build's answer of the state = %+v, want the state read and the reviews unread for %q", facts, notFound)
		}
		if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: 21, HeadSHA: "head-21b", HeadRef: "branch-21", BaseRef: "main", State: "open",
		}); err != nil {
			t.Fatal(err)
		}
		if ready := windowReadinessOf(t, r, 21); ready.Unread != "the state of #21 at head-21" || ready.Cause != "" {
			t.Errorf("readiness after the head move = %+v, want the state unread with no earlier failure", ready)
		}
		precedingMarkUnread(t, r, 21, mergewindow.UnreadState, mergewindow.UnreadReviews)
		if ready := windowReadinessOf(t, r, 21); ready.Unread != "the state of #21 at head-21" || ready.Cause != "" {
			t.Errorf("readiness after the earlier build's mark again = %+v, want the state unread with no earlier failure", ready)
		}
		if facts := windowOpenFactsOf(t, r, 21); facts.UnreadCauses[mergewindow.UnreadState] != "" || facts.UnreadCauses[mergewindow.UnreadReviews] != notFound {
			t.Errorf("answers after the earlier build's mark again = %v, want the reviews' alone, %q", facts.UnreadCauses, notFound)
		}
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
			precedingChecksAnswer(t, r, 7, "head-7b")
			if ready := windowReadinessOf(t, r, 7); ready.Unread != "the checks of #7 at head-7" || ready.Cause != failedWindowChecksRead {
				t.Errorf("readiness after the earlier build's answer at another head = %+v, want head-7's checks unread for %q", ready, failedWindowChecksRead)
			}
			precedingChecksAnswer(t, r, 7, "head-7")
			if cause := storedUnreadCause(t, r, 7, "checks@head-7"); cause != nil {
				t.Errorf("the earlier build's answer of the checks at head-7 kept the failure: %q", *cause)
			}
			precedingChecksMark(t, r, 7, "head-7")
			if ready := windowReadinessOf(t, r, 7); ready.Unread != "the checks of #7 at head-7" || ready.Cause != "" {
				t.Errorf("readiness after the earlier build's mark again = %+v, want the checks unread with no earlier reason", ready)
			}
		})
	}
	testWindowChecksOrders(t)
	testWindowHeadRepairReasons(t)
	// GitHub's text in a refused queue read's reason is kept with each lone carriage return a line
	// feed. Each refused read marks the queue place with its reason, whatever the mark holds, so
	// where a build before this one stored the reason with GitHub's lone carriage return, the next
	// refusal's write of the line feed is the one change of what the evaluator loads, and the window
	// judges #25 on it.
	t.Run("a refused queue read's reason stored with a lone carriage return is written again with a line feed", func(t *testing.T) {
		t.Parallel()
		const message = "Something went\rwrong"
		raw := "the read of the merge queue failed: window GraphQL INTERNAL: " + message
		kept := strings.ReplaceAll(raw, "\r", "\n")
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		fake.mu.Lock()
		windowQueuedPass(t, r, fake)
		fake.queueRefused, fake.internalMessage = true, message
		fake.mu.Unlock()
		_ = r.Pass(t.Context())
		if cause := storedUnreadCause(t, r, 25, mergewindow.UnreadQueue); cause == nil || *cause != kept {
			t.Errorf("#25's queue reason after the refused read = %q, want %q", windowValue(cause), kept)
		}
		storeWindowCause(t, r, 25, mergewindow.UnreadQueue, raw)
		before := windowSnapshotOf(t, r)
		_ = r.Pass(t.Context())
		requireWindowInput(t, "after the next refused read", before, windowSnapshotOf(t, r), 25, mergewindow.UnreadQueue, kept)
		requireJudgedOn(t, r, 25, "the queue of #25", kept)
	})
	// GitHub's text in a refused direct read's reason, which marks the reviews of each pull request
	// the read held (markReviewsUnread), is kept the same way. That mark writes only where the
	// reason it keeps differs from the one stored, so a reason a build before this one stored with
	// GitHub's lone carriage return is written once with the line feed, the one change of what the
	// evaluator loads, and the next refusal writes nothing.
	t.Run("a refused direct read's reason stored with a lone carriage return is written again with a line feed once", func(t *testing.T) {
		t.Parallel()
		const message = "Something went\rwrong"
		raw := "window GraphQL INTERNAL: " + message
		kept := strings.ReplaceAll(raw, "\r", "\n")
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 26, "main")
		fake.mu.Lock()
		fake.pulls = append(fake.pulls, windowTestPull(26, "main"))
		fake.mu.Unlock()
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("the pass that lists #26: %v", err)
		}
		fake.mu.Lock()
		fake.pulls = []map[string]any{windowTestPull(7, "main")}
		fake.directRefused, fake.internalMessage = true, message
		fake.mu.Unlock()
		_ = r.Pass(t.Context())
		if cause := storedUnreadCause(t, r, 26, mergewindow.UnreadReviews); cause == nil || *cause != kept {
			t.Errorf("#26's reviews reason after the refused read = %q, want %q", windowValue(cause), kept)
		}
		storeWindowCause(t, r, 26, mergewindow.UnreadReviews, raw)
		for _, step := range []struct{ name, cause string }{
			{"after the next refused read", kept},
			{"after the refused read after it", ""},
		} {
			before := windowSnapshotOf(t, r)
			_ = r.Pass(t.Context())
			requireWindowInput(t, step.name, before, windowSnapshotOf(t, r), 26, mergewindow.UnreadReviews, step.cause)
		}
		requireJudgedOn(t, r, 26, "the reviews of #26", kept)
	})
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
		facts := windowOpenFactsOf(t, r, 7)
		if !slices.Contains(facts.Unread, mergewindow.UnreadChecks) || facts.UnreadCauses[mergewindow.UnreadChecks] != "" {
			t.Errorf("facts at the pushed head = %+v, want its checks unread with no reason of head-7's read", facts)
		}
		if ready := windowReadinessOf(t, r, 7); ready.Cause == failedWindowChecksRead {
			t.Errorf("readiness at the pushed head = %+v, names head-7's read reason", ready)
		}
	})
	for _, moved := range []struct {
		way  windowUnreadWay
		fact string
	}{
		{windowApprovalCheckElsewhereWay(), mergewindow.UnreadApprovalCheck},
		{windowStackRefusedWay(), mergewindow.UnreadStack},
	} {
		t.Run("a push takes out the "+moved.fact+" reason of the head it leaves, and an event at that head keeps it", func(t *testing.T) {
			t.Parallel()
			r, _, _, _ := moved.way.start(t)
			moved.way.leave(t, r)
			n := moved.way.number
			before := storedUnreadCause(t, r, n, moved.fact)
			if before == nil {
				t.Fatalf("#%d's %s holds no reason before the push", n, moved.fact)
			}
			recordWindowPayload(t, t.Context(), r.pool, map[string]any{
				"kind": "pr", "action": "labeled", "number": strconv.Itoa(n), "head_sha": fmt.Sprintf("head-%d", n), "base_ref": "main",
			})
			if cause := storedUnreadCause(t, r, n, moved.fact); cause == nil || *cause != *before {
				t.Errorf("an event at #%d's head left its %s reason %v, want %q", n, moved.fact, windowValue(cause), *before)
			}
			pushed := fmt.Sprintf("head-%db", n)
			recordWindowPayload(t, t.Context(), r.pool, map[string]any{
				"kind": "pr", "action": "synchronize", "number": strconv.Itoa(n), "head_sha": pushed, "base_ref": "main",
			})
			if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{
				Repo: "acme/widgets", Number: n, HeadSHA: pushed, HeadRef: fmt.Sprintf("branch-%d", n), BaseRef: "main", State: "open",
			}); err != nil {
				t.Fatal(err)
			}
			if cause := storedUnreadCause(t, r, n, moved.fact); cause != nil {
				t.Errorf("the push kept the %s reason of #%d's earlier head: %q", moved.fact, n, *cause)
			}
			if facts := windowOpenFactsOf(t, r, n); !slices.Contains(facts.Unread, moved.fact) || facts.UnreadCauses[moved.fact] != "" {
				t.Errorf("#%d at %s = %+v, want its %s unread with no reason", n, pushed, facts, moved.fact)
			}
		})
	}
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
	t.Run("a read an event fences off keeps and logs only the facts it marked", func(t *testing.T) {
		t.Parallel()
		// In check mode, #19's direct read leaves its approval check unread too (no last commit is
		// answered), which the fenced write does not mark; the refused page of its reviews marks
		// them over the event.
		r, fake := newApprovalCheckReconcile(t)
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 19, "main")
		recordWindowApproval(t, r, "bob", 19, 19)
		logs := &logtest.Buffer{}
		r.logger = slog.New(slog.NewJSONHandler(logs, nil))
		fake.mu.Lock()
		fake.direct[19], fake.reviewsRefused = withReviewPage(windowTestPull(19, "main"), windowMorePages()), true
		fake.beforeDirect = sync.OnceFunc(func() {
			if _, err := RecordWindowEnvelope(context.Background(), r.pool, []string{"acme/widgets"},
				`{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"19","head_sha":"head-19","base_ref":"main"}`); err != nil {
				t.Error(err)
			}
		})
		fake.mu.Unlock()
		_ = r.Pass(t.Context())
		const refused = "the read of page 2 of its reviews failed: window GraphQL FORBIDDEN: Resource not accessible by integration"
		if cause := storedUnreadCause(t, r, 19, mergewindow.UnreadReviews); cause == nil || *cause != refused {
			t.Errorf("#19's stored reviews reason = %v, want the read's own %q", windowValue(cause), refused)
		}
		if cause := storedUnreadCause(t, r, 19, mergewindow.UnreadApprovalCheck); cause != nil {
			t.Errorf("the fenced write stored #19's approval check reason %q", *cause)
		}
		lines := windowUnreadLines(t, logs, 19)
		if len(lines) != 1 {
			t.Fatalf("the pass logged #19 %d times, want once: %s", len(lines), logs.String())
		}
		if unread, _ := lines[0]["unread"].(map[string]any); len(unread) != 1 || unread[mergewindow.UnreadReviews] != refused {
			t.Errorf("the log's unread facts of #19 = %v, want its reviews alone, for %q", unread, refused)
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
