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

func (h *headBatchRig) seed(room int, statuses map[string]cirecord.Status) {
	h.t.Helper()
	st := cirecord.State{
		Owner: h.head.owner, Repo: h.head.repo, Number: h.head.number, SHA: h.head.sha,
		Checks:   map[string]cirecord.Check{"seed": {Name: "seed", CheckRunID: 1, Status: "completed", Conclusion: "success"}},
		Statuses: statuses, Generation: 1, Schema: 1, RunsWhole: true,
	}
	data, err := json.Marshal(st)
	if err != nil {
		h.t.Fatal(err)
	}
	seed := st.Checks["seed"]
	seed.URL = strings.Repeat("x", headBatchRecordBound-room-len(data))
	st.Checks["seed"] = seed
	data, err = json.Marshal(st)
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

func headBatchStatus(name, state string) github.RepoStatus {
	return github.RepoStatus{Context: new(name), State: new(state), CreatedAt: &github.Timestamp{Time: headBatchTime}}
}

func TestHeadEvidenceReportsChangeOnAnotherCommit(t *testing.T) {
	t.Parallel()
	h := newHeadBatchRig(t)
	const otherSHA = "0123456789abcdef0123456789abcdef01234567"
	changed, ok := h.r.recordEvidence(t.Context(), h.writer, h.head, headAnswer{
		suites: []github.CheckSuite{headBatchSuite(100, otherSHA, "success")},
	})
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
	if _, ok := h.r.recordEvidence(t.Context(), h.writer, h.head, headAnswer{
		suites: []github.CheckSuite{headBatchSuite(100, headSHA, strings.Repeat("x", 2048))},
	}); !ok {
		t.Fatal("could not record the initial overflow")
	}
	st, revision := h.stored(headSHA)
	if !st.Overflowed {
		t.Fatal("the initial oversized suite did not mark the record overflowed")
	}

	changed, ok := h.r.recordEvidence(t.Context(), h.writer, h.head, headAnswer{
		suites: []github.CheckSuite{headBatchSuite(101, headSHA, "success")},
	})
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
		t.Fatalf("record made %d storage reads and %d writes; want two each: runs, then one suite/status group", h.calls.reads, h.calls.writes)
	}
	if first := h.calls.states[0]; len(first.Checks) != 1 || len(first.Suites) != 0 || len(first.Statuses) != 0 {
		t.Fatalf("first write holds %d checks, %d suites, %d statuses; want check runs alone", len(first.Checks), len(first.Suites), len(first.Statuses))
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
	h := newHeadBatchRig(t)
	h.calls.before = func(call int) error {
		if call == 1 {
			return nats.ErrPermissionViolation
		}
		return nil
	}
	changed, ok := h.r.record(t.Context(), h.writer, h.head, headAnswer{
		suites:   []github.CheckSuite{headBatchSuite(100, headSHA, "success"), headBatchSuite(101, headSHA, "success")},
		statuses: []github.RepoStatus{headBatchStatus("ci/build", "success")},
	})
	if changed || ok || h.calls.writes != 1 {
		t.Fatalf("failed group = changed %v, ok %v, %d writes; want no change, not ok, one attempt without item fallback", changed, ok, h.calls.writes)
	}
	if _, err := h.kv.GetFromLeader(t.Context(), cirecord.Key(h.head.owner, h.head.repo, h.head.number, headSHA)); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("failed group left a record: %v; want key not found", err)
	}
}

func TestHeadEvidenceBatchSizeFallbackPreservesItemOrdering(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"large first", "large last"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			h := newHeadBatchRig(t)
			h.seed(1200, nil)
			large := headBatchSuite(100, headSHA, strings.Repeat("x", 2048))
			small := headBatchSuite(101, headSHA, "success")
			suites := []github.CheckSuite{large, small}
			if order == "large last" {
				suites[0], suites[1] = suites[1], suites[0]
			}
			statuses := []github.RepoStatus{headBatchStatus("ci/build", "success")}
			changed, ok := h.r.record(t.Context(), h.writer, h.head, headAnswer{suites: suites, statuses: statuses})
			if !changed || !ok {
				t.Fatalf("size fallback = changed %v, ok %v; want fitting peers recorded", changed, ok)
			}
			st, _ := h.stored(headSHA)
			if !st.Overflowed || len(st.Suites) != 1 || st.Suites["101"].Conclusion != "success" || len(st.Statuses) != 1 {
				t.Fatalf("size fallback holds overflowed %v, suites %+v, statuses %+v; want the small suite and status, with only the large suite refused", st.Overflowed, st.Suites, st.Statuses)
			}
		})
	}
}

func TestHeadEvidenceBatchCombinedSizeFallsBackWithoutLosingFittingPeers(t *testing.T) {
	t.Parallel()
	h := newHeadBatchRig(t)
	h.seed(1800, nil)
	answer := headAnswer{statuses: []github.RepoStatus{headBatchStatus("ci/small", "success")}}
	for i := range 2 {
		answer.suites = append(answer.suites, headBatchSuite(int64(100+i), headSHA, strings.Repeat("x", 1000)))
	}
	changed, ok := h.r.record(t.Context(), h.writer, h.head, answer)
	if !changed || !ok {
		t.Fatalf("size fallback = changed %v, ok %v; want fitting items recorded", changed, ok)
	}
	st, _ := h.stored(headSHA)
	if !st.Overflowed || len(st.Suites) != 1 || st.Suites["100"].ID != "100" || len(st.Statuses) != 1 {
		t.Fatalf("combined size fallback holds overflowed %v, suites %v, statuses %v; want first suite, small status, and the individually refused second suite's overflow mark", st.Overflowed, len(st.Suites), len(st.Statuses))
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
	h := newHeadBatchRig(t)
	const otherSHA = "0123456789abcdef0123456789abcdef01234567"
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
	if reads, writes := h.calls.reads-baseline.calls.reads, h.calls.writes-baseline.calls.writes; reads != 1 || writes != 1 {
		t.Fatalf("valid peers took %d extra reads and %d extra writes; want one group", reads, writes)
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
	h := newHeadBatchRig(t)
	h.seed(5000, nil)
	var webhookErr error
	h.calls.before = func(call int) error {
		if call != 1 {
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
	before, revision := h.stored(headSHA)
	if changed, ok := h.r.record(t.Context(), h.writer, h.head, headAnswer{suites: []github.CheckSuite{headBatchSuite(100, headSHA, "success")}}); changed || !ok {
		t.Fatalf("stale suite alone = changed %v, ok %v; want no change", changed, ok)
	}
	after, next := h.stored(headSHA)
	if next != revision || !reflect.DeepEqual(before, after) {
		t.Fatal("a stale suite rewrote evidence after the webhook won")
	}
}
