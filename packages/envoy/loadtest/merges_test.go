package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

func toldNothing(context.Context, githubfake.Merge) error { return nil }

type ackedFuture struct {
	msg *nats.Msg
	ok  chan *nats.PubAck
	err chan error
}

func (f ackedFuture) Ok() <-chan *nats.PubAck { return f.ok }
func (f ackedFuture) Err() <-chan error       { return f.err }
func (f ackedFuture) Msg() *nats.Msg          { return f.msg }

func capturedPublishes() (*[]*nats.Msg, func(*nats.Msg) (nats.PubAckFuture, error)) {
	var msgs []*nats.Msg
	return &msgs, func(msg *nats.Msg) (nats.PubAckFuture, error) {
		msgs = append(msgs, msg)
		f := ackedFuture{msg: msg, ok: make(chan *nats.PubAck, 1), err: make(chan error, 1)}
		f.ok <- &nats.PubAck{Stream: "ENVOY_NOTIFICATIONS"}
		return f, nil
	}
}

var mergeTestHeads = []prHead{
	{Repo: "acme/widgets", Number: 101, SHA: strings.Repeat("1", 40), State: "open"},
	{Repo: "acme/widgets", Number: 102, SHA: strings.Repeat("2", 40), State: "open"},
	{Repo: "acme/widgets", Number: 103, SHA: strings.Repeat("3", 40), State: "open"},
}

func TestTheMergesDriverPublishesAtItsRate(t *testing.T) {
	t.Parallel()
	msgs, publish := capturedPublishes()
	driver := &mergesDriver{perDay: mergesPerDayTenfold, seed: 1, workflowPath: ".github/workflows/deploy.yml",
		heads: mergeTestHeads, authors: []string{"alice"}, tell: toldNothing, publish: publish, ackWait: time.Second}
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(30 * 24 * time.Hour)
	var arrivals []time.Time
	rec := driver.run(context.Background(), from, to, func(_ context.Context, at time.Time) bool {
		if len(arrivals) > 0 && at.Before(arrivals[len(arrivals)-1]) {
			t.Fatalf("an arrival at %s came before the one at %s", at, arrivals[len(arrivals)-1])
		}
		arrivals = append(arrivals, at)
		return true
	})
	if len(arrivals) < 2 {
		t.Fatalf("30 days at %d a day gave %d arrivals", mergesPerDayTenfold, len(arrivals))
	}
	mean := arrivals[len(arrivals)-1].Sub(from).Seconds() / float64(len(arrivals))
	if math.Abs(mean-59.6) > 0.596 {
		t.Errorf("the arrivals average one merge each %.2f s over 30 days, want 59.6 s within 1%% (%d arrivals)", mean, len(arrivals))
	}
	if rec.Attempts != len(arrivals) || rec.Merges != len(arrivals) || rec.Envelopes != 2*rec.Merges || len(*msgs) != rec.Envelopes {
		t.Errorf("%d arrivals gave %d attempts, %d notified merges, %d planned envelopes and %d publishes, want one attempted and notified merge each and two envelopes a merge",
			len(arrivals), rec.Attempts, rec.Merges, rec.Envelopes, len(*msgs))
	}
	if rec.Acked != rec.Envelopes || rec.Unacked != 0 || rec.PerDay != mergesPerDayTenfold {
		t.Errorf("the record is %+v, want every envelope acknowledged at %d a day", rec, mergesPerDayTenfold)
	}

	stopped := driver.run(context.Background(), from, to, func(context.Context, time.Time) bool { return false })
	if stopped.Merges != 0 {
		t.Errorf("a run that ended before the first arrival published %d merges", stopped.Merges)
	}
}

type silentFuture struct{ msg *nats.Msg }

func (f silentFuture) Ok() <-chan *nats.PubAck { return nil }
func (f silentFuture) Err() <-chan error       { return nil }
func (f silentFuture) Msg() *nats.Msg          { return f.msg }

