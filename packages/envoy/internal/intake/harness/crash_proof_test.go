//go:build intake_harness && unix

package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCrashWireObserverDecodesReclaimListings(t *testing.T) {
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	for _, bucket := range []string{bus.IntakeBodiesBucket, bus.IntakeCIPendingBodiesBucket} {
		testnats.CreateObjectStoreOn(t, admin, &nats.ObjectStoreConfig{Bucket: bucket})
	}
	observer := crashStartWireObserver(t, uri)
	conn := testnats.Connect(t, observer.URL())
	t.Cleanup(conn.Close)
	ctx := testwait.Context(t)
	var before, after atomic.Int64
	observer.setBarrier(func(*nats.Msg) bool { before.Add(1); return true }, func(*nats.Msg, []byte) { after.Add(1) })
	bodiesGet := "$JS.API.STREAM.MSG.GET.OBJ_" + bus.IntakeBodiesBucket
	pendingGet := "$JS.API.STREAM.MSG.GET.OBJ_" + bus.IntakeCIPendingBodiesBucket
	bodiesFilter := "$O." + bus.IntakeBodiesBucket + ".M.>"
	pendingFilter := "$O." + bus.IntakeCIPendingBodiesBucket + ".M.>"
	request := func(subject string, fields map[string]string) {
		t.Helper()
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(raw, []byte(`\u003e`)) {
			t.Fatalf("wire request did not exercise the escaped wildcard: %s", raw)
		}
		if _, err := conn.RequestWithContext(ctx, subject, raw); err != nil {
			t.Fatalf("send real object metadata request: %v", err)
		}
	}
	request(pendingGet, map[string]string{"last_by_subj": pendingFilter})
	request(bodiesGet, map[string]string{"other": bodiesFilter})
	request(bodiesGet, map[string]string{"last_by_subj": bodiesFilter + ".other"})
	request(pendingGet, map[string]string{"last_by_subj": bodiesFilter})
	observer.mu.Lock()
	started := observer.activeReclaimStart
	observer.mu.Unlock()
	if !started.IsZero() || len(observer.snapshotReclaimPasses()) != 0 {
		t.Fatal("unrelated requests started or completed a reclaim pass")
	}
	request(bodiesGet, map[string]string{"last_by_subj": bodiesFilter})
	request(pendingGet, map[string]string{"last_by_subj": bodiesFilter, "other": pendingFilter})
	if len(observer.snapshotReclaimPasses()) != 0 {
		t.Fatal("a wildcard outside last_by_subj completed a reclaim pass")
	}
	request(pendingGet, map[string]string{"last_by_subj": pendingFilter})
	passes := observer.snapshotReclaimPasses()
	if len(passes) != 1 || passes[0].StartedAt.IsZero() || passes[0].FinishedAt.Before(passes[0].StartedAt) {
		t.Fatalf("escaped metadata listings did not complete exactly one pass: %+v", passes)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: bus.IntakeDeliveriesStream, Subjects: []string{bus.IntakeDeliveryFenceSubject}}, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	fence := nats.NewMsg(bus.IntakeDeliveryFenceSubject)
	fence.Header.Set(nats.ExpectedStreamHdr, bus.IntakeDeliveriesStream)
	fence.Header.Set(nats.ExpectedLastSubjSeqHdr, "0")
	ack, err := js.PublishMsg(fence, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	fences := observer.snapshotFences()
	if len(fences) != 1 || fences[0].Kind != "delivery" || fences[0].AckStream != ack.Stream || fences[0].AckSequence != ack.Sequence || fences[0].ExpectedLastSubjSeq != "0" {
		t.Fatalf("reclaim observation lost the fence acknowledgement: %+v", fences)
	}
	if before.Load() < 9 || before.Load() != after.Load() {
		t.Fatalf("barrier hooks did not receive all requests and replies: before=%d after=%d", before.Load(), after.Load())
	}
}

// crashReclaimLogLine is one JSON line of the processor's log, as slog writes it: its time in
// RFC 3339 with nanoseconds, here in a zone other than the pass's UTC times.
func crashReclaimLogLine(msg string, at time.Time) string {
	return fmt.Sprintf(`{"time":%q,"level":"WARN","msg":%q,"error":"intake reclaim: list bodies: timeout"}`+"\n",
		at.In(time.FixedZone("UTC+2", 2*60*60)).Format(time.RFC3339Nano), msg)
}

// A complete reclaim pass counts only where the processor's log, read whole, holds no reclaim
// failure within it: a failure logged within the pass, its two ends included, fails it; one logged
// before or after it does not; and a log not read whole, or a failure line whose time does not
// read, is an error, so it shows neither that the pass failed nor that it succeeded.
func TestCrashReclaimPassFailuresRejectOnlyAFailureWithinThePass(t *testing.T) {
	start := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	pass := crashReclaimPass{StartedAt: start, FinishedAt: start.Add(2 * time.Second)}
	other := crashReclaimLogLine("checks settlement published", start.Add(time.Second))
	within := crashReclaimLogLine(crashReclaimFailedLine, start.Add(time.Second))
	readErr := errors.New("log read interrupted")
	for _, row := range []struct {
		name     string
		log      string
		readErr  error
		failures int
		wantErr  bool
	}{
		{"no failure logged", other, nil, 0, false},
		{"a failure logged within the pass", other + within, nil, 1, false},
		{"a failure logged at the pass's start", crashReclaimLogLine(crashReclaimFailedLine, pass.StartedAt), nil, 1, false},
		{"a failure logged at the pass's end", crashReclaimLogLine(crashReclaimFailedLine, pass.FinishedAt), nil, 1, false},
		{"a failure logged before the pass", crashReclaimLogLine(crashReclaimFailedLine, pass.StartedAt.Add(-time.Nanosecond)), nil, 0, false},
		{"a failure logged after the pass", crashReclaimLogLine(crashReclaimFailedLine, pass.FinishedAt.Add(time.Nanosecond)), nil, 0, false},
		{"a log not read whole", other, readErr, 0, true},
		{"a failure within the pass in a log not read whole", within, readErr, 1, true},
		{"a failure line whose time does not read", `{"time":"later","level":"WARN","msg":"intake reclaim failed"}` + "\n", nil, 0, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rows, err := crashScanJSONLogs(strings.NewReader(row.log), "processor-1.log")
			if err != nil {
				t.Fatal(err)
			}
			failures, err := crashReclaimPassFailures(pass, rows, row.readErr)
			if len(failures) != row.failures || (err != nil) != row.wantErr {
				t.Fatalf("failures=%v error=%v, want %d failures and an error %t", failures, err, row.failures, row.wantErr)
			}
			if row.readErr != nil && !errors.Is(err, row.readErr) {
				t.Fatalf("the log's read error lost its cause: %v", err)
			}
		})
	}
}

