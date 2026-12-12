//go:build unix

package intakeprocessor_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/reads"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The head whose verify requests the model's request stands for, its installation, the commit
// its pull request moves to, and the path of its pull request's named read.
const (
	headOwner           = "acme"
	headRepo            = "widgets"
	headNumber    int64 = 7
	headSHA             = "abcdef1234567890abcdef1234567890abcdef12"
	otherSHA            = "0123456789abcdef0123456789abcdef01234567"
	installation        = "4242"
	namedPullPath       = "/repos/acme/widgets/pulls/7"
)

var verifyHead = contracts.CIHead{Owner: headOwner, Repo: headRepo, Number: "7", SHA: headSHA}

// The head's check run and check suite, as GitHub's listings answer them: a finished run, and a
// suite GitHub runs with a run in it until the model's suite ends.
func checkRun() map[string]any {
	return map[string]any{"id": float64(1), "name": "ci-ok", "status": "completed", "conclusion": "success",
		"app": map[string]any{"id": float64(98765)}, "started_at": "2026-12-10T09:00:00Z", "completed_at": "2026-12-10T09:01:00Z",
		"html_url": "https://github.com/acme/widgets/runs/1"}
}

func checkSuite(status, conclusion string) map[string]any {
	return map[string]any{"id": float64(901), "status": status, "conclusion": conclusion, "app": map[string]any{"id": float64(15368)},
		"updated_at": "2026-12-10T09:01:00Z", "latest_check_runs_count": float64(1)}
}

// verifyWorld is the processor's reads (internal/intake/reads) over the fold's writer of
// envoy_ci_state, on a NATS server of their own, apart from the processor the deliveries reach,
// whose fold would act on the records the listener's requests stand on, with a fake GitHub of the
// head and its pull request, and on a clock the steps move. The writer here stands for the
// listener: it writes each request and the claim the request names, as the listener's summary loop
// writes them.
type verifyWorld struct {
	ctx    context.Context
	clock  *clocktest.Fake
	github *proctest.FakeGitHub
	ci     natsgo.KeyValue
	logs   *logtest.Buffer
	open   func() (reads.Writer, error)
	reads  *reads.Reads
	// revision is the bucket's revision of the latest request the listener wrote.
	revision      uint64
	askedGen      uint64
	askedHash     string
	askedChecks   map[string]cistore.Check
	askedSuites   map[string]cistore.Suite
	askedStatuses map[string]cistore.Status
}

func newVerifyWorld(t *testing.T) (*verifyWorld, error) {
	t.Helper()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		return nil, err
	}
	v := &verifyWorld{ctx: t.Context(), clock: clocktest.New(time.Now()), logs: &logtest.Buffer{}}
	v.ci = testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Storage: natsgo.FileStorage, Replicas: 1, TTL: 7 * 24 * time.Hour})
	testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: bus.IntakeStateBucket, Storage: natsgo.FileStorage, Replicas: 1})
	state, err := bus.OpenKeyValue(testwait.Context(t), conn, js, bus.IntakeStateBucket)
	if err != nil {
		return nil, err
	}
	v.github = proctest.NewFakeGitHub(t, v.clock.Now)
	v.github.SetCheckRuns(headOwner, headRepo, headSHA, checkRun())
	v.github.SetCheckSuites(headOwner, headRepo, headSHA, checkSuite("in_progress", ""))
	v.github.SetPull(headOwner, headRepo, headNumber, "open", headSHA)
	logger := slog.New(slog.NewJSONHandler(v.logs, nil))
	watch := cistore.NewVerifyWatch(logging.NewWithWriter("reads", v.logs))
	t.Cleanup(func() { watch.End(testnats.Context(t)) })
	v.open = func() (reads.Writer, error) {
		return cistore.OpenWriter(conn, js, logging.NewWithWriter("reads", v.logs), watch, cistore.WithWriterClock(v.clock))
	}
	installations := map[string]string{headOwner: installation}
	budget, err := reads.NewBudget(reads.BudgetConfig{State: state, Installations: installations, Clock: v.clock, Logger: logger})
	if err != nil {
		return nil, err
	}
	// The steps move the clock by the currentness interval, so the pace is one no pass reaches.
	caller, err := reads.NewCaller(reads.CallerConfig{
		Loop: reads.LoopReads, Call: github.CallRead,
		Grants:   func(string) (http.RoundTripper, bool) { return v.github.Transport(), true },
		Recorder: github.NewRecorder(github.RecorderConfig{Installations: installations, Clock: v.clock, Logger: logger}),
		Budget:   budget, Installations: installations, APIBase: v.github.URL, Clock: v.clock, PerSecond: 1000,
	})
	if err != nil {
		return nil, err
	}
	// The processor's record of pull requests holds the head's pull request, as the reconcile's
	// listing names it: a request held for a running suite is a candidate for retirement only then.
	pulls := reads.NewPulls()
	pulls.Listed(headOwner, headRepo, []reads.Pull{{Number: "7", Open: true, SHA: headSHA}})
	if v.reads, err = reads.New(reads.Config{Open: v.open, GitHub: caller, Pulls: pulls, Budget: budget, Clock: v.clock, Logger: logger}); err != nil {
		return nil, err
	}
	return v, v.readWhole()
}

