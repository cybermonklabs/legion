package cireconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord/cirecordtest"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

const headBatchRecordBound = 384 << 10

var headBatchTime = time.Date(2026, 12, 1, 0, 5, 0, 0, time.UTC)

type headBatchStorage struct {
	mu     sync.Mutex
	reads  int
	writes int
	states []cirecord.State
	before func(int) error
}

type headBatchLegacy struct {
	nats.KeyValue
	calls *headBatchStorage
}

func (k headBatchLegacy) Get(key string) (nats.KeyValueEntry, error) {
	k.calls.mu.Lock()
	k.calls.reads++
	k.calls.mu.Unlock()
	return k.KeyValue.Get(key)
}

type headBatchWatch struct {
	jetstream.KeyValue
	calls *headBatchStorage
}

func (k headBatchWatch) write(value []byte, call func() (uint64, error)) (uint64, error) {
	k.calls.mu.Lock()
	k.calls.writes++
	n, before := k.calls.writes, k.calls.before
	k.calls.mu.Unlock()
	if before != nil {
		if err := before(n); err != nil {
			return 0, err
		}
	}
	revision, err := call()
	if err == nil {
		var st cirecord.State
		if json.Unmarshal(value, &st) == nil {
			k.calls.mu.Lock()
			k.calls.states = append(k.calls.states, st)
			k.calls.mu.Unlock()
		}
	}
	return revision, err
}

func (k headBatchWatch) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	return k.write(value, func() (uint64, error) { return k.KeyValue.Create(ctx, key, value, opts...) })
}

func (k headBatchWatch) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return k.write(value, func() (uint64, error) { return k.KeyValue.Update(ctx, key, value, revision) })
}

type headBatchRig struct {
	t        *testing.T
	r        *Reconciler
	writer   *cirecord.Writer
	listener *cirecordtest.Store
	kv       envoybustest.KeyValue
	calls    *headBatchStorage
	head     pullHead
}

func newHeadBatchRig(t *testing.T) *headBatchRig {
	t.Helper()
	conn := envoybustest.ConnectFixture(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	listener := cirecordtest.OpenStore(t, conn, cirecordtest.WithReplicas(1))
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := envoybustest.OpenKeyValue(t.Context(), conn, js, cievidence.BucketName)
	if err != nil {
		t.Fatal(err)
	}
	calls := &headBatchStorage{}
	requests := cirecord.NewVerifyWatch(logging.New("batch requests"))
	t.Cleanup(func() { requests.End(testnats.Context(t)) })
	writer, err := cirecord.OpenWriter(conn, js, logging.New("batch writer"), requests,
		cirecord.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clocktest.WithNow(clock.Real(), func() time.Time { return headBatchTime }))),
		bucketWrappedBy(t, func(kv envoybustest.KeyValue) envoybustest.KeyValue {
			return envoybustest.NewKeyValue(headBatchLegacy{kv.Legacy(), calls}, headBatchWatch{kv.WatchHandle(), calls}, kv.Streams())
		}))
	if err != nil {
		t.Fatal(err)
	}
	return &headBatchRig{
		t: t, r: &Reconciler{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
		writer: writer, listener: listener, kv: kv, calls: calls,
		head: pullHead{owner: "batch", repo: "evidence", number: "7", sha: headSHA},
	}
}

func (h *headBatchRig) stored(sha string) (cirecord.State, uint64) {
	h.t.Helper()
	entry, err := h.kv.GetFromLeader(h.t.Context(), cirecord.Key(h.head.owner, h.head.repo, h.head.number, sha))
	if err != nil {
		h.t.Fatal(err)
	}
	var st cirecord.State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		h.t.Fatal(err)
	}
	return st, entry.Revision()
}

func padRecord(t *testing.T, st cirecord.State, name string, size int) {
	t.Helper()
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	check := st.Checks[name]
	check.URL += strings.Repeat("x", size-len(data))
	st.Checks[name] = check
}

