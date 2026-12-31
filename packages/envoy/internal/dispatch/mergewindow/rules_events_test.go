package mergewindow_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// readyUnderRules is a harness whose #1 is approved and passes ci-ok, the one check the rules of main
// require, before any decision.
func readyUnderRules(t *testing.T) (*mergewindowtest.Harness, string) {
	t.Helper()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 2, "A")
	head := h.Commit(h.Origin.SHA("main"), "add a file", map[string]string{"a.txt": "a\n"})
	h.Open(1, "ACME-1", head, "b1", "main")
	h.Approve(1, head)
	h.CI.Add(head, cievidence.CheckRun{ID: 101, Name: "ci-ok", AppID: mergewindowtest.RequiredCheckApp, AppSlug: "github-actions",
		CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess})
	h.SettleAsRecorded(1, head)
	h.Refresh()
	return h, head
}

type windowDecision struct {
	input     string
	judgement int64
	verdict   string
}

func lastDecision(t *testing.T, h *mergewindowtest.Harness) windowDecision {
	t.Helper()
	var d windowDecision
	if err := h.Store.Pool.QueryRow(t.Context(), `select i.input, i.judgement, coalesce(d.verdict, '')
		from merge_window_decision_inputs i left join merge_window_decisions d on d.repo = i.repo and d.number = 1
		where i.repo = $1`, mergewindowtest.Repo).Scan(&d.input, &d.judgement, &d.verdict); err != nil {
		t.Fatalf("read the window's last decision: %v", err)
	}
	return d
}

func requireReady(t *testing.T, h *mergewindowtest.Harness, head string) {
	t.Helper()
	if run, posted := h.GitHub.LatestCheckRun(head); !posted || run.Conclusion != "success" {
		t.Fatalf("under the rules that require ci-ok alone the window posted %+v (%t), want success", run, posted)
	}
}

// requireNewCheckMissing holds the window's decision after the rules of main came to require
// new-check, which #1 has no run of: a new decision, under the new rules, that names #1 not ready
// for new-check. The merge-window check of a pull request that is not ready still passes where no
// ready pull request of higher rank conflicts with it, since GitHub holds it on the missing check.
func requireNewCheckMissing(t *testing.T, h *mergewindowtest.Harness, head string, before windowDecision) {
	t.Helper()
	after := lastDecision(t, h)
	if after.input == before.input {
		t.Fatalf("the window made no new decision after the rules changed: before %+v, after %+v", before, after)
	}
	const notReady = "not ready: the required check new-check has no passing result"
	if run, posted := h.GitHub.LatestCheckRun(head); !posted || !strings.Contains(run.Summary, notReady) {
		t.Fatalf("under the rules that require new-check the window posted %+v (%t), want a summary with %q", run, posted, notReady)
	}
}

// requireRulesUnread holds the window's decision after the rules of main changed while #1's
// GitHub facts stand as read under the old rules: a new decision that judges #1 unread.
func requireRulesUnread(t *testing.T, h *mergewindowtest.Harness, before windowDecision) {
	t.Helper()
	if got := lastDecision(t, h); got.verdict != "unread" || got.input == before.input {
		t.Fatalf("with #1's facts read under other rules the window decided %+v (was %+v), want a new decision of #1 unread", got, before)
	}
}

// requireReadinessOwedSince holds that a writer invalidated #1's GitHub facts at or after since, a
// time of the database's clock, which owes their readiness read: the readiness repair reads each
// row invalidated at or after its read. The writer also dropped the rules the facts were read
// under, so no reader of the facts (a workflow task's readiness among them) takes them as current.
func requireReadinessOwedSince(t *testing.T, h *mergewindowtest.Harness, since time.Time) {
	t.Helper()
	var invalidated *time.Time
	var rulesKept bool
	if err := h.Store.Pool.QueryRow(t.Context(), `select github_readiness_invalidated_at,
			coalesce(github_readiness->'rules', 'null'::jsonb) <> 'null'::jsonb
		from pull_request_window_facts where repo = $1 and number = 1`, mergewindowtest.Repo).Scan(&invalidated, &rulesKept); err != nil {
		t.Fatal(err)
	}
	if invalidated == nil || invalidated.Before(since) || rulesKept {
		t.Fatalf("#1's GitHub facts were last invalidated at %v and keep their rules: %t; want at or after %s, with no rules", invalidated, rulesKept, since)
	}
}

