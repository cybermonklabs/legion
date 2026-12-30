package cireconcile

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

type owedRow struct {
	outcome *string
	readAt  *time.Time
	oldest  *time.Time
	undated *int
}

func (o owedRow) String() string {
	show := func(at *time.Time) string {
		if at == nil {
			return "null"
		}
		return at.UTC().Format(time.RFC3339Nano)
	}
	outcome, undated := "null", "null"
	if o.outcome != nil {
		outcome = *o.outcome
	}
	if o.undated != nil {
		undated = fmt.Sprint(*o.undated)
	}
	return fmt.Sprintf("outcome %s, owed_read_at %s, oldest_owed_event_at %s, owed_undated %s",
		outcome, show(o.readAt), show(o.oldest), undated)
}

func newestPassRow(h *harness, instance string) owedRow {
	h.t.Helper()
	var row owedRow
	if err := h.pool.QueryRow(h.ctx, `
		select outcome, owed_read_at, oldest_owed_event_at, owed_undated from ci_reconcile_passes
		where instance = $1 order by started_at desc, id desc limit 1`, instance).Scan(&row.outcome, &row.readAt, &row.oldest, &row.undated); err != nil {
		h.t.Fatalf("read the newest pass row of %s: %v", instance, err)
	}
	return row
}

func (h *harness) seedUndatedHead(number int64, sha string) {
	h.t.Helper()
	read := h.databaseTime(0)
	if err := delivery.UpsertPullRequestHead(h.ctx, h.pool, nil, delivery.PullRequestHead{
		Repo: gitHubRepository, Number: int(number), HeadSHA: sha, HeadRef: fmt.Sprintf("topic-%d", number), BaseRef: "main",
		State: "open", AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", gitHubRepository, number), CheckedAt: &read,
	}); err != nil {
		h.t.Fatalf("store the undated head row of #%d: %v", number, err)
	}
}

func recorded(t *testing.T, h *harness) string {
	t.Helper()
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	instance := registerProcess(t, h.pool, 0)
	h.reconciler.Instance = func() string { return instance }
	return instance
}

func TestCIReconcileLogsEmptyOwedEnumerationAsUnknown(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	closed := head(1)
	h.seedHead(gitHubRepository, closed.number, closed.sha, "closed", h.databaseTime(time.Hour))

	before := h.databaseTime(0)
	h.pass()
	after := h.databaseTime(0)

	line := h.passLine()
	if line["owed_status"] != "UNKNOWN" || line["owed_heads_enumerated"] != float64(0) {
		t.Fatalf("empty owed enumeration must report UNKNOWN with a count of zero, got %v", line)
	}
	readAt, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["owed_read_at"]))
	if err != nil || readAt.Before(before) || readAt.After(after) {
		t.Fatalf("owed_read_at must be within the database read interval [%s, %s], got %v", before, after, line["owed_read_at"])
	}
	end, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["owed_window_end"]))
	if err != nil || !end.Equal(readAt.Add(-UnreadGrace)) || line["owed_window_start"] != "-infinity" {
		t.Fatalf("owed event-time window must be unbounded below and end at %s, got %v to %v",
			readAt.Add(-UnreadGrace), line["owed_window_start"], line["owed_window_end"])
	}
}

