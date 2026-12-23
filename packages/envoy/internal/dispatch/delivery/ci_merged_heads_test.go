package delivery

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// keptAppID is the App id every run of these rows names, so a row that drops it reads as a change.
const keptAppID = "15368"

// keptRun is one row of ci_merged_head_runs. writtenAt is its written_at in microseconds, so two
// reads of an unchanged row compare equal.
type keptRun struct {
	name, status, conclusion, url, appID, observedAt, source string
	id                                                       int64
	pullRequest                                              int
	writtenAt                                                int64
}

// keptRuns is every row ci_merged_head_runs holds at sha, by check key.
func keptRuns(t *testing.T, ctx context.Context, pool *store.Pool, sha string) map[string]keptRun {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select check_key, name, check_run_id, status, conclusion, url, app_id, observed_at, pull_request, source,
		       (extract(epoch from written_at) * 1000000)::bigint
		from ci_merged_head_runs where head_sha = $1`, sha)
	if err != nil {
		t.Fatalf("read the kept runs at %.7s: %v", sha, err)
	}
	defer rows.Close()
	kept := map[string]keptRun{}
	for rows.Next() {
		var key string
		var run keptRun
		if err := rows.Scan(&key, &run.name, &run.id, &run.status, &run.conclusion, &run.url, &run.appID, &run.observedAt,
			&run.pullRequest, &run.source, &run.writtenAt); err != nil {
			t.Fatalf("read a kept run at %.7s: %v", sha, err)
		}
		kept[key] = run
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the kept runs at %.7s: %v", sha, err)
	}
	return kept
}

// wantKept fails unless kept holds one row for each check of record, and nothing else, each the
// record's run as written by pull request number through source.
func wantKept(t *testing.T, what string, kept map[string]keptRun, record cistore.State, number int, source string) {
	t.Helper()
	if len(kept) != len(record.Checks) {
		t.Fatalf("%s: %d runs are kept, want the record's %d: %v", what, len(kept), len(record.Checks), kept)
	}
	for key, check := range record.Checks {
		run, ok := kept[key]
		want := keptRun{name: check.Name, id: int64(check.CheckRunID), status: check.Status, conclusion: check.Conclusion,
			url: check.URL, appID: check.AppID, observedAt: check.ObservedAt, pullRequest: number, source: source, writtenAt: run.writtenAt}
		if !ok || run != want {
			t.Fatalf("%s: the kept run of %q is %+v (kept %t), want %+v", what, key, run, ok, want)
		}
	}
}

// recordRun writes a run of pull request number of owner/repo at sha as the listener's webhook
// route does, naming keptAppID and completed (or started) at a time its id orders.
func (r *recordWatchRig) recordRun(owner, repo string, number int, sha, name string, id uint64, status, conclusion string) {
	r.t.Helper()
	observed := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).Add(time.Duration(id) * time.Second).Format(time.RFC3339)
	if err := writeRecord(r.t, func() error {
		return r.listener.Record(r.ctx, contracts.CIObservation{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha,
			AppID: keptAppID, CheckName: contracts.CheckNameKey(name), CheckRunID: id,
			URL:    fmt.Sprintf("https://github.com/%s/%s/runs/%d", owner, repo, id),
			Status: status, Conclusion: conclusion, ObservedAt: observed})
	}); err != nil {
		r.t.Fatalf("record run %d of %s/%s#%d at %.7s: %v", id, owner, repo, number, sha, err)
	}
}

// settlerRecord is the record of acme/tools' pull request number at sha as Dispatch's check states
// settler reads it: every key of the head, in any case of the repository's name, folded
// (cistore.WithSettlerLookup).
func (r *recordWatchRig) settlerRecord(number int, sha string) cistore.State {
	r.t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(r.t))
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	reader, err := cistore.OpenReader(r.conn, js, cistore.WithSettlerLookup())
	if err != nil {
		r.t.Fatalf("open the settler's CI reader: %v", err)
	}
	record, held, err := reader.Head(testnats.Context(r.t), "acme", "tools", strconv.Itoa(number), sha)
	if err != nil || !held {
		r.t.Fatalf("read the record of acme/tools#%d at %.7s: held %t, %v", number, sha, held, err)
	}
	return record
}

// expireRecord removes the record of owner/repo's pull request number at sha from the bucket as the
// bucket's MaxAge does: every message of its key leaves the stream with no marker.
func (r *recordWatchRig) expireRecord(owner, repo string, number int, sha string) {
	r.t.Helper()
	js, err := jetstream.New(r.conn)
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	stream, err := js.Stream(testnats.Context(r.t), "KV_"+bus.CIStateBucket)
	if err != nil {
		r.t.Fatalf("bind the CI bucket's stream: %v", err)
	}
	subject := "$KV." + bus.CIStateBucket + "." + cistore.Key(owner, repo, strconv.Itoa(number), sha)
	if err := stream.Purge(testnats.Context(r.t), jetstream.WithPurgeSubject(subject)); err != nil {
		r.t.Fatalf("expire the record of %s/%s#%d: %v", owner, repo, number, err)
	}
}

// closeEnvelope is the `pull_request` envelope of acme/tools' pull request number closing at sha,
// merged or not.
func closeEnvelope(number int, sha string, merged bool) map[string]string {
	return map[string]string{
		"kind": "pr", "action": "closed", "repo": marksRepo, "number": strconv.Itoa(number), "author": "octocat",
		"state": "closed", "merged": strconv.FormatBool(merged), "head_sha": sha, "head_ref": "topic", "base_ref": "main",
		"title": "ACME-1: a change", "url": fmt.Sprintf("https://github.com/acme/tools/pull/%d", number),
		"updated_at": "2026-12-01T10:00:00Z",
	}
}

// toolsPullRequest is the subject of acme/tools' pull request number's `pull_request` envelopes.
func toolsPullRequest(number int) string {
	return contracts.GithubResourceSubject("acme", "tools", "pr", strconv.Itoa(number))
}

// deliverClose publishes GitHub delivery delivery of acme/tools' pull request number closing at sha
// (closeEnvelope) and waits for the intake to acknowledge it.
func deliverClose(t *testing.T, client *bus.Client, number int, delivery, sha string, merged bool) {
	t.Helper()
	publishDelivery(t, client, toolsPullRequest(number), delivery, closeEnvelope(number, sha, merged))
	awaitAcknowledged(t, client)
}

// settleChecks publishes the listener's settlement of acme/tools' pull request number at sha and
// waits for the intake to acknowledge it.
func settleChecks(t *testing.T, client *bus.Client, number int, sha string) {
	t.Helper()
	publishGitHubEnvelope(t, client, contracts.GithubSubject("acme", "tools", fmt.Sprintf("pr.%d.checks", number)),
		settlementPayload(marksRepo, number, sha))
	awaitAcknowledged(t, client)
}

// headState is the state of acme/tools' pull request number and the head it is stored at.
func headState(t *testing.T, ctx context.Context, pool *store.Pool, number int) (state, head string) {
	t.Helper()
	if err := pool.QueryRow(ctx, `select state, head_sha from pull_request_heads where repo = $1 and number = $2`, marksRepo, number).
		Scan(&state, &head); err != nil {
		t.Fatalf("read the head row of acme/tools#%d: %v", number, err)
	}
	return state, head
}

// TestAMergeKeepsTheCIRunsOfItsFinalHead: a `closed` envelope of a merged pull request has the
// intake keep, in ci_merged_head_runs, each run the listener's record holds of its final head under
// any case spelling of the repository, folded as the settler folds them. The same delivery again
// changes no row, and the close of a pull request that was not merged keeps nothing, though its head
// has a record.
func TestAMergeKeepsTheCIRunsOfItsFinalHead(t *testing.T) {
	t.Parallel()
	r := newRecordWatchRig(t, testnats.URL(t))
	r.openBucket()
	client := r.startKeyedIntake()
	awaitBoundDurable(t, client)

	merged := sha("a")
	r.recordRun("Acme", "Tools", 101, merged, "unit", 1001, "completed", "success")
	r.recordRun("acme", "tools", 101, merged, "lint", 1002, "completed", "failure")
	r.recordRun("acme", "tools", 101, merged, "unit", 1003, "in_progress", "")
	record := r.settlerRecord(101, merged)
	if !record.MultiKey || len(record.Checks) != 2 || record.Checks["unit"].CheckRunID != 1003 {
		t.Fatalf("the record of #101 holds %d checks under several keys %t, unit at run %d; want two, under two spellings, unit at the rerun",
			len(record.Checks), record.MultiKey, record.Checks["unit"].CheckRunID)
	}
	delivery := testID(t)
	deliverClose(t, client, 101, delivery, merged, true)
	kept := keptRuns(t, r.ctx, r.pool, merged)
	wantKept(t, "after the merge of #101", kept, record, 101, "merge")

	deliverClose(t, client, 101, delivery, merged, true)
	if again := keptRuns(t, r.ctx, r.pool, merged); fmt.Sprint(again) != fmt.Sprint(kept) {
		t.Fatalf("the same delivery again changed the kept runs of #101:\n%v\nwant\n%v", again, kept)
	}

	closed := sha("b")
	r.recordRun("acme", "tools", 102, closed, "unit", 1101, "completed", "success")
	deliverClose(t, client, 102, testID(t), closed, false)
	if state, head := headState(t, r.ctx, r.pool, 102); state != "closed" || head != closed {
		t.Fatalf("the unmerged close stored #102 %s at %.7s, want closed at %.7s", state, head, closed)
	}
	if kept := keptRuns(t, r.ctx, r.pool, closed); len(kept) != 0 {
		t.Fatalf("the close of #102, which was not merged, kept %v, want nothing", kept)
	}
}

func TestAMergeKeepsOnlyDispatchAdmittedVerificationRuns(t *testing.T) {
	t.Parallel()
	const name = "Dispatch verification"
	const foreignApp = "5341305"
	r := newRecordWatchRig(t, testnats.URL(t))
	// The listener has no list, so it can still hold observations from before the cutover.
	r.openBucket()
	WithRecordVerificationApps([]string{keptAppID})(tuningFor(t))
	client := r.startKeyedIntake()
	awaitBoundDurable(t, client)

	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	// Unlike the intake's settling reader, a point reader leaves the raw primary in Checks.
	pointReader, err := cistore.OpenReader(r.conn, js, cistore.WithReaderVerificationApps([]string{keptAppID}))
	if err != nil {
		t.Fatal(err)
	}
	legacyReader, err := cistore.OpenReader(r.conn, js)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		number  int
		head    string
		allowed bool
	}{
		{108, sha("a"), true},
		{109, sha("b"), false},
	} {
		if tc.allowed {
			r.recordRun("acme", "tools", tc.number, tc.head, name, 4001, "completed", "success")
		}
		if err := writeRecord(t, func() error {
			return r.listener.Record(r.ctx, contracts.CIObservation{
				Owner: "acme", Repo: "tools", Number: strconv.Itoa(tc.number), SHA: tc.head,
				AppID: foreignApp, CheckName: contracts.CheckNameKey(name), CheckRunID: 4002,
				Status: "completed", Conclusion: "failure", ObservedAt: "2026-12-01T09:00:02Z",
			})
		}); err != nil {
			t.Fatalf("record foreign run on #%d: %v", tc.number, err)
		}
		r.recordRun("acme", "tools", tc.number, tc.head, "unit", 4003, "completed", "success")
		if raw := r.settlerRecord(tc.number, tc.head).Checks[name]; raw.CheckRunID != 4002 || raw.AppID != foreignApp {
			t.Fatalf("fixture for #%d: unfiltered verification is %+v, want foreign run 4002", tc.number, raw)
		}

		deliverClose(t, client, tc.number, testID(t), tc.head, true)
		kept := keptRuns(t, r.ctx, r.pool, tc.head)
		wantCount := 1
		verify, exists := kept[name]
		if tc.allowed {
			wantCount++
			if !exists || verify.id != 4001 || verify.appID != keptAppID || verify.conclusion != "success" {
				t.Errorf("#%d archived verification %+v (present %t), want allowed successful run 4001 from App %s",
					tc.number, verify, exists, keptAppID)
			}
		} else if exists {
			t.Errorf("#%d archived foreign-only verification %+v, want no verification row", tc.number, verify)
		}
		if len(kept) != wantCount || kept["unit"].id != 4003 {
			t.Errorf("#%d archived %v, want %d rows including unit run 4003", tc.number, kept, wantCount)
		}
		if err := RecordMergedHeadCI(r.ctx, r.pool, marksRepo, tc.number, tc.head, pointReader, "backfill"); err != nil {
			t.Fatalf("archive a point read of #%d: %v", tc.number, err)
		}
		if after := keptRuns(t, r.ctx, r.pool, tc.head); !maps.Equal(after, kept) {
			t.Errorf("#%d archive changed after a point read: before %v, after %v", tc.number, kept, after)
		}

		if err := RecordMergedHeadCI(r.ctx, r.pool, marksRepo, tc.number, tc.head, legacyReader, "backfill"); err != nil {
			t.Fatalf("seed #%d archive from before the App list was set: %v", tc.number, err)
		}
		if legacy := keptRuns(t, r.ctx, r.pool, tc.head)[name]; legacy.id != 4002 || legacy.appID != foreignApp {
			t.Fatalf("#%d legacy verification row = %+v, want foreign run 4002", tc.number, legacy)
		}
		settleChecks(t, client, tc.number, tc.head)
		repaired := keptRuns(t, r.ctx, r.pool, tc.head)
		if got, ok := repaired[name]; ok != tc.allowed || tc.allowed && (got.id != 4001 || got.appID != keptAppID || got.conclusion != "success") {
			t.Errorf("#%d retained the wrong result after settlement: %+v (present %t), want allowed run 4001 present %t",
				tc.number, got, ok, tc.allowed)
		}
		if repaired["unit"] != kept["unit"] {
			t.Errorf("#%d rewrote unrelated unit run: before %+v, after %+v", tc.number, kept["unit"], repaired["unit"])
		}
	}
}

// TestAMergeWhoseHeadHasNoReadableRecordKeepsNothing: the merge of a pull request whose final head
// the bucket holds no record of keeps nothing and is acknowledged; so is one where NATS has no CI
// bucket at all, which is no read that a redelivery mends, and the intake logs a WARN naming the
// bucket and the pull request. One whose record overflowed keeps nothing, and the intake logs a
// WARN naming the head.
func TestAMergeWhoseHeadHasNoReadableRecordKeepsNothing(t *testing.T) {
	t.Parallel()
	t.Run("no CI bucket", func(t *testing.T) {
		t.Parallel()
		r := newRecordWatchRig(t, testnats.URL(t))
		logs := captureIntakeLogs(t)
		client := r.startKeyedIntake()
		awaitBoundDurable(t, client)
		head := sha("c")
		deliverClose(t, client, 103, testID(t), head, true)
		if state, _ := headState(t, r.ctx, r.pool, 103); state != "merged" {
			t.Fatalf("#103 is %s, want merged", state)
		}
		if kept := keptRuns(t, r.ctx, r.pool, head); len(kept) != 0 {
			t.Fatalf("the merge of #103 with no CI bucket kept %v, want nothing", kept)
		}
		warned := false
		for _, record := range logs() {
			if record["msg"] == mergedHeadHandBackLine {
				t.Fatalf("the merge of #103 with no CI bucket was handed back: %v", record)
			}
			if record["level"] == "WARN" && record["msg"] == mergedHeadNoBucketLine && record["bucket"] == bus.CIStateBucket &&
				record["repo"] == marksRepo && record["number"] == float64(103) && record["sha"] == head {
				warned = true
			}
		}
		if !warned {
			t.Fatalf("no WARN %q names the bucket %s and acme/tools#103 at %.7s; the lines are %v", mergedHeadNoBucketLine, bus.CIStateBucket, head, logs())
		}
	})
	t.Run("no record, and an overflowed record", func(t *testing.T) {
		t.Parallel()
		r := newRecordWatchRig(t, testnats.URL(t))
		logs := captureIntakeLogs(t)
		r.openBucket()
		client := r.startKeyedIntake()
		awaitBoundDurable(t, client)

		unrecorded := sha("c")
		deliverClose(t, client, 103, testID(t), unrecorded, true)
		if state, _ := headState(t, r.ctx, r.pool, 103); state != "merged" {
			t.Fatalf("#103 is %s, want merged", state)
		}
		if kept := keptRuns(t, r.ctx, r.pool, unrecorded); len(kept) != 0 {
			t.Fatalf("the merge of #103, whose head has no record, kept %v, want nothing", kept)
		}

		overflowed := sha("d")
		r.overflow(104, overflowed)
		deliverClose(t, client, 104, testID(t), overflowed, true)
		if kept := keptRuns(t, r.ctx, r.pool, overflowed); len(kept) != 0 {
			t.Fatalf("the merge of #104, whose record overflowed, kept %d runs, want none", len(kept))
		}
		warned := false
		for _, record := range logs() {
			if record["level"] == "WARN" && record["msg"] == mergedHeadOverflowLine &&
				record["repo"] == marksRepo && record["number"] == float64(104) && record["sha"] == overflowed {
				warned = true
			}
		}
		if !warned {
			t.Fatalf("no WARN %q names acme/tools#104 at %.7s; the lines are %v", mergedHeadOverflowLine, overflowed, logs())
		}
	})
}

// failingFirstRecords answers its first read through first, after calling atFirst, and every
// later one through then.
type failingFirstRecords struct {
	first, then CIRecords
	atFirst     func()
	reads       atomic.Int64
}

func (f *failingFirstRecords) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	if f.reads.Add(1) == 1 {
		f.atFirst()
		return f.first.Head(ctx, owner, repo, number, sha)
	}
	return f.then.Head(ctx, owner, repo, number, sha)
}

// TestAMergeWhoseRecordReadFailsIsHandedBackAndKeptOnRedelivery: the intake's first read of the
// record of a merged head goes through a NATS client that is closed, the read a lost connection
// makes, so the merge keeps nothing and is handed back with its WARN; its redelivery reads the
// record through the intake's own client and keeps the runs. The first delivery's head write pages
// the pull request's commits, its head being a branch of its own repository; the redelivery, whose
// head write that delivery made, asks GitHub nothing.
func TestAMergeWhoseRecordReadFailsIsHandedBackAndKeptOnRedelivery(t *testing.T) {
	t.Parallel()
	r := newRecordWatchRig(t, testnats.URL(t))
	logs := captureIntakeLogs(t)
	redeliverHeadWritesSoon(t)
	r.openBucket()
	head := sha("c")
	r.recordRun("acme", "tools", 105, head, "unit", 1201, "completed", "success")

	var gitHubRequests, commitReads atomic.Int64
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/tools/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		mustEncode(t, w, []any{})
	})
	gitHub := newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		gitHubRequests.Add(1)
		fake.mux.ServeHTTP(w, r)
	}})
	closed, err := bus.Connect([]string{r.url}, bus.WithName("dispatch-closed"))
	if err != nil {
		t.Fatalf("connect the client the row closes: %v", err)
	}
	closed.Close()
	client, err := bus.ConnectOwningStream([]string{r.url}, bus.WithName(intakeConnectionName))
	if err != nil {
		t.Fatalf("connect the intake: %v", err)
	}
	t.Cleanup(client.Close)
	intake := newIntake(tuningFor(t), client, r.pool, deliveryTestLeases(t, r.pool), gitHub,
		events.NewBroker(), loadedSettingsCache(t, r.ctx, r.pool), NewAttributor())
	var firstDeliveryRequests int64
	records := &failingFirstRecords{first: cistore.NewClientReader(closed, cistore.WithSettlerLookup()), then: intake.mergedHeadRecords,
		atFirst: func() { firstDeliveryRequests = gitHubRequests.Load() }}
	intake.mergedHeadRecords = records
	startIntake(t, intake)
	awaitBoundDurable(t, client)

	merge := closeEnvelope(105, head, true)
	merge["head_repo"] = marksRepo
	publishDelivery(t, client, toolsPullRequest(105), testID(t), merge)
	awaitAcknowledged(t, client)
	handBacks := 0
	for _, record := range logs() {
		if record["level"] == "WARN" && record["msg"] == mergedHeadHandBackLine && strings.Contains(fmt.Sprint(record["error"]), "not connected") {
			handBacks++
		}
	}
	if reads := records.reads.Load(); handBacks != 1 || reads != 2 {
		t.Fatalf("the merge of #105 was handed back %d times over %d reads of its record, want once over two; the lines are %v", handBacks, reads, logs())
	}
	if pages, first, all := commitReads.Load(), firstDeliveryRequests, gitHubRequests.Load(); pages != 1 || first == 0 || all != first {
		t.Fatalf("the merge of #105 paged its commits %d times and asked GitHub %d times on its first delivery and %d on its redelivery; want its commits paged once, on the first delivery, and nothing asked on the redelivery",
			pages, first, all-first)
	}
	wantKept(t, "after the redelivery of the merge of #105", keptRuns(t, r.ctx, r.pool, head), r.settlerRecord(105, head), 105, "merge")
}

// TestALaterSettlementRefreshesTheKeptRunsOfAMergedHead: once a pull request merged, the listener's
// settlement of its final head folds the record into the kept runs, so a run the record gains after
// the merge, from a webhook that still names the pull request, replaces the run kept at the merge; a
// write of the record that brings no settlement changes no row. A run older than the one kept never
// replaces it: a record written again after it expired, holding the first attempt alone, leaves the
// newer run kept. A settlement of an open pull request keeps nothing.
func TestALaterSettlementRefreshesTheKeptRunsOfAMergedHead(t *testing.T) {
	t.Parallel()
	r := newRecordWatchRig(t, testnats.URL(t))
	r.openBucket()
	client := r.startKeyedIntake()
	awaitBoundDurable(t, client)
	r.awaitAttaches(1)

	rerun := sha("e")
	r.recordRun("acme", "tools", 106, rerun, "unit", 2001, "completed", "failure")
	deliverClose(t, client, 106, testID(t), rerun, true)
	atMerge := r.settlerRecord(106, rerun)
	wantKept(t, "after the merge of #106", keptRuns(t, r.ctx, r.pool, rerun), atMerge, 106, "merge")
	r.recordRun("acme", "tools", 106, rerun, "unit", 2002, "completed", "success")
	r.barrier()
	wantKept(t, "after the rerun of #106 was recorded, with no settlement", keptRuns(t, r.ctx, r.pool, rerun), atMerge, 106, "merge")
	settleChecks(t, client, 106, rerun)
	settled := r.settlerRecord(106, rerun)
	if settled.Checks["unit"].CheckRunID != 2002 {
		t.Fatalf("the record of #106 holds unit at run %d, want the rerun 2002", settled.Checks["unit"].CheckRunID)
	}
	wantKept(t, "after the settlement of #106", keptRuns(t, r.ctx, r.pool, rerun), settled, 106, "settlement")

	older := sha("f")
	r.recordRun("acme", "tools", 107, older, "unit", 3002, "completed", "success")
	deliverClose(t, client, 107, testID(t), older, true)
	newer := r.settlerRecord(107, older)
	wantKept(t, "after the merge of #107", keptRuns(t, r.ctx, r.pool, older), newer, 107, "merge")
	before := keptRuns(t, r.ctx, r.pool, older)
	r.expireRecord("acme", "tools", 107, older)
	r.recordRun("acme", "tools", 107, older, "unit", 3001, "completed", "failure")
	if again := r.settlerRecord(107, older); again.Checks["unit"].CheckRunID != 3001 || len(again.Checks) != 1 {
		t.Fatalf("the record of #107 written again holds %v, want unit at the first attempt 3001 alone", again.Checks)
	}
	settleChecks(t, client, 107, older)
	if after := keptRuns(t, r.ctx, r.pool, older); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("a settlement of #107 whose record holds an older run changed the kept runs:\n%v\nwant\n%v", after, before)
	}

	open := sha("9")
	storeMarksHead(t, r.ctx, r.pool, marksRepo, 108, open, "open", "")
	r.recordRun("acme", "tools", 108, open, "unit", 4001, "completed", "success")
	settleChecks(t, client, 108, open)
	if kept := keptRuns(t, r.ctx, r.pool, open); len(kept) != 0 {
		t.Fatalf("the settlement of #108, which is open, kept %v, want nothing", kept)
	}
}

// TestAMergedHeadsRunsAreKeptOnlyThereAndReadUnderAnySpelling: RecordMergedHeadCI keeps a record's
// runs only where pull_request_heads holds the pull request merged at the head, under any spelling
// of its repository, as a writer with no delivery (a backfill) calls it; a write under another
// spelling folds into the same rows. MergedHeadCI reads them under any spelling, and answers false
// for a head or a repository it keeps nothing of.
func TestAMergedHeadsRunsAreKeptOnlyThereAndReadUnderAnySpelling(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	head, other := sha("a"), sha("b")
	record := cistore.State{Checks: map[string]cistore.Check{
		"unit": {Name: "unit", CheckRunID: 9001, URL: "https://github.com/Acme/Widgets/runs/9001", Status: "completed",
			Conclusion: "success", ObservedAt: "2026-12-01T09:00:00Z", AppID: keptAppID},
		"lint": {Name: "lint", CheckRunID: 9002, URL: "https://github.com/Acme/Widgets/runs/9002", Status: "in_progress",
			ObservedAt: "2026-12-01T09:01:00Z", AppID: keptAppID},
	}}
	storeMarksHead(t, ctx, pool, "Acme/Widgets", 7, head, "open", "")
	if err := RecordMergedHeadCI(ctx, pool, "acme/widgets", 7, head, &windowTestCI{state: record, present: true}, "backfill"); err != nil {
		t.Fatalf("keep the runs of open #7: %v", err)
	}
	if kept := keptRuns(t, ctx, pool, head); len(kept) != 0 {
		t.Fatalf("the runs of #7 while it is open were kept: %v", kept)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set state = 'merged' where repo = 'Acme/Widgets' and number = 7`); err != nil {
		t.Fatalf("merge #7: %v", err)
	}
	if err := RecordMergedHeadCI(ctx, pool, "acme/widgets", 7, other, &windowTestCI{state: record, present: true}, "backfill"); err != nil {
		t.Fatalf("keep the runs of #7 at a commit that is not its final head: %v", err)
	}
	if kept := keptRuns(t, ctx, pool, other); len(kept) != 0 {
		t.Fatalf("the runs of #7 at a commit that is not its final head were kept: %v", kept)
	}
	if err := RecordMergedHeadCI(ctx, pool, "Acme/Widgets", 7, head, &windowTestCI{state: record, present: true}, "backfill"); err != nil {
		t.Fatalf("keep the runs of merged #7: %v", err)
	}
	wantKept(t, "after the backfill of merged #7", keptRuns(t, ctx, pool, head), record, 7, "backfill")

	rerun := record.Checks["lint"]
	rerun.Status, rerun.Conclusion, rerun.ObservedAt = "completed", "failure", "2026-12-01T09:05:00Z"
	again := cistore.State{Checks: map[string]cistore.Check{"lint": rerun}}
	if err := RecordMergedHeadCI(ctx, pool, "acme/widgets", 7, head, &windowTestCI{state: again, present: true}, mergedHeadSourceSettlement); err != nil {
		t.Fatalf("keep the ended lint run of #7 under the lowercase spelling: %v", err)
	}
	kept := keptRuns(t, ctx, pool, head)
	if lint := kept["lint"]; len(kept) != 2 || lint.conclusion != "failure" || lint.source != mergedHeadSourceSettlement || kept["unit"].source != "backfill" {
		t.Fatalf("after the lint run ended, #7 keeps %v, want two rows: lint failed by the settlement, unit as the backfill kept it", kept)
	}

	read, held, err := MergedHeadCI(ctx, pool, "acme/widgets", head)
	if err != nil || !held {
		t.Fatalf("read the kept runs of acme/widgets at %.7s: held %t, %v", head, held, err)
	}
	want := map[string]cistore.Check{"unit": record.Checks["unit"], "lint": rerun}
	if len(read.Checks) != len(want) || read.Checks["unit"] != want["unit"] || read.Checks["lint"] != want["lint"] {
		t.Fatalf("the kept runs of acme/widgets at %.7s read %v, want %v", head, read.Checks, want)
	}
	for _, miss := range []struct{ repo, sha string }{{"acme/widgets", other}, {"acme/gadgets", head}} {
		if read, held, err := MergedHeadCI(ctx, pool, miss.repo, miss.sha); err != nil || held || len(read.Checks) != 0 {
			t.Fatalf("the kept runs of %s at %.7s read %v (held %t, %v), want none", miss.repo, miss.sha, read.Checks, held, err)
		}
	}
}

