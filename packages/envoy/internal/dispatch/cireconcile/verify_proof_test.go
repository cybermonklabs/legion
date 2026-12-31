package cireconcile

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type proofWriter struct {
	Writer
	afterRuns     func()
	afterRequests func()
	afterLookup   func()
	deleteRequest func(context.Context, contracts.CIVerifyRequest) error
	afterCarriage func(cirecord.Carriage)
	afterCarries  func(cirecord.Carriage)
	afterClear    func(bool)
}

func (w *proofWriter) RecordHeadRuns(ctx context.Context, head contracts.CIHead, observations []contracts.CIObservation) (bool, error) {
	changed, err := w.Writer.RecordHeadRuns(ctx, head, observations)
	if err == nil && w.afterRuns != nil {
		w.afterRuns()
	}
	return changed, err
}

func (w *proofWriter) VerifyRequests(ctx context.Context) ([]contracts.CIVerifyRequest, error) {
	requests, err := w.Writer.VerifyRequests(ctx)
	if err == nil && w.afterRequests != nil {
		w.afterRequests()
	}
	return requests, err
}

func (w *proofWriter) VerifyRequest(head contracts.CIHead) (contracts.CIVerifyRequest, time.Time, bool, error) {
	request, written, held, err := w.Writer.VerifyRequest(head)
	if err == nil && w.afterLookup != nil {
		w.afterLookup()
	}
	return request, written, held, err
}

func (w *proofWriter) DoneVerifying(ctx context.Context, request contracts.CIVerifyRequest) error {
	if w.deleteRequest != nil {
		return w.deleteRequest(ctx, request)
	}
	return w.Writer.DoneVerifying(ctx, request)
}

func (w *proofWriter) CarriesHead(owner, repo, number, sha string) (cirecord.Carriage, error) {
	carriage, err := w.Writer.CarriesHead(owner, repo, number, sha)
	if err == nil && w.afterCarries != nil {
		w.afterCarries(carriage)
	}
	return carriage, err
}

func (w *proofWriter) ReadHead(owner, repo, number, sha string) (cirecord.HeadRecord, error) {
	record, err := w.Writer.ReadHead(owner, repo, number, sha)
	if err == nil && w.afterCarriage != nil {
		w.afterCarriage(record.Carriage)
	}
	return record, err
}

func (w *proofWriter) ClearVerifyStop(ctx context.Context, head contracts.CIHead, stop cirecord.VerifyStop, stream int64) (bool, error) {
	cleared, err := w.Writer.ClearVerifyStop(ctx, head, stop, stream)
	if err == nil && w.afterClear != nil {
		w.afterClear(cleared)
	}
	return cleared, err
}

func (h *harness) interposeProofWriter() *proofWriter {
	h.t.Helper()
	writer, err := h.reconciler.Open()
	if err != nil {
		h.t.Fatalf("bind the real proof writer: %v", err)
	}
	interposed := &proofWriter{Writer: writer}
	h.reconciler.Open = func() (Writer, error) { return interposed, nil }
	return interposed
}

func (h *harness) putProofRecord(state cirecord.State) uint64 {
	h.t.Helper()
	body, err := json.Marshal(state)
	if err != nil {
		h.t.Fatalf("encode the interleaved record: %v", err)
	}
	revision, err := h.ci.Put(cirecord.Key(state.Owner, state.Repo, state.Number, state.SHA), body)
	if err != nil {
		h.t.Fatalf("write the interleaved record: %v", err)
	}
	return revision
}

func (h *harness) proofRequest(number string, after uint64) contracts.CIVerifyRequest {
	h.t.Helper()
	return drivenUntil(h, "the real listener's request for pull request "+number, func() (contracts.CIVerifyRequest, bool) {
		for _, request := range h.requests() {
			if request.Head.Number == number && request.Revision > after {
				return request, true
			}
		}
		return contracts.CIVerifyRequest{}, false
	})
}

func (h *harness) requireProofHold(request contracts.CIVerifyRequest) {
	h.t.Helper()
	state := h.stateAt(request.Head.Owner+"/"+request.Head.Repo, mustProofNumber(h.t, request.Head.Number), request.Head.SHA)
	if state == nil || state.Claim == nil || state.Claim.ID != request.ClaimID || state.Generation != request.Episode ||
		state.VerifiedRev != 0 || state.VerifyStopped != "" || state.SettledEmitted || !h.listing().holds(request.Head, request.Revision) {
		h.t.Fatalf("request %+v lost its unanswered hold: %+v", request, state)
	}
}