// The wait for a reclaim pass passes over a pass whose failure the processor logged within it and
// answers the next pass, with the failed one as evidence; and it takes no pass while the
// processor's log cannot be read, but reads the log again until it can.
func TestCrashReclaimPassAwaitTakesOnlyAPassItsLogShowsSucceeded(t *testing.T) {
	start := time.Now().UTC().Add(-time.Minute)
	failed := crashReclaimPass{StartedAt: start, FinishedAt: start.Add(time.Second)}
	succeeded := crashReclaimPass{StartedAt: start.Add(10 * time.Second), FinishedAt: start.Add(11 * time.Second)}
	failureLog := crashReclaimLogLine(crashReclaimFailedLine, failed.StartedAt.Add(500*time.Millisecond))

	t.Run("a failed pass is passed over for the next", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "processor-1.log")
		if err := os.WriteFile(logPath, []byte(failureLog), 0o600); err != nil {
			t.Fatal(err)
		}
		observer := &crashWireObserver{reclaimNotify: make(chan struct{}, 1), reclaimPasses: []crashReclaimPass{failed, succeeded}}
		got, rejected := observer.awaitReclaimPassAfter(t, start.Add(-time.Second), time.Minute, logPath)
		if !got.StartedAt.Equal(succeeded.StartedAt) || len(rejected) != 1 || !rejected[0].Pass.StartedAt.Equal(failed.StartedAt) || len(rejected[0].Failures) != 1 {
			t.Fatalf("pass=%+v rejected=%+v, want the second pass and the first rejected with its one failure", got, rejected)
		}
	})

	t.Run("no pass is taken before its log is read", func(t *testing.T) {
		dir := t.TempDir()
		logPath := filepath.Join(dir, "processor-1.log")
		var written atomic.Bool
		done := make(chan struct{})
		t.Cleanup(func() { <-done })
		go func() {
			defer close(done)
			time.Sleep(1500 * time.Millisecond)
			staged := filepath.Join(dir, "staged.log")
			if err := os.WriteFile(staged, []byte(failureLog), 0o600); err != nil {
				t.Errorf("stage the processor log: %v", err)
				return
			}
			written.Store(true)
			if err := os.Rename(staged, logPath); err != nil {
				t.Errorf("place the processor log: %v", err)
			}
		}()
		observer := &crashWireObserver{reclaimNotify: make(chan struct{}, 1), reclaimPasses: []crashReclaimPass{succeeded}}
		got, rejected := observer.awaitReclaimPassAfter(t, start.Add(-time.Second), time.Minute, logPath)
		if !written.Load() {
			t.Fatal("the wait took a pass while the processor log could not be read")
		}
		if !got.StartedAt.Equal(succeeded.StartedAt) || len(rejected) != 0 {
			t.Fatalf("pass=%+v rejected=%+v, want the one pass with none rejected", got, rejected)
		}
	})
}