// TestAKeptRunTakesTheAppIDItsRecordNamesInEitherOrder: a copy of a kept run that differs from the
// kept row in the App id alone moves the row to the copy that names the App, and a copy that names
// none leaves a row that names it as it is.
func TestAKeptRunTakesTheAppIDItsRecordNamesInEitherOrder(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	unnamed := cistore.Check{Name: "unit", CheckRunID: 9001, URL: "https://github.com/acme/widgets/runs/9001",
		Status: "completed", Conclusion: "success", ObservedAt: "2026-12-01T09:00:00Z"}
	named := unnamed
	named.AppID = keptAppID
	for index, order := range [][]cistore.Check{{unnamed, named}, {named, unnamed}} {
		number, head := 7+index, sha(strconv.Itoa(index+1))
		storeMarksHead(t, ctx, pool, "acme/widgets", number, head, "merged", "")
		for _, check := range order {
			if err := RecordMergedHeadCI(ctx, pool, "acme/widgets", number, head,
				&windowTestCI{state: cistore.State{Checks: map[string]cistore.Check{"unit": check}}, present: true}, "backfill"); err != nil {
				t.Fatalf("keep the runs of #%d: %v", number, err)
			}
		}
		if run := keptRuns(t, ctx, pool, head)["unit"]; run.appID != keptAppID {
			t.Fatalf("#%d keeps unit naming App %q after the copies %q then %q, want %q", number, run.appID, order[0].AppID, order[1].AppID, keptAppID)
		}
	}
}