func mustProofNumber(t *testing.T, value string) int64 {
	t.Helper()
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		t.Fatalf("the proof's pull request number %q is invalid: %v", value, err)
	}
	return number
}

func (h *harness) requireProofStop(request contracts.CIVerifyRequest) cirecord.State {
	h.t.Helper()
	state, _, ok := h.record()
	if !ok || state.Claim != nil || state.Generation <= request.Episode || state.VerifyStopped == "" || state.VerifiedRev != 0 || state.SettledEmitted {
		h.t.Fatalf("request %+v was not stopped without an answer: %+v", request, state)
	}
	return state
}

func (h *harness) requireProofRequestGone(request contracts.CIVerifyRequest) {
	h.t.Helper()
	testwait.Until(h.t, "the retired request to leave Dispatch's watch", func() (listed, bool) {
		got := h.listing()
		return got, got.Err == nil && !got.holds(request.Head, request.Revision)
	})
}

// Each ERROR names a request revision. An unproved successor request Dispatch does not hold
// retains its ten-minute ERRORs; only the retired request is required to have none after its stop.
func (h *harness) proofEpisodeErrors(revision uint64) int {
	h.t.Helper()
	count := 0
	for _, line := range logtest.JSONLines(h.t, h.loopLogs.String()) {
		if line["level"] == "ERROR" && line["request"] != nil && number(h.t, line, "request") == int(revision) {
			count++
		}
	}
	return count
}

// proofEpisodeHolds counts the listener's lines of a look at request revision that found
// Dispatch's hold of it (listenerVerifyHeld), which take the place of its ten-minute ERRORs.
func (h *harness) proofEpisodeHolds(revision uint64) int {
	h.t.Helper()
	count := 0
	for _, line := range logtest.JSONLines(h.t, h.loopLogs.String()) {
		if line["msg"] == listenerVerifyHeld && number(h.t, line, "request") == int(revision) {
			count++
		}
	}
	return count
}

func (h *harness) requireNoProofErrors() {
	h.t.Helper()
	for _, line := range logtest.JSONLines(h.t, h.loopLogs.String()) {
		if line["level"] == "ERROR" {
			h.t.Fatalf("retired episodes logged an ERROR:\n%s", h.loopLogs.String())
		}
	}
}

// duringProofRead holds an actual HTTP request, not a fabricated currentness answer. The pass
// resumes only after change has made its real-store write or driven the real listener.
func (h *harness) duringProofRead(path string, pass func(), change func()) {
	h.t.Helper()
	entered, released, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var enter, release sync.Once
	unhold := func() { release.Do(func() { close(released) }) }
	h.t.Cleanup(unhold)
	h.github.mu.Lock()
	h.github.beforeAnswer = func(request *http.Request) {
		if request.URL.Path == path {
			enter.Do(func() {
				close(entered)
				select {
				case <-released:
				case <-request.Context().Done():
				}
			})
		}
	}
	h.github.mu.Unlock()
	go func() {
		defer close(ended)
		pass()
	}()
	testwait.Receive(h.t, "the GitHub read at "+path, entered)
	change()
	unhold()
	testwait.Receive(h.t, "the pass after the interleaved GitHub read", ended)
	h.github.mu.Lock()
	h.github.beforeAnswer = nil
	h.github.mu.Unlock()
}

// proofPullTimeout ends only the named-pull HTTP request on its own fake deadline. The outer
// Verify context remains live, so this exercises a failed attempt rather than pass cancellation.
type proofPullTimeout struct {
	base  http.RoundTripper
	clock *clocktest.Fake
}

func (p proofPullTimeout) RoundTrip(request *http.Request) (*http.Response, error) {
	if githubtest.Path(request.URL.Path) != namedPullPath {
		return p.base.RoundTrip(request)
	}
	ctx, cancel := p.clock.WithTimeout(request.Context(), githubapp.RequestTimeout)
	defer cancel()
	return p.base.RoundTrip(request.WithContext(ctx))
}