func TestTheMergesDriverCountsEachEnvelopeTheStreamNeverAnswers(t *testing.T) {
	t.Parallel()
	_, acked := capturedPublishes()
	silent := 0
	publish := func(msg *nats.Msg) (nats.PubAckFuture, error) {
		if silent < 2 {
			silent++
			return silentFuture{msg: msg}, nil
		}
		return acked(msg)
	}
	driver := &mergesDriver{perDay: 86_400 * 60, seed: 7, workflowPath: ".github/workflows/deploy.yml",
		heads: mergeTestHeads, authors: []string{"alice"}, tell: toldNothing, publish: publish, ackWait: 50 * time.Millisecond}
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	done := make(chan mergesRecord, 1)
	go func() {
		done <- driver.run(context.Background(), from, from.Add(5*time.Second), func(context.Context, time.Time) bool { return true })
	}()
	var rec mergesRecord
	select {
	case rec = <-done:
	case <-time.After(time.Minute):
		t.Fatal("the driver still waits on envelopes the stream never answers, a minute past its 50 ms wait")
	}
	if rec.Unacked != 2 || rec.Acked != rec.Envelopes-2 || !strings.Contains(rec.FirstError, "no acknowledgement within") {
		t.Errorf("the record is %+v; want the two envelopes the stream never answered unacknowledged and every other acknowledged", rec)
	}

	silent = 0
	driver.ackWait = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	go func() {
		done <- driver.run(ctx, from, from.Add(5*time.Second), func(context.Context, time.Time) bool { return true })
	}()
	select {
	case rec = <-done:
	case <-time.After(time.Minute):
		t.Fatal("the driver waits on the stream past the end of its run")
	}
	if rec.Unacked != 2 || !strings.Contains(rec.FirstError, "before the run ended") {
		t.Errorf("the record of a run that ended is %+v; want the two envelopes still unanswered counted", rec)
	}
}

func mergePayload(t *testing.T, msg *nats.Msg) (contracts.Envelope, map[string]string) {
	t.Helper()
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		t.Fatalf("the message on %s is not an envelope: %v", msg.Subject, err)
	}
	if err := envelope.Validate(); err != nil {
		t.Errorf("the envelope on %s is not valid: %v", msg.Subject, err)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		t.Fatalf("the payload on %s is not a flat object: %v", msg.Subject, err)
	}
	return envelope, payload
}

// Each merge publishes, in order, a pull_request envelope of kind pr with action closed and merged
// true for the next open head, by the next population author, and a workflow envelope of kind
// workflow, the completed run of the deploy workflow on main at the merge's commit (the fake's
// MergeCommitSHA); each goes on the subject the normalizer names under the notification stream's
// GitHub subjects, which Dispatch's intake filters on, with a Nats-Msg-Id of its own.
func TestTheMergesDriversEnvelopesNameAMergedCloseAndAWorkflowRun(t *testing.T) {
	t.Parallel()
	msgs, publish := capturedPublishes()
	const workflowPath = ".github/workflows/deploy.yml"
	authors := []string{"alice", "bob"}
	driver := &mergesDriver{perDay: 86_400 * 60, seed: 7, workflowPath: workflowPath, heads: mergeTestHeads, authors: authors, tell: toldNothing, publish: publish, ackWait: time.Second}
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	rec := driver.run(context.Background(), from, from.Add(5*time.Second), func(context.Context, time.Time) bool { return true })
	if rec.Merges < 4 || len(*msgs) != 2*rec.Merges {
		t.Fatalf("5 s at 60 merges a second published %d merges in %d messages, want at least 4 merges of two envelopes each", rec.Merges, len(*msgs))
	}
	ids := map[string]bool{}
	for n := range rec.Merges {
		pr, workflow := (*msgs)[2*n], (*msgs)[2*n+1]
		head := mergeTestHeads[n%len(mergeTestHeads)]
		for _, msg := range []*nats.Msg{pr, workflow} {
			id := msg.Header.Get(nats.MsgIdHdr)
			if id == "" || ids[id] {
				t.Errorf("merge %d's message on %s carries the Nats-Msg-Id %q, want one of its own", n, msg.Subject, id)
			}
			ids[id] = true
			if !strings.HasPrefix(msg.Subject, "notifications.github.") {
				t.Errorf("merge %d's message goes on %s, outside the intake's notifications.github.>", n, msg.Subject)
			}
		}
		envelope, payload := mergePayload(t, pr)
		if pr.Subject != envelope.Topic || payload["kind"] != "pr" || payload["action"] != "closed" || payload["merged"] != "true" ||
			payload["repo"] != head.Repo || payload["number"] != strconv.Itoa(head.Number) || payload["head_sha"] != head.SHA ||
			payload["author"] != authors[n%len(authors)] || payload["merge_commit_sha"] != githubfake.MergeCommitSHA(head.Repo, head.Number) {
			t.Errorf("merge %d's pr envelope on %s has %v, want kind pr, action closed, merged true, %s#%d at %s by %s", n, pr.Subject, payload, head.Repo, head.Number, head.SHA, authors[n%len(authors)])
		}
		mergeSHA := payload["merge_commit_sha"]
		envelope, payload = mergePayload(t, workflow)
		if workflow.Subject != envelope.Topic || payload["kind"] != "workflow" || payload["action"] != "completed" || payload["path"] != workflowPath ||
			payload["head_branch"] != "main" || payload["conclusion"] != "success" || payload["head_sha"] != mergeSHA || payload["repo"] != head.Repo {
			t.Errorf("merge %d's workflow envelope on %s has %v, want kind workflow, the completed run of %s on main at %s", n, workflow.Subject, payload, workflowPath, mergeSHA)
		}
	}
}