// databaseNow is the time on the database's clock.
func databaseNow(t *testing.T, h *mergewindowtest.Harness) time.Time {
	t.Helper()
	var now time.Time
	if err := h.Store.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	return now
}

func TestMergeWindowActsOnEvents(t *testing.T) {
	t.Parallel()
	// One decision pass reads the rules of main once. A pass with no change reads them again with
	// one conditional read, which GitHub answers 304, and makes no new decision.
	t.Run("start_reads_once", func(t *testing.T) {
		t.Parallel()
		h, head := readyUnderRules(t)
		reads, _ := h.GitHub.RulesReads()
		h.Pass()
		first, _ := h.GitHub.RulesReads()
		if first-reads != 1 {
			t.Fatalf("the first decision pass read the rules %d times, want once", first-reads)
		}
		requireReady(t, h, head)
		decided, posts := lastDecision(t, h), len(h.Posted())
		_, notModified := h.GitHub.RulesReads()
		h.Pass()
		again, againNotModified := h.GitHub.RulesReads()
		if again-first != 1 || againNotModified-notModified != 1 {
			t.Fatalf("a pass with no change read the rules %d times, %d answered 304; want one conditional read answered 304",
				again-first, againNotModified-notModified)
		}
		if got := lastDecision(t, h); got != decided || len(h.Posted()) != posts {
			t.Fatalf("a pass with no change made a decision (%+v, was %+v) or posted (%d posts, was %d)", got, decided, len(h.Posted()), posts)
		}
	})
	// A ruleset delivery, of the repository's ruleset or of its organization's, carries no rules and
	// wakes the window: the pass it starts, with the clock not moved, reads the changed rules and
	// decides under them. #1's GitHub facts were read under the old rules, so that decision holds
	// them unread, and the delivery owes their readiness read; the pass after that read decides #1
	// under the new rules.
	t.Run("ruleset_change_decided_at_once", func(t *testing.T) {
		t.Parallel()
		for _, org := range []bool{false, true} {
			name := "a repository ruleset"
			if org {
				name = "an organization ruleset"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h, head := readyUnderRules(t)
				h.Pass()
				requireReady(t, h, head)
				before := lastDecision(t, h)
				h.GitHub.ChangeRequiredChecks("ci-ok", "new-check")
				// The harness's clock runs with the wall clock; a set or an advance moves it apart.
				at, wall := h.Clock.Now(), time.Now()
				since := databaseNow(t, h)
				h.DeliverRuleset(org)
				requireReadinessOwedSince(t, h, since)
				h.Pass()
				requireRulesUnread(t, h, before)
				h.SettleRulesetWake()
				h.ReadGitHub(1)
				h.Pass()
				if moved := h.Clock.Now().Sub(at) - time.Since(wall); moved > time.Second || moved < -time.Second {
					t.Fatalf("the clock moved %s past the wall clock", moved)
				}
				requireNewCheckMissing(t, h, head, before)
			})
		}
	})
	// Rules that change with no delivery are the rules of the next decision: the pass reads them
	// from GitHub, with no restart and no stored copy to refresh, and holds #1's facts, read under
	// the old rules, unread until a readiness read (here the census's) reads them again.
	t.Run("rules_change_without_a_delivery_reach_the_next_decision", func(t *testing.T) {
		t.Parallel()
		h, head := readyUnderRules(t)
		h.Pass()
		requireReady(t, h, head)
		before := lastDecision(t, h)
		h.GitHub.ChangeRequiredChecks("ci-ok", "new-check")
		h.Pass()
		requireRulesUnread(t, h, before)
		h.ReadGitHub(1)
		h.Pass()
		requireNewCheckMissing(t, h, head, before)
	})
	// A read of the rules that fails judges no pull request: #1's decision is unread, which admits
	// no group, and the pass stores when to read again. A pass before that time, as a wake starts,
	// reads no rules and keeps #1 unread. The pass at that time reads the rules again and decides
	// under them. #1's facts are read under the new rules first, so the failed read is the one
	// reason the pass cannot judge it.
	t.Run("failed_read_admits_nothing_and_is_read_again_at_the_stored_time", func(t *testing.T) {
		t.Parallel()
		h, head := readyUnderRules(t)
		h.Pass()
		requireReady(t, h, head)
		before := lastDecision(t, h)
		h.GitHub.ChangeRequiredChecks("ci-ok", "new-check")
		h.ReadGitHub(1)
		h.GitHub.FailRulesReads(1, http.StatusServiceUnavailable)
		reads, _ := h.GitHub.RulesReads()
		start := h.Clock.Now()
		h.Pass()
		failed, _ := h.GitHub.RulesReads()
		if failed-reads != 1 {
			t.Fatalf("the pass read the rules %d times, want once", failed-reads)
		}
		if got := lastDecision(t, h); got.verdict != "unread" {
			t.Fatalf("after a failed read of the rules #1's decision is %+v, want unread", got)
		}
		var retryAt *time.Time
		if err := h.Store.Pool.QueryRow(t.Context(), `select retry_at from merge_window_passes where repo = $1`, mergewindowtest.Repo).Scan(&retryAt); err != nil {
			t.Fatal(err)
		}
		if now := h.Clock.Now(); retryAt == nil || !retryAt.After(now) || retryAt.After(now.Add(time.Minute)) {
			t.Fatalf("after a failed read of the rules the pass stored the next try %v; want within a minute after %s", retryAt, now)
		}
		// The harness's clock runs with the wall clock: the early pass starts from the time the
		// failed pass started, so it runs before the stored time however long the failed pass took.
		h.Clock.Set(start)
		h.Pass()
		if early, _ := h.GitHub.RulesReads(); early != failed {
			t.Fatalf("a pass before the stored time read the rules %d times, want none", early-failed)
		}
		if got := lastDecision(t, h); got.verdict != "unread" {
			t.Fatalf("after a pass before the stored time #1's decision is %+v, want unread", got)
		}
		h.Clock.Set(*retryAt)
		h.Pass()
		if again, _ := h.GitHub.RulesReads(); again-failed != 1 {
			t.Fatalf("the pass at the stored time read the rules %d times, want once", again-failed)
		}
		if got := lastDecision(t, h); got.verdict != "free" {
			t.Fatalf("after the rules were read again #1's decision is %+v, want free", got)
		}
		requireNewCheckMissing(t, h, head, before)
	})
}