func (h *headBatchRig) seed(room int, statuses map[string]cirecord.Status) {
	h.t.Helper()
	st := cirecord.State{
		Owner: h.head.owner, Repo: h.head.repo, Number: h.head.number, SHA: h.head.sha,
		Checks:   map[string]cirecord.Check{"seed": {Name: "seed", CheckRunID: 1, Status: "completed", Conclusion: "success"}},
		Statuses: statuses, Generation: 1, Schema: 1, RunsWhole: true,
	}
	padRecord(h.t, st, "seed", headBatchRecordBound-room)
	data, err := json.Marshal(st)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.kv.Put(cirecord.Key(h.head.owner, h.head.repo, h.head.number, h.head.sha), data); err != nil {
		h.t.Fatal(err)
	}
}

func headBatchSuite(id int64, sha, conclusion string) github.CheckSuite {
	return github.CheckSuite{
		ID: new(id), HeadSHA: new(sha), App: &github.App{ID: new(int64(15368))},
		Status: new("completed"), Conclusion: new(conclusion), UpdatedAt: &github.Timestamp{Time: headBatchTime},
	}
}

func (h *headBatchRig) recordSuites(items ...github.CheckSuite) (changed, ok bool) {
	h.t.Helper()
	return h.r.recordEvidence(h.t.Context(), h.writer, h.head, h.r.completedSuites(h.head, items), nil)
}

func headBatchStatus(name, state string) github.RepoStatus {
	return github.RepoStatus{Context: new(name), State: new(state), CreatedAt: &github.Timestamp{Time: headBatchTime}}
}

func TestHeadEvidenceReportsChangeOnAnotherCommit(t *testing.T) {
	t.Parallel()
	h := newHeadBatchRig(t)
	const otherSHA = "0123456789abcdef0123456789abcdef01234567"
	changed, ok := h.recordSuites(headBatchSuite(100, otherSHA, "success"))
	st, _ := h.stored(otherSHA)
	if st.Suites["100"].Conclusion != "success" {
		t.Fatalf("other commit holds suites %+v, want suite 100 recorded", st.Suites)
	}
	if !changed || !ok {
		t.Fatalf("record after writing a suite for another commit = changed %t, ok %t; want true, true", changed, ok)
	}
}

func TestHeadEvidenceAcceptsRefusalFromOverflowedRecord(t *testing.T) {
	t.Parallel()
	h := newHeadBatchRig(t)
	h.seed(1200, nil)
	if _, ok := h.recordSuites(headBatchSuite(100, headSHA, strings.Repeat("x", 2048))); !ok {
		t.Fatal("could not record the initial overflow")
	}
	st, revision := h.stored(headSHA)
	if !st.Overflowed {
		t.Fatal("the initial oversized suite did not mark the record overflowed")
	}

	changed, ok := h.recordSuites(headBatchSuite(101, headSHA, "success"))
	if changed || !ok {
		t.Fatalf("record after a permanent size refusal = changed %t, ok %t; want false, true", changed, ok)
	}
	if _, after := h.stored(headSHA); after != revision {
		t.Fatalf("size refusal rewrote the record at revision %d, want %d", after, revision)
	}
}

func TestHeadEvidenceBatchUsesOneWriteAfterCheckRuns(t *testing.T) {
	t.Parallel()
	h := newHeadBatchRig(t)
	answer := headAnswer{runs: []github.CheckRun{{
		ID: new(int64(17)), Name: new("build"), HeadSHA: new(headSHA),
		Status: new("completed"), Conclusion: new("success"),
	}}}
	for i := range 12 {
		answer.suites = append(answer.suites, headBatchSuite(int64(100+i), headSHA, "success"))
	}
	for i := range 3 {
		answer.statuses = append(answer.statuses, headBatchStatus(fmt.Sprintf("ci/%d", i), "success"))
	}
	changed, ok := h.r.record(t.Context(), h.writer, h.head, answer)
	if !changed || !ok {
		t.Fatalf("record = changed %v, ok %v; want the head recorded", changed, ok)
	}
	st, _ := h.stored(headSHA)
	if len(st.Checks) != 1 || len(st.Suites) != 12 || len(st.Statuses) != 3 {
		t.Fatalf("record holds %d checks, %d suites, %d statuses; want 1, 12, 3", len(st.Checks), len(st.Suites), len(st.Statuses))
	}
	if h.calls.reads != 2 || h.calls.writes != 2 {
		t.Fatalf("record made %d storage reads and %d writes; want two each: runs and suites, then the statuses", h.calls.reads, h.calls.writes)
	}
	if first := h.calls.states[0]; len(first.Checks) != 1 || len(first.Suites) != 12 || len(first.Statuses) != 0 {
		t.Fatalf("first write holds %d checks, %d suites, %d statuses; want the runs with their suites", len(first.Checks), len(first.Suites), len(first.Statuses))
	}
	if changed, ok := h.r.record(t.Context(), h.writer, h.head, answer); changed || !ok {
		t.Fatalf("unchanged answer = changed %v, ok %v; want no change", changed, ok)
	}
	if h.calls.writes != 2 {
		t.Fatalf("unchanged answer made %d total writes; want the original two alone", h.calls.writes)
	}
}