func TestMergesJSONGivesTheInstantOfTheLastPublish(t *testing.T) {
	t.Parallel()
	lastSent := func(rec mergesRecord) *time.Time {
		t.Helper()
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			LastSent *time.Time `json:"last_sent"`
		}
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		return got.LastSent
	}
	_, uri := testnats.Start(t)
	observer := testnats.Connect(t, uri)
	js, err := observer.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "MERGES_JSON", Subjects: []string{contracts.GithubTopicPrefix + ">"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	connected := make(chan *nats.Conn, 1)
	publish, transport, closeNATS, err := jetStreamPublisher(uri, nats.ConnectHandler(func(nc *nats.Conn) { connected <- nc }))
	if err != nil {
		t.Fatal(err)
	}
	defer closeNATS()
	var publisher *nats.Conn
	select {
	case publisher = <-connected:
	case <-time.After(30 * time.Second):
		t.Fatal("the publisher connection callback did not finish")
	}
	sent := 0
	var firstTaken, finalTaken *time.Time
	var beforeFinal time.Time
	send := func(msg *nats.Msg) (nats.PubAckFuture, error) {
		sent++
		if sent == 6 {
			beforeFinal = time.Now()
		}
		future, err := publish(msg)
		if err != nil {
			return nil, err
		}
		select {
		case ack := <-future.Ok():
			if _, err := publisher.Buffered(); err != nil {
				return nil, err
			}
			_, finalTaken = transport.snapshot()
			if firstTaken == nil {
				firstTaken = finalTaken
			}
			if sent == 6 {
				return silentFuture{msg: msg}, nil
			}
			ok := make(chan *nats.PubAck, 1)
			ok <- ack
			return ackedFuture{msg: msg, ok: ok, err: make(chan error, 1)}, nil
		case err := <-future.Err():
			return nil, err
		case <-time.After(5 * time.Second):
			return nil, errors.New("the real stream did not answer")
		}
	}
	driver := &mergesDriver{perDay: 86_400 * 60, seed: 7, workflowPath: ".github/workflows/deploy.yml",
		heads: mergeTestHeads, authors: []string{"alice"}, tell: toldNothing, publish: send, transport: transport, ackWait: 20 * time.Millisecond}
	scheduled := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	merges := 0
	rec := driver.run(context.Background(), scheduled, scheduled.Add(5*time.Second), func(context.Context, time.Time) bool {
		merges++
		if merges == 4 {
			closeNATS()
		}
		return true
	})
	if rec.Attempts != merges || rec.Merges != merges || rec.Envelopes != 2*merges || rec.Written != 6 || rec.Acked != 5 || rec.Unacked != 2*merges-5 ||
		firstTaken == nil || finalTaken == nil || !finalTaken.After(*firstTaken) {
		t.Fatalf("record=%+v, first transport write=%v, final transport write=%v; want six written envelopes, five acknowledgements then refused publications", rec, firstTaken, finalTaken)
	}
	info, err := js.StreamInfo("MERGES_JSON")
	if err != nil || info.State.Msgs != 6 {
		t.Fatalf("the receiver holds %+v, %v; want all six written envelopes despite the lost acknowledgement", info, err)
	}
	if got := lastSent(rec); got == nil || got.Before(beforeFinal) || !got.Equal(*finalTaken) {
		t.Errorf("merges.json last_sent=%v, want the final accepted transport write %v (at or after %s), not first %v", got, finalTaken, beforeFinal.Format(time.RFC3339Nano), firstTaken)
	}
	driver.transport = &publicationTrace{}
	none := driver.run(context.Background(), scheduled, scheduled.Add(time.Hour), func(context.Context, time.Time) bool { return false })
	if got := lastSent(none); got != nil {
		t.Errorf("a run that published nothing records its last send at %s", got)
	}
	driver.publish, driver.transport, closeNATS, err = jetStreamPublisher(uri)
	if err != nil {
		t.Fatal(err)
	}
	closeNATS()
	attempts := 0
	failed := driver.run(t.Context(), scheduled, scheduled.Add(5*time.Second), func(context.Context, time.Time) bool {
		attempts++
		return attempts == 1
	})
	if failed.Attempts != 1 || failed.Merges != 1 || failed.Envelopes != 2 || failed.Written != 0 || failed.Acked != 0 || failed.Unacked != 2 ||
		failed.FirstError == "" || lastSent(failed) != nil {
		t.Errorf("the closed publisher's record is %+v, want one notified merge, two failed envelope attempts, no writes or acknowledgements, and no last_sent", failed)
	}
	body, err := json.Marshal(failed)
	if err != nil {
		t.Fatal(err)
	}
	var counts struct {
		Attempts *int `json:"attempts"`
		Written  *int `json:"written"`
		Acked    int  `json:"acked"`
		Unacked  int  `json:"unacked"`
	}
	if err := json.Unmarshal(body, &counts); err != nil {
		t.Fatal(err)
	}
	if counts.Attempts == nil || *counts.Attempts != 1 || counts.Written == nil || *counts.Written != 0 || counts.Acked != 0 || counts.Unacked != 2 {
		t.Errorf("closed publisher JSON is %s, want one attempt, explicit zero writes and acknowledgements, and two unacknowledged envelopes", body)
	}
}

