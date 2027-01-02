package lanerepair

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	repairRepo = "octo-org/octo-repo"
	repairSHA  = "6dcb09b5b57875f334f61aebed695e2e4193db5e"
	// repairSubject is octo-org/octo-repo's repair subject.
	repairSubject = "notifications.github.octo-org.octo-repo.ci.repair"
)

type repairRig struct {
	publisher  *Publisher
	js         nats.JetStreamContext
	mu         sync.Mutex
	runs       map[int64]string
	reads      []string
	callers    []string
	duringRead func()
}

func (p *Publisher) Repair(ctx context.Context, o Object, f Fields, callerKind string) ([]envoybustest.StoredAck, error) {
	r, err := p.Read(ctx, o, callerKind)
	if err != nil {
		return nil, err
	}
	return p.PublishRead(ctx, r, f)
}

func newRepairRig(t *testing.T, change func(*nats.StreamConfig), mint ...http.HandlerFunc) *repairRig {
	t.Helper()
	client, err := envoybustest.ConnectOwningStream([]string{testnats.URL(t)}, envoybustest.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	rig := &repairRig{js: client.JS(), runs: map[int64]string{}}
	if err := envoybustest.ProvisionCIEvidence(rig.js, 1); err != nil {
		t.Fatal(err)
	}
	config := ciEventsConfig(t)
	if change != nil {
		change(&config)
	}
	if _, err := rig.js.UpdateStream(&config, testnats.MaxWait(t)); err != nil {
		t.Fatalf("configure %s: %v", config.Name, err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":1,"app_slug":"lanerepair-test","permissions":{"checks":"read","metadata":"read"}}`))
	})
	mintToken := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_lanerepair","expires_at":%q,"permissions":{"checks":"read","metadata":"read"}}`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	}
	if len(mint) != 0 {
		mintToken = mint[0]
	}
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", mintToken)
	mux.HandleFunc("GET /repos/{owner}/{repo}/check-runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		rig.mu.Lock()
		rig.reads = append(rig.reads, r.URL.Path)
		body, known := rig.runs[id]
		during := rig.duringRead
		rig.mu.Unlock()
		if during != nil {
			during()
		}
		if !known || r.PathValue("owner")+"/"+r.PathValue("repo") != repairRepo {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(body))
	})
	base := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	counter := githubrate.NewCounter()
	counter.SetRecorder(func(call githubrate.Call) {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		rig.callers = append(rig.callers, call.Caller)
	})
	_, key := githubtest.Key(t)
	gh, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.lanerepair", PEM: key}, base,
		githubapp.WithRateCounter(counter), githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	if err != nil {
		t.Fatalf("new GitHub client: %v", err)
	}
	rig.publisher = &Publisher{GitHub: gh, Bus: client, Readers: map[string]Reader{contracts.GithubCheckRun: ReadCheckRun}}
	return rig
}

// ciEventsConfig gives the notification stream a test-sized byte limit.
func ciEventsConfig(t *testing.T) nats.StreamConfig {
	t.Helper()
	config := envoybustest.StreamConfig()
	config.Replicas, config.MaxBytes = 1, 1<<20
	return config
}

type stored struct {
	subject, id, sourceEventID string
	payload                    map[string]json.RawMessage
}