func TestHeadEvidenceBatchDoesNotRetryItemsAfterStorageFailure(t *testing.T) {
	t.Parallel()
	for _, stage := range []struct {
		name string
		call int
	}{
		{"runs and suites", 1},
		{"status evidence", 2},
	} {
		t.Run(stage.name, func(t *testing.T) {
			t.Parallel()
			h := newHeadBatchRig(t)
			h.calls.before = func(call int) error {
				if call == stage.call {
					return nats.ErrPermissionViolation
				}
				return nil
			}
			changed, ok := h.r.record(t.Context(), h.writer, h.head, headAnswer{
				suites:   []github.CheckSuite{headBatchSuite(100, headSHA, "success"), headBatchSuite(101, headSHA, "success")},
				statuses: []github.RepoStatus{headBatchStatus("ci/build", "success")},
			})
			if changed != (stage.call == 2) || ok || h.calls.writes != stage.call {
				t.Fatalf("failed %s = changed %v, ok %v, %d writes; want changed %v, not ok, %d attempts without item fallback", stage.name, changed, ok, h.calls.writes, stage.call == 2, stage.call)
			}
			if stage.call == 1 {
				if _, err := h.kv.GetFromLeader(t.Context(), cirecord.Key(h.head.owner, h.head.repo, h.head.number, headSHA)); !errors.Is(err, nats.ErrKeyNotFound) {
					t.Fatalf("failed runs left a record: %v; want key not found", err)
				}
				return
			}
			if st, _ := h.stored(headSHA); len(st.Suites) != 2 || len(st.Statuses) != 0 {
				t.Fatalf("failed evidence left suites %+v, statuses %+v; want both suites and no status", st.Suites, st.Statuses)
			}
		})
	}
}

func TestAListingPastTheBoundEndsTheRecordAndCountsAsWritten(t *testing.T) {
	t.Parallel()
	large, small := headBatchSuite(100, headSHA, strings.Repeat("x", 2048)), headBatchSuite(101, headSHA, "success")
	for _, tc := range []struct {
		name   string
		room   int
		suites []github.CheckSuite
	}{
		{"its first suite is too large", 1200, []github.CheckSuite{large, small}},
		{"its last suite is too large", 1200, []github.CheckSuite{small, large}},
		{"each suite fits alone", 1800, []github.CheckSuite{headBatchSuite(100, headSHA, strings.Repeat("x", 1000)), headBatchSuite(101, headSHA, strings.Repeat("x", 1000))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHeadBatchRig(t)
			h.seed(tc.room, nil)
			answer := headAnswer{
				runs:     []github.CheckRun{{ID: new(int64(17)), Name: new("build"), HeadSHA: new(headSHA), Status: new("completed"), Conclusion: new("success")}},
				suites:   tc.suites,
				statuses: []github.RepoStatus{headBatchStatus("ci/build", "success")},
			}
			changed, ok := h.r.record(t.Context(), h.writer, h.head, answer)
			st, revision := h.stored(headSHA)
			if changed || !ok || !st.Overflowed || st.RunsWhole || st.VerifiedRev != 0 || cirecordtest.SettlementReady(st) {
				t.Fatalf("a listing past the bound = changed %t, ok %t, overflowed %t, whole %t, verified at %d, ready to settle %t; want it taken as written on an overflowed record that settles nothing",
					changed, ok, st.Overflowed, st.RunsWhole, st.VerifiedRev, cirecordtest.SettlementReady(st))
			}
			if len(st.Checks) != 1 || st.Checks["seed"].CheckRunID != 1 || len(st.Suites) != 0 || len(st.Statuses) != 0 {
				t.Fatalf("the overflowed record holds %d checks, suites %+v and statuses %+v, want the check it had alone", len(st.Checks), st.Suites, st.Statuses)
			}

			answer.suites = []github.CheckSuite{small}
			changed, ok = h.r.record(t.Context(), h.writer, h.head, answer)
			if _, later := h.stored(headSHA); changed || !ok || later != revision {
				t.Fatalf("a listing that would fit the overflowed record = changed %t, ok %t, revision %d after %d; want it taken as written, with the record as it was", changed, ok, later, revision)
			}
		})
	}
}

