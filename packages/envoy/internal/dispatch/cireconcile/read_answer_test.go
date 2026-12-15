package cireconcile

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cievidence/kvask"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The heads of cybermonklabs/legion whose GitHub answers testdata/github holds (its capture.txt): a
// merged head, merged on 2026-11-07, thirty days before its capture; a closed head, which GitHub's
// list of the commit's pull requests names none of, with a pending commit status; and a head closed
// unmerged, which GitHub's list names none of either.
const (
	capturedOwner        = "cybermonklabs"
	capturedName         = "legion"
	capturedRepository   = capturedOwner + "/" + capturedName
	capturedRepositoryID = 1137
	mergedHead           = "cbbfe0f20fa9e310a8ee618ef1f4974968509cd8"
	mergedNumber         = 2934
	unnamedHead          = "72bdb00e47895aee76f61839a701b33db54be9a6"
	closedHead           = "1b5bc6b5fdb1dd12b23f7434a24e75600841ff53"
	closedNumber         = 8612
)

// oldHeadReadAt is when a test reads the merged head as a head thirty days old: a day past its
// capture (capture.txt), every run of it completed more than thirty days before.
var oldHeadReadAt = time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)

// answeredMessage is the line each answer of a read request of the contract logs.
const answeredMessage = "ci read answered"

// capturedHead is the head sha of cybermonklabs/legion as the contract names it.
func capturedHead(sha string) cievidence.Head {
	return cievidence.Head{Owner: capturedOwner, Repo: capturedName, SHA: sha}
}

// capturedObjects is every object of one list GitHub answered for sha on capture
// (testdata/github/<sha>/<list>.json, every page slurped into one array): each page's objects under
// key, or the page itself where key is "", a list GitHub answers as a bare array. Numbers stay as
// GitHub wrote them. A list the capture holds no file of is nil.
func capturedObjects(t *testing.T, sha, list, key string) []object {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "github", sha, list+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the captured %s of %s: %v", list, sha, err)
	}
	decode := func(raw []byte, into any) {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(into); err != nil {
			t.Fatalf("decode the captured %s of %s: %v", list, sha, err)
		}
	}
	var pages []json.RawMessage
	decode(data, &pages)
	objects := []object{}
	for _, page := range pages {
		if key != "" {
			var wrapped map[string]json.RawMessage
			decode(page, &wrapped)
			page = wrapped[key]
		}
		var items []object
		decode(page, &items)
		objects = append(objects, items...)
	}
	return objects
}

// serveCaptured makes the fake GitHub answer the head sha of cybermonklabs/legion as GitHub
// answered it on capture: each list testdata/github holds for it, and an empty list for each it
// holds none of. The App is installed on the repository.
func (h *harness) serveCaptured(sha string) {
	h.t.Helper()
	h.github.setRepository(capturedRepository, capturedRepository, capturedRepositoryID)
	h.github.setCheckRuns(capturedRepository, sha, capturedObjects(h.t, sha, "check-runs", "check_runs")...)
	h.github.setCheckSuites(capturedRepository, sha, capturedObjects(h.t, sha, "check-suites", "check_suites")...)
	h.github.setStatuses(capturedRepository, sha, capturedObjects(h.t, sha, "statuses", "")...)
	h.github.setWorkflowRuns(capturedRepository, sha, capturedObjects(h.t, sha, "actions-runs", "workflow_runs")...)
	h.github.setPulls(capturedRepository, sha, capturedObjects(h.t, sha, "pulls", "")...)
}

// grant grants the App's installation checks, contents, metadata and pull requests, and each of
// permissions besides, at read: "statuses" has a read take each head's statuses list, and
// "actions" each head's workflow runs, which a read takes only where its token holds them.
func (h *harness) grant(permissions ...string) {
	granted := map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"}
	for _, permission := range permissions {
		granted[permission] = "read"
	}
	h.github.setGrant(granted)
}

// evidenceBucket is the evidence bucket as D16 reviews it, for a test: history one, on one copy
// in memory.
func evidenceBucket() jetstream.KeyValueConfig {
	return jetstream.KeyValueConfig{Bucket: cievidence.EvidenceBucketName, History: 1, Storage: jetstream.MemoryStorage}
}

// newEvidenceHarness is newHarness with the CI evidence store: the test makes the evidence bucket
// with bucket's settings, as no serving process makes it, and the listener's store and every writer
// the Reconciler binds open it (harness.evidence).
func newEvidenceHarness(t *testing.T, bucket jetstream.KeyValueConfig) *harness {
	t.Helper()
	h := newHarnessBeforeTheListener(t, verdictAppID)
	if _, err := h.jetStream().CreateKeyValue(h.giveUp, bucket); err != nil {
		t.Fatalf("make the evidence bucket: %v", err)
	}
	evidence, err := bus.OpenKeyValue(h.giveUp, h.bus.Conn, h.bus.JS(), cievidence.EvidenceBucketName)
	if err != nil {
		t.Fatalf("open the evidence bucket: %v", err)
	}
	h.evidence = evidence
	h.startListener()
	return h
}

// jetStream is a JetStream handle of the harness's connection.
func (h *harness) jetStream() jetstream.JetStream {
	h.t.Helper()
	js, err := jetstream.New(h.bus.Conn)
	if err != nil {
		h.t.Fatalf("jetstream: %v", err)
	}
	return js
}

// askRead writes the contract's read request of head into the CI bucket, as the fold or
// Dispatch's backfill of old heads writes it (kvask.Ask), and fails where one waits already.
func (h *harness) askRead(head cievidence.Head) {
	h.t.Helper()
	kv, err := h.jetStream().KeyValue(h.giveUp, cievidence.BucketName)
	if err != nil {
		h.t.Fatalf("open the CI bucket: %v", err)
	}
	put, err := kvask.Ask(h.giveUp, kv, cievidence.ReadRequest{Head: head, Reason: "backfill of a head the reader holds no revision of", AskedAt: h.ciClock.Now()})
	if err != nil || !put {
		h.t.Fatalf("ask a read of %s: put %v, %v", head, put, err)
	}
}

// asked reports whether the CI bucket still holds head's read request of the contract.
func (h *harness) asked(head cievidence.Head) bool {
	h.t.Helper()
	_, err := h.ci.Get(cievidence.AskKey(head))
	return err == nil
}

// answeredLines is each `ci read answered` line the Reconciler logged for head.
func (h *harness) answeredLines(head cievidence.Head) []map[string]any {
	h.t.Helper()
	var found []map[string]any
	for _, line := range h.lines(answeredMessage) {
		if line["repo"] == head.Owner+"/"+head.Repo && line["sha"] == head.SHA {
			found = append(found, line)
		}
	}
	return found
}

// answeredLine is the one `ci read answered` line of head, which the test fails without.
func (h *harness) answeredLine(head cievidence.Head) map[string]any {
	h.t.Helper()
	lines := h.answeredLines(head)
	if len(lines) != 1 {
		h.t.Fatalf("%d %q lines of %s, want one:\n%s", len(lines), answeredMessage, head, h.logs.String())
	}
	return lines[0]
}

// recordSeq is the committed record sequence a `ci read answered` line names, which fails the test
// where the line names none.
func recordSeq(t *testing.T, line map[string]any) uint64 {
	t.Helper()
	seq, ok := line["record_seq"].(float64)
	if !ok || seq <= 0 {
		t.Fatalf("the %q line names no committed record sequence: %v", answeredMessage, line)
	}
	return uint64(seq)
}

// evidenceSource is what a test reads of a head's evidence record: the fields of its source
// series (D3, at head.<owner>.<repository>.<sha>.src.<series> of the evidence bucket) that a read
// answer sets, the workflow event of each suite, and its ledger's counts.
type evidenceSource struct {
	Series      string                `json:"series"`
	Seq         uint64                `json:"seq"`
	LowestSeq   uint64                `json:"lowest_seq"`
	Complete    bool                  `json:"complete"`
	AnswersRead bool                  `json:"answers_read"`
	Unreadable  string                `json:"unreadable"`
	Record      cievidence.Record     `json:"record"`
	Suites      map[string]suiteEvent `json:"suites"`
	Read        *cievidence.ReadPoint `json:"read"`
	Ledger      struct {
		Changes uint64 `json:"changes"`
		Joined  uint64 `json:"joined"`
		Expired uint64 `json:"expired"`
	} `json:"ledger"`
}

// suiteEvent is the workflow event a head's evidence record keeps of a suite.
type suiteEvent struct {
	WorkflowEvent string `json:"workflow_event"`
}

// evidenceOf is head's current source series as the evidence bucket's stream holds it, and false
// where it holds none. The stream holds it framed as internal/cistore writes it
// (evidence_value.go): a format byte, 2, the big-endian lengths of its record compressed with
// deflate, of the text of the revision it keeps and of the sending state it carries, then those
// parts and the text of its current revision's first send; the test reads the record,
// decompressed through a reader bounded at 16 MiB plus one byte, and refuses any byte after its
// stream.
func (h *harness) evidenceOf(head cievidence.Head) (evidenceSource, bool) {
	h.t.Helper()
	stream, err := h.jetStream().Stream(h.giveUp, "KV_"+cievidence.EvidenceBucketName)
	if err != nil {
		h.t.Fatalf("the evidence bucket's stream: %v", err)
	}
	subject := "$KV." + cievidence.EvidenceBucketName + ".head." + cievidence.Segment(head.Owner) + "." +
		cievidence.Segment(head.Repo) + "." + cievidence.Segment(head.SHA) + ".src.>"
	msg, err := stream.GetLastMsgForSubject(h.giveUp, subject)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return evidenceSource{}, false
	}
	if err != nil {
		h.t.Fatalf("read the evidence of %s: %v", head, err)
	}
	const header = 1 + 3*4
	if len(msg.Data) < header || msg.Data[0] != 2 {
		h.t.Fatalf("the evidence of %s is not framed as a source series: % x", head, msg.Data[:min(len(msg.Data), header)])
	}
	parts := uint64(binary.BigEndian.Uint32(msg.Data[1:])) + uint64(binary.BigEndian.Uint32(msg.Data[5:])) + uint64(binary.BigEndian.Uint32(msg.Data[9:]))
	if parts > uint64(len(msg.Data)-header) {
		h.t.Fatalf("the evidence of %s names parts of %d bytes in its %d", head, parts, len(msg.Data)-header)
	}
	compressed := bytes.NewReader(msg.Data[header : header+int(binary.BigEndian.Uint32(msg.Data[1:]))])
	record, err := io.ReadAll(io.LimitReader(flate.NewReader(compressed), cievidence.DecodedRevisionBytes+1))
	if err != nil || len(record) > cievidence.DecodedRevisionBytes || compressed.Len() > 0 {
		h.t.Fatalf("the evidence of %s decompresses to %d bytes with %d after its stream: %v", head, len(record), compressed.Len(), err)
	}
	var source evidenceSource
	if err := json.Unmarshal(record, &source); err != nil {
		h.t.Fatalf("decode the evidence of %s: %v", head, err)
	}
	return source, true
}