// A pass records in its row what it owes a CI read, read on its own with no order and no limit
// over the heads its own read would take up: when that read answered, the oldest event of the dated
// heads owed and how many owed heads have no event. Every event is older than UnreadGrace unless
// the row says otherwise, and the database's clock stamps each one, as it judges the grace.
//
// The rows: the oldest owed head outside the pass's page (limited to 2, the newest first, beside a
// listener that writes no mark) is still the one recorded, and a head the pass waits on, older
// still, is not owed; a head whose event is inside the grace is not owed yet; a pass that finds
// none owed records that it read; a pass a limit in force ends, and one with no CI record writer,
// both before the read, record none of the three; an undated head owed beside the dated ones is
// counted and leaves the oldest dated head recorded; and an undated head owed alone records no
// oldest event and a count of 1, which a pass that finds none owed, counting 0, does not.
func TestTheCIReconcilePassRecordsItsOldestOwedHead(t *testing.T) {
	t.Parallel()
	measured := func(t *testing.T, h *harness, instance string) owedRow {
		t.Helper()
		before := h.databaseTime(0)
		h.pass()
		after := h.databaseTime(0)
		row := newestPassRow(h, instance)
		if row.readAt == nil || row.readAt.Before(before) || row.readAt.After(after) {
			t.Fatalf("the pass row reads %s, want owed_read_at between %s and %s", row,
				before.UTC().Format(time.RFC3339Nano), after.UTC().Format(time.RFC3339Nano))
		}
		return row
	}
	wantOwed := func(t *testing.T, row owedRow, oldest *time.Time, undated int) {
		t.Helper()
		if (oldest == nil) != (row.oldest == nil) || (oldest != nil && !row.oldest.Equal(*oldest)) {
			want := "null"
			if oldest != nil {
				want = oldest.UTC().Format(time.RFC3339Nano)
			}
			t.Errorf("the pass row reads %s, want oldest_owed_event_at %s", row, want)
		}
		if row.undated == nil || *row.undated != undated {
			t.Errorf("the pass row reads %s, want owed_undated %d", row, undated)
		}
	}
	unmeasured := func(t *testing.T, row owedRow, outcome PassState) {
		t.Helper()
		if row.outcome == nil || *row.outcome != string(outcome) {
			t.Errorf("the pass row reads %s, want the pass ended %s", row, outcome)
		}
		if row.readAt != nil || row.oldest != nil || row.undated != nil {
			t.Errorf("the pass row reads %s, want all three owed columns null: the pass ended before it read its heads", row)
		}
	}

	t.Run("the oldest owed head lies past the pass's page, and a head it waits on is not owed", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		instance := recorded(t, h)
		h.reconciler.unreadPerPass = 2
		forty, thirty, twenty, waiting := head(1), head(2), head(3), head(4)
		fortyAt := h.databaseTime(40 * time.Minute)
		h.seedHead(gitHubRepository, forty.number, forty.sha, "open", fortyAt)
		h.seedHead(gitHubRepository, thirty.number, thirty.sha, "open", h.databaseTime(30*time.Minute))
		h.seedHead(gitHubRepository, twenty.number, twenty.sha, "open", h.databaseTime(20*time.Minute))
		h.seedHead(gitHubRepository, waiting.number, waiting.sha, "open", h.databaseTime(90*time.Minute))
		waitHead := unreadHead{repo: gitHubRepository, number: int(waiting.number), sha: waiting.sha}
		if err := h.pool.QueryRow(h.ctx, `select ci_head_version from pull_request_heads where repo = $1 and number = $2`,
			waitHead.repo, waitHead.number).Scan(&waitHead.headVersion); err != nil {
			t.Fatalf("read the waiting head's version: %v", err)
		}
		h.reconciler.headFailed(waitHead, h.reconciler.clock())
		from := h.github.count()

		row := measured(t, h, instance)

		read := h.firstRunReads(from, forty, thirty, twenty, waiting)
		slices.Sort(read)
		if !slices.Equal(read, []int64{thirty.number, twenty.number}) {
			t.Fatalf("the pass read the check runs of %v, want its page of the two newest owed heads, %d and %d", read, thirty.number, twenty.number)
		}
		wantOwed(t, row, &fortyAt, 0)
		if line := h.passLine(); line["owed_status"] != "ENUMERATED" || line["owed_heads_enumerated"] != float64(3) {
			t.Errorf("the audit must count all three owed heads, including the one beyond the read page: %v", line)
		}
	})

	t.Run("a head whose event is inside the grace is not owed yet", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		instance := recorded(t, h)
		fresh := head(1)
		h.seedHead(gitHubRepository, fresh.number, fresh.sha, "open", h.databaseTime(5*time.Minute))

		wantOwed(t, measured(t, h, instance), nil, 0)
	})

	t.Run("a pass that finds none owed records that it read", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		instance := recorded(t, h)
		closed := head(1)
		h.seedHead(gitHubRepository, closed.number, closed.sha, "closed", h.databaseTime(40*time.Minute))

		wantOwed(t, measured(t, h, instance), nil, 0)
	})

	t.Run("a pass a limit in force ends before its heads records none of the three", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		instance := recorded(t, h)
		h.listHead()
		if _, err := h.reconciler.Limits.Record(h.ctx, githubapp.AppScope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
			t.Fatalf("record a limit on the App: %v", err)
		}

		h.pass()

		unmeasured(t, newestPassRow(h, instance), outcomeRateLimit)
	})

	t.Run("a pass with no CI record writer records none of the three", func(t *testing.T) {
		t.Parallel()
		h := newHarnessBeforeTheListener(t, verdictAppID)
		instance := recorded(t, h)
		h.listHead()

		h.pass()

		unmeasured(t, newestPassRow(h, instance), outcomeComplete)
	})

	t.Run("an undated head owed beside the dated ones is counted, and the oldest dated head stays recorded", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		instance := recorded(t, h)
		forty, thirty, twenty, undated := head(1), head(2), head(3), head(4)
		fortyAt := h.databaseTime(40 * time.Minute)
		h.seedHead(gitHubRepository, forty.number, forty.sha, "open", fortyAt)
		h.seedHead(gitHubRepository, thirty.number, thirty.sha, "open", h.databaseTime(30*time.Minute))
		h.seedHead(gitHubRepository, twenty.number, twenty.sha, "open", h.databaseTime(20*time.Minute))
		h.seedUndatedHead(undated.number, undated.sha)

		wantOwed(t, measured(t, h, instance), &fortyAt, 1)
	})

	t.Run("an undated head owed alone records no oldest event and a count of 1", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		instance := recorded(t, h)
		undated := head(1)
		h.seedUndatedHead(undated.number, undated.sha)

		wantOwed(t, measured(t, h, instance), nil, 1)
	})

	t.Run("a matching SHA with an older head version still owes a read", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		instance := recorded(t, h)
		stale := head(1)
		eventAt := h.databaseTime(40 * time.Minute)
		h.seedHead(gitHubRepository, stale.number, stale.sha, "open", eventAt)
		if _, err := h.pool.Exec(h.ctx, `update pull_request_heads
			set ci_read_sha = head_sha, ci_read_version = ci_head_version - 1
			where repo = $1 and number = $2`, gitHubRepository, stale.number); err != nil {
			t.Fatalf("leave the prior version stamped at the same SHA: %v", err)
		}
		wantOwed(t, measured(t, h, instance), &eventAt, 0)
	})

	t.Run("a head is owed until a pass reads it, and then the next oldest is", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, verdictAppID)
		h.clockAt(h.ciClock.Now())
		instance := recorded(t, h)
		h.besideAListenerThatMarksRecords()
		owe := func(pull fakePull, ago time.Duration) time.Time {
			at := h.databaseTime(ago)
			h.seedHead(gitHubRepository, pull.number, pull.sha, "open", at)
			h.putRecordAt(gitHubOwner, gitHubName, pull, cistore.State{
				Checks: map[string]cistore.Check{"test": {Name: "test", CheckRunID: 1, Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-05T03:01:00Z"}},
				Suites: map[string]cistore.Suite{}, LastEventAt: h.ciClock.Now().UnixMilli(),
			})
			h.github.setCheckRuns(gitHubRepository, pull.sha,
				listsPulls(atHead(gitHubRepository, pull.sha, checkRun(2, "test", "completed", "success", otherApp, "2026-11-05T04:01:00Z")), gitHubRepository, pull.number))
			return at
		}
		wantRead := func(pull fakePull) {
			t.Helper()
			if read := h.ciReadSHA(gitHubRepository, pull.number); read != pull.sha {
				t.Fatalf("#%d is stamped read at %q, want %q: the pass did not read it", pull.number, read, pull.sha)
			}
		}
		forty, thirty := head(1), head(2)
		fortyAt := owe(forty, 40*time.Minute)
		wantOwed(t, measured(t, h, instance), &fortyAt, 0)
		wantRead(forty)
		thirtyAt := owe(thirty, 30*time.Minute)
		wantOwed(t, measured(t, h, instance), &thirtyAt, 0)
		wantRead(thirty)
		wantOwed(t, measured(t, h, instance), nil, 0)
	})
}