func TestHeadEvidenceBatchAtBoundRestoresStatusesAfterSuiteDropsThem(t *testing.T) {
	t.Parallel()
	h := newHeadBatchRig(t)
	old := cirecord.Status{Context: "ci/large", State: "success", Description: strings.Repeat("x", 2000), CreatedAt: headBatchTime.Format(time.RFC3339)}
	h.seed(100, map[string]cirecord.Status{old.Context: old})
	large := headBatchStatus(old.Context, "success")
	large.Description = new(old.Description)
	changed, ok := h.r.record(t.Context(), h.writer, h.head, headAnswer{
		suites:   []github.CheckSuite{headBatchSuite(100, headSHA, "success")},
		statuses: []github.RepoStatus{large, headBatchStatus("ci/small", "success")},
	})
	if !changed || !ok {
		t.Fatalf("at-bound answer = changed %v, ok %v", changed, ok)
	}
	st, _ := h.stored(headSHA)
	if st.Overflowed || len(st.Suites) != 1 || len(st.Statuses) != 1 || st.Statuses["ci/small"].State != "success" {
		t.Fatalf("at-bound answer holds overflowed %v, %d suites, statuses %+v; want suite and fitting status restored, no overflow", st.Overflowed, len(st.Suites), st.Statuses)
	}
}

func TestHeadEvidenceBatchCombinedStatusSizeKeepsFittingItemsWithoutOverflow(t *testing.T) {
	t.Parallel()
	h := newHeadBatchRig(t)
	h.seed(2800, nil)
	first := headBatchStatus("ci/first", "failure")
	first.Description = new(strings.Repeat("x", 1500))
	second := headBatchStatus("ci/second", "failure")
	second.Description = new(strings.Repeat("x", 1500))
	changed, ok := h.r.record(t.Context(), h.writer, h.head, headAnswer{
		suites:   []github.CheckSuite{headBatchSuite(100, headSHA, "success")},
		statuses: []github.RepoStatus{first, second, headBatchStatus("ci/small", "success")},
	})
	if !changed || !ok {
		t.Fatalf("combined status size fallback = changed %v, ok %v", changed, ok)
	}
	st, _ := h.stored(headSHA)
	if st.Overflowed || len(st.Suites) != 1 || len(st.Statuses) != 2 || st.Statuses["ci/first"].State != "failure" || st.Statuses["ci/small"].State != "success" {
		t.Fatalf("combined status size fallback holds overflowed %v, %d suites, statuses %+v; want the first and small statuses, no overflow", st.Overflowed, len(st.Suites), st.Statuses)
	}
}

func TestHeadEvidenceBatchRefusedStatusPreservesPeersInBothOrders(t *testing.T) {
	t.Parallel()
	for _, first := range []bool{true, false} {
		t.Run(fmt.Sprint(first), func(t *testing.T) {
			t.Parallel()
			h := newHeadBatchRig(t)
			h.seed(1200, nil)
			large := headBatchStatus("ci/large", "failure")
			large.Description = new(strings.Repeat("x", 2000))
			small := headBatchStatus("ci/small", "success")
			statuses := []github.RepoStatus{large, small}
			if !first {
				statuses[0], statuses[1] = statuses[1], statuses[0]
			}
			changed, ok := h.r.record(t.Context(), h.writer, h.head, headAnswer{
				suites:   []github.CheckSuite{headBatchSuite(100, headSHA, "success")},
				statuses: statuses,
			})
			if !changed || !ok {
				t.Fatalf("refused status = changed %v, ok %v", changed, ok)
			}
			st, _ := h.stored(headSHA)
			if st.Overflowed || len(st.Suites) != 1 || len(st.Statuses) != 1 || st.Statuses["ci/small"].State != "success" {
				t.Fatalf("refused status displaced peers: overflowed %v, suites %+v, statuses %+v", st.Overflowed, st.Suites, st.Statuses)
			}
		})
	}
}