// messages are the messages the notification stream holds, oldest first, from the sequence from on.
func (r *repairRig) messages(t *testing.T, from uint64) []stored {
	t.Helper()
	info, err := r.js.StreamInfo(testnatsstream.NotificationsStream, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	var held []stored
	for seq := max(from, info.State.FirstSeq); seq <= info.State.LastSeq && info.State.Msgs > 0; seq++ {
		msg, err := r.js.GetMsg(testnatsstream.NotificationsStream, seq, testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("read the message at %d: %v", seq, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Fatalf("decode the envelope at %d: %v", seq, err)
		}
		payload := map[string]json.RawMessage{}
		if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
			t.Fatalf("decode the payload at %d: %v", seq, err)
		}
		held = append(held, stored{subject: msg.Subject, id: msg.Header.Get(nats.MsgIdHdr), sourceEventID: item.SourceEventID, payload: payload})
	}
	return held
}

// state is the notification stream's last sequence and its epoch (microseconds, bus.StreamEpoch).
func (r *repairRig) state(t *testing.T) (uint64, int64) {
	t.Helper()
	return r.stateOf(t, testnatsstream.NotificationsStream)
}

func (r *repairRig) copies(t *testing.T) (uint64, int64) {
	t.Helper()
	return r.stateOf(t, cievidence.CopiesStream)
}

func (r *repairRig) stateOf(t *testing.T, stream string) (uint64, int64) {
	t.Helper()
	info, err := r.js.StreamInfo(stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return info.State.LastSeq, envoybustest.StreamEpoch(info.Created)
}

func (r *repairRig) store(body string) error {
	copySubject := contracts.GithubCICopySubject("octo-org", "octo-repo", contracts.GithubWorkflowJob, "completed")
	for _, subject := range []string{contracts.GitHubCICopyReferenceStreamSubject(copySubject), copySubject} {
		if _, err := r.js.Publish(subject, []byte(body)); err != nil {
			return err
		}
	}
	return nil
}

func (r *repairRig) seed(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		if err := r.store(`{"seed":` + strconv.Itoa(i) + `}`); err != nil {
			t.Fatalf("seed the streams: %v", err)
		}
	}
}

func member[T any](t *testing.T, m stored, name string) T {
	t.Helper()
	var v T
	raw, held := m.payload[name]
	if !held {
		t.Fatalf("the message %s holds no %s: %v", m.id, name, m.payload)
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode %s of %s: %v", name, m.id, err)
	}
	return v
}

// checkRunAnswer is GitHub's answer to a read of check run id, with an output text.
func checkRunAnswer(id int64) string {
	return fmt.Sprintf(`{"id":%d,"name":"build","head_sha":%q,"status":"completed","conclusion":"success",`+
		`"output":{"title":"Build passed","summary":"all green","text":"a long text no reader keeps","annotations_count":0},`+
		`"app":{"id":15368,"slug":"github-actions"},"check_suite":{"id":900}}`, id, repairSHA)
}

// Each read the repair publisher makes is published under its own id: one GET of the check run
// under the caller kind given, one message on the repository's repair subject whose id ends in the
// read's time and whose payload holds GitHub's answer without output.text, with the copy stream's last
// sequence when the read began as its boundary: the stand-in stores one more message on each stream
// while it answers the read, so a boundary read after GitHub's answer names that message instead.
// A second read of the same answer publishes a second message. A read GitHub answers 404 publishes
// one message with status 404, reason read_failed and no body. A reader that answers three
// answers publishes three messages.
func TestTheRepairPublisherPublishesEachReadUnderItsOwnID(t *testing.T) {
	rig := newRepairRig(t, nil)
	rig.runs[7001] = checkRunAnswer(7001)
	rig.seed(t, 3)
	ctx := testwait.Context(t)
	object := Object{Kind: contracts.GithubCheckRun, Repo: repairRepo, HeadSHA: repairSHA, ID: 7001}
	fields := Fields{Reason: contracts.RepairOverdue, Need: "1"}
	rig.duringRead = func() {
		if err := rig.store(`{"during":"the read"}`); err != nil {
			t.Errorf("store a message during the read: %v", err)
		}
	}

	var reads []stored
	for range 2 {
		boundary, epoch := rig.copies(t)
		before, _ := rig.state(t)
		acks, err := rig.publisher.Repair(ctx, object, fields, "ci_repair")
		if err != nil || len(acks) != 1 {
			t.Fatalf("Repair = %v, %v; want one acknowledgement", acks, err)
		}
		if acks[0].Sequence != before+2 {
			t.Fatalf("the read's answer is at %d, want %d: the notification stream held %d when the read began and the stand-in stored one message during it", acks[0].Sequence, before+2, before)
		}
		held := rig.messages(t, acks[0].Sequence)
		if len(held) != 1 {
			t.Fatalf("the read stored %d messages, want one", len(held))
		}
		m := held[0]
		readAt := member[time.Time](t, m, "read_at")
		if want := fmt.Sprintf("repair:check_run:%s:7001:%d", repairRepo, readAt.UnixNano()); m.id != want || m.subject != repairSubject {
			t.Fatalf("the read is on %s under %q, want %s under %q", m.subject, m.id, repairSubject, want)
		}
		if got := member[uint64](t, m, "boundary"); got != boundary {
			t.Errorf("boundary = %d, want the copy stream's last sequence when the read began, %d", got, boundary)
		}
		if got := member[int64](t, m, "boundary_epoch"); got != epoch {
			t.Errorf("boundary_epoch = %d, want the copy stream's epoch %d", got, epoch)
		}
		if member[int](t, m, "status") != http.StatusOK || member[string](t, m, "reason") != contracts.RepairOverdue || member[string](t, m, "need") != "1" {
			t.Errorf("status %d, reason %q, need %q: want 200, overdue and 1", member[int](t, m, "status"), member[string](t, m, "reason"), member[string](t, m, "need"))
		}
		body := member[map[string]json.RawMessage](t, m, "body")
		output := map[string]json.RawMessage{}
		if err := json.Unmarshal(body["output"], &output); err != nil {
			t.Fatalf("decode the answer's output: %v", err)
		}
		if _, held := output["text"]; held || string(output["title"]) != `"Build passed"` || string(output["summary"]) != `"all green"` || string(body["id"]) != "7001" {
			t.Errorf("the published answer is %s, want GitHub's answer with output.text removed and the rest kept", m.payload["body"])
		}
		reads = append(reads, m)
	}
	if reads[0].id == reads[1].id {
		t.Fatalf("two reads were published under one id %q", reads[0].id)
	}
	rig.mu.Lock()
	gets, callers := slices.Clone(rig.reads), slices.Clone(rig.callers)
	rig.mu.Unlock()
	if want := []string{"/repos/octo-org/octo-repo/check-runs/7001", "/repos/octo-org/octo-repo/check-runs/7001"}; !slices.Equal(gets, want) {
		t.Fatalf("GitHub was asked for %v, want one GET of the check run for each read", gets)
	}
	for _, caller := range callers {
		if caller != "ci_repair" {
			t.Fatalf("GitHub's calls were counted under %v, want every one under ci_repair", callers)
		}
	}

	// A read GitHub answers 404: one message, status 404, no body.
	acks, err := rig.publisher.Repair(ctx, Object{Kind: contracts.GithubCheckRun, Repo: repairRepo, HeadSHA: repairSHA, ID: 404}, fields, "ci_repair")
	if err != nil || len(acks) != 1 {
		t.Fatalf("Repair of a missing run = %v, %v; want one acknowledgement", acks, err)
	}
	missing := rig.messages(t, acks[0].Sequence)
	if len(missing) != 1 || member[int](t, missing[0], "status") != http.StatusNotFound || member[string](t, missing[0], "reason") != contracts.RepairReadFailed {
		t.Fatalf("the 404 read published %v, want one message of status 404 and reason read_failed", missing)
	}
	if _, held := missing[0].payload["body"]; held || member[string](t, missing[0], "phase") != contracts.RepairPhaseObject {
		t.Fatalf("the 404 read's payload is %v, want no body and phase object", missing[0].payload)
	}

	// A reader of three answers: three messages.
	rig.publisher.Readers[SuiteRuns] = func(_ context.Context, _ *githubapp.Client, _ string, o Object) ([]Answer, error) {
		var answers []Answer
		for id := int64(1); id <= 3; id++ {
			answers = append(answers, Answer{Kind: contracts.GithubCheckRun, ID: id, Status: http.StatusOK, Body: json.RawMessage(checkRunAnswer(id))})
		}
		return answers, nil
	}
	acks, err = rig.publisher.Repair(ctx, Object{Kind: SuiteRuns, Repo: repairRepo, HeadSHA: repairSHA, ID: 900, Attempt: 1}, Fields{Reason: contracts.RepairSuiteShort, Need: "3", ListingResult: contracts.ListingChanged}, "ci_repair")
	if err != nil || len(acks) != 3 {
		t.Fatalf("Repair of a listing = %v, %v; want three acknowledgements", acks, err)
	}
	if listed := rig.messages(t, acks[0].Sequence); len(listed) != 3 {
		t.Fatalf("the listing stored %d messages, want three", len(listed))
	}
}

// A token mint GitHub refuses with a 429 publishes no repair answer: the repair gets GitHub's rate
// limit, and the stream is as it was. The limit is marked incomplete where GitHub cut the body off,
// also when the JSON ends early at a clean end of the transfer, and not where the 429 is whole.
func TestTheRepairPublisherDoesNotPublishACutOffTokenRefusal(t *testing.T) {
	for _, row := range []struct {
		name   string
		cutOff bool
		framed bool
	}{
		{"cut off", true, false},
		{"unfinished JSON at a clean end of the transfer", true, true},
		{"whole", false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := `{"message":"Too Many Requests"}`
			if row.framed {
				body = `{"message":`
			}
			rig := newRepairRig(t, nil, func(w http.ResponseWriter, _ *http.Request) {
				if row.cutOff && !row.framed {
					w.Header().Set("Content-Length", strconv.Itoa(len(body)+100))
				}
				w.Header().Set("Retry-After", "30")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, body)
			})
			rig.seed(t, 1)
			before, _ := rig.state(t)
			object := Object{Kind: contracts.GithubCheckRun, Repo: repairRepo, HeadSHA: repairSHA, ID: 7001}
			acks, err := rig.publisher.Repair(testwait.Context(t), object, Fields{Reason: contracts.RepairOverdue, Need: "1"}, "ci_repair")
			if after, _ := rig.state(t); after != before || len(acks) != 0 {
				t.Errorf("the token refusal published a repair answer: sequence %d -> %d, acknowledgements %v", before, after, acks)
			}
			if limited, ok := githubapp.AsRateLimit(err); !ok || limited.Held || limited.Incomplete != row.cutOff || limited.Status != http.StatusTooManyRequests {
				t.Fatalf("Repair error = %v, want a fresh rate limit with GitHub's 429, marked incomplete: %t", err, row.cutOff)
			}
		})
	}
}