// mustEvidenceOf is evidenceOf of a head whose record the bucket must hold.
func (h *harness) mustEvidenceOf(head cievidence.Head) evidenceSource {
	h.t.Helper()
	source, ok := h.evidenceOf(head)
	if !ok {
		h.t.Fatalf("the evidence bucket holds no record of %s", head)
	}
	return source
}

// revisions is the revisions stream with Dispatch's durable on it, and a listener's revision loop
// sending on it, with its logs.
type revisions struct {
	durable jetstream.Consumer
	logs    *syncBuffer
}

// startRevisions makes the revisions stream as the hub declares it and Dispatch's durable on it,
// as no serving process makes either, and starts the revision loop of a listener's store of the
// harness's buckets, sending (cistore.StartRevisionLoop). The loop's store runs on the real clock,
// apart from the summary loop's ciClock, which only a test moves. The test's end stops the loop.
func (h *harness) startRevisions() revisions {
	h.t.Helper()
	js := h.jetStream()
	if _, err := js.CreateStream(h.giveUp, jetstream.StreamConfig{Name: cievidence.RevisionsStream, Subjects: []string{cievidence.RevisionsSubjects},
		Retention: jetstream.InterestPolicy, Discard: jetstream.DiscardNew, Duplicates: 2 * time.Minute, MaxBytes: 8 << 20,
		Storage: jetstream.MemoryStorage}); err != nil {
		h.t.Fatalf("make the revisions stream: %v", err)
	}
	durable, err := js.CreateOrUpdateConsumer(h.giveUp, cievidence.RevisionsStream, jetstream.ConsumerConfig{
		Durable: cievidence.DispatchDurable, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: cievidence.RevisionsSubjects,
	})
	if err != nil {
		h.t.Fatalf("make Dispatch's durable: %v", err)
	}
	logs := &syncBuffer{}
	store, err := cistore.Open(h.ctx, h.bus.Conn, logging.NewWithWriter("revisions", logs), cistore.WithReplicas(1),
		cistore.WithTTL(time.Hour), cistore.WithEvidenceBucket(h.evidence))
	if err != nil {
		h.t.Fatalf("open the revision loop's store: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	loop, err := cistore.StartRevisionLoop(ctx, store, cistore.RevisionLoopConfig{Revisions: js, Send: true})
	if err != nil {
		cancel()
		h.t.Fatalf("start the revision loop: %v", err)
	}
	h.t.Cleanup(func() {
		cancel()
		testwait.Receive(h.t, "the revision loop to stop", loop.Done())
	})
	return revisions{durable: durable, logs: logs}
}

// receive takes the next n revisions Dispatch's durable delivers, each acknowledged once the stream
// answered the acknowledgement, and decoded as a reader decodes it (cievidence.DecodeRevision).
func (r revisions) receive(t *testing.T, n int) []cievidence.Revision {
	t.Helper()
	var got []cievidence.Revision
	for len(got) < n {
		batch, err := r.durable.Fetch(n-len(got), jetstream.FetchContext(testwait.Context(t)))
		if err != nil {
			t.Fatalf("pull Dispatch's durable: %v", err)
		}
		for msg := range batch.Messages() {
			revision, err := cievidence.DecodeRevision(msg.Subject(), msg.Data())
			if err != nil {
				t.Fatalf("the durable took a message that is no revision: %v", err)
			}
			if err := msg.DoubleAck(testwait.Context(t)); err != nil {
				t.Fatalf("acknowledge %s: %v", msg.Subject(), err)
			}
			got = append(got, revision)
		}
		if err := batch.Error(); err != nil {
			t.Fatalf("pull Dispatch's durable: %v", err)
		}
	}
	return got
}

// acknowledged waits for the listener's `ci revision acknowledged` line of each of n revisions, and
// answers them.
func (r revisions) acknowledged(t *testing.T, n int) []map[string]any {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d acknowledged-revision lines", n), func() ([]map[string]any, bool) {
		var lines []map[string]any
		for _, text := range strings.Split(strings.TrimSpace(r.logs.String()), "\n") {
			var fields map[string]any
			if json.Unmarshal([]byte(text), &fields) == nil && fields["msg"] == "ci revision acknowledged" {
				lines = append(lines, fields)
			}
		}
		return lines, len(lines) >= n
	})
}

// fullRun is a check run of sha of repository as GitHub's list and its webhook carry it, with every
// field a revision's check run carries: its App and slug, its suite, its URL and its times.
func fullRun(repository, sha string, id int64, name, status, conclusion, at string) object {
	run := object{
		"id": id, "name": name, "status": status, "head_sha": sha, "started_at": at,
		"html_url":    fmt.Sprintf("https://github.com/%s/runs/%d", repository, id),
		"app":         object{"id": otherApp, "slug": "ci-app"},
		"check_suite": object{"id": 900 + id},
		"output":      object{"title": name, "summary": "ran " + name},
	}
	if status == "completed" {
		run["conclusion"], run["completed_at"] = conclusion, at
	}
	return run
}

// pagedRunCount is how many check runs pagedRuns lists: more than the hundred a read asks GitHub
// for a page of (githubapp's objectsPerPage), so GitHub answers such a listing in more than one
// page, and an answer that stopped at its first page would hold fewer runs than GitHub listed.
const pagedRunCount = 103

// pagedRuns is a listing of pagedRunCount check runs of sha of repository, each of an App whose
// runs a read records (fullRun, Reconciler.recordVerdict), named build, test and lint in turn at
// ascending ids: the listing holds the reruns of each name under the newest run of that name, which
// the record keeps beside it.
func pagedRuns(repository, sha string) []object {
	names := [...]string{"build", "test", "lint"}
	runs := make([]object, 0, pagedRunCount)
	for i := range pagedRunCount {
		runs = append(runs, fullRun(repository, sha, int64(6100+i), names[i%len(names)], "completed", "success", "2026-11-05T02:00:00Z"))
	}
	return runs
}

// requireListedRuns fails unless runs holds exactly the check runs listed, by id, whatever their
// order: an answer carries every run of the listing it read, the runs of its pages after the first
// and the reruns under the newest run of a name among them.
func requireListedRuns(t *testing.T, what string, listed []object, runs []cievidence.CheckRun) {
	t.Helper()
	want := make([]int64, 0, len(listed))
	for _, run := range listed {
		want = append(want, run["id"].(int64))
	}
	got := make([]int64, 0, len(runs))
	for _, run := range runs {
		got = append(got, run.ID)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("%s holds the check runs %v, want the %d GitHub listed: %v", what, got, len(want), want)
	}
}

// capturedRuns is each check run the capture holds for sha, by id, with the event of its suite's
// workflow run where the capture's workflow runs name the suite.
func capturedRuns(t *testing.T, sha string) map[int64]cievidence.CheckRun {
	t.Helper()
	events := map[string]string{}
	for _, run := range capturedObjects(t, sha, "actions-runs", "workflow_runs") {
		events[fmt.Sprint(run["check_suite_id"])] = fmt.Sprint(run["event"])
	}
	runs := map[int64]cievidence.CheckRun{}
	for _, raw := range capturedObjects(t, sha, "check-runs", "check_runs") {
		id, _ := raw["id"].(json.Number).Int64()
		app := raw["app"].(object)
		appID, _ := app["id"].(json.Number).Int64()
		suite := raw["check_suite"].(object)
		suiteID, _ := suite["id"].(json.Number).Int64()
		runs[id] = cievidence.CheckRun{ID: id, AppID: appID, AppSlug: fmt.Sprint(app["slug"]), Name: fmt.Sprint(raw["name"]),
			Status: cievidence.RunStatus(fmt.Sprint(raw["status"])), Conclusion: cievidence.Conclusion(fmt.Sprint(raw["conclusion"])),
			URL: fmt.Sprint(raw["html_url"]), CheckSuiteID: suiteID, WorkflowEvent: events[fmt.Sprint(suite["id"])]}
	}
	return runs
}

// requireCapturedRuns fails unless record holds exactly the check runs captured for sha, each with
// GitHub's App, slug, name, status, conclusion, URL, suite and workflow event.
func requireCapturedRuns(t *testing.T, sha string, record cievidence.Record) {
	t.Helper()
	want := capturedRuns(t, sha)
	if len(record.CheckRuns) != len(want) {
		t.Fatalf("the record holds %d check runs, want the %d GitHub lists", len(record.CheckRuns), len(want))
	}
	for _, run := range record.CheckRuns {
		w, ok := want[run.ID]
		if !ok || run.Held || run.AppID != w.AppID || run.AppSlug != w.AppSlug || run.Name != w.Name || run.Status != w.Status ||
			run.Conclusion != w.Conclusion || run.URL != w.URL || run.CheckSuiteID != w.CheckSuiteID || run.WorkflowEvent != w.WorkflowEvent || w.WorkflowEvent == "" {
			t.Fatalf("the record's run %d is %+v, want GitHub's %+v", run.ID, run, w)
		}
	}
}