// readWhole has the reads answer a read request of the head, which writes what GitHub holds of it
// into its record, so a verify read of the same answer later moves no snapshot, as a listener's
// webhooks have written the head's runs before it asks.
func (v *verifyWorld) readWhole() error {
	key := "read." + cistore.Key(headOwner, headRepo, "7", headSHA)
	value, err := json.Marshal(map[string]string{"kind": "read", "owner": headOwner, "repo": headRepo, "number": "7", "sha": headSHA})
	if err != nil {
		return err
	}
	if _, err := v.ci.Create(key, value); err != nil {
		return fmt.Errorf("write the head's read request: %w", err)
	}
	v.reads.Pass(v.ctx)
	if _, err := v.ci.Get(key); !errors.Is(err, natsgo.ErrKeyNotFound) {
		return fmt.Errorf("the reads did not answer the head's read request: %v", err)
	}
	_, _, err = v.record()
	return err
}

// record is the head's record and its revision.
func (v *verifyWorld) record() (cistore.State, uint64, error) {
	entry, err := v.ci.Get(cistore.Key(headOwner, headRepo, "7", headSHA))
	if err != nil {
		return cistore.State{}, 0, fmt.Errorf("read the head's record: %w", err)
	}
	var state cistore.State
	err = json.Unmarshal(entry.Value(), &state)
	return state, entry.Revision(), err
}

// ask is the listener's claim of the head in a new settlement episode and the one verify request
// that claim names: the record's generation moves on, a claim of its own waits for a GitHub read,
// a stop an earlier retirement left is cleared, and the request names the claim's ID and
// generation, its fence. It waits until the reads' watch lists the request.
func (v *verifyWorld) ask() error {
	state, revision, err := v.record()
	if err != nil {
		return err
	}
	state.Generation++
	state.SettledEmitted = false
	state.VerifyStopped, state.VerifyStops, state.VerifyRetryAt = "", 0, 0
	claim := fmt.Sprintf("replay-claim-%d", state.Generation)
	state.Claim = &cistore.SettlementClaim{ID: claim, Hash: state.Hash(), Generation: state.Generation, ClaimedAt: v.clock.Now().UnixMilli(), Verify: true}
	v.askedGen = state.Generation
	v.askedHash = state.Claim.Hash
	v.askedChecks = maps.Clone(state.Checks)
	v.askedSuites = maps.Clone(state.Suites)
	v.askedStatuses = maps.Clone(state.Statuses)
	record, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if _, err := v.ci.Update(cistore.Key(headOwner, headRepo, "7", headSHA), record, revision); err != nil {
		return fmt.Errorf("write the claim of episode %d: %w", state.Generation, err)
	}
	request, err := json.Marshal(map[string]any{"kind": "verify", "owner": headOwner, "repo": headRepo, "number": "7", "sha": headSHA,
		"generation": state.Generation, "claim_id": claim})
	if err != nil {
		return err
	}
	if v.revision, err = v.ci.Put("verify."+cistore.Key(headOwner, headRepo, "7", headSHA), request); err != nil {
		return fmt.Errorf("write the verify request of episode %d: %w", state.Generation, err)
	}
	return within(fmt.Sprintf("the reads' watch to list the verify request at %d", v.revision), func() bool {
		writer, err := v.open()
		if err != nil {
			return false
		}
		requests, err := writer.VerifyRequests(v.ctx)
		if err != nil {
			return false
		}
		return slices.ContainsFunc(requests, func(request contracts.CIVerifyRequest) bool {
			return request.Head == verifyHead && request.Revision == v.revision
		})
	})
}