func TestAKeptVerificationRunTakesTheLiveFoldedCorrection(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, name = "acme/widgets", "Dispatch verification"
	head := sha("a")
	storeMarksHead(t, ctx, pool, repo, 7, head, "merged", "")
	record := cistore.State{Owner: "acme", Repo: "Widgets", Number: "7", SHA: head, Checks: map[string]cistore.Check{
		name: {Name: name, CheckRunID: 200, AppID: keptAppID, Status: "completed", Conclusion: "failure", Verification: true},
		"unit": {Name: "unit", CheckRunID: 300, AppID: keptAppID, Status: "completed", Conclusion: "success",
			ObservedAt: "2026-12-01T09:00:00Z"},
	}}
	keep := func() map[string]keptRun {
		t.Helper()
		if err := RecordMergedHeadCI(ctx, pool, repo, 7, head, &windowTestCI{state: record, present: true}, mergedHeadSourceSettlement); err != nil {
			t.Fatal(err)
		}
		return keptRuns(t, ctx, pool, head)
	}
	before := keep()
	if got := before[name]; got.conclusion != "failure" {
		t.Errorf("first kept result = %+v, want the live failure", got)
	}
	corrected := record.Checks[name]
	corrected.Conclusion, corrected.ObservedAt = "success", "2026-12-01T09:10:00Z"
	record.Generation++
	record.Checks[name] = corrected
	delete(record.Checks, "unit")
	after := keep()
	if got := after[name]; got.conclusion != "success" || got.observedAt != corrected.ObservedAt {
		t.Errorf("kept result = %+v, want the live success of the same run", got)
	}
	if after["unit"] != before["unit"] {
		t.Errorf("the unrelated run was changed: %+v", after["unit"])
	}
	corrected.CheckRunID--
	record.Checks[name] = corrected
	if got := keep()[name]; got != after[name] {
		t.Errorf("an older run replaced the archived one: %+v", got)
	}
}