func TestReadInEpochRefusesAnotherEpochBeforeItsClaimAndItsRead(t *testing.T) {
	rig := newRepairRig(t, nil)
	rig.runs[7001] = checkRunAnswer(7001)
	rig.seed(t, 1)
	_, current := rig.copies(t)
	object := Object{Kind: contracts.GithubCheckRun, Repo: repairRepo, HeadSHA: repairSHA, ID: 7001}
	for _, row := range []struct {
		name  string
		epoch int64
		reads int
	}{
		{"no epoch", 0, 0},
		{"an earlier epoch", current - 1, 0},
		{"the stream's epoch", current, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			claims := 0
			_, sent, err := rig.publisher.ReadInEpoch(testwait.Context(t), object, "ci_repair", row.epoch, func(uint64) (bool, error) {
				claims++
				return true, nil
			})
			rig.mu.Lock()
			reads := len(rig.reads)
			rig.mu.Unlock()
			if (err == nil) != (row.reads == 1) || sent != (row.reads == 1) || claims != row.reads || reads != row.reads {
				t.Errorf("ReadInEpoch with epoch %d of a stream of epoch %d: error %v, sent %t, %d claims and %d reads of GitHub, want %d of each",
					row.epoch, current, err, sent, claims, reads, row.reads)
			}
		})
	}
}