// A read request of the contract of the head of a merged pull request is answered, though
// Dispatch's row of the pull request says merged, which deletes a read request unread (openHead):
// the verify loop reads the head from GitHub whole -- its check runs, its suites, its statuses
// list and its workflow runs -- and writes them through the writer as one read answer. The head's
// evidence record then holds every captured run with its App, slug, suite and its suite's workflow
// event, is complete and answers the read, at the boundary and the read time of the read. The
// request is deleted, and the answer's line names the head merged by its row: a row that names the
// head needs no read of GitHub's pull requests of the commit.
func TestDispatchAnswersAContractReadOfAMergedHead(t *testing.T) {
	t.Parallel()
	h := newEvidenceHarness(t, evidenceBucket())
	h.grant("statuses", "actions")
	h.serveCaptured(mergedHead)
	h.seedHead(capturedRepository, mergedNumber, mergedHead, "merged", longAgo)
	head := capturedHead(mergedHead)
	h.askRead(head)

	h.verifyPass()

	source := h.mustEvidenceOf(head)
	requireCapturedRuns(t, mergedHead, source.Record)
	if !source.Complete || !source.AnswersRead || source.Read == nil || source.Read.Boundary != 0 || !source.Read.ReadAt.Equal(h.ciClock.Now()) {
		t.Fatalf("the evidence record is complete %v, answers the read %v, read at %+v; want complete, answering, at boundary 0 and %s",
			source.Complete, source.AnswersRead, source.Read, h.ciClock.Now())
	}
	line := h.answeredLine(head)
	if line["state"] != "merged" || line["complete"] != true || recordSeq(t, line) != source.Seq || line["cause"] != nil {
		t.Fatalf("the answer's line is %v, want the head merged, complete, at the record's sequence %d", line, source.Seq)
	}
	for _, path := range []string{"check-runs", "check-suites", "statuses"} {
		if asked := h.github.sincePath(0, "/repos/"+capturedRepository+"/commits/"+mergedHead+"/"+path); len(asked) != 1 {
			t.Fatalf("the answer read the head's %s %d times, want once", path, len(asked))
		}
	}
	if asked := h.github.byRoute()[workflowRunsRoute]; asked != 1 {
		t.Fatalf("the answer read the head's workflow runs %d times, want once", asked)
	}
	if asked := h.github.byRoute()[pullsRoute]; asked != 0 {
		t.Fatalf("the answer read GitHub's pull requests of a head a row names %d times, want none", asked)
	}
	if h.asked(head) {
		t.Fatal("the answered read request is still in the CI bucket")
	}
}

// A read request of the contract of a head thirty days old that no row of Dispatch's names -- a
// head GitHub alone knows -- is answered as any other: the verify loop reads it whole at the read
// time, its record holds every run GitHub lists and is complete, and the head's state on the line
// is the newest pull request GitHub names for the commit, merged, from one read of that list.
func TestDispatchAnswersAContractReadOfAnOldUnknownHead(t *testing.T) {
	t.Parallel()
	h := newEvidenceHarness(t, evidenceBucket())
	h.grant("statuses", "actions")
	h.clockAt(oldHeadReadAt)
	h.serveCaptured(mergedHead)
	head := capturedHead(mergedHead)
	h.askRead(head)

	h.verifyPass()

	source := h.mustEvidenceOf(head)
	requireCapturedRuns(t, mergedHead, source.Record)
	if !source.Complete || source.Read == nil || !source.Read.ReadAt.Equal(oldHeadReadAt) {
		t.Fatalf("the old head's record is complete %v, read at %+v; want complete at %s", source.Complete, source.Read, oldHeadReadAt)
	}
	for _, run := range source.Record.CheckRuns {
		if age := oldHeadReadAt.Sub(run.CompletedAt); age < 30*24*time.Hour {
			t.Fatalf("the run %d completed %s before the read, want a head at least thirty days old", run.ID, age)
		}
	}
	line := h.answeredLine(head)
	if line["state"] != "merged" || line["complete"] != true || recordSeq(t, line) != source.Seq {
		t.Fatalf("the answer's line is %v, want the head merged by GitHub's list, complete, at %d", line, source.Seq)
	}
	if asked := h.github.byRoute()[pullsRoute]; asked != 1 {
		t.Fatalf("the answer read GitHub's pull requests of the commit %d times, want once", asked)
	}
	if h.asked(head) {
		t.Fatal("the answered read request is still in the CI bucket")
	}
}

// The revision a read answer makes is published marked complete and answering the read: the
// listener's revision loop sends it, and Dispatch's durable takes one revision of the head, which
// covers the sequence the answer's line names and carries every run GitHub lists; the listener's
// acknowledged-revision line says the same.
func TestAReadRequestIsAnsweredByARevisionMarkedComplete(t *testing.T) {
	t.Parallel()
	h := newEvidenceHarness(t, evidenceBucket())
	h.grant("statuses", "actions")
	h.serveCaptured(mergedHead)
	sent := h.startRevisions()
	head := capturedHead(mergedHead)
	h.askRead(head)

	h.verifyPass()

	seq := recordSeq(t, h.answeredLine(head))
	revision := sent.receive(t, 1)[0]
	if revision.Head() != head || !revision.Covers(head, seq) || !revision.Complete || !revision.AnswersRead {
		t.Fatalf("the durable took the revision %d..%d of %s, complete %v, answering %v; want one of %s covering %d, complete and answering the read",
			revision.LowestSeq, revision.Seq, revision.Head(), revision.Complete, revision.AnswersRead, head, seq)
	}
	requireCapturedRuns(t, mergedHead, revision.Record)
	ack := sent.acknowledged(t, 1)[0]
	if ack["sha"] != head.SHA || ack["complete"] != true || ack["answers_read"] != true || ack["seq"] != float64(revision.Seq) {
		t.Fatalf("the acknowledged-revision line is %v, want the revision %d, complete and answering the read", ack, revision.Seq)
	}
}

// Each answered read logs one line, `ci read answered`, naming the head's repository and SHA, its
// state, the sequence its write committed and whether the answer is complete: a head whose row
// says open, one whose row says closed (a closed unmerged pull request, which GitHub's list names
// none of), one known only to GitHub's list of the commit's pull requests (merged), and one neither
// names (none), whose pending commit status the answer carries. The state is the line's alone, so a
// head whose list of pull requests GitHub refuses (403, which no later read mends) or gives up on
// (502) after its whole read is still answered complete in that pass and its request deleted, and
// its line names the state unknown and why.
func TestEachAnsweredReadLogsItsHeadAndState(t *testing.T) {
	t.Parallel()
	h := newEvidenceHarness(t, evidenceBucket())
	h.grant("statuses", "actions")
	open := fmt.Sprintf("%040x", 7101)
	h.github.setRepository(capturedRepository, capturedRepository, capturedRepositoryID)
	h.github.setCheckRuns(capturedRepository, open, fullRun(capturedRepository, open, 71, "build", "in_progress", "", "2026-11-05T02:00:00Z"))
	h.seedHead(capturedRepository, 7101, open, "open", longAgo)
	h.serveCaptured(closedHead)
	h.seedHead(capturedRepository, closedNumber, closedHead, "closed", longAgo)
	h.serveCaptured(mergedHead)
	h.serveCaptured(unnamedHead)
	rows := []struct {
		sha, state string
	}{{open, "open"}, {closedHead, "closed"}, {mergedHead, "merged"}, {unnamedHead, "none"}}
	for _, row := range rows {
		h.askRead(capturedHead(row.sha))
	}
	unread := []struct {
		sha    string
		status int
	}{{fmt.Sprintf("%040x", 7102), http.StatusForbidden}, {fmt.Sprintf("%040x", 7103), http.StatusBadGateway}}
	for i, row := range unread {
		h.github.setCheckRuns(capturedRepository, row.sha, fullRun(capturedRepository, row.sha, int64(72+i), "build", "completed", "success", "2026-11-05T02:00:00Z"))
		h.github.answerStatus("/repos/"+capturedRepository+"/commits/"+row.sha+"/pulls", row.status)
		h.askRead(capturedHead(row.sha))
	}

	h.verifyPass()

	for _, row := range rows {
		head := capturedHead(row.sha)
		source := h.mustEvidenceOf(head)
		line := h.answeredLine(head)
		if line["state"] != row.state || line["complete"] != true || recordSeq(t, line) != source.Seq || line["state_error"] != nil {
			t.Fatalf("the line of %s is %v, want state %s, complete, at the record's sequence %d, with no state_error", head, line, row.state, source.Seq)
		}
	}
	if statuses := h.mustEvidenceOf(capturedHead(unnamedHead)).Record.Statuses; len(statuses) != 1 || statuses[0].State != cievidence.StatePending ||
		statuses[0].Context != "scratch-proof-gate" || statuses[0].CreatorLogin == "" {
		t.Fatalf("the unnamed head's record holds statuses %+v, want its pending scratch-proof-gate with its creator", statuses)
	}
	for _, row := range unread {
		head := capturedHead(row.sha)
		source, recorded := h.evidenceOf(head)
		lines := h.answeredLines(head)
		switch {
		case !recorded || len(lines) != 1:
			t.Errorf("GitHub answered %d to the pull requests of %s: its answer recorded %v, %d %q lines; want the answer recorded and one line",
				row.status, head, recorded, len(lines), answeredMessage)
		case lines[0]["state"] != "unknown" || lines[0]["state_error"] == nil || lines[0]["complete"] != true || recordSeq(t, lines[0]) != source.Seq ||
			!source.Complete || !source.AnswersRead:
			t.Errorf("GitHub answered %d to the pull requests of %s: the line is %v, the record complete %v and answering the read %v; want state unknown with its state_error, complete, at the record's sequence %d, and the record complete and answering the read",
				row.status, head, lines[0], source.Complete, source.AnswersRead, source.Seq)
		}
		if h.asked(head) {
			t.Errorf("GitHub answered %d to the pull requests of %s: its read request is still in the CI bucket, for a later pass to read whole again", row.status, head)
		}
	}
}