func TestAnOlderCopyOfAKeptVerificationRunDoesNotReplaceIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, name = "acme/widgets", "Dispatch verification"
	older := cistore.Check{Name: name, CheckRunID: 200, AppID: keptAppID, Status: "completed",
		Conclusion: "success", ObservedAt: "2026-12-01T10:18:00+01:00", Verification: true}
	newer := older
	newer.Conclusion, newer.ObservedAt = "failure", "2026-12-01T09:28:00Z"
	undated := older
	undated.ObservedAt = ""
	tied := older
	tied.ObservedAt = "2026-12-01T10:28:00+01:00"
	for i, tc := range []struct {
		order [2]cistore.Check
		want  cistore.Check
	}{
		{[2]cistore.Check{older, newer}, newer},
		{[2]cistore.Check{newer, older}, newer},
		{[2]cistore.Check{newer, undated}, newer},
		{[2]cistore.Check{newer, tied}, tied},
		{[2]cistore.Check{tied, newer}, newer},
	} {
		head := sha(strconv.Itoa(i + 1))
		first := 7 + 2*i
		storeMarksHead(t, ctx, pool, repo, first, head, "merged", "")
		storeMarksHead(t, ctx, pool, repo, first+1, head, "merged", "")
		for j, check := range tc.order {
			number := first + j
			record := cistore.State{Owner: "acme", Repo: "widgets", Number: strconv.Itoa(number), SHA: head,
				Checks: map[string]cistore.Check{name: check}}
			if err := RecordMergedHeadCI(ctx, pool, repo, number, head, &windowTestCI{state: record, present: true}, mergedHeadSourceSettlement); err != nil {
				t.Fatal(err)
			}
		}
		if got := keptRuns(t, ctx, pool, head)[name]; got.conclusion != tc.want.Conclusion || got.observedAt != tc.want.ObservedAt {
			t.Errorf("after %+v: kept %+v, want %s at %s", tc.order, got, tc.want.Conclusion, tc.want.ObservedAt)
		}
	}
}

