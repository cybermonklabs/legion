package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

func TestEveryBasePushCopyStartsBeforeTheFirstReplicaAnswers(t *testing.T) {
	t.Parallel()
	const copies = 10
	started := make(chan string, copies)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unhold := func() { releaseOnce.Do(func() { close(release) }) }
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Ref        string `json:"ref"`
			Repository struct {
				FullName string `json:"full_name"`
			} `json:"repository"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if event := r.Header.Get("X-GitHub-Event"); event != "push" || body.Ref != "refs/heads/"+webhookBase {
			t.Errorf("the sender posted a %s delivery on %q, want a push to the base", event, body.Ref)
		}
		started <- body.Repository.FullName
		if body.Repository.FullName == "acme/replica0" {
			<-release
		}
		w.Header().Set("X-Dispatch-Process", "relay-process")
		w.WriteHeader(http.StatusAccepted)
	}))
	defer listener.Close()

	defer unhold()
	replicas := make([][]prHead, copies)
	for k := range copies {
		replicas[k] = []prHead{{Repo: fmt.Sprintf("acme/replica%d", k), Number: k + 1, SHA: strings.Repeat("a", 40), State: "open"}}
	}
	arrivals := 0
	receipts := newPhaseReceiptCollector("webhooks")
	run := webhookRun{
		plan: webhookPlan{sent: []webhookPlanned{{"push", "", 1}}, total: 1}, replicas: replicas, copies: copies,
		run: 1_700_000_000, seed: 7, inflight: webhookMaxInFlight, subscriptions: &webhookSubscriptions{baseShare: 1},
		poster: webhookPoster{client: listener.Client(), listener: listener.URL, secret: "the copy's webhook secret", receipts: receipts},
		sleep: func(context.Context, time.Time) bool {
			arrivals++
			return arrivals == 1
		},
	}
	rec := &webhooksRecord{Answered: map[string]int{}, statuses: map[string]*webhooksSent{}, MergeState: &webhooksMergeState{}}
	sent := make(chan struct{})
	from := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	go func() {
		run.send(context.Background(), from, from.Add(time.Minute), rec)
		close(sent)
	}()

	posting := map[string]bool{}
	waiting := time.NewTimer(30 * time.Second)
	defer waiting.Stop()
	for len(posting) < copies {
		select {
		case repo := <-started:
			posting[repo] = true
		case <-sent:
			t.Fatalf("the sender finished while replica 0 held its answer; %d replicas had posted", len(posting))
		case <-waiting.C:
			t.Fatalf("while replica 0 held its answer, %d of %d replicas had posted: %v", len(posting), copies, posting)
		}
	}
	select {
	case <-sent:
		t.Error("the sender finished before replica 0 answered")
	default:
	}
	unhold()
	select {
	case <-sent:
	case <-time.After(30 * time.Second):
		t.Fatal("the sender did not finish once replica 0 answered")
	}
	if rec.Deliveries != copies || rec.Answered["202"] != copies || rec.Dropped != 0 || rec.MergeState.BasePushes != copies {
		t.Errorf("the record holds %d deliveries answered %v, %d dropped and %d base pushes; want %d of each, none dropped",
			rec.Deliveries, rec.Answered, rec.Dropped, rec.MergeState.BasePushes, copies)
	}
	ledger := receipts.snapshot()
	if len(ledger.Attempts) != copies {
		t.Fatalf("the phase kept %d relay attempts, want %d", len(ledger.Attempts), copies)
	}
	for _, attempt := range ledger.Attempts {
		if attempt.Writer != "webhooks" || attempt.Transport != "http-relay" || attempt.Correlation == "" || attempt.Outcome != phaseReceiptUnknown || attempt.Process != "relay-process" || attempt.ReceiptAt == nil || attempt.BeginEvent == 0 || attempt.EndEvent <= attempt.BeginEvent || attempt.SendStart.IsZero() || attempt.SendEnd.Before(attempt.SendStart) {
			t.Errorf("a relay answer gave an invalid or falsely confirmed attempt: %+v", attempt)
		}
	}
}

func TestEveryMergeCopyTellsTheFakeBeforeItsOwnEnvelopesAndNotTheOthers(t *testing.T) {
	t.Parallel()
	const copies = 10
	_, uri := testnats.Start(t)
	observer := testnats.Connect(t, uri)
	js, err := observer.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	subjects := contracts.GithubTopicPrefix + ">"
	if _, err := js.AddStream(&nats.StreamConfig{Name: "MERGE_DISPATCH", Subjects: []string{subjects}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe(subjects, "merge-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	collect := func(n int, wait time.Duration) []*nats.Msg {
		t.Helper()
		var msgs []*nats.Msg
		for deadline := time.Now().Add(wait); len(msgs) < n && time.Now().Before(deadline); {
			batch, err := sub.Fetch(n-len(msgs), nats.MaxWait(time.Second))
			if err != nil && !errors.Is(err, nats.ErrTimeout) {
				t.Fatal(err)
			}
			msgs = append(msgs, batch...)
		}
		return msgs
	}
	ids := func(msgs []*nats.Msg) []string {
		out := make([]string, 0, len(msgs))
		for _, msg := range msgs {
			out = append(out, msg.Header.Get(nats.MsgIdHdr))
		}
		slices.Sort(out)
		return out
	}

	var heads []githubfake.Head
	replicas := make([][]prHead, copies)
	var open []prHead
	for k := range copies {
		head := prHead{Repo: "acme/widgets", Number: k + 1, SHA: fmt.Sprintf("%040d", k+1), State: "open"}
		replicas[k] = []prHead{head}
		open = append(open, head)
		heads = append(heads, githubfake.Head{Repository: head.Repo, Number: head.Number, SHA: head.SHA, State: "open"})
	}
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{"acme/widgets"}, Latency: githubfake.LatencyNone, Heads: heads})
	if err != nil {
		t.Fatal(err)
	}
	told := make(chan int, copies)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unhold := func() { releaseOnce.Do(func() { close(release) }) }
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != githubfake.MergesPath {
			fake.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var merge githubfake.Merge
		if err := json.Unmarshal(body, &merge); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		told <- merge.Number
		if merge.Number == 1 {
			<-release
		}
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		fake.ServeHTTP(w, r)
	}))
	defer github.Close()
	defer unhold()

	publish, transport, closeNATS, err := jetStreamPublisher(uri)
	if err != nil {
		t.Fatal(err)
	}
	defer closeNATS()
	arrivals := 0
	driver := &mergesDriver{
		perDay: 86_400, seed: 7, workflowPath: ".github/workflows/deploy.yml", heads: open, authors: []string{"alice"},
		copies: copies, replicas: replicas, publish: publish, transport: transport, ackWait: 30 * time.Second,
		receipts: newPhaseReceiptCollector("run"),
		tell: func(ctx context.Context, m githubfake.Merge) error {
			return githubfake.TellMerge(ctx, github.Client(), github.URL, m)
		},
	}
	from := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	done := make(chan mergesRecord, 1)
	go func() {
		done <- driver.run(context.Background(), from, from.Add(time.Minute), func(context.Context, time.Time) bool {
			arrivals++
			return arrivals == 1
		})
	}()

	telling := map[int]bool{}
	waiting := time.NewTimer(30 * time.Second)
	defer waiting.Stop()
	for len(telling) < copies {
		select {
		case number := <-told:
			telling[number] = true
		case rec := <-done:
			t.Fatalf("the driver ended with %+v while copy 1 held its notification; %d copies had told the fake", rec, len(telling))
		case <-waiting.C:
			t.Fatalf("while copy 1 held its notification, %d of %d copies had told the fake: %v", len(telling), copies, telling)
		}
	}

	var want []string
	for k := 1; k < copies; k++ {
		id := fmt.Sprintf("loadgen-merge-%d-%d", from.Unix(), k)
		want = append(want, id+"-pr", id+"-workflow")
	}
	slices.Sort(want)
	others := collect(len(want), 30*time.Second)
	if got := ids(others); !slices.Equal(got, want) {
		t.Fatalf("while copy 1 held its notification, the stream took %v; want each other copy's two envelopes %v", got, want)
	}
	if extra := collect(1, time.Second); len(extra) != 0 {
		t.Errorf("copy 1 published %v before its own notification was answered", ids(extra))
	}

	unhold()
	var rec mergesRecord
	select {
	case rec = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the driver did not finish once copy 1's notification was answered")
	}
	if rec.Attempts != copies || rec.Merges != copies || rec.Envelopes != 2*copies || rec.Acked != 2*copies || rec.Unacked != 0 {
		t.Errorf("the record is %+v; want %d attempted merges, each told to the fake and its two envelopes acknowledged", rec, copies)
	}
	if rec.PhaseReceipts == nil || len(rec.PhaseReceipts.Attempts) != 2*copies {
		t.Fatalf("the phase's receipt ledger is %+v, want %d independent NATS attempts", rec.PhaseReceipts, 2*copies)
	}
	for _, attempt := range rec.PhaseReceipts.Attempts {
		if attempt.Writer != "merges" || attempt.Transport != "nats" || attempt.Correlation == "" || attempt.Outcome != phaseReceiptUnknown || attempt.Process != "" || attempt.ReceiptAt != nil || attempt.Error != "consumer not observed" || attempt.BeginEvent == 0 || attempt.EndEvent <= attempt.BeginEvent || attempt.SendStart.IsZero() || attempt.SendEnd.Before(attempt.SendStart) {
			t.Errorf("a NATS acknowledgement gave an invalid or falsely confirmed attempt: %+v", attempt)
		}
	}
	first := fmt.Sprintf("loadgen-merge-%d-0", from.Unix())
	last := []string{first + "-pr", first + "-workflow"}
	slices.Sort(last)
	if got := ids(collect(2, 30*time.Second)); !slices.Equal(got, last) {
		t.Errorf("once copy 1's notification was answered the stream took %v, want its own two envelopes %v", got, last)
	}
}

func TestTheMergeReportBoundsPublisherWritesThroughItsFinalClose(t *testing.T) {
	t.Parallel()
	receipts := newPhaseReceiptCollector("run")
	tail := receipts.begin("merges", "nats", "", "publisher-tail", time.Now().UTC())
	opened := phaseEvent()
	attempt := receipts.begin("merges", "nats", "", "envelope", time.Now().UTC())
	receipts.finish(attempt, time.Now().UTC(), errors.New("consumer not observed"))
	record := make(chan mergesRecord, 1)
	stale := receipts.snapshot()
	record <- mergesRecord{PhaseReceipts: &stale}
	trace := &publicationTrace{}
	var closed uint64
	var finalWrite time.Time
	run := &mergesRun{
		driver: &mergesDriver{receipts: receipts, transport: trace},
		views:  &deliveryViews{}, record: record, tailReceipt: tail,
		close: func() {
			finalWrite = time.Now()
			trace.wrote(finalWrite, 1)
			closed = phaseEvent()
		},
	}
	out := t.TempDir()
	run.finish(out, log.New(io.Discard, "", 0))
	data, err := os.ReadFile(filepath.Join(out, mergesFile))
	if err != nil {
		t.Fatal(err)
	}
	var got mergesRecord
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.LastSent == nil || !got.LastSent.Equal(finalWrite) {
		t.Errorf("merges.json last_sent=%v, want the write during final close at %v", got.LastSent, finalWrite)
	}
	if got.Written != 1 {
		t.Errorf("merges.json written=%d, want the publication write during final close", got.Written)
	}
	if got.PhaseReceipts == nil || got.PhaseReceipts.Domain != "run" || len(got.PhaseReceipts.Attempts) != 2 {
		t.Fatalf("merges.json kept %+v, want the run ledger including the final publisher tail", got.PhaseReceipts)
	}
	for _, kept := range got.PhaseReceipts.Attempts {
		if kept.Correlation != "publisher-tail" {
			continue
		}
		if kept.BeginEvent >= opened || kept.EndEvent <= closed || kept.SendStart.IsZero() || kept.SendEnd.Before(finalWrite) ||
			kept.Outcome != phaseReceiptUnknown || kept.Process != "" || kept.ReceiptAt != nil || kept.Error != "consumer not observed" {
			t.Errorf("the publisher tail does not enclose open through final close as unknown: %+v (open event %d, close event %d, final write %s)", kept, opened, closed, finalWrite.Format(time.RFC3339Nano))
		}
		return
	}
	t.Fatal("merges.json omitted the publisher-tail attempt")
}

// The records of the sender and of the merges driver count the deliveries that send a made-up pull
// request id, since the copy holds none for the head: those of the events that carry the pull
// request, and no other event's.
func TestTheRecordsCountTheDeliveriesWithMadeUpIDs(t *testing.T) {
	t.Parallel()
	held := prHead{Repo: "acme/widgets", Number: 1, SHA: strings.Repeat("a", 40), State: "open", RepositoryID: 11, PullRequestID: 12}
	bare := prHead{Repo: "acme/widgets", Number: 2, SHA: strings.Repeat("b", 40), State: "open", RepositoryID: 11}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer listener.Close()
	from := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	atOnce := func(context.Context, time.Time) bool { return true }
	for _, tc := range []struct {
		event  string
		head   prHead
		madeUp bool
	}{{"pull_request", held, false}, {"pull_request", bare, true}, {"pull_request_review", bare, true}, {"check_run", bare, false}} {
		run := webhookRun{plan: webhookPlan{sent: []webhookPlanned{{tc.event, "completed", 1}}, total: 1}, replicas: [][]prHead{{tc.head}},
			copies: 1, run: 1, seed: 7, inflight: 1 << 20, poster: webhookPoster{client: listener.Client(), listener: listener.URL, secret: "s"}, sleep: atOnce}
		rec := &webhooksRecord{Answered: map[string]int{}, statuses: map[string]*webhooksSent{}}
		run.send(t.Context(), from, from.Add(time.Minute), rec)
		want := 0
		if tc.madeUp {
			want = rec.Deliveries
		}
		if rec.Deliveries == 0 || rec.MadeUpIDs != want {
			t.Errorf("%d deliveries of %s about #%d count %d with made-up ids, want %d", rec.Deliveries, tc.event, tc.head.Number, rec.MadeUpIDs, want)
		}
	}
	_, publish := capturedPublishes()
	driver := &mergesDriver{perDay: 86_400 * 60, seed: 7, workflowPath: ".github/workflows/deploy.yml", heads: []prHead{held, bare},
		authors: []string{"alice"}, tell: toldNothing, publish: publish, ackWait: time.Second}
	if rec := driver.run(t.Context(), from, from.Add(5*time.Second), atOnce); rec.Merges < 2 || rec.MadeUpIDs != rec.Merges/2 {
		t.Errorf("%d merges, every second one of a head without ids, count %d with made-up ids, want %d", rec.Merges, rec.MadeUpIDs, rec.Merges/2)
	}
}

func TestTheWebhookCommandWaitsForItsProbeAndPersistsTheJoinedTail(t *testing.T) {
	t.Parallel()
	doc, _, err := readMixFile(mixFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, value any) string {
		t.Helper()
		path := filepath.Join(dir, name)
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	secret := filepath.Join(dir, "secret")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	rates := webhookRates{From: doc.Source.From, To: doc.Source.To, Source: "fixture",
		Deliveries: []webhookRate{{Event: "check_run", Action: "completed", Count: 8_640_000}}}
	heads := seededHeads{Multiple: 2, Written: 1,
		Heads: []prHead{{Repo: "acme/widgets", Number: 1, SHA: strings.Repeat("a", 40), State: "open", IssueKey: "FIXT-1"}}}
	dispatched := make(chan uint64, 1000)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		dispatched <- phaseEvent()
		w.Header().Set("X-Dispatch-Process", "relay-process")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	probeDir, err := os.MkdirTemp("/tmp", "sender-probe-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(probeDir) }()
	socket := filepath.Join(probeDir, "probe.sock")
	defer func() { _ = phaseProbeRead(socket) }()
	out := filepath.Join(dir, "webhooks.json")
	args := []string{"-listener", server.URL, "-secret-file", secret,
		"-rates", write("rates.json", rates), "-mix", mixFixtureFile, "-heads", write("heads.json", heads),
		"-copy", copyFixtureFile, "-hour", "day", "-duration", "100ms", "-phase-copies", "1",
		"-phase-probe", socket, "-out", out}
	done := make(chan error, 1)
	go func() { done <- sendWebhooks(context.Background(), args) }()
	if err := testwait.Until(t, "the webhook command's phase probe to listen", func() (error, bool) {
		_, err := os.Stat(socket)
		return err, err == nil
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("the command ended before its first causal sample: %v", err)
	case event := <-dispatched:
		t.Fatalf("the command dispatched event %d before its first causal sample", event)
	default:
	}
	if sample := phaseProbeRead(socket); strings.HasPrefix(sample, "error ") {
		t.Fatal(sample)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the webhook command did not join after its phase window")
	}
	final, err := os.ReadFile(socket + ".final")
	if err != nil {
		t.Fatal(err)
	}
	counter, err := strconv.ParseUint(strings.TrimSpace(string(final)), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var record webhooksRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if record.Deliveries == 0 || record.PhaseReceipts == nil || record.PhaseReceipts.Domain != "webhooks" ||
		len(record.PhaseReceipts.Attempts) != record.Deliveries {
		t.Fatalf("the command kept %+v, want a phase receipt for every joined dispatch", &record)
	}
	for _, attempt := range record.PhaseReceipts.Attempts {
		if attempt.BeginEvent == 0 || attempt.EndEvent <= attempt.BeginEvent || counter < attempt.EndEvent ||
			attempt.Outcome != phaseReceiptUnknown || attempt.Process != "relay-process" || attempt.ReceiptAt == nil {
			t.Errorf("the final counter %d does not enclose a correctly unconfirmed relay dispatch: %+v", counter, attempt)
		}
	}
	if _, err := os.Stat(socket); !os.IsNotExist(err) {
		t.Errorf("the stopped probe socket remains or failed to stat: %v", err)
	}
	bad := slices.Clone(args)
	bad = append(bad, "-phase-probe", filepath.Join(probeDir, "missing", "probe.sock"))
	before := len(dispatched)
	if err := sendWebhooks(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "serve the phase probe") {
		t.Errorf("a probe under a missing directory answered %v, want the probe startup refusal", err)
	}
	if got := len(dispatched); got != before {
		t.Errorf("the command dispatched %d deliveries after its probe failed, want none", got-before)
	}
}