// merges.json's settings_given is the word of loadgen delivery-settings' record (-merge-settings):
// given where the record says the load test gave the copy its delivery settings, and not where it
// says the copy held its own. A run with no record, or with a file that is no record, is refused
// naming it.
func TestMergesJSONSaysTheSettingsGivenAsTheDeliverySettingsRecordSays(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	at := time.Date(2026, 12, 22, 3, 40, 0, 0, time.UTC)
	for _, given := range []bool{true, false} {
		path := filepath.Join(dir, "delivery-settings-"+strconv.FormatBool(given)+".json")
		if err := os.WriteFile(path, []byte(`{"given": `+strconv.FormatBool(given)+`, "at": "`+at.Format(time.RFC3339)+`"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		read, err := readMergeSettings(path)
		if err != nil {
			t.Fatalf("a record that says given %t: %v", given, err)
		}
		driver := &mergesDriver{perDay: mergesPerDayTenfold, seed: 1, settingsGiven: read, heads: mergeTestHeads, authors: []string{"alice"}, tell: toldNothing, ackWait: time.Second}
		rec := driver.run(context.Background(), at, at.Add(time.Hour), func(context.Context, time.Time) bool { return false })
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if rec.SettingsGiven != given || strings.Contains(string(b), `"settings_given":true`) != given {
			t.Errorf("a record that says given %t made merges.json %s, want settings_given %t", given, b, given)
		}
	}

	missing := filepath.Join(dir, "delivery-settings.json")
	if _, err := readMergeSettings(missing); err == nil || !strings.Contains(err.Error(), missing) || !strings.Contains(err.Error(), "no record of loadgen delivery-settings") {
		t.Errorf("a run with no record of delivery-settings answered %v, want a refusal naming the missing record %s", err, missing)
	}
	notRecord := filepath.Join(dir, "seeded-heads.json")
	if err := os.WriteFile(notRecord, []byte(`{"heads": []}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readMergeSettings(notRecord); err == nil || !strings.Contains(err.Error(), notRecord) {
		t.Errorf("a run whose -merge-settings is no record answered %v, want a refusal naming %s", err, notRecord)
	}
}

// Each viewer opens the Legion state of an issue that an open head's pull request belongs to and that
// the merge actor reads: a head with no issue, one of an issue Dispatch does not show it and a second
// head of one issue give no viewer an issue, and the reads stop at the last viewer's. Heads that give
// no issue at all are refused, since the viewers would hold nothing.
func TestTheViewersOpenTheOpenHeadsIssues(t *testing.T) {
	t.Parallel()
	var read []string
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/api/v2/issues/")
		read = append(read, key)
		if strings.HasPrefix(key, "HIDE-") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(dispatch.Close)
	a := newAPI(dispatch.URL, "", 1)
	heads := []prHead{{Number: 1}, {Number: 2, IssueKey: "HIDE-1"}, {Number: 3, IssueKey: "ACME-1"}, {Number: 4, IssueKey: "ACME-1"}, {Number: 5, IssueKey: "ACME-2"}, {Number: 6, IssueKey: "ACME-3"}}
	issues, err := viewedIssues(t.Context(), a, heads, 2)
	if err != nil || !slices.Equal(issues, []string{"ACME-1", "ACME-2"}) || !slices.Equal(read, []string{"HIDE-1", "ACME-1", "ACME-2"}) {
		t.Fatalf("two viewers open %v, %v after the reads %v; want ACME-1 and ACME-2, with ACME-3 not read", issues, err, read)
	}
	if issues, err := viewedIssues(t.Context(), a, heads[:2], 2); err == nil {
		t.Fatalf("heads whose one issue is hidden gave the viewers %v; want a refusal", issues)
	}
	frame, err := json.Marshal(issueViewFrame(3, "ACME-1"))
	if want := `{"sub":"merges-3","type":"subscribe","view":{"issue":"ACME-1","kind":"legion_issue"}}`; err != nil || string(frame) != want {
		t.Fatalf("viewer 3 subscribes with %s, %v; want %s", frame, err, want)
	}
}