// A ruleset wake makes the rules recorded on the repository's row unread (reviews_read), and the
// intake then keeps every check status before a pull request's first observation. A record of the
// rules read within the settle margin of the wake keeps them unread: the read may have answered the
// rules from before the change. The first record after the margin makes them read.
//
// Fails where a record within the margin marks the recorded rules read.
func TestARulesRecordWithinTheSettleOfAWakeKeepsTheRulesUnread(t *testing.T) {
	t.Parallel()
	h, _ := readyUnderRules(t)
	h.Pass()
	reviewsRead := func() bool {
		t.Helper()
		var read bool
		if err := h.Store.Pool.QueryRow(t.Context(), `select reviews_read from merge_window_repositories where repo = $1`,
			mergewindowtest.Repo).Scan(&read); err != nil {
			t.Fatal(err)
		}
		return read
	}
	if !reviewsRead() {
		t.Fatal("setup: the window's record of the rules left them unread")
	}
	h.DeliverRuleset(false)
	h.Pass()
	if reviewsRead() {
		t.Fatal("a record of the rules within the settle margin of a ruleset wake marked them read")
	}
	h.SettleRulesetWake()
	h.Pass()
	if !reviewsRead() {
		t.Fatal("the first record of the rules after the settle margin left them unread")
	}
}