func TestCrashCIInspectionIncludesAcceptedCorpusHeads(t *testing.T) {
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv := testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bus.CIStateBucket})
	fixture := contracts.CIHead{Owner: "fixture", Repo: "repo", Number: "7", SHA: strings.Repeat("a", 40)}
	corpus := contracts.CIHead{Owner: "Other", Repo: "Repo", Number: "8", SHA: strings.Repeat("B", 40)}
	missing := corpus
	missing.Number = "9"
	corpusKey := crashHeadKey("Other/Repo", 8, corpus.SHA)
	missingKey := crashHeadKey("Other/Repo", 9, missing.SHA)
	entry := crashDeliveryEntry{DeliveryID: "accepted-corpus", ExpectedCIHeads: []string{corpusKey, missingKey}, ciHeads: []contracts.CIHead{corpus, missing}}
	heads, err := crashExpectedCIHeads(fixture.Owner, fixture.Repo, []ReadersHead{{Number: 7, SHA: fixture.SHA}}, []crashDeliveryEntry{entry, entry})
	if err != nil || len(heads) != 3 || heads[corpusKey] != corpus {
		t.Fatalf("collect fixture and distinct corpus identities: heads=%+v error=%v", heads, err)
	}
	put := func(head contracts.CIHead, webhookAt int64) {
		t.Helper()
		raw, err := json.Marshal(cistore.State{Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA, Generation: 1, SettledEmitted: true, Webhook: true, WebhookAt: webhookAt})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Put(cistore.Key(head.Owner, head.Repo, head.Number, head.SHA), raw); err != nil {
			t.Fatal(err)
		}
	}
	put(fixture, 10)
	put(corpus, 20)
	before := crashReadAllCIHeads(t, conn, js, heads)
	if len(before) != 2 || before[corpusKey].Owner != corpus.Owner {
		t.Fatalf("CI inspection omitted the external repository or changed its spelling: %+v", before)
	}
	if _, present := before[missingKey]; present {
		t.Fatal("CI inspection assumed a missing corpus record was present")
	}
	put(corpus, 21)
	after := crashReadAllCIHeads(t, conn, js, heads)
	if crashCIStateEqual(before[corpusKey], after[corpusKey]) {
		t.Fatal("a persisted change outside the fixture repository passed delayed-resend comparison")
	}
	for _, bad := range []crashDeliveryEntry{
		{DeliveryID: "missing-identity", ExpectedCIHeads: []string{corpusKey}},
		{DeliveryID: "malformed-key", ExpectedCIHeads: []string{"other/repo#8"}, ciHeads: []contracts.CIHead{corpus}},
		{DeliveryID: "malformed-number", ExpectedCIHeads: []string{corpusKey}, ciHeads: []contracts.CIHead{{Owner: corpus.Owner, Repo: corpus.Repo, Number: "not-a-number", SHA: corpus.SHA}}},
		{DeliveryID: "empty-owner", ExpectedCIHeads: []string{corpusKey}, ciHeads: []contracts.CIHead{{Repo: corpus.Repo, Number: corpus.Number, SHA: corpus.SHA}}},
		{DeliveryID: "wildcard-owner", ExpectedCIHeads: []string{corpusKey}, ciHeads: []contracts.CIHead{{Owner: "*", Repo: corpus.Repo, Number: corpus.Number, SHA: corpus.SHA}}},
		{DeliveryID: "conflicting-spelling", ExpectedCIHeads: []string{corpusKey, corpusKey}, ciHeads: []contracts.CIHead{corpus, {Owner: strings.ToLower(corpus.Owner), Repo: corpus.Repo, Number: corpus.Number, SHA: corpus.SHA}}},
	} {
		if _, err := crashExpectedCIHeads(fixture.Owner, fixture.Repo, nil, []crashDeliveryEntry{bad}); err == nil {
			t.Errorf("accepted malformed expected CI identity %s", bad.DeliveryID)
		}
	}
}