// A read's position orders its answer against the messages of the stream, and a whole commit counts as read
// once its answers are applied. A position from the old copy of a server that sees no leader would place
// the answer before facts that it is newer than. So the read asks GitHub nothing. Mutant: the read takes its
// position from any answer.
func TestAReadTakesNoPositionFromAnAnswerThatNamesNoLeader(t *testing.T) {
	rig := newRepairRig(t, nil)
	rig.runs[7001] = checkRunAnswer(7001)
	rig.seed(t, 1)
	url := testnats.ChangeAnswersOn(t, rig.publisher.Bus.Connection().ConnectedUrl(), "$JS.API.STREAM.INFO."+cievidence.CopiesStream,
		func(_ []byte, answer map[string]any) error {
			answer["cluster"] = map[string]any{"name": "envoy-nats"}
			return nil
		})
	client, err := envoybustest.Connect([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	rig.publisher.Bus = client
	_, err = rig.publisher.Read(testwait.Context(t), Object{Kind: contracts.GithubCheckRun, Repo: repairRepo, HeadSHA: repairSHA, ID: 7001}, "ci_repair")
	rig.mu.Lock()
	reads := len(rig.reads)
	rig.mu.Unlock()
	if !errors.Is(err, envoybustest.ErrNotFromLeader) || reads != 0 {
		t.Errorf("a read on an answer that names no leader = %v after %d reads of GitHub, want %v and none", err, reads, envoybustest.ErrNotFromLeader)
	}
}

// A listing is read with nothing published, then published by PublishRead with the need on each
// message and the boundary's epoch, and only the last message carries listing_last true and the
// listing's outcome.
func TestPublishReadSetsNeedOnEachAnswerAndTheListingOutcomeOnTheLast(t *testing.T) {
	rig := newRepairRig(t, nil)
	rig.seed(t, 2)
	rig.publisher.Readers[SuiteRuns] = func(_ context.Context, _ *githubapp.Client, _ string, o Object) ([]Answer, error) {
		var answers []Answer
		for id := int64(1); id <= 3; id++ {
			answers = append(answers, Answer{Kind: contracts.GithubCheckRun, ID: id, Status: http.StatusOK, Body: json.RawMessage(checkRunAnswer(id))})
		}
		return answers, nil
	}
	ctx := testwait.Context(t)
	before, _ := rig.state(t)
	_, epoch := rig.copies(t)
	read, err := rig.publisher.Read(ctx, Object{Kind: SuiteRuns, Repo: repairRepo, HeadSHA: repairSHA, ID: 900, Attempt: 2}, "ci_repair")
	if err != nil || len(read.Answers) != 3 {
		t.Fatalf("Read = %+v, %v; want three answers", read, err)
	}
	if after, _ := rig.state(t); after != before {
		t.Fatalf("Read moved the stream from %d to %d, want nothing published", before, after)
	}
	acks, err := rig.publisher.PublishRead(ctx, read, Fields{Reason: contracts.RepairSuiteShort, Need: "3", ListingResult: contracts.ListingChanged})
	if err != nil || len(acks) != 3 {
		t.Fatalf("PublishRead = %v, %v; want three acknowledgements", acks, err)
	}
	held := rig.messages(t, before+1)
	if len(held) != 3 {
		t.Fatalf("PublishRead stored %d messages, want three", len(held))
	}
	for i, m := range held {
		last := i == len(held)-1
		if member[string](t, m, "need") != "3" || member[int64](t, m, "boundary_epoch") != epoch || member[int](t, m, "attempt") != 2 {
			t.Errorf("message %d carries need %q, boundary_epoch %d and attempt %d, want 3, %d and 2", i, member[string](t, m, "need"), member[int64](t, m, "boundary_epoch"), member[int](t, m, "attempt"), epoch)
		}
		if got := member[bool](t, m, "listing_last"); got != last {
			t.Errorf("message %d carries listing_last %t, want %t", i, got, last)
		}
		result, held := m.payload["listing_result"]
		if last && string(result) != `"changed"` || !last && held {
			t.Errorf("message %d carries listing_result %s (held %t), want changed on the last message alone", i, result, held)
		}
		if got := member[int64](t, m, "object_id"); got != int64(i+1) || member[string](t, m, "kind") != contracts.GithubCheckRun {
			t.Errorf("message %d names %s %d, want check_run %d", i, member[string](t, m, "kind"), got, i+1)
		}
	}
}

// listing is a read of n check runs, already made, as a caller hands PublishRead one.
func listing(n int) Read {
	read := Read{Object: Object{Kind: SuiteRuns, Repo: repairRepo, HeadSHA: repairSHA, ID: 900, Attempt: 1}, Boundary: 1, BoundaryEpoch: 1_796_083_200_000_000,
		ReadAt: time.Date(2026, 12, 19, 3, 41, 7, 500_000_000, time.UTC)}
	for id := int64(1); id <= int64(n); id++ {
		read.Answers = append(read.Answers, Answer{Kind: contracts.GithubCheckRun, ID: id, Status: http.StatusOK, Body: json.RawMessage(`{"id":` + strconv.FormatInt(id, 10) + `}`)})
	}
	return read
}

// Every check run that Publish puts on the lane is without its output.text, whoever read it: a read the
// backfill made itself, handed to Publish as it stands, is stored without the text, and the read the
// caller holds is left as it was. Its acknowledgement gives the bytes that the stream grew by.
func TestEveryPublishedCheckRunLeavesOutItsOutputText(t *testing.T) {
	rig := newRepairRig(t, nil)
	read := listing(1)
	read.Answers[0].Body = json.RawMessage(checkRunAnswer(1))
	acks, err := rig.publisher.Publish(testwait.Context(t), repairSubject, read, Fields{Reason: contracts.RepairColdStart, Need: "10"})
	if err != nil || len(acks) != 1 {
		t.Fatalf("Publish = %v, %v; want one acknowledgement", acks, err)
	}
	held := rig.messages(t, acks[0].Sequence)
	if len(held) != 1 {
		t.Fatalf("Publish stored %d messages, want one", len(held))
	}
	fill, err := rig.publisher.AnswersFill(testwait.Context(t))
	if err != nil || fill != (StreamFill{Bytes: int64(acks[0].Bytes), Limit: 1 << 20}) {
		t.Errorf("the stream holds %+v (%v), want the %d bytes of the acknowledgement and the limit of 1 MiB", fill, err, acks[0].Bytes)
	}
	body := member[map[string]json.RawMessage](t, held[0], "body")
	output := map[string]json.RawMessage{}
	if err := json.Unmarshal(body["output"], &output); err != nil {
		t.Fatalf("decode the stored answer's output: %v", err)
	}
	if _, kept := output["text"]; kept || string(output["title"]) != `"Build passed"` || string(body["id"]) != "1" {
		t.Fatalf("the stored answer is %s, want the short answer without output.text", held[0].payload["body"])
	}
	if string(read.Answers[0].Body) != checkRunAnswer(1) {
		t.Fatalf("Publish changed the caller's read to %s", read.Answers[0].Body)
	}
}

// A publish that fails partway is published again from the first answer not acknowledged, under
// the same ids, so all 120 answers land once; a bus that refuses every publish returns the error
// after the three more tries, 1, 2 and 4 s apart. Each answer has these tries of its own.
func TestPublishReadRetriesTheRemainingAnswersUnderTheirIDs(t *testing.T) {
	t.Run("the bus fails after 50 of 120 answers", func(t *testing.T) {
		rig := newRepairRig(t, func(config *nats.StreamConfig) { config.MaxMsgs, config.Discard = 50, nats.DiscardNew })
		read := listing(120)
		type result struct {
			acks []envoybustest.StoredAck
			err  error
		}
		done := make(chan result, 1)
		go func() {
			acks, err := rig.publisher.PublishRead(testwait.Context(t), read, Fields{Reason: contracts.RepairSuiteShort, Need: "3", ListingResult: contracts.ListingChanged})
			done <- result{acks, err}
		}()
		testwait.Until(t, "the stream to hold the first 50 answers", func() (uint64, bool) {
			last, _ := rig.state(t)
			return last, last == 50
		})
		testwait.UntilBeforeAnswer(t, "it paused after the refused publish", "PublishRead", done, func() (struct{}, bool) {
			return struct{}{}, len(goroutinetest.ParkedIn("select", "clock.realClock.Sleep(", "lanerepair.(*Publisher).PublishIDs(")) > 0
		})
		config := ciEventsConfig(t)
		config.MaxMsgs, config.Discard = -1, nats.DiscardNew
		if _, err := rig.js.UpdateStream(&config, testnats.MaxWait(t)); err != nil {
			t.Fatalf("lift the stream's message limit: %v", err)
		}
		got := testwait.Receive(t, "PublishRead's answer", done)
		if got.err != nil || len(got.acks) != 120 {
			t.Fatalf("PublishRead = %d acknowledgements, %v; want 120 and no error", len(got.acks), got.err)
		}
		held := rig.messages(t, 1)
		if len(held) != 120 {
			t.Fatalf("the stream holds %d messages, want each of the 120 answers once", len(held))
		}
		for i, m := range held {
			if want := fmt.Sprintf("repair:check_run:%s:%d:%d", repairRepo, i+1, read.ReadAt.UnixNano()); m.id != want {
				t.Fatalf("message %d is under %q, want %q", i+1, m.id, want)
			}
		}
	})
	t.Run("the bus fails the first publish of each of four answers", func(t *testing.T) {
		rig := newRepairRig(t, nil)
		rig.seed(t, 1)
		refused := false
		rig.publisher.Room = func(context.Context) (func(error), error) {
			config := ciEventsConfig(t)
			config.MaxMsgs, config.Discard = -1, nats.DiscardNew
			if refused = !refused; refused {
				last, _ := rig.state(t)
				config.MaxMsgs = int64(last)
			}
			_, err := rig.js.UpdateStream(&config, testnats.MaxWait(t))
			return func(error) {}, err
		}
		acks, err := rig.publisher.PublishRead(testwait.Context(t), listing(4), Fields{Reason: contracts.RepairSuiteShort, Need: "3"})
		if last, _ := rig.state(t); err != nil || len(acks) != 4 || last != 5 {
			t.Fatalf("PublishRead = %d acknowledgements, %v, and the stream holds %d messages; want the four answers after the seed's 1 and no error", len(acks), err, last)
		}
	})
	t.Run("the bus fails every publish", func(t *testing.T) {
		rig := newRepairRig(t, func(config *nats.StreamConfig) { config.MaxMsgs, config.Discard = 1, nats.DiscardNew })
		rig.seed(t, 1)
		start := time.Now()
		acks, err := rig.publisher.PublishRead(testwait.Context(t), listing(3), Fields{Reason: contracts.RepairSuiteShort, Need: "3"})
		if err == nil || len(acks) != 0 {
			t.Fatalf("PublishRead = %v, %v; want the bus's error and nothing acknowledged", acks, err)
		}
		if elapsed := time.Since(start); elapsed < 7*time.Second {
			t.Fatalf("PublishRead gave up after %s, want after its three more tries, 1, 2 and 4 s apart", elapsed)
		}
		if last, _ := rig.state(t); last != 1 {
			t.Fatalf("the stream's last sequence is %d, want the seed's 1 alone", last)
		}
	})
}

func keyedBus(t *testing.T) *envoybustest.Client {
	t.Helper()
	path := filepath.Join(t.TempDir(), "public-message-id-key")
	if err := os.WriteFile(path, []byte(strings.Repeat("19", 32)), 0o600); err != nil {
		t.Fatalf("write the message id key: %v", err)
	}
	client, err := envoybustest.Connect([]string{testnats.URL(t)}, envoybustest.WithEnvironment(func(name string) (string, bool) {
		if name == "ENVOY_MESSAGE_ID_KEY_FILE" {
			return path, true
		}
		return "", false
	}))
	if err != nil {
		t.Fatalf("connect a bus that holds the message id key: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	return client
}

func TestAKeyedAnswerIsStoredOnceDespiteAMessageUnderItsPredictableID(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t, nil)
	rig.publisher.Bus = keyedBus(t)
	repair := Fields{Reason: contracts.RepairSuiteShort, Need: "3"}
	oversized := listing(1)
	oversized.Answers[0].ID = 2
	oversized.Answers[0].Body = json.RawMessage(`{"id":2,"name":"` + strings.Repeat("a", 1<<20) + `"}`)
	for _, row := range []struct {
		name     string
		read     Read
		fields   Fields
		clearID  string
		tooLarge bool
	}{
		{"a repair", listing(1), repair, "repair:check_run:octo-org/octo-repo:1:1797651667500000000", false},
		{"a backfill", listing(1), Fields{Reason: contracts.RepairColdStart, Need: "10"},
			"backfill:check_run:octo-org/octo-repo:1/1:037c9214eef74cc3:1797651667500000000", false},
		{"an answer past the hub's payload", oversized, repair, "repair:check_run:octo-org/octo-repo:2:1797651667500000000", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			planted, err := rig.js.Publish(contracts.LegacyAgentSubject("ses_planted"), []byte(`{}`), nats.MsgId(row.clearID))
			if err != nil {
				t.Fatalf("store another program's message under %s: %v", row.clearID, err)
			}
			var first envoybustest.StoredAck
			for try := range 2 {
				acks, ids, err := rig.publisher.PublishIDs(testwait.Context(t), repairSubject, row.read, row.fields)
				if err != nil || len(acks) != 1 || !slices.Equal(ids, []string{row.clearID}) {
					t.Fatalf("publish %d = %v under %v, %v; want one acknowledgement under the protocol id %s", try+1, acks, ids, err, row.clearID)
				}
				if try == 0 {
					first = acks[0]
					if first.Duplicate || first.Sequence <= planted.Sequence {
						t.Fatalf("the first publish = %+v, want it stored after the message planted at %d", first, planted.Sequence)
					}
				} else if !acks[0].Duplicate || acks[0].Sequence != first.Sequence {
					t.Fatalf("the same publish again = %+v, want a duplicate of sequence %d", acks[0], first.Sequence)
				}
			}
			held := rig.messages(t, planted.Sequence+1)
			if len(held) != 1 {
				t.Fatalf("two publishes of one answer stored %d messages, want one", len(held))
			}
			m := held[0]
			if m.sourceEventID != row.clearID {
				t.Errorf("the stored answer's source_event_id is %q, want %q", m.sourceEventID, row.clearID)
			}
			if m.id == "" || m.id == row.clearID || strings.Contains(m.id, repairRepo) {
				t.Errorf("the answer is stored under %q, want an id that tells nothing of %q", m.id, row.clearID)
			}
			_, whole := m.payload["body"]
			if tooLarge := member[bool](t, m, "too_large"); tooLarge != row.tooLarge || whole == row.tooLarge {
				t.Errorf("the stored answer has too_large %t and a body %t, want %t and %t", tooLarge, whole, row.tooLarge, !row.tooLarge)
			}
		})
	}
}