// A record of changed rules within the settle margin of a ruleset wake writes the rules it read and
// keeps them unread: the read may still answer some of the rules from before the change. Only the
// first record after the margin makes them read.
//
// Fails where a record that changes the row within the margin marks the rules read: a record of
// unchanged rules leaves the row as it is, so TestARulesRecordWithinTheSettleOfAWakeKeepsTheRulesUnread
// cannot see that.
func TestARulesChangeRecordedWithinTheSettleOfAWakeKeepsTheRulesUnread(t *testing.T) {
	t.Parallel()
	h, _ := readyUnderRules(t)
	h.Pass()
	recorded := func() (required []string, read bool) {
		t.Helper()
		if err := h.Store.Pool.QueryRow(t.Context(), `select required_checks, reviews_read from merge_window_repositories where repo = $1`,
			mergewindowtest.Repo).Scan(&required, &read); err != nil {
			t.Fatal(err)
		}
		return required, read
	}
	if _, read := recorded(); !read {
		t.Fatal("setup: the window's record of the rules left them unread")
	}
	h.DeliverRuleset(false)
	h.GitHub.ChangeRequiredChecks("ci-ok", "new-check")
	h.Pass()
	required, read := recorded()
	if !slices.Contains(required, "new-check") {
		t.Fatalf("setup: within the settle margin the window recorded the required checks %v, not those its read answered", required)
	}
	if read {
		t.Fatal("a record of changed rules within the settle margin of a ruleset wake marked them read")
	}
	h.SettleRulesetWake()
	h.Pass()
	if _, read := recorded(); !read {
		t.Fatal("the first record of the rules after the settle margin left them unread")
	}
}

// A read of the rules that started within the settle margin of a ruleset wake keeps them unread
// however late the window records its answer: the record judges the margin at the read's start,
// on the database's clock, which times the wake's fence too, not at the time of the write.
//
// Fails where the record judges the margin by the time it writes, or does not judge it.
func TestARulesReadStartedWithinTheSettleOfAWakeKeepsTheRulesUnreadWhenRecordedLate(t *testing.T) {
	t.Parallel()
	h, _ := readyUnderRules(t)
	h.Pass()
	h.DeliverRuleset(false)
	// During the read the wake moves back so that its settle margin ends at that moment, on the
	// database's clock: the margin has not passed at the read's start, which came before, and has
	// passed when the window records the answer, which comes after. The rules change during the
	// read, so the row shows that the window recorded the answer.
	h.GitHub.DuringRulesRead(func() {
		h.Exec(`update merge_window_readiness_policy_fences set recorded_at = clock_timestamp() - $2::float8 * interval '1 second'
			where repo = $1`, mergewindowtest.Repo, mergewindow.RulesSettle.Seconds())
		h.GitHub.ChangeRequiredChecks("ci-ok", "new-check")
	})
	h.Pass()
	var required []string
	var read bool
	if err := h.Store.Pool.QueryRow(t.Context(), `select required_checks, reviews_read from merge_window_repositories where repo = $1`,
		mergewindowtest.Repo).Scan(&required, &read); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(required, "new-check") {
		t.Fatalf("setup: the window recorded the required checks %v, not those its read answered", required)
	}
	if read {
		t.Fatal("a read of the rules that started within the settle margin of a ruleset wake marked them read, recorded after the margin")
	}
}

// rulesOnlyReader reads the rules as the reader it holds does and records none: it is no
// mergewindow.BranchRulesRecorder.
type rulesOnlyReader struct{ mergewindow.BranchRulesReader }

// A rules reader that records no rules leaves the repository's recorded rules unread after a
// ruleset wake. That is a wrong wiring, so the pass that reads the rules says so in its log.
// Control: the harness's reader records, and its pass logs no such line.
//
// Fails where a reader that is no BranchRulesRecorder is passed over in silence.
func TestAPassSaysWhereItsRulesReaderRecordsNoRules(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		records bool
	}{{"the harness's reader, which records", true}, {"a reader that records no rules", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, _ := readyUnderRules(t)
			if !row.records {
				h.Evaluator.Rules = rulesOnlyReader{h.Evaluator.Rules}
			}
			logged := logJSON(h.Evaluator)
			h.Pass()
			if reads, _ := h.GitHub.RulesReads(); reads == 0 {
				t.Fatal("setup: the pass read no rules")
			}
			said := strings.Contains(logged.String(), "records no rules (it is no BranchRulesRecorder)")
			if said == row.records {
				t.Fatalf("the pass with %s logged the wrong wiring: %t; want %t:\n%s", row.name, said, !row.records, logged.String())
			}
		})
	}
}