// movePull makes the named read of the head's pull request answer the model's pull.
func (v *verifyWorld) movePull(pull string) error {
	switch pull {
	case "openAtHead":
		v.github.SetPull(headOwner, headRepo, headNumber, "open", headSHA)
	case "openAtOther":
		v.github.SetPull(headOwner, headRepo, headNumber, "open", otherSHA)
	case "closed":
		v.github.SetPull(headOwner, headRepo, headNumber, "closed", headSHA)
	default:
		return fmt.Errorf("the model moved the pull request to %q, which the replay has no answer for", pull)
	}
	return nil
}

// endSuite has GitHub finish the head's check suite.
func (v *verifyWorld) endSuite() {
	v.github.SetCheckSuites(headOwner, headRepo, headSHA, checkSuite("completed", "success"))
}

// pass is one pass of the reads past the currentness interval and the wait after a held answer,
// so the pass reads the head again and, for a held request, its pull request: conclusively, or
// answered 404, which no read takes as evidence.
func (v *verifyWorld) pass(conclusive bool) {
	v.clock.Advance(reads.CurrentnessInterval + time.Minute)
	if !conclusive {
		v.github.AnswerStatus(namedPullPath, http.StatusNotFound)
		defer v.github.AnswerStatus(namedPullPath, 0)
	}
	v.reads.Pass(v.ctx)
}

// compare requires that the reads left the request as the model's request.
func (v *verifyWorld) compare(t *testing.T, want modelRequest) error {
	entry, err := v.ci.Get("verify." + cistore.Key(headOwner, headRepo, "7", headSHA))
	held := err == nil && entry.Revision() == v.revision
	if err != nil && !errors.Is(err, natsgo.ErrKeyNotFound) {
		return fmt.Errorf("read the verify request: %w", err)
	}
	state, _, err := v.record()
	if err != nil {
		return err
	}
	answered := v.revision != 0 && state.VerifiedRev == v.revision
	var retired []map[string]any
	for _, line := range intaketest.LinesOf(t, v.logs, reads.RetiredLine) {
		if request, ok := line["request"].(float64); ok && uint64(request) == v.revision {
			retired = append(retired, line)
		}
	}
	got := "none"
	switch {
	case held:
		got = "pending"
	case v.revision == 0:
	case answered && len(retired) == 0:
		got = "answered"
	case !answered && len(retired) == 1:
		got = "retired"
	default:
		return fmt.Errorf("the request at %d is gone, its record's verified revision %d, with %d retirement lines", v.revision, state.VerifiedRev, len(retired))
	}
	if got != want.status {
		return fmt.Errorf("the verify request is %s, the model's %s", got, want.status)
	}
	if got == "retired" {
		line := retired[0]
		obsolete := line["pull_state"] == "closed" || (line["pull_state"] == "open" && line["pull_head_sha"] == otherSHA)
		if !obsolete || want.evidence != want.episode {
			return fmt.Errorf("the reads retired the request on %v, the model's evidence of episode %d in episode %d", line, want.evidence, want.episode)
		}
		if state.Claim != nil {
			return fmt.Errorf("retired record still holds a claim: %+v", state.Claim)
		}
		if state.Generation != v.askedGen+1 {
			return fmt.Errorf("retired record generation = %d, want %d (asked generation %d + 1)", state.Generation, v.askedGen+1, v.askedGen)
		}
		if state.VerifyStopped != v.askedHash {
			return fmt.Errorf("retired record VerifyStopped = %q, want %q", state.VerifyStopped, v.askedHash)
		}
		if state.VerifyStops != 1 {
			return fmt.Errorf("retired record VerifyStops = %d, want 1", state.VerifyStops)
		}
		const bucketTTL = 7 * 24 * time.Hour
		now := v.clock.Now().UnixMilli()
		var wantRetryAt int64
		if now-state.LastEventAt < bucketTTL.Milliseconds() {
			wantRetryAt = now + (5 * time.Minute).Milliseconds()
		}
		if state.VerifyRetryAt != wantRetryAt {
			return fmt.Errorf("retired record VerifyRetryAt = %d, want %d (now=%d, lastEventAt=%d)", state.VerifyRetryAt, wantRetryAt, now, state.LastEventAt)
		}
		if state.Hash() != v.askedHash {
			return fmt.Errorf("retired record snapshot changed: got %q, want %q", state.Hash(), v.askedHash)
		}
		if !reflect.DeepEqual(state.Checks, v.askedChecks) || !reflect.DeepEqual(state.Suites, v.askedSuites) || !reflect.DeepEqual(state.Statuses, v.askedStatuses) {
			return fmt.Errorf("retired record checks/suites/statuses changed during retirement")
		}
	}
	return nil
}