func TestCrashMultiEnvelopeTopicsRequireExactCopies(t *testing.T) {
	for _, row := range []struct {
		name   string
		counts map[string]int
		want   bool
	}{
		{"exact", map[string]int{"first": 1, "second": 1}, true},
		{"missing", map[string]int{"first": 1}, false},
		{"replaced", map[string]int{"first": 1, "wrong": 1}, false},
		{"duplicate", map[string]int{"first": 2, "second": 1}, false},
		{"unexpected", map[string]int{"first": 1, "second": 1, "wrong": 1}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := crashTopicsExactlyOnce([]string{"first", "second"}, row.counts); got != row.want {
				t.Fatalf("topic counts %v: accepted=%t, want %t", row.counts, got, row.want)
			}
		})
	}
}

func TestCrashJSONLogInspectionReportsIncompleteInput(t *testing.T) {
	stack := &Stack{Dir: t.TempDir()}
	if _, err := crashReadProgramJSONLogs(stack, "processor"); err == nil {
		t.Fatal("an unreadable log directory counted as complete inspection")
	}
	logs := filepath.Join(stack.Dir, "logs")
	if err := os.Mkdir(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := crashReadProgramJSONLogs(stack, "processor"); err == nil {
		t.Fatal("missing generation logs counted as complete inspection")
	}
	for name, text := range map[string]string{
		"processor-000002.log": "plain process output\n{\"msg\":\"second\",\"level\":\"ERROR\"}\n",
		"processor-000001.log": "{\"msg\":\"first\",\"level\":\"INFO\"}\nplain process output\n",
		"receiver-000001.log":  "{\"msg\":\"not a processor\"}\n",
	} {
		if err := os.WriteFile(filepath.Join(logs, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := crashReadProgramJSONLogs(stack, "processor")
	if err != nil || len(rows) != 2 || rows[0]["msg"] != "first" || rows[1]["msg"] != "second" || rows[0]["_log_file"] != "processor-000001.log" || rows[1]["_log_file"] != "processor-000002.log" {
		t.Fatalf("mixed logs lost deterministic generation order or metadata: rows=%v error=%v", rows, err)
	}
	missing := filepath.Join(logs, "absent")
	if _, err := crashReadFileJSONLogs(missing); err == nil {
		t.Fatal("an unreadable fault log counted as complete inspection")
	}
	if err := os.Symlink(missing, filepath.Join(logs, "processor-000003.log")); err != nil {
		t.Fatal(err)
	}
	rows, err = crashReadProgramJSONLogs(stack, "processor")
	if err == nil || len(rows) != 2 {
		t.Fatalf("an unreadable generation must return both diagnostics and an inspection error: rows=%v error=%v", rows, err)
	}
	readErr := errors.New("log read interrupted")
	rows, err = crashScanJSONLogs(io.MultiReader(strings.NewReader("{\"msg\":\"before read error\"}\n"), iotest.ErrReader(readErr)), "processor-read-error.log")
	if !errors.Is(err, readErr) || len(rows) != 1 || rows[0]["_log_file"] != "processor-read-error.log" {
		t.Fatalf("a scanner read error lost its cause or partial diagnostics: rows=%v error=%v", rows, err)
	}
	rows, err = crashScanJSONLogs(strings.NewReader("{\"level\":\"ERROR\"\n{\"msg\":\"after malformed JSON\"}\n"), "processor-malformed.log")
	if err == nil || len(rows) != 1 || rows[0]["msg"] != "after malformed JSON" {
		t.Fatalf("malformed JSON must retain later diagnostics without proving absence: rows=%v error=%v", rows, err)
	}
}

func TestCrashCIStateComparisonIncludesPersistedMetadata(t *testing.T) {
	before := cistore.State{Owner: "acme", Repo: "widgets", Number: "7", SHA: strings.Repeat("a", 40), Generation: 2, EmittedCount: 1, SettledEmitted: true, SettledHash: "snapshot", LastEventAt: 10, Webhook: true, WebhookAt: 11, Schema: 1, VerifiedRev: 12, VerifiedStream: 13}
	for _, row := range []struct {
		name   string
		change func(*cistore.State)
	}{
		{"owner", func(st *cistore.State) { st.Owner = "other" }},
		{"repository", func(st *cistore.State) { st.Repo = "other" }},
		{"number", func(st *cistore.State) { st.Number = "8" }},
		{"sha", func(st *cistore.State) { st.SHA = strings.Repeat("b", 40) }},
		{"last event time", func(st *cistore.State) { st.LastEventAt++ }},
		{"webhook time", func(st *cistore.State) { st.WebhookAt++ }},
		{"webhook mark", func(st *cistore.State) { st.Webhook = false }},
		{"schema", func(st *cistore.State) { st.Schema++ }},
		{"generation", func(st *cistore.State) { st.Generation++ }},
		{"emitted count", func(st *cistore.State) { st.EmittedCount++ }},
		{"settled", func(st *cistore.State) { st.SettledEmitted = false }},
		{"settled hash", func(st *cistore.State) { st.SettledHash = "other" }},
		{"overflow", func(st *cistore.State) { st.Overflowed = true }},
		{"claim", func(st *cistore.State) { st.Claim = &cistore.SettlementClaim{Generation: st.Generation, ClaimedAt: 99} }},
		{"verify stop", func(st *cistore.State) { st.VerifyStopped = "other" }},
		{"verify stop count", func(st *cistore.State) { st.VerifyStops++ }},
		{"verify retry", func(st *cistore.State) { st.VerifyRetryAt++ }},
		{"check metadata", func(st *cistore.State) {
			st.Checks = map[string]cistore.Check{"build": {AppID: "15368", ObservedAt: "2026-12-01T00:00:00Z"}}
		}},
		{"suite metadata", func(st *cistore.State) { st.Suites = map[string]cistore.Suite{"suite": {NoPullRequest: true}} }},
		{"status metadata", func(st *cistore.State) { st.Statuses = map[string]cistore.Status{"build": {ObservedAt: 99}} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			after := before
			row.change(&after)
			if crashCIStateEqual(before, after) {
				t.Fatalf("persisted %s changed unnoticed", row.name)
			}
		})
	}
	after := before
	after.VerifiedRev++
	after.VerifiedStream++
	if !crashCIStateEqual(before, after) {
		t.Fatal("a late MarkVerified answer alone changed the event state comparison")
	}
	after.WebhookAt++
	if crashCIStateEqual(before, after) {
		t.Fatal("a late verify answer hid a changed webhook time")
	}
}

func TestCrashObjectListingPreservesDeletedMetadata(t *testing.T) {
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	objects := testnats.CreateObjectStoreOn(t, conn, &nats.ObjectStoreConfig{Bucket: bus.IntakeBodiesBucket})
	if got := crashListObjects(t, js, bus.IntakeBodiesBucket); len(got) != 0 {
		t.Fatalf("empty object store: %v", got)
	}
	if _, err := objects.PutBytes("gone", []byte("deleted body")); err != nil {
		t.Fatal(err)
	}
	if err := objects.Delete("gone"); err != nil {
		t.Fatal(err)
	}
	if _, err := objects.PutBytes("live", []byte("present body")); err != nil {
		t.Fatal(err)
	}
	got := crashListObjects(t, js, bus.IntakeBodiesBucket)
	if len(got) != 2 || got[0].Name != "gone" || !got[0].Deleted || got[1].Name != "live" || got[1].Deleted {
		t.Fatalf("bounded inspection lost sorted deleted metadata: %+v", got)
	}
}

func TestCrashHeadSettlementIdentityAllowsIdenticalCopiesAndRejectsDivergentSecondCopy(t *testing.T) {
	sha := strings.Repeat("a", 40)
	ciState := cistore.State{
		Owner:          "acme",
		Repo:           "widgets",
		Number:         "7",
		SHA:            sha,
		Generation:     3,
		EmittedCount:   1,
		SettledEmitted: true,
	}
	hk := crashHeadKey("acme/widgets", 7, sha)
	dedupeKey := "github.checks.acme/widgets.pr.7." + sha + ".g3"
	eventID := "ci-settle-0123456789abcdef0123456789abcdef"
	makePayload := func(gen uint64, snapshot string) string {
		t.Helper()
		raw, err := json.Marshal(cistore.Summary{
			Repo:       "acme/widgets",
			Number:     "7",
			SHA:        sha,
			Generation: gen,
			Snapshot:   snapshot,
		})
		if err != nil {
			t.Fatalf("marshal summary: %v", err)
		}
		return string(raw)
	}
	snapshot := ciState.Hash()
	payload := makePayload(3, snapshot)
	first := crashStoredEnvelope{
		Sequence: 10,
		Subject:  "notifications.github.acme.widgets.pr.7.checks",
		Envelope: contracts.Envelope{
			EventID:       eventID,
			Source:        "github",
			SourceEventID: "src-1",
			Topic:         "notifications.github.acme.widgets.pr.7.checks",
			DedupeKey:     dedupeKey,
			Payload:       payload,
		},
	}
	second := first
	second.Sequence = 11
	second.Envelope.SourceEventID = "src-2"

	if got := crashVerifyHeadSettlementIdentity(hk, ciState, true, []crashStoredEnvelope{first}); len(got.Issues) != 0 || got.StoredCopies != 1 || got.EventID != eventID || got.DedupeKey != dedupeKey {
		t.Fatalf("single valid copy = %+v, want no issues with stored_copies=1", got)
	}
	if got := crashVerifyHeadSettlementIdentity(hk, ciState, true, []crashStoredEnvelope{first, second}); len(got.Issues) != 0 || got.StoredCopies != 2 || got.EventID != eventID || got.DedupeKey != dedupeKey {
		t.Fatalf("two identical copies = %+v, want no issues with stored_copies=2", got)
	}
	if got := crashVerifyHeadSettlementIdentity(hk, ciState, true, nil); len(got.Issues) == 0 || got.StoredCopies != 0 {
		t.Fatalf("zero copies = %+v, want issues and stored_copies=0", got)
	}

	// Copies that agree with each other but whose snapshot is not the hash of the head's CI state
	// settled another state of the head: one such copy, or two identical ones, fail.
	wrongFirst := first
	wrongFirst.Envelope.Payload = makePayload(3, "snap-1")
	wrongSecond := second
	wrongSecond.Envelope.Payload = wrongFirst.Envelope.Payload
	for _, copies := range [][]crashStoredEnvelope{{wrongFirst}, {wrongFirst, wrongSecond}} {
		got := crashVerifyHeadSettlementIdentity(hk, ciState, true, copies)
		if len(got.Issues) == 0 || got.StoredCopies != len(copies) || got.EventID != eventID || got.DedupeKey != dedupeKey {
			t.Fatalf("%d equal copies whose snapshot is not the CI state's hash = %+v, want issues with stored_copies=%d", len(copies), got, len(copies))
		}
		for _, issue := range got.Issues {
			if !strings.Contains(issue, "!= ci state hash") {
				t.Fatalf("%d equal copies whose snapshot is not the CI state's hash failed for another reason: %q", len(copies), issue)
			}
		}
	}

	for _, row := range []struct {
		name   string
		mutate func(*crashStoredEnvelope)
	}{
		{
			name: "different generation",
			mutate: func(e *crashStoredEnvelope) {
				e.Envelope.DedupeKey = "github.checks.acme/widgets.pr.7." + sha + ".g4"
				e.Envelope.Payload = makePayload(4, snapshot)
			},
		},
		{
			name: "different payload generation only",
			mutate: func(e *crashStoredEnvelope) {
				e.Envelope.Payload = makePayload(4, snapshot)
			},
		},
		{
			name: "different EventID",
			mutate: func(e *crashStoredEnvelope) {
				e.Envelope.EventID = "ci-settle-ffffffffffffffffffffffffffffffff"
			},
		},
		{
			name: "different DedupeKey",
			mutate: func(e *crashStoredEnvelope) {
				e.Envelope.DedupeKey = dedupeKey + ".random"
			},
		},
		{
			name: "different Payload",
			mutate: func(e *crashStoredEnvelope) {
				e.Envelope.Payload = makePayload(3, "snap-2")
			},
		},
		{
			name: "different Payload bytes with the state's snapshot",
			mutate: func(e *crashStoredEnvelope) {
				e.Envelope.Payload = payload + " "
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			divergent := second
			row.mutate(&divergent)
			got := crashVerifyHeadSettlementIdentity(hk, ciState, true, []crashStoredEnvelope{first, divergent})
			if len(got.Issues) == 0 || got.StoredCopies != 2 {
				t.Fatalf("%s: got %+v, want identity verification failure with stored_copies=2", row.name, got)
			}
		})
	}
}