func TestHeadEvidenceBatchKeepsAnotherCommitSuiteOnItsOwnRecord(t *testing.T) {
	t.Parallel()
	for _, seeded := range []bool{true, false} {
		t.Run(fmt.Sprintf("other record exists %t", seeded), func(t *testing.T) {
			t.Parallel()
			h := newHeadBatchRig(t)
			const otherSHA = "0123456789abcdef0123456789abcdef01234567"
			if seeded {
				partial, err := json.Marshal(cirecord.State{
					Owner: h.head.owner, Repo: h.head.repo, Number: h.head.number, SHA: otherSHA, Generation: 1, Schema: 1,
					Checks: map[string]cirecord.Check{"test": {Name: "test", CheckRunID: 17, SuiteID: "101", Status: "completed", Conclusion: "success"}},
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := h.kv.Put(cirecord.Key(h.head.owner, h.head.repo, h.head.number, otherSHA), partial); err != nil {
					t.Fatal(err)
				}
			}
			changed, ok := h.r.record(t.Context(), h.writer, h.head, headAnswer{
				suites:   []github.CheckSuite{headBatchSuite(100, headSHA, "success"), headBatchSuite(101, otherSHA, "success"), headBatchSuite(102, headSHA, "failure")},
				statuses: []github.RepoStatus{headBatchStatus("ci/build", "success")},
			})
			if !changed || !ok {
				t.Fatalf("mixed-commit answer = changed %v, ok %v; want both commits recorded", changed, ok)
			}
			st, _ := h.stored(headSHA)
			other, _ := h.stored(otherSHA)
			if len(st.Suites) != 2 || st.Suites["100"].ID != "100" || st.Suites["102"].ID != "102" || len(st.Statuses) != 1 || len(other.Suites) != 1 || other.Suites["101"].ID != "101" || len(other.Statuses) != 0 {
				t.Fatalf("asked record suites %+v, statuses %+v; other record suites %+v, statuses %+v", st.Suites, st.Statuses, other.Suites, other.Statuses)
			}
			if seeded {
				if other.RunsWhole || len(other.Checks) != 1 || other.Checks["test"].CheckRunID != 17 || len(other.Runs) != 0 {
					t.Fatalf("other record whole %v, checks %+v, runs %+v; want its incomplete run list as it was, with run 17 alone", other.RunsWhole, other.Checks, other.Runs)
				}
			} else if !other.RunsWhole || len(other.Checks) != 0 || len(other.Runs) != 0 {
				t.Fatalf("new other record whole %v, checks %+v, runs %+v; want a whole record with no runs", other.RunsWhole, other.Checks, other.Runs)
			}
		})
	}
}

func TestAListedRunCountNeverReplacesTheRecordedOneOfTheSameCompletion(t *testing.T) {
	t.Parallel()
	h := newHeadBatchRig(t)
	const otherSHA = "0123456789abcdef0123456789abcdef01234567"
	other := h.head
	other.sha = otherSHA
	listed := func(count int64) []github.CheckSuite {
		suite := headBatchSuite(101, otherSHA, "failure")
		suite.LatestCheckRunsCount = new(count)
		return []github.CheckSuite{suite}
	}
	runs := []github.CheckRun{{
		ID: new(int64(17)), Name: new("test"), HeadSHA: new(otherSHA), App: listed(2)[0].App,
		CheckSuite: &github.CheckSuite{ID: new(int64(101))}, Status: new("completed"), Conclusion: new("success"),
	}}
	empty := headBatchSuite(102, otherSHA, "success")
	empty.LatestCheckRunsCount = new(int64(0))
	for _, write := range []struct {
		name string
		do   func() bool
	}{
		{"the commit's own listing, with the count of 2", func() bool {
			_, ok := h.r.record(t.Context(), h.writer, other, headAnswer{runs: runs, suites: listed(2)})
			return ok
		}},
		{"the commit's own listing again", func() bool {
			_, ok := h.r.record(t.Context(), h.writer, other, headAnswer{runs: runs, suites: listed(1)})
			return ok
		}},
		{"a listing of another commit", func() bool {
			_, ok := h.r.record(t.Context(), h.writer, h.head, headAnswer{suites: listed(1)})
			return ok
		}},
		{"the commit's own listing, after one that storage refused for its size", func() bool {
			answer := headAnswer{runs: runs, suites: append(listed(1), empty)}
			h.calls.before = func(int) error { return envoybustest.ErrTooLarge }
			_, landed := h.r.record(t.Context(), h.writer, other, answer)
			h.calls.before = nil
			if landed {
				t.Error("the listing that storage refused was taken as recorded")
			}
			unchanged, _ := h.stored(otherSHA)
			if suite, held := unchanged.Suites["102"]; held {
				t.Errorf("the refused listing left suite %+v, want none of its suites", suite)
			}
			if count := unchanged.Suites["101"].LatestRuns; count != 2 {
				t.Errorf("the refused listing left a count of %d, want the recorded 2", count)
			}
			_, ok := h.r.record(t.Context(), h.writer, other, answer)
			if st, _ := h.stored(otherSHA); st.Suites["102"].ID != "102" {
				t.Errorf("the listing after the refused one left suites %+v, want suite 102 among them", st.Suites)
			}
			return ok
		}},
	} {
		if !write.do() {
			t.Fatalf("%s: not recorded", write.name)
		}
		if st, _ := h.stored(otherSHA); st.Suites["101"].LatestRuns != 2 || cirecordtest.SettlementReady(st) {
			t.Fatalf("%s: suite %+v, ready %v; want the count of 2 kept and the commit held for its second run", write.name, st.Suites["101"], cirecordtest.SettlementReady(st))
		}
	}
	fewer, mapped := githubCheckSuiteObservation(&listed(1)[0], h.head.owner, h.head.repo, h.head.number)
	if !mapped {
		t.Fatal("the listed suite maps to no observation")
	}
	if _, err := h.listener.RecordSuite(t.Context(), fewer); err != nil {
		t.Fatal(err)
	}
	if st, _ := h.stored(otherSHA); st.Suites["101"].LatestRuns != 1 || !cirecordtest.SettlementReady(st) {
		t.Fatalf("suite %+v, ready %v; want a webhook to correct the count at the same time", st.Suites["101"], cirecordtest.SettlementReady(st))
	}
	later := listed(3)
	later[0].UpdatedAt = &github.Timestamp{Time: headBatchTime.Add(time.Minute)}
	if _, ok := h.r.record(t.Context(), h.writer, h.head, headAnswer{suites: later}); !ok {
		t.Fatal("the later completion was not recorded")
	}
	if st, _ := h.stored(otherSHA); st.Suites["101"].LatestRuns != 3 || cirecordtest.SettlementReady(st) {
		t.Fatalf("suite %+v, ready %v; want the count of a later completion, and the commit held for its runs", st.Suites["101"], cirecordtest.SettlementReady(st))
	}
}

func TestHeadEvidenceBatchInvalidStatusesDoNotRejectValidPeers(t *testing.T) {
	t.Parallel()
	h := newHeadBatchRig(t)
	answer := headAnswer{
		suites:   []github.CheckSuite{headBatchSuite(100, headSHA, "success")},
		statuses: []github.RepoStatus{headBatchStatus("", "success"), headBatchStatus("ci/pending", "pending"), headBatchStatus("ci/build", "failure")},
	}
	baseline := newHeadBatchRig(t)
	empty := answer
	empty.suites, empty.statuses = nil, nil
	if changed, ok := baseline.r.record(t.Context(), baseline.writer, baseline.head, empty); changed || !ok {
		t.Fatalf("empty evidence baseline = changed %v, ok %v; want no change and ok", changed, ok)
	}
	changed, ok := h.r.record(t.Context(), h.writer, h.head, answer)
	if !changed || !ok {
		t.Fatalf("answer with invalid statuses = changed %v, ok %v; want valid peers recorded", changed, ok)
	}
	st, _ := h.stored(headSHA)
	if len(st.Suites) != 1 || len(st.Statuses) != 1 || st.Statuses["ci/build"].State != "failure" {
		t.Fatalf("answer holds suites %+v, statuses %+v; want valid suite and final status alone", st.Suites, st.Statuses)
	}
	if reads, writes := h.calls.reads-baseline.calls.reads, h.calls.writes-baseline.calls.writes; reads != 1 || writes != 2 {
		t.Fatalf("valid peers took %d extra reads and %d extra writes; want the suite with the check runs and one write of statuses", reads, writes)
	}
}

func TestHeadEvidenceBatchWithNoValidItemsCallsNoStorage(t *testing.T) {
	t.Parallel()
	h := newHeadBatchRig(t)
	baseline := newHeadBatchRig(t)
	for _, answer := range []headAnswer{
		{},
		{statuses: []github.RepoStatus{headBatchStatus("", "success"), headBatchStatus("ci/pending", "pending")}},
		{suites: []github.CheckSuite{{ID: new(int64(100)), HeadSHA: new(headSHA), Status: new("in_progress")}}},
	} {
		empty := answer
		empty.suites, empty.statuses = nil, nil
		if changed, ok := baseline.r.record(t.Context(), baseline.writer, baseline.head, empty); changed || !ok {
			t.Fatalf("empty evidence baseline = changed %v, ok %v; want no change and ok", changed, ok)
		}
		if changed, ok := h.r.record(t.Context(), h.writer, h.head, answer); changed || !ok {
			t.Fatalf("no valid items = changed %v, ok %v", changed, ok)
		}
		if reads, writes := h.calls.reads-baseline.calls.reads, h.calls.writes-baseline.calls.writes; reads != 0 || writes != 0 {
			t.Fatalf("no valid items made %d extra reads and %d extra writes; want none", reads, writes)
		}
	}
}

func TestHeadEvidenceBatchReappliesAfterWebhookWinsCompareAndSwap(t *testing.T) {
	t.Parallel()
	for _, stage := range []struct {
		name string
		call int
	}{
		{"runs and suites", 1},
		{"status evidence", 2},
	} {
		t.Run(stage.name, func(t *testing.T) {
			t.Parallel()
			h := newHeadBatchRig(t)
			h.seed(5000, nil)
			var webhookErr error
			h.calls.before = func(call int) error {
				if call != stage.call {
					return nil
				}
				_, webhookErr = h.listener.RecordSuite(t.Context(), contracts.CIObservation{
					Owner: h.head.owner, Repo: h.head.repo, Number: h.head.number, SHA: headSHA,
					SuiteID: "100", AppID: contracts.GithubActionsAppID, Status: "in_progress", ObservedAt: headBatchTime.Add(time.Minute).Format(time.RFC3339),
					Repository: contracts.RepositoryIDs{ID: "42", NodeID: "repository-node"},
				})
				return webhookErr
			}
			changed, ok := h.r.record(t.Context(), h.writer, h.head, headAnswer{
				suites:   []github.CheckSuite{headBatchSuite(100, headSHA, "success"), headBatchSuite(101, headSHA, "success")},
				statuses: []github.RepoStatus{headBatchStatus("ci/build", "success")},
			})
			if webhookErr != nil || !changed || !ok {
				t.Fatalf("racing answer = changed %v, ok %v, webhook %v", changed, ok, webhookErr)
			}
			st, _ := h.stored(headSHA)
			if st.Suites["100"].Status != "in_progress" || st.Suites["101"].Status != "completed" || len(st.Statuses) != 1 || !st.Webhook || st.WebhookAt == 0 || st.RepositoryID != "42" || st.RepositoryNodeID != "repository-node" {
				t.Fatalf("read displaced webhook or lost peers: suites %+v, statuses %+v, webhook %v at %d, repository %s/%s", st.Suites, st.Statuses, st.Webhook, st.WebhookAt, st.RepositoryID, st.RepositoryNodeID)
			}
			if h.calls.writes != 3 {
				t.Fatalf("the %s race made %d writes; want the two batches and one compare-and-swap retry", stage.name, h.calls.writes)
			}
			before, revision := h.stored(headSHA)
			if changed, ok := h.r.record(t.Context(), h.writer, h.head, headAnswer{suites: []github.CheckSuite{headBatchSuite(100, headSHA, "success")}}); changed || !ok {
				t.Fatalf("stale suite alone = changed %v, ok %v; want no change", changed, ok)
			}
			after, next := h.stored(headSHA)
			if next != revision || !reflect.DeepEqual(before, after) {
				t.Fatal("a stale suite rewrote evidence after the webhook won")
			}
		})
	}
}

func TestAVerifyRequestWaitsWhileStorageFailsAWriteOfTheHead(t *testing.T) {
	t.Parallel()
	type write struct {
		name   string
		fails  func(call int) bool
		writes int
		holds  func(cirecord.State) bool
	}
	runs := write{"the check runs", func(call int) bool { return call == 1 }, 0, func(st cirecord.State) bool { return st.Checks["late"].CheckRunID == 2 }}
	status := write{"the commit status", func(call int) bool { return call > 1 }, 2, func(st cirecord.State) bool { return len(st.Statuses) == 1 }}
	for _, tc := range []struct {
		write
		failure error
	}{
		{runs, envoybustest.ErrTooLarge}, {runs, nats.ErrPermissionViolation},
		{status, envoybustest.ErrTooLarge}, {status, nats.ErrPermissionViolation},
	} {
		t.Run(tc.name+", "+tc.failure.Error(), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			advance := h.clockAt(h.ciClock.Now())
			h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
			h.listHead()
			calls := &headBatchStorage{before: func(call int) error {
				if tc.fails(call) {
					return tc.failure
				}
				return nil
			}}
			requests := cirecord.NewVerifyWatch(logging.New("failing writer"))
			t.Cleanup(func() { requests.End(h.natsGiveUp) })
			h.reconciler.Open = func() (Writer, error) {
				return cirecord.OpenWriter(h.bus.Connection(), h.bus.JS(), logging.New("failing writer"), requests,
					cirecord.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clocktest.WithNow(clock.Real(), h.ciClock.Now))),
					bucketWrappedBy(t, func(kv envoybustest.KeyValue) envoybustest.KeyValue {
						return envoybustest.NewKeyValue(headBatchLegacy{kv.Legacy(), calls}, headBatchWatch{kv.WatchHandle(), calls}, kv.Streams())
					}))
			}
			h.putRecordAt(gitHubOwner, gitHubName, fakePull{number: 7, sha: headSHA}, h.completedRecord())
			h.github.setCheckRuns(gitHubRepository, headSHA,
				checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"),
				checkRun(2, "late", "completed", "success", otherApp, "2026-11-05T03:02:00Z"))
			h.github.setStatuses(gitHubRepository, headSHA, object{"id": 1, "context": "ci/external", "state": "success", "created_at": "2026-11-05T03:01:30Z"})
			asked := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: "7", SHA: headSHA}
			h.requestVerify(asked)

			h.verifyPass()

			if state, _, ok := h.record(); !ok || state.Overflowed || tc.holds(state) || state.VerifiedRev != 0 || tc.writes != 0 && calls.writes != tc.writes {
				t.Fatalf("after %d writes the record holds %s of the read: %t, overflowed %t, verified at %d (held %t); want them missing, unverified",
					calls.writes, tc.name, tc.holds(state), state.Overflowed, state.VerifiedRev, ok)
			}
			if listed := h.listing(); !listed.holdsHead(asked) {
				t.Fatalf("the requests after a write that storage failed are %+v, want the head's kept", listed.Requests)
			}
			calls.before = nil
			advance(verifyRetryMax)
			h.verifyPass()
			if state, _, ok := h.record(); !ok || !tc.holds(state) || state.VerifiedRev == 0 {
				t.Fatalf("once storage works the record holds %s of the read: %t, verified at %d (held %t); want them there, verified", tc.name, tc.holds(state), state.VerifiedRev, ok)
			}
			h.requireNoVerifyRequest(asked, "after the retry landed")
		})
	}
}