type mergedHeadReaderFunc func(context.Context, string, string, string, string) (cistore.State, bool, error)

func (f mergedHeadReaderFunc) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	return f(ctx, owner, repo, number, sha)
}

func TestAnOlderArchiveWriterReadsAgainAfterTheNewerWriterCommits(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, name = "acme/widgets", "Dispatch verification"
	head := sha("b")
	storeMarksHead(t, ctx, pool, repo, 7, head, "merged", "")
	before := cistore.State{Owner: "Acme", Repo: "Widgets", Number: "7", SHA: head, Generation: 1, Checks: map[string]cistore.Check{
		name: {Name: name, CheckRunID: 200, AppID: keptAppID, Status: "completed", Conclusion: "failure",
			ObservedAt: "2026-12-01T09:10:00Z", Verification: true},
	}}
	after := before
	after.Generation++
	run := before.Checks[name]
	// At an equal GitHub time only the locked read prevents the stale failure from winning.
	run.Conclusion = "success"
	after.Checks = map[string]cistore.Check{name: run}
	current := &windowTestCI{state: before, present: true}
	olderStarted, newerCommitted := make(chan struct{}), make(chan struct{})
	olderDone := make(chan error, 1)
	go func() {
		// The older delivery was prepared before the other writer read the corrected result.
		stale, _, err := current.Head(ctx, "Acme", "Widgets", "7", head)
		close(olderStarted)
		if err != nil {
			olderDone <- err
			return
		}
		select {
		case <-newerCommitted:
		case <-ctx.Done():
			olderDone <- ctx.Err()
			return
		}
		reader := mergedHeadReaderFunc(func(ctx context.Context, owner, name, number, sha string) (cistore.State, bool, error) {
			// A separate transaction can take this lock only if the writer has not taken it.
			var unlocked bool
			err := pool.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext('ci-merged-head:' || lower($1) || ':' || $2))`,
				repo, head).Scan(&unlocked)
			if err != nil || unlocked {
				return stale, err == nil, err
			}
			return current.Head(ctx, owner, name, number, sha)
		})
		olderDone <- RecordMergedHeadCI(ctx, pool, "Acme/Widgets", 7, head, reader, mergedHeadSourceMerge)
	}()
	select {
	case <-olderStarted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	current.set(after, true, nil)
	err := RecordMergedHeadCI(ctx, pool, repo, 7, head, current, mergedHeadSourceSettlement)
	close(newerCommitted)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-olderDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	got := keptRuns(t, ctx, pool, head)[name]
	if got.conclusion != "success" || got.source != mergedHeadSourceSettlement || got.observedAt != run.ObservedAt {
		t.Fatalf("older writer committed its stale result: %+v", got)
	}
}