// A head with no check run is answered by an evidence record with no check, complete: a whole read
// that found nothing is GitHub's whole answer.
func TestAReadOfAHeadWithNoRunIsAnsweredComplete(t *testing.T) {
	t.Parallel()
	h := newEvidenceHarness(t, evidenceBucket())
	h.grant("statuses", "actions")
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	head := cievidence.Head{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA}
	h.askRead(head)

	h.verifyPass()

	source := h.mustEvidenceOf(head)
	if len(source.Record.CheckRuns) != 0 || len(source.Record.Statuses) != 0 || !source.Complete || !source.AnswersRead || source.Read == nil {
		t.Fatalf("the record of a head with no run is %+v, want no check, complete and answering the read", source)
	}
	if line := h.answeredLine(head); line["complete"] != true || recordSeq(t, line) != source.Seq || line["state"] != "none" {
		t.Fatalf("the answer's line is %v, want complete at %d, state none", line, source.Seq)
	}
	if h.asked(head) {
		t.Fatal("the answered read request is still in the CI bucket")
	}
}

// GitHub's `status` event names a commit and no pull request, and fires for each commit a CI
// service reports on, most of which no pull request names. Signed `status` deliveries of a head the
// evidence store holds no record of -- a success, a newer pending status of the context, and an
// older failure, which changes nothing -- make the head's record through the listener's real
// webhook handler, and a `workflow_run` delivery of a push's run of the head, which names no pull
// request either, records its suite's event there. The verify loop, which reads whole from GitHub
// each head a read request of the contract names, then sends GitHub no request: neither asks a
// read. A check run that names pull request 7 then asks the read a head's first record owes, and
// the next pass reads the head whole and answers it complete, which is the control that the pass
// reads a head asked of it. Pull request 7's record keeps the run, the context's newest terminal
// status and its newest status in any state, with the creator the deliveries' sender named.
func TestAStatusAloneCostsNoGitHubReadUntilAPullRequestNamesItsHead(t *testing.T) {
	t.Parallel()
	h := newEvidenceHarness(t, evidenceBucket())
	h.grant("statuses", "actions")
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	head := cievidence.Head{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA}
	// listed is a status of the context as GitHub's statuses list carries it, and delivered the
	// `status` delivery of it, which holds its fields at the top of its body and names its creator as
	// the sender alone.
	listed := func(id int64, state, at string) object {
		return object{"id": id, "context": "ci/preview", "state": state, "created_at": at, "updated_at": at,
			"target_url": fmt.Sprintf("https://ci.example.com/%d", id), "description": "the preview build is " + state,
			"creator": object{"login": "preview-bot[bot]", "id": 41}}
	}
	delivered := func(status object) string {
		body := object{"sha": headSHA, "name": gitHubRepository, "sender": object{"login": "preview-bot[bot]", "id": 41, "type": "Bot"},
			"repository": object{"name": gitHubName, "owner": object{"login": gitHubOwner}, "full_name": gitHubRepository}}
		for key, value := range status {
			if key != "creator" {
				body[key] = value
			}
		}
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	success := listed(4020, "success", "2026-11-05T02:00:00Z")
	pending := listed(4021, "pending", "2026-11-05T02:05:00Z")
	older := listed(4019, "failure", "2026-11-05T01:55:00Z")
	h.post("status", delivered(success), "d-success")
	h.post("status", delivered(pending), "d-pending")
	h.post("status", delivered(older), "d-older")
	if statuses := h.mustEvidenceOf(head).Record.Statuses; len(statuses) != 1 || statuses[0].ID != 4021 || statuses[0].CreatorID != 41 {
		t.Fatalf("the head's record holds the statuses %+v, want the delivered pending status 4021 with its creator", statuses)
	}
	push := object{"id": 9001, "name": "push-ci", "head_branch": "feature", "head_sha": headSHA, "event": "push",
		"status": "completed", "conclusion": "success", "check_suite_id": 9001, "pull_requests": []any{}}
	unassociated, err := json.Marshal(object{
		"action":       "completed",
		"workflow_run": push,
		"sender":       object{"login": "ci", "type": "Bot"},
		"repository":   object{"name": gitHubName, "owner": object{"login": gitHubOwner}, "full_name": gitHubRepository, "default_branch": "main"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.post("workflow_run", string(unassociated), "d-workflow")
	if suite := h.mustEvidenceOf(head).Suites["9001"]; suite.WorkflowEvent != "push" {
		t.Fatalf("the head's record holds the suite %+v after the workflow run's delivery, want its event push", suite)
	}
	advance := h.clockAt(harnessStart)
	sent := h.github.count()

	h.verifyPass()

	if requests, answers := h.github.count()-sent, len(h.answeredLines(head)); requests != 0 || answers != 0 || h.asked(head) {
		t.Fatalf("the verify pass after statuses alone sent GitHub %d requests and logged %d answers, and the head asks a read %t; want none",
			requests, answers, h.asked(head))
	}

	run := fullRun(gitHubRepository, headSHA, 1, "build", "completed", "success", "2026-11-05T02:04:00Z")
	h.post("check_run", webhookBody("check_run", run), "d-run")
	if !h.asked(head) {
		t.Fatal("the check run that named pull request 7 asked no read of a head no read made the record of")
	}
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.github.setStatuses(gitHubRepository, headSHA, pending, success, older)
	advance(ReadRequestInterval)
	h.verifyPass()

	source := h.mustEvidenceOf(head)
	if line := h.answeredLine(head); line["complete"] != true || recordSeq(t, line) != source.Seq || !source.Complete {
		t.Fatalf("the answer's line is %v and the record complete %t, want a complete answer at the record's sequence %d", line, source.Complete, source.Seq)
	}
	if h.asked(head) {
		t.Fatal("the answered read request is still in the CI bucket")
	}
	state, _, ok := h.record()
	if !ok {
		t.Fatal("the bucket holds no record of pull request 7")
	}
	if check := state.Checks["build"]; check.CheckRunID != 1 || check.Conclusion != "success" {
		t.Fatalf("pull request 7's record keeps the check %+v, want run 1 concluded success", check)
	}
	if terminal := state.Statuses["ci/preview"]; len(state.Statuses) != 1 || terminal.State != "success" || terminal.CreatedAt != "2026-11-05T02:00:00Z" {
		t.Fatalf("pull request 7's record keeps the statuses %+v, want the context's newest terminal one, the success", state.Statuses)
	}
	if state.Ext == nil || len(state.Ext.AllStatuses) != 1 {
		t.Fatalf("pull request 7's record keeps no newest status of each context: %+v", state.Ext)
	}
	if newest := state.Ext.AllStatuses["ci/preview"]; newest.State != "pending" || newest.CreatedAt != "2026-11-05T02:05:00Z" ||
		newest.CreatorLogin != "preview-bot[bot]" || newest.CreatorID != 41 {
		t.Fatalf("pull request 7's record keeps %+v as the context's newest status, want the pending one with its creator", newest)
	}
}

// A head the App cannot read is answered by a revision of its record as it stands, not complete,
// and a line naming why, so no reader asks for it for ever: GitHub's answer where the App cannot
// read it (404, 410, the App not installed, 403) and the limit the read reached where it can (a
// listing past maxPages, a page past the client's response limit). A read that took the head's
// check runs but gave up its statuses list (GitHub refusing it) or its workflow runs (GitHub's 502)
// is no whole read either: its answer holds the run it read, not complete, and its line names the
// list it gave up. Each request is deleted.
func TestAReadOfAHeadTheAppCannotReadIsAnsweredNotComplete(t *testing.T) {
	t.Parallel()
	h := newEvidenceHarness(t, evidenceBucket())
	h.grant("statuses", "actions")
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	const partial = gitHubOwner + "/Partial"
	h.github.setRepository(partial, partial, repositoryID+1)
	sent := h.startRevisions()
	tooMany := make([]object, 0, maxPages*100)
	for i := range maxPages * 100 {
		tooMany = append(tooMany, checkRun(int64(1000+i), fmt.Sprintf("job-%d", i), "completed", "success", otherApp, "2026-11-22T00:05:00Z"))
	}
	huge := checkRun(1, "huge", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	huge["output"] = object{"summary": strings.Repeat("x", githubapp.PollResponseLimit)}
	rows := []struct {
		name, repo, cause string
		serve             func(sha string)
		// runs is how many check runs the answer read and its record and revision hold.
		runs int
		// paged says GitHub lists the head's check runs in more than one page (pagedRuns), every
		// one of which the answer carries.
		paged bool
	}{
		{"GitHub's 404", gitHubName, "GitHub answered 404", func(sha string) {
			h.github.answerStatus("/repos/"+gitHubRepository+"/commits/"+sha+"/check-runs", http.StatusNotFound)
		}, 0, false},
		{"GitHub's 410", gitHubName, "status 410", func(sha string) {
			h.github.answerStatus("/repos/"+gitHubRepository+"/commits/"+sha+"/check-runs", http.StatusGone)
		}, 0, false},
		{"the App not installed", "Uninstalled", githubapp.ErrNoInstallation.Error(), func(string) {}, 0, false},
		{"GitHub's 403, the repository unreadable", gitHubName, "GitHub answered 403", func(sha string) {
			h.github.answerStatus("/repos/"+gitHubRepository+"/commits/"+sha+"/check-runs", http.StatusForbidden)
		}, 0, false},
		{"a listing past maxPages", gitHubName, fmt.Sprintf("did not end within %d pages", maxPages), func(sha string) {
			h.github.setCheckRuns(gitHubRepository, sha, tooMany...)
		}, 0, false},
		{"a page past the response limit", gitHubName, fmt.Sprintf("exceeds the %d-byte limit", githubapp.PollResponseLimit), func(sha string) {
			h.github.setCheckRuns(gitHubRepository, sha, huge)
		}, 0, false},
		{"the statuses list refused", gitHubName, "the head's statuses list was not read", func(sha string) {
			h.github.setCheckRuns(gitHubRepository, sha, pagedRuns(gitHubRepository, sha)...)
			h.github.refuseStatuses(gitHubRepository, sha)
		}, pagedRunCount, true},
		{"the workflow runs not answered", "Partial", "the head's workflow runs were not read", func(sha string) {
			h.github.setCheckRuns(partial, sha, pagedRuns(partial, sha)...)
			h.github.answerStatus("/repos/"+partial+"/actions/runs", http.StatusBadGateway)
		}, pagedRunCount, true},
	}
	heads := make([]cievidence.Head, len(rows))
	for i, row := range rows {
		heads[i] = cievidence.Head{Owner: gitHubOwner, Repo: row.repo, SHA: fmt.Sprintf("%040x", 4100+i)}
		row.serve(heads[i].SHA)
		h.askRead(heads[i])
	}

	h.verifyPass()

	got := map[cievidence.Head]cievidence.Revision{}
	for _, revision := range sent.receive(t, len(rows)) {
		got[revision.Head()] = revision
	}
	for i, row := range rows {
		head := heads[i]
		line := h.answeredLine(head)
		cause, _ := line["cause"].(string)
		if line["complete"] != false || !strings.Contains(cause, row.cause) {
			t.Fatalf("%s: the answer's line is %v, want not complete, its cause naming %q", row.name, line, row.cause)
		}
		revision, ok := got[head]
		if !ok || revision.Complete || !revision.AnswersRead || !revision.Covers(head, recordSeq(t, line)) || len(revision.Record.CheckRuns) != row.runs {
			t.Fatalf("%s: the revision of %s is %+v (present %v), want one not complete, answering the read, covering %v and carrying %d runs",
				row.name, head, revision, ok, line["record_seq"], row.runs)
		}
		source := h.mustEvidenceOf(head)
		if source.Complete || source.Unreadable == "" || len(source.Record.CheckRuns) != row.runs {
			t.Fatalf("%s: the evidence record is complete %v with the cause %q and %d runs, want not complete with its cause and %d runs",
				row.name, source.Complete, source.Unreadable, len(source.Record.CheckRuns), row.runs)
		}
		if row.paged {
			repository := gitHubOwner + "/" + row.repo
			if asked := h.github.countPath("/repos/" + repository + "/commits/" + head.SHA + "/check-runs"); asked < 2 {
				t.Fatalf("%s: the answer read the head's check runs in %d requests, want a listing GitHub answered in more than one page", row.name, asked)
			}
			listed := pagedRuns(repository, head.SHA)
			requireListedRuns(t, row.name+": the evidence record of "+head.String(), listed, source.Record.CheckRuns)
			requireListedRuns(t, row.name+": the revision of "+head.String(), listed, revision.Record.CheckRuns)
		}
		if h.asked(head) {
			t.Fatalf("%s: the answered read request is still in the CI bucket", row.name)
		}
	}
}

// The answer of a head GitHub refuses is written before the head's row is read for its line, so a
// row that cannot be read leaves that answer written, not complete with GitHub's refusal, and its
// request deleted, and the line names the state unknown and why.
func TestAnUnreadableHeadIsAnsweredThoughItsRowIsNotRead(t *testing.T) {
	t.Parallel()
	h := newEvidenceHarness(t, evidenceBucket())
	h.grant("statuses", "actions")
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	head := cievidence.Head{Owner: gitHubOwner, Repo: gitHubName, SHA: fmt.Sprintf("%040x", 4201)}
	h.github.answerStatus("/repos/"+gitHubRepository+"/commits/"+head.SHA+"/check-runs", http.StatusNotFound)
	h.askRead(head)
	h.hideProofRows()

	h.verifyPass()

	source, recorded := h.evidenceOf(head)
	lines := h.answeredLines(head)
	if !recorded || len(lines) != 1 {
		t.Fatalf("the answer recorded %v, %d %q lines; want the answer recorded and one line:\n%s", recorded, len(lines), answeredMessage, h.logs.String())
	}
	line := lines[0]
	cause, _ := line["cause"].(string)
	if line["state"] != "unknown" || line["state_error"] == nil || line["complete"] != false || !strings.Contains(cause, "GitHub answered 404") ||
		recordSeq(t, line) != source.Seq || source.Complete || source.Unreadable == "" {
		t.Fatalf("the line is %v and the record complete %v with the cause %q; want state unknown with its state_error, not complete, GitHub's 404 its cause, at the record's sequence %d, and the record not complete with its cause",
			line, source.Complete, source.Unreadable, source.Seq)
	}
	if h.asked(head) {
		t.Fatal("the answered read request is still in the CI bucket, for a later pass to read whole again")
	}
}

// The causes a read answer names for a list its token cannot read, of the harness's repository.
const (
	noStatusesCause = "the head's statuses list was not read: the App holds no Commit statuses read on " + gitHubRepository
	noActionsCause  = "the head's workflow runs were not read: the App holds no Actions read on " + gitHubRepository
)

// grantedRead is one row of a read answer of a head under the App's grant (answerUnder): the
// permissions granted besides the base reads, how many requests the answer sends GitHub for the
// head's statuses list and for its workflow runs, how many statuses its record then holds and the
// event of its run's suite, and the cause of an answer not complete, "" for a complete one.
type grantedRead struct {
	name                string
	grant               []string
	statusAsks, runAsks int
	statuses            int
	event, cause        string
}

// answerUnder asks the contract's read of a head that holds one completed check run, one commit
// status and one workflow run naming the run's suite, under row's grant, and runs the verify pass.
// It fails unless the answer sent row's requests for the two lists -- the stand-in fails the test
// besides where one is asked of a token that cannot read it (fakeGitHub.tokenHolds) -- its line and
// its record are complete or name exactly row's cause, the record holds row's statuses and run 1
// with row's event, and the request is deleted.
func answerUnder(t *testing.T, row grantedRead) {
	t.Helper()
	h := newEvidenceHarness(t, evidenceBucket())
	h.grant(row.grant...)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.github.setCheckRuns(gitHubRepository, headSHA, fullRun(gitHubRepository, headSHA, 1, "build", "completed", "success", "2026-11-05T02:00:00Z"))
	h.github.setStatuses(gitHubRepository, headSHA, object{"id": 801, "context": "ci", "state": "success", "created_at": "2026-11-05T02:01:00Z",
		"creator": object{"login": "ci-bot", "id": 9}})
	h.github.setWorkflowRuns(gitHubRepository, headSHA, object{"id": 501, "head_sha": headSHA, "check_suite_id": 901, "event": "pull_request"})
	head := cievidence.Head{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA}
	h.askRead(head)

	h.verifyPass()

	asked := h.github.byRoute()
	if asked[statusesRoute] != row.statusAsks || asked[workflowRunsRoute] != row.runAsks {
		t.Fatalf("the answer asked GitHub for the head's statuses %d times and its workflow runs %d times, want %d and %d",
			asked[statusesRoute], asked[workflowRunsRoute], row.statusAsks, row.runAsks)
	}
	complete := row.cause == ""
	line := h.answeredLine(head)
	if cause, _ := line["cause"].(string); line["complete"] != complete || cause != row.cause {
		t.Fatalf("the answer's line is %v, want complete %v with the cause %q", line, complete, row.cause)
	}
	source := h.mustEvidenceOf(head)
	if source.Complete != complete || source.Unreadable != row.cause || !source.AnswersRead || recordSeq(t, line) != source.Seq {
		t.Fatalf("the evidence record is complete %v with the cause %q, answering %v at %d; want complete %v with the cause %q, answering the read at the line's %v",
			source.Complete, source.Unreadable, source.AnswersRead, source.Seq, complete, row.cause, line["record_seq"])
	}
	if runs := source.Record.CheckRuns; len(runs) != 1 || runs[0].ID != 1 || runs[0].WorkflowEvent != row.event {
		t.Fatalf("the record holds the runs %+v, want run 1 with its suite's event %q", runs, row.event)
	}
	if len(source.Record.Statuses) != row.statuses {
		t.Fatalf("the record holds the statuses %+v, want %d", source.Record.Statuses, row.statuses)
	}
	if h.asked(head) {
		t.Fatal("the answered read request is still in the CI bucket")
	}
}

// A read answer lists a head's workflow runs only where the App's token holds Actions: under a
// token without Actions the answer sends GitHub no request for the runs -- GitHub refuses one at
// every read -- and holds the run it read with no event of its suite, not complete, its line's
// cause and its record naming the App's missing Actions read on the repository. The control is the
// same head under a token with Commit statuses and Actions read: the answer reads each list once,
// gives the run its suite's event and is complete. Each request is deleted (answerUnder).
func TestAReadAnswerUnderATokenWithoutActionsAsksNoWorkflowRunAndIsNotComplete(t *testing.T) {
	t.Parallel()
	for _, row := range []grantedRead{
		{name: "a token without Actions", grant: []string{"statuses"}, statusAsks: 1, statuses: 1, cause: noActionsCause},
		{name: "a token with Commit statuses and Actions, the control", grant: []string{"statuses", "actions"},
			statusAsks: 1, runAsks: 1, statuses: 1, event: "pull_request"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answerUnder(t, row)
		})
	}
}

// A read answer lists a head's commit statuses only where the App's token holds Commit statuses,
// and a read without them is no whole read: under a token without Commit statuses the answer sends
// GitHub no request for the statuses list -- GitHub refuses one at every read -- and holds no
// status, not complete, its line's cause and its record naming the App's missing Commit statuses
// read on the repository; under a token with neither Commit statuses nor Actions the cause names
// both lists. The control is the same head under a token with both: the answer reads each list
// once, holds the head's status and is complete. Each request is deleted (answerUnder).
func TestAReadAnswerUnderATokenWithoutCommitStatusesAsksNoStatusAndIsNotComplete(t *testing.T) {
	t.Parallel()
	for _, row := range []grantedRead{
		{name: "a token without Commit statuses", grant: []string{"actions"}, runAsks: 1, event: "pull_request", cause: noStatusesCause},
		{name: "a token with neither Commit statuses nor Actions", cause: noStatusesCause + "; " + noActionsCause},
		{name: "a token with Commit statuses and Actions, the control", grant: []string{"statuses", "actions"},
			statusAsks: 1, runAsks: 1, statuses: 1, event: "pull_request"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answerUnder(t, row)
		})
	}
}

// coveringLines is each acknowledged-revision line whose revision answers line, the read answer's:
// a revision of the same repository and head whose inclusive range, from lowest_seq to seq, holds
// the sequence the answer's write committed (cievidence.Revision.Covers, spec 20, R4).
func coveringLines(t *testing.T, line map[string]any, acknowledged []map[string]any) []map[string]any {
	t.Helper()
	seq := recordSeq(t, line)
	head := cievidence.Head{SHA: fmt.Sprint(line["sha"])}
	head.Owner, head.Repo, _ = strings.Cut(fmt.Sprint(line["repo"]), "/")
	var covering []map[string]any
	for _, ack := range acknowledged {
		of := cievidence.Head{SHA: fmt.Sprint(ack["sha"])}
		of.Owner, of.Repo, _ = strings.Cut(fmt.Sprint(ack["repo"]), "/")
		revision := cievidence.Revision{Seq: uint64(ack["seq"].(float64)), LowestSeq: uint64(ack["lowest_seq"].(float64)), Record: cievidence.Record{Head: of}}
		if revision.Covers(head, seq) {
			covering = append(covering, ack)
		}
	}
	return covering
}

// A read answer matches the acknowledged revision whose inclusive range holds the sequence its
// write committed, of the same repository and head: the answer's change starts a revision that two
// later changes of the head join before the head's first send, so the revision's sequence is the
// last change's, not the answer's, and another head's revision, whose one change took the same
// sequence, is no match. Matching by sequence alone, a range that drops its first change, or a
// match to another head's revision fails.
func TestAReadAnswerMatchesTheRevisionWhoseRangeContainsItsCommit(t *testing.T) {
	t.Parallel()
	h := newEvidenceHarness(t, evidenceBucket())
	h.grant("statuses", "actions")
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.github.setCheckRuns(gitHubRepository, headSHA, fullRun(gitHubRepository, headSHA, 1, "build", "completed", "success", "2026-11-05T02:00:00Z"))
	head := cievidence.Head{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA}
	h.askRead(head)
	h.verifyPass()
	line := h.answeredLine(head)
	seq := recordSeq(t, line)

	// Two later changes of the head join the revision the answer started, and another head's first
	// change takes the answer's sequence: the store's clock stands still between them.
	h.post("check_run", webhookBody("check_run", fullRun(gitHubRepository, headSHA, 2, "test", "queued", "", "2026-11-05T02:01:00Z")), "d1")
	h.post("check_run", webhookBody("check_run", fullRun(gitHubRepository, headSHA, 2, "test", "completed", "success", "2026-11-05T02:02:00Z")), "d2")
	other := head
	other.SHA = fmt.Sprintf("%040x", 8)
	h.post("check_run", webhookFor("check_run", fullRun(gitHubRepository, other.SHA, 3, "build", "queued", "", "2026-11-05T02:01:00Z"), 8), "d3")
	if joined := h.mustEvidenceOf(head); joined.LowestSeq != seq || joined.Seq <= seq || joined.Ledger.Joined != 2 {
		t.Fatalf("the head's revision covers %d..%d with %d joined, want the answer's change %d first and two joined", joined.LowestSeq, joined.Seq, joined.Ledger.Joined, seq)
	}
	if first := h.mustEvidenceOf(other); first.Seq != seq {
		t.Fatalf("the other head's change took the sequence %d, want the answer's %d, which a match by sequence alone takes for the answer's", first.Seq, seq)
	}

	sent := h.startRevisions()
	sent.receive(t, 2)
	acknowledged := sent.acknowledged(t, 2)

	covering := coveringLines(t, line, acknowledged)
	if len(covering) != 1 || covering[0]["sha"] != head.SHA {
		t.Fatalf("the answer at %d matches the acknowledged revisions %v of %v, want exactly the head's own", seq, covering, acknowledged)
	}
	if ack := covering[0]; ack["lowest_seq"] != float64(seq) || ack["seq"] == float64(seq) {
		t.Fatalf("the matching revision covers %v..%v, want it to start at the answer's change %d and end at a later one", ack["lowest_seq"], ack["seq"], seq)
	}
}

// A read reconstructs the head's state now, not the history its record lost: the head's record
// expires with three changes in one revision, never sent, and a read of the head made again starts
// a new series whose one change is the answer's, at a sequence above every earlier one, carrying
// GitHub's state now. Its revision covers that change alone, and its ledger counts one change, no
// join and no expiry: no intermediate change is recovered, and no expiry is inferred from the
// record's absence or the current answer. The read is the one the head's first observation asked:
// its request still waits once the evidence record has expired.
func TestAReadReconstructsCurrentStateNotExpiredHistory(t *testing.T) {
	t.Parallel()
	bucket := evidenceBucket()
	bucket.TTL = 2 * time.Second
	h := newEvidenceHarness(t, bucket)
	h.grant("statuses", "actions")
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	head := cievidence.Head{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA}
	h.post("check_run", webhookBody("check_run", fullRun(gitHubRepository, headSHA, 1, "build", "queued", "", "2026-11-05T02:00:00Z")), "d1")
	h.post("check_run", webhookBody("check_run", fullRun(gitHubRepository, headSHA, 1, "build", "in_progress", "", "2026-11-05T02:01:00Z")), "d2")
	h.post("check_run", webhookBody("check_run", fullRun(gitHubRepository, headSHA, 2, "test", "queued", "", "2026-11-05T02:01:00Z")), "d3")
	old := h.mustEvidenceOf(head)
	if old.Ledger.Changes != 3 || old.Ledger.Joined != 2 {
		t.Fatalf("the history is %+v, want three changes, two joined", old.Ledger)
	}
	testwait.Until(t, "the head's evidence record to expire", func() (evidenceSource, bool) {
		source, ok := h.evidenceOf(head)
		return source, !ok
	})
	advance := h.clockAt(harnessStart)
	advance(time.Hour)
	h.reconciler.Open = h.openWriter(func() time.Time { return h.reconciler.clock() })
	h.github.setCheckRuns(gitHubRepository, headSHA,
		fullRun(gitHubRepository, headSHA, 1, "build", "completed", "success", "2026-11-05T02:30:00Z"),
		fullRun(gitHubRepository, headSHA, 2, "test", "completed", "failure", "2026-11-05T02:31:00Z"))
	// No separate ask: the head's first observation asked this read, and its request still waits,
	// so a backfill's kvask.Ask would find it waiting and put none.
	if !h.asked(head) {
		t.Fatal("the read request the head's first observation asked is missing from the CI bucket")
	}

	h.verifyPass()

	seq := recordSeq(t, h.answeredLine(head))
	now := h.mustEvidenceOf(head)
	if now.Series == old.Series || now.Seq != seq || now.LowestSeq != seq || seq <= old.Seq {
		t.Fatalf("the read made the head again as series %s covering %d..%d at %d, after %s ending at %d; want a new series whose range is its one change, above the old",
			now.Series, now.LowestSeq, now.Seq, seq, old.Series, old.Seq)
	}
	if now.Ledger.Changes != 1 || now.Ledger.Joined != 0 || now.Ledger.Expired != 0 {
		t.Fatalf("the new series counts %+v, want one change, no join and no expiry", now.Ledger)
	}
	for _, run := range now.Record.CheckRuns {
		if run.Status != cievidence.RunCompleted {
			t.Fatalf("the reconstructed record holds run %d %s, want GitHub's state now, completed", run.ID, run.Status)
		}
	}
	if len(now.Record.CheckRuns) != 2 || !now.Complete {
		t.Fatalf("the reconstructed record holds %d runs, complete %v; want GitHub's two, complete", len(now.Record.CheckRuns), now.Complete)
	}
	sent := h.startRevisions()
	revision := sent.receive(t, 1)[0]
	if revision.LowestSeq != seq || revision.Seq != seq || slices.ContainsFunc([]uint64{old.LowestSeq, old.Seq}, func(lost uint64) bool { return revision.Covers(head, lost) }) {
		t.Fatalf("the revision after the expiry covers %d..%d, want the answer's change %d alone and none of the expired %d..%d", revision.LowestSeq, revision.Seq, seq, old.LowestSeq, old.Seq)
	}
}

// askRevision is the revision the CI bucket holds head's read request of the contract at, as its
// stream's leader answers, which fails the test where it holds no request.
func (h *harness) askRevision(head cievidence.Head) uint64 {
	h.t.Helper()
	latest, err := h.ci.GetLatestFromLeader(h.giveUp, cievidence.AskKey(head))
	if err != nil || latest.Entry == nil {
		h.t.Fatalf("the CI bucket holds no read request of %s (revision %d): %v", head, latest.Revision, err)
	}
	return latest.Revision
}

// boundaryHook is a writer the Reconciler binds, with the test's hand after each read of a head's
// boundary (Writer.EvidenceSeq), the read an answer of a read request of the contract makes before
// it reads GitHub: what after does lands after the boundary and before the answer is written. Every
// call reaches the writer as it is.
type boundaryHook struct {
	Writer
	after func()
}

func (w boundaryHook) EvidenceSeq(ctx context.Context, head cievidence.Head) (uint64, error) {
	boundary, err := w.Writer.EvidenceSeq(ctx, head)
	w.after()
	return boundary, err
}

// afterBoundary runs after once, right after the next read of a head's boundary that a writer the
// Reconciler binds from now on makes (boundaryHook).
func (h *harness) afterBoundary(after func()) {
	open := h.reconciler.Open
	var once sync.Once
	h.reconciler.Open = func() (Writer, error) {
		writer, err := open()
		if err != nil {
			return nil, err
		}
		return boundaryHook{Writer: writer, after: func() { once.Do(after) }}, nil
	}
}

// A read request of the contract that a change of its head renews while Dispatch reads it -- a
// webhook the listener records after the answer read the head's boundary and before the answer is
// written -- outlives that answer: the request stands past the revision the verify loop listed, so
// the answer's delete at that revision is refused, and the next listing reads the head again and
// answers the change; that answer's delete leaves no request, and a later pass reads nothing.
func TestAReadRequestRenewedDuringItsReadIsReadAgain(t *testing.T) {
	t.Parallel()
	h := newEvidenceHarness(t, evidenceBucket())
	h.grant("statuses", "actions")
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	build := fullRun(gitHubRepository, headSHA, 1, "build", "completed", "success", "2026-11-05T02:00:00Z")
	test := fullRun(gitHubRepository, headSHA, 2, "test", "queued", "", "2026-11-05T02:01:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, build)
	head := cievidence.Head{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA}
	h.post("check_run", webhookBody("check_run", build), "d1")
	listed := h.askRevision(head)
	h.afterBoundary(func() { h.post("check_run", webhookBody("check_run", test), "d2") })
	advance := h.clockAt(harnessStart)

	h.verifyPass()

	if lines := h.answeredLines(head); len(lines) != 1 || lines[0]["complete"] != true {
		t.Fatalf("the first pass logged %v, want one complete answer", lines)
	}
	if renewed := h.askRevision(head); renewed <= listed {
		t.Fatalf("the read request stands at %d, want it renewed past the listed %d", renewed, listed)
	}
	h.github.setCheckRuns(gitHubRepository, headSHA, build, test)
	advance(ReadRequestInterval)
	h.verifyPass()
	lines := h.answeredLines(head)
	if len(lines) != 2 || lines[1]["complete"] != true || recordSeq(t, lines[1]) != h.mustEvidenceOf(head).Seq {
		t.Fatalf("the second pass left the lines %v, want a second complete answer at the record's sequence", lines)
	}
	if runs := h.mustEvidenceOf(head).Record.CheckRuns; len(runs) != 2 {
		t.Fatalf("the record holds the runs %+v, want both", runs)
	}
	if h.asked(head) {
		t.Fatal("the read request the second answer answered is still in the CI bucket")
	}
	t.Logf("in-flight source renewal: %d whole reads, %d GitHub requests",
		len(lines), number(t, lines[0], "requests")+number(t, lines[1], "requests"))
	advance(ReadRequestInterval)
	h.verifyPass()
	if lines := h.answeredLines(head); len(lines) != 2 {
		t.Fatalf("a pass after the answer logged %d answers, want none more", len(lines)-2)
	}
}

// A change of a head committed after Dispatch read the boundary of its answer -- a completion of the
// head's run that differs from the one GitHub answers, which leaves the run unresolved -- keeps the
// request through an answer that is not whole: one whose statuses list GitHub refused, one whose
// workflow runs it did not answer, and one of a head GitHub refuses (404), each answered not
// complete. The answer renews the request past the change's own renewal, the delete at the listed
// revision is refused, and the next pass answers again, with no cause past its boundary: that
// answer discharges the request, its delete leaves none, and a later pass reads nothing.
func TestAChangePastTheBoundaryKeepsTheRequestThroughAnAnswerNotWhole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, cause string
		serve       func(h *harness)
	}{
		{"the statuses list refused", "the head's statuses list was not read", func(h *harness) { h.github.refuseStatuses(gitHubRepository, headSHA) }},
		{"the workflow runs not answered", "the head's workflow runs were not read", func(h *harness) {
			h.github.answerStatus("/repos/"+gitHubRepository+"/actions/runs", http.StatusBadGateway)
		}},
		{"a head GitHub refuses", "GitHub answered 404", func(h *harness) { h.github.answerStatus(checkRunsPath, http.StatusNotFound) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newEvidenceHarness(t, evidenceBucket())
			h.grant("statuses", "actions")
			h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
			build := fullRun(gitHubRepository, headSHA, 1, "build", "completed", "success", "2026-11-05T02:00:00Z")
			h.github.setCheckRuns(gitHubRepository, headSHA, build)
			row.serve(h)
			head := cievidence.Head{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA}
			h.post("check_run", webhookBody("check_run", build), "d1")
			listed := h.askRevision(head)
			var changed uint64
			h.afterBoundary(func() {
				h.post("check_run", webhookBody("check_run", fullRun(gitHubRepository, headSHA, 1, "build", "completed", "failure", "2026-11-05T02:00:00Z")), "d2")
				changed = h.askRevision(head)
			})
			advance := h.clockAt(harnessStart)

			h.verifyPass()

			line := h.answeredLine(head)
			if cause, _ := line["cause"].(string); line["complete"] != false || !strings.Contains(cause, row.cause) {
				t.Fatalf("the answer's line is %v, want not complete, its cause naming %q", line, row.cause)
			}
			if answered := h.askRevision(head); changed <= listed || answered <= changed {
				t.Fatalf("the read request stands at %d after the change's %d past the listed %d, want the answer's renewal past the change's", answered, changed, listed)
			}
			advance(ReadRequestInterval)
			h.verifyPass()
			if lines := h.answeredLines(head); len(lines) != 2 || lines[1]["complete"] != false {
				t.Fatalf("the second pass left the lines %v, want a second answer, not complete", lines)
			}
			if h.asked(head) {
				t.Fatal("the read request the second answer discharged is still in the CI bucket")
			}
			advance(ReadRequestInterval)
			h.verifyPass()
			if lines := h.answeredLines(head); len(lines) != 2 {
				t.Fatalf("a pass after the answer logged %d answers, want none more", len(lines)-2)
			}
		})
	}
}

// A read of a head whose check runs GitHub fails to list with a 502, a failure a later read mends,
// answers nothing and keeps the request where the verify loop listed it, and the loop leaves the
// head for a wait that doubles at each failure (askFailed): a second failure a minute later waits two
// minutes, so the pass a minute after it reads nothing of the head, and the pass at the end of the
// wait answers it and deletes the request.
func TestATransientCheckRunsFailureKeepsTheRequestUnderItsBackoff(t *testing.T) {
	t.Parallel()
	h := newEvidenceHarness(t, evidenceBucket())
	h.grant("statuses", "actions")
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	build := fullRun(gitHubRepository, headSHA, 1, "build", "completed", "success", "2026-11-05T02:00:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, build)
	head := cievidence.Head{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA}
	h.post("check_run", webhookBody("check_run", build), "d1")
	listed := h.askRevision(head)
	h.github.failNext(checkRunsPath)
	h.github.failNext(checkRunsPath)
	advance := h.clockAt(harnessStart)
	const failed = "ci verify did not answer a read request of the contract: GitHub's answer for the head was not read whole"
	for i, pass := range []struct {
		reads    int
		failures int
		retry    string
	}{{1, 1, "1m0s"}, {2, 2, "2m0s"}, {2, 2, ""}} {
		if i > 0 {
			advance(ReadRequestInterval)
		}
		h.verifyPass()
		warnings := h.lines(failed)
		if reads := h.github.countPath(checkRunsPath); reads != pass.reads || len(warnings) != pass.failures || len(h.answeredLines(head)) != 0 {
			t.Fatalf("pass %d read the check runs %d times, logged %d failures and %d answers; want %d reads, %d failures and no answer",
				i+1, reads, len(warnings), len(h.answeredLines(head)), pass.reads, pass.failures)
		}
		if last := warnings[len(warnings)-1]; pass.retry != "" && (last["retry_in"] != pass.retry || number(t, last, "failures") != pass.failures) {
			t.Fatalf("pass %d logged %v, want the failure numbered %d with a retry in %s", i+1, last, pass.failures, pass.retry)
		}
		if revision := h.askRevision(head); revision != listed {
			t.Fatalf("pass %d left the read request at %d, want it at the listed %d", i+1, revision, listed)
		}
	}
	advance(ReadRequestInterval)
	h.verifyPass()
	if line := h.answeredLine(head); line["complete"] != true {
		t.Fatalf("the pass at the end of the wait logged %v, want a complete answer", line)
	}
	if h.asked(head) {
		t.Fatal("the answered read request is still in the CI bucket")
	}
}

// A read of a head whose check suites GitHub fails to list with a 502 after it answered the head's
// check runs, a failure a later read mends, answers nothing, as a failed listing of its check runs
// does: both check listings are read whole or the head was not read, so no answer of what the read
// held stands for it. The request stays where the verify loop listed it, and the loop leaves the
// head for a wait that doubles at each failure (askFailed): a second failure a minute later waits
// two minutes, so the pass a minute after it reads nothing of the head, and the pass at the end of
// the wait answers it and deletes the request.
func TestATransientCheckSuitesFailureKeepsTheRequestUnderItsBackoff(t *testing.T) {
	t.Parallel()
	h := newEvidenceHarness(t, evidenceBucket())
	h.grant("statuses", "actions")
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	build := fullRun(gitHubRepository, headSHA, 1, "build", "completed", "success", "2026-11-05T02:00:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, build)
	head := cievidence.Head{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA}
	h.post("check_run", webhookBody("check_run", build), "d1")
	listed := h.askRevision(head)
	h.github.failNext(checkSuitesPath)
	h.github.failNext(checkSuitesPath)
	advance := h.clockAt(harnessStart)
	const failed = "ci verify did not answer a read request of the contract: GitHub's answer for the head was not read whole"
	for i, pass := range []struct {
		reads    int
		failures int
		retry    string
	}{{1, 1, "1m0s"}, {2, 2, "2m0s"}, {2, 2, ""}} {
		if i > 0 {
			advance(ReadRequestInterval)
		}
		h.verifyPass()
		warnings := h.lines(failed)
		if reads := h.github.countPath(checkSuitesPath); reads != pass.reads || len(warnings) != pass.failures || len(h.answeredLines(head)) != 0 {
			t.Fatalf("pass %d read the check suites %d times, logged %d failures and %d answers; want %d reads, %d failures and no answer",
				i+1, reads, len(warnings), len(h.answeredLines(head)), pass.reads, pass.failures)
		}
		if last := warnings[len(warnings)-1]; pass.retry != "" && (last["retry_in"] != pass.retry || number(t, last, "failures") != pass.failures) {
			t.Fatalf("pass %d logged %v, want the failure numbered %d with a retry in %s", i+1, last, pass.failures, pass.retry)
		}
		if revision := h.askRevision(head); revision != listed {
			t.Fatalf("pass %d left the read request at %d, want it at the listed %d", i+1, revision, listed)
		}
	}
	advance(ReadRequestInterval)
	h.verifyPass()
	if line := h.answeredLine(head); line["complete"] != true {
		t.Fatalf("the pass at the end of the wait logged %v, want a complete answer", line)
	}
	if h.asked(head) {
		t.Fatal("the answered read request is still in the CI bucket")
	}
}

// refusingAsks is a jetstream handle of the CI state bucket that refuses each update of the key key
// while refusing holds, answering it with errRenewalRefused without sending it, as a bus that
// cannot take the write answers. The renewal of a read request is sent under its caller's context,
// through the bucket's jetstream handle (bus.KeyValue.UpdateWithin), so the writer is given a
// handle with this one in it (cistore.WithWriterStateBucket). Every other call is the handle's own.
type refusingAsks struct {
	jetstream.KeyValue
	key      string
	refusing *atomic.Bool
}

// errRenewalRefused is refusingAsks' refusal.
var errRenewalRefused = errors.New("the bus refused the read request's renewal")

func (kv refusingAsks) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if key == kv.key && kv.refusing.Load() {
		return 0, errRenewalRefused
	}
	return kv.KeyValue.Update(ctx, key, value, last)
}

// A commit status the build before writes into the head's pull request record after Dispatch read
// the boundary of its answer -- a record that keeps no GitHub id or creator of it -- is bridged into
// the head's evidence record by the answer's own write, held: a cause the answer's read did not
// cover. The answer, not complete, renews the request, so its delete at the listed revision is
// refused, and the next pass reads the status whole, ends the hold, answers complete and deletes the
// request. Where the bus refuses that renewal, the answer is no answer: the verify loop logs the
// failure, logs no answer and deletes nothing, and its next pass, past the wait, answers the head
// and deletes the request it listed. Either way a later pass reads nothing.
func TestAHoldTheAnswersOwnWriteBridgesRenewsTheRequestOrFailsTheAnswer(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		t.Run(map[bool]string{false: "the renewal lands", true: "the bus refuses the renewal"}[refused], func(t *testing.T) {
			t.Parallel()
			h := newEvidenceHarness(t, evidenceBucket())
			h.grant("statuses", "actions")
			h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
			build := fullRun(gitHubRepository, headSHA, 1, "build", "completed", "success", "2026-11-05T02:00:00Z")
			h.github.setCheckRuns(gitHubRepository, headSHA, build)
			head := cievidence.Head{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA}
			h.post("check_run", webhookBody("check_run", build), "d1")
			listed := h.askRevision(head)

			var refusing atomic.Bool
			refusing.Store(refused)
			requests := cistore.NewVerifyWatch(logging.New("writer"))
			t.Cleanup(func() { requests.End(h.natsGiveUp) })
			h.reconciler.Open = func() (Writer, error) {
				state, err := bus.OpenKeyValue(t.Context(), h.bus.Connection(), h.bus.JS(), bus.CIStateBucket)
				if err != nil {
					return nil, err
				}
				refusingState := bus.NewKeyValue(state.Legacy(), refusingAsks{KeyValue: state.WatchHandle(), key: cievidence.AskKey(head), refusing: &refusing}, state.Streams())
				writer, err := cistore.OpenWriter(h.bus.Connection(), h.bus.JS(), logging.New("writer"), requests,
					cistore.WithWriterClock(clocktest.WithNow(clock.Real(), h.ciClock.Now)), cistore.WithWriterEvidenceBucket(h.evidence),
					cistore.WithWriterStateBucket(refusingState))
				if err != nil {
					return nil, err
				}
				return writer, nil
			}
			olderRequests := cistore.NewVerifyWatch(logging.New("the build before's writer"))
			t.Cleanup(func() { olderRequests.End(h.natsGiveUp) })
			older, err := cistore.OpenWriter(h.bus.Connection(), h.bus.JS(), logging.New("the build before's writer"), olderRequests)
			if err != nil {
				t.Fatal(err)
			}
			h.afterBoundary(func() {
				if _, err := older.RecordStatus(h.ctx, contracts.StatusObservation{Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA,
					ID: "801", Context: "ci/legacy", State: "success", CreatedAt: "2026-11-05T02:01:00Z", CreatorLogin: "ci-bot", CreatorID: "9"}); err != nil {
					t.Errorf("the build before's write of the status: %v", err)
				}
			})
			advance := h.clockAt(harnessStart)

			h.verifyPass()

			if source := h.mustEvidenceOf(head); len(source.Record.Statuses) != 1 || source.Record.Statuses[0].CreatorLogin != "" || source.Complete || !source.AnswersRead {
				t.Fatalf("the first answer left the record %+v, want the status as the build before's record keeps it, held, not complete, answering the read", source)
			}
			if refused {
				if lines := h.answeredLines(head); len(lines) != 0 || !h.logged(errRenewalRefused.Error()) {
					t.Fatalf("the answer whose renewal the bus refused logged %v, want no answer and the refusal", lines)
				}
				if revision := h.askRevision(head); revision != listed {
					t.Fatalf("the failed answer left the read request at %d, want it at the listed %d", revision, listed)
				}
			} else {
				if line := h.answeredLine(head); line["complete"] != false {
					t.Fatalf("the answer's line is %v, want not complete", line)
				}
				if revision := h.askRevision(head); revision <= listed {
					t.Fatalf("the read request stands at %d, want it renewed past the listed %d", revision, listed)
				}
			}
			refusing.Store(false)
			h.github.setStatuses(gitHubRepository, headSHA, object{"id": 801, "context": "ci/legacy", "state": "success", "created_at": "2026-11-05T02:01:00Z",
				"creator": object{"login": "ci-bot", "id": 9}})
			advance(ReadRequestInterval)
			h.verifyPass()
			lines := h.answeredLines(head)
			if len(lines) == 0 || lines[len(lines)-1]["complete"] != true {
				t.Fatalf("the second pass left the lines %v, want its answer complete", lines)
			}
			if source := h.mustEvidenceOf(head); len(source.Record.Statuses) != 1 || source.Record.Statuses[0].CreatorLogin != "ci-bot" || !source.Complete {
				t.Fatalf("the second answer left the record %+v, want the status whole in it, complete", source)
			}
			if h.asked(head) {
				t.Fatal("the read request the second answer answered is still in the CI bucket")
			}
			answered := len(lines)
			advance(ReadRequestInterval)
			h.verifyPass()
			if lines := h.answeredLines(head); len(lines) != answered {
				t.Fatalf("a pass after the answer logged %d answers, want none more", len(lines)-answered)
			}
		})
	}
}

// A source redelivery or claim that renews a covered-but-held head's request while its answer is in
// flight renews it at the sequence the answer passes, for the cause the answer covers: the answer's
// delete discharges it, and no follow-up whole read is sent. Count the reads and their GitHub
// requests.
func TestRenewingACoveredButHeldHeadsRequestCostsNoFollowUpWholeRead(t *testing.T) {
	t.Parallel()
	for _, claim := range []bool{false, true} {
		t.Run(map[bool]string{false: "unchanged source redelivery", true: "accounted claim path"}[claim], func(t *testing.T) {
			t.Parallel()
			h := newEvidenceHarness(t, evidenceBucket())
			h.grant("statuses", "actions")
			h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
			run := fullRun(gitHubRepository, headSHA, 1, "build", "completed", "success", "2026-11-05T02:00:00Z")
			run["app"] = object{"id": otherApp} // Neither observation nor read supplies the slug.
			h.github.setCheckRuns(gitHubRepository, headSHA, run)
			head := cievidence.Head{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA}
			h.post("check_run", webhookBody("check_run", run), "first")
			firstSeq := h.mustEvidenceOf(head).Seq
			listed := h.askRevision(head)
			var renewed uint64
			h.afterBoundary(func() {
				defer func() { renewed = h.askRevision(head) }()
				if !claim {
					h.post("check_run", webhookBody("check_run", run), "redelivery")
					return
				}
				state := h.stateAt(gitHubRepository, 7, headSHA)
				if state == nil {
					t.Fatal("the claim has no pull record")
				}
				if _, claimed, err := h.listener.ClaimSettlement(cistore.Key(gitHubOwner, gitHubName, pullNumber, headSHA),
					state.Hash(), state.Generation, h.ciClock.Now().UnixMilli(), 0); err != nil || !claimed {
					t.Fatalf("the accounted claim answered %t, %v; want a claim while its request renews", claimed, err)
				}
			})
			advance := h.clockAt(harnessStart)
			h.verifyPass()
			if renewed <= listed {
				t.Fatalf("the in-flight renewal left the request at %d, want it past the listed %d", renewed, listed)
			}
			if h.asked(head) {
				t.Fatal("the in-flight renewal outlived the answer that covers its cause")
			}
			if source := h.mustEvidenceOf(head); source.Complete || len(source.Record.CheckRuns) != 1 || !source.Record.CheckRuns[0].Held ||
				source.Seq != firstSeq+1 {
				t.Fatalf("the covered-but-held answer left %+v, want only the answer's source change and a held run", source)
			}
			lines := h.answeredLines(head)
			t.Logf("covered-but-held renewal: %d whole read, %d GitHub requests", len(lines), number(t, lines[0], "requests"))
			advance(ReadRequestInterval)
			h.verifyPass()
			if len(h.answeredLines(head)) != 1 {
				t.Fatalf("the in-flight renewal cost %d follow-up whole reads, want none", len(h.answeredLines(head))-1)
			}
		})
	}
}