func (h *harness) timeoutProofPull() {
	h.t.Helper()
	fake := clocktest.New(harnessStart)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	h.t.Cleanup(transport.CloseIdleConnections)
	h.reconciler.GitHub = h.github.client(h.reconciler.Limits,
		githubapp.WithHTTPClient(&http.Client{Transport: proofPullTimeout{base: transport, clock: fake}}))
	h.github.stall(namedPullPath)
	h.github.atStall(func() { fake.Advance(githubapp.RequestTimeout) })
}

func (h *harness) proofRequestObserver(number string) *nats.Subscription {
	h.t.Helper()
	head := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: number, SHA: headSHA}
	sub, err := h.bus.Conn.SubscribeSync(testnats.KVSubject(cievidence.BucketName, verifyRequestKey(head)))
	if err != nil {
		h.t.Fatalf("observe pull request %s's request puts: %v", number, err)
	}
	h.t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := h.bus.Conn.FlushWithContext(h.natsGiveUp); err != nil {
		h.t.Fatalf("flush the request observer: %v", err)
	}
	return sub
}

func (h *harness) requireProofReads(whole, pulls int) {
	h.t.Helper()
	for path, want := range map[string]int{checkRunsPath: whole, checkSuitesPath: whole, namedPullPath: pulls} {
		if got := h.github.countPath(path); got != want {
			h.t.Errorf("GitHub received %d reads of %s, want %d", got, path, want)
		}
	}
	for _, request := range h.github.received() {
		if request.route == pullRoute && request.ifNoneMatch != "" {
			h.t.Errorf("proof evidence was read conditionally: %+v", request)
		}
	}
}

func (h *harness) makeProofTTLOld() {
	h.t.Helper()
	state, _, ok := h.record()
	if !ok || state.Claim == nil {
		h.t.Fatal("the TTL-old schedule needs the listener's real claim")
	}
	state.LastEventAt = h.ciClock.Now().Add(-time.Hour).UnixMilli()
	h.putProofRecord(state)
}

// closeProofGate closes one gate a GitHub read must pass: "cancellation" ends the pass's context
// (cancel), and "app" or "installation" records an hour's limit on that budget.
func (h *harness) closeProofGate(gate string, cancel context.CancelFunc) {
	h.t.Helper()
	if gate == "cancellation" {
		cancel()
		return
	}
	scope := githubapp.AppScope
	if gate == "installation" {
		scope = githubapp.InstallationScope(h.github.installationID())
	}
	if _, err := h.reconciler.Limits.Record(h.ctx, scope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
		h.t.Fatalf("record the %s budget limit: %v", gate, err)
	}
}

// removeProofRows deletes every stored pull request row, the candidacy a head's read needs.
func (h *harness) removeProofRows() {
	h.t.Helper()
	if _, err := h.pool.Exec(h.ctx, `delete from pull_request_heads`); err != nil {
		h.t.Fatalf("remove the stored candidacy: %v", err)
	}
}

// hideProofRows makes every read of a stored pull request row fail.
func (h *harness) hideProofRows() {
	h.t.Helper()
	if _, err := h.pool.Exec(h.ctx, `alter table pull_request_heads rename to unavailable_pull_request_heads`); err != nil {
		h.t.Fatalf("make the stored candidacy unreadable: %v", err)
	}
}

// recreateProofBucket deletes the CI bucket, creates it again with the config the listener's store
// makes it with (startListener), and moves h.ci to it. It moves no listener.
func (h *harness) recreateProofBucket() {
	h.t.Helper()
	if err := h.bus.JS().DeleteKeyValue(cievidence.BucketName); err != nil {
		h.t.Fatalf("delete the CI bucket: %v", err)
	}
	testnats.RecreateKeyValue(h.t, h.bus.JS(), &nats.KeyValueConfig{Bucket: cievidence.BucketName, Replicas: 1, Storage: nats.FileStorage, TTL: time.Hour})
	ci, err := envoybustest.OpenKeyValue(h.ctx, h.bus.Conn, h.bus.JS(), cievidence.BucketName)
	if err != nil {
		h.t.Fatalf("bind the recreated CI bucket: %v", err)
	}
	h.ci = ci
}
