//go:build unix

package reads_test

//ci:reads packages/envoy/internal/intake/github/testdata/head-merged-* TestAReadOfAnUnknownHeadIsAnsweredByARevisionMarkedComplete proctest.GitHubCapture reads the captured answers of a merged head
//ci:reads packages/envoy/internal/intake/github/testdata/ratelimit-* TestTheReadsTheReconcileAndTheSweepShareOneBackoff proctest.GitHubCapture reads the rate-limit fixture answers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/reads"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

// runReads runs answers until the test ends, as the processor runs them once the hand-over and the
// grant let it, with no lease.
func runReads(t *testing.T, answers *reads.Reads) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		answers.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// The reads answer the requests of open heads before those of closed and merged heads (R10): a
// closed head's and a merged head's read requests, then a later request of an open head, all
// pending at once, and the order in which the reads start, each read's first request to GitHub,
// not the order in which they end. Its rows are opened since the listing (the reconcile's listing
// named the pull request closed, and a pull_request delivery processed since names it open), no
// source names the head, and restart: a new process holds no record of the pull requests an
// earlier one listed, no key of envoy_intake_state holds it, so each head is unknown and so open,
// and the reads start oldest first.
func TestTheProcessorAnswersOpenHeadsFirst(t *testing.T) {
	t.Parallel()
	closed, merged, open := rigHead("widgets", 1), rigHead("widgets", 2), rigHead("widgets", 3)
	for _, row := range []struct {
		name   string
		record func(r *rig)
		want   []string
	}{
		{name: "opened since the listing", want: []string{"3", "1", "2"}, record: func(r *rig) {
			r.pulls.Listed(rigOwner, "widgets", []reads.Pull{
				{Number: "1", SHA: closed.SHA}, {Number: "2", SHA: merged.SHA}, {Number: "3", SHA: open.SHA},
			})
			r.pulls.DeliveredPayload(map[string]any{
				"action":       "reopened",
				"repository":   map[string]any{"full_name": rigOwner + "/widgets"},
				"pull_request": map[string]any{"number": float64(3), "state": "open", "head": map[string]any{"sha": open.SHA}},
			})
		}},
		{name: "no source names the head", want: []string{"3", "1", "2"}, record: func(r *rig) {
			r.pulls.Listed(rigOwner, "widgets", []reads.Pull{{Number: "1", SHA: closed.SHA}, {Number: "2", SHA: merged.SHA}})
		}},
		{name: "restart", want: []string{"1", "2", "3"}, record: func(r *rig) {
			earlier := reads.NewPulls()
			earlier.Listed(rigOwner, "widgets", []reads.Pull{
				{Number: "1", SHA: closed.SHA}, {Number: "2", SHA: merged.SHA}, {Number: "3", Open: true, SHA: open.SHA},
			})
			// The restarted process's record is a new one: what the earlier one listed is gone.
			r.pulls = reads.NewPulls()
			r.reads = r.newReads(r.budget, r.github, 1)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, 1)
			row.record(r)
			for _, head := range []contracts.CIHead{closed, merged, open} {
				r.writeRead(head)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				r.reads.Pass(r.ctx)
			}()
			for sent := 1; sent <= 3*3; sent++ {
				testwait.Until(t, fmt.Sprintf("request %d to reach GitHub", sent), func() (int, bool) {
					n := len(r.github.Received())
					return n, n >= sent
				})
				if sent == 3*3 {
					break
				}
				r.clock.AwaitArmedAt(t, "the next second's pace wait", r.clock.Now().Add(time.Second))
				r.clock.Advance(time.Second)
			}
			testwait.Receive(t, "the reads pass to finish", done)
			if got := r.readStarts(closed, merged, open); !slices.Equal(got, row.want) {
				t.Fatalf("the reads started in the order %v, want %v", got, row.want)
			}
			for _, head := range []contracts.CIHead{closed, merged, open} {
				if r.readPending(head) {
					t.Fatalf("the read request of pull request %s was not answered", head.Number)
				}
			}
			if keys, err := r.state.Legacy().Keys(); !errors.Is(err, nats.ErrNoKeysFound) {
				t.Fatalf("envoy_intake_state holds %v (%v), want no key of the heads' state", keys, err)
			}
		})
	}
}

// A closed head's read waits for no open head that arrives after it (R10): seven open heads'
// reads are held at GitHub, the most open heads read at once, then a closed head's request and
// newer open heads' requests arrive, and more keep arriving each pass; the closed head is read on
// the place kept for it, while every open head's read is still held.
func TestAClosedHeadIsReadWhileOpenHeadsKeepArriving(t *testing.T) {
	t.Parallel()
	r := newRig(t, 0)
	hold := newHolder()
	r.github.Before(hold.before)
	t.Cleanup(hold.releaseAll)
	var opens []contracts.CIHead
	openHead := func() contracts.CIHead {
		head := rigHead("widgets", 100+len(opens))
		opens = append(opens, head)
		hold.hold(runPathOf(head))
		r.writeVerify(head)
		return head
	}
	for range reads.MaxReads - 1 {
		openHead()
	}
	r.awaitListed(opens...)
	runReads(t, r.reads)
	hold.awaitHolding(t, reads.MaxReads-1)
	closed := rigHead("widgets", 1)
	r.pulls.Listed(rigOwner, "widgets", []reads.Pull{{Number: closed.Number, SHA: closed.SHA}})
	r.writeVerify(closed)
	for range 2 {
		openHead()
	}
	r.awaitListed(append([]contracts.CIHead{closed}, opens...)...)
	// Each try that finds the closed head unanswered has another open head arrive and lets the
	// reads' next pass come.
	testwait.Until(t, "the closed head read while open heads keep arriving", func() (int, bool) {
		if !r.verifyPending(closed) {
			return len(opens), true
		}
		openHead()
		r.clock.Advance(reads.VerifyInterval)
		return len(opens), false
	})
	if holding, most := hold.counts(); holding != reads.MaxReads-1 || most != reads.MaxReads-1 {
		t.Fatalf("%d open heads' reads are held (at most %d), want the %d open places and no more", holding, most, reads.MaxReads-1)
	}
}

// A slow or failed read of one head holds back no read of another head (R10): the fake GitHub holds
// the read of one head for 60 seconds, or fails it, and the answers of the other heads, one listed
// beside it and one that arrives while it is held, complete in that time.
func TestOneSlowHeadHoldsNoOtherAnswer(t *testing.T) {
	t.Parallel()
	for _, failed := range []bool{false, true} {
		name := "slow"
		if failed {
			name = "failed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, 0)
			hold := newHolder()
			r.github.Before(hold.before)
			t.Cleanup(hold.releaseAll)
			slow, beside, later := rigHead("widgets", 1), rigHead("widgets", 2), rigHead("widgets", 3)
			if failed {
				r.github.AnswerStatus(runPathOf(slow), http.StatusBadGateway)
			} else {
				hold.hold(runPathOf(slow))
			}
			r.writeVerify(slow)
			r.writeVerify(beside)
			r.awaitListed(slow, beside)
			heldAt := r.clock.Now()
			runReads(t, r.reads)
			if !failed {
				hold.awaitHolding(t, 1)
			}
			testwait.Until(t, "the head beside the slow one answered", func() (bool, bool) {
				return r.verifyPending(beside), !r.verifyPending(beside)
			})
			r.writeVerify(later)
			r.awaitListed(later)
			r.clock.Advance(reads.VerifyInterval)
			testwait.Until(t, "the head that arrived while the slow one is read answered", func() (bool, bool) {
				return r.verifyPending(later), !r.verifyPending(later)
			})
			if holding, _ := hold.counts(); !failed && holding != 1 {
				t.Fatalf("the slow head's read is not held while the others are answered: %d held", holding)
			}
			if !r.verifyPending(slow) {
				t.Fatal("the slow or failed head's request is answered, want it waiting")
			}
			if !failed {
				r.clock.Set(heldAt.Add(time.Minute))
				hold.releaseAll()
				testwait.Until(t, "the slow head answered once GitHub answers it", func() (bool, bool) {
					return r.verifyPending(slow), !r.verifyPending(slow)
				})
			}
		})
	}
}

// The reads read at most MaxReads heads at once, at most MaxReads-1 of them open, one place kept
// for a closed or merged head, and send at most ReadsPerSecond GitHub requests in any second (R10):
// twenty open heads' and four closed heads' requests, every read held at GitHub until the places
// are full, and then each read let go, on a test clock that moves to each wait the reads arm.
func TestTheReadsRunAtMostEightAtOnceAndTenRequestsASecond(t *testing.T) {
	t.Parallel()
	r := newRig(t, 0)
	hold := newHolder()
	r.github.Before(hold.before)
	t.Cleanup(hold.releaseAll)
	var heads, closed []contracts.CIHead
	var rows []reads.Pull
	for n := 1; n <= 24; n++ {
		head := rigHead("widgets", n)
		heads = append(heads, head)
		hold.hold(runPathOf(head))
		if n > 20 {
			closed = append(closed, head)
			rows = append(rows, reads.Pull{Number: head.Number, SHA: head.SHA})
		}
	}
	r.pulls.Listed(rigOwner, "widgets", rows)
	for _, head := range heads {
		r.writeVerify(head)
	}
	r.awaitListed(heads...)
	runReads(t, r.reads)
	hold.awaitHolding(t, reads.MaxReads)
	started := r.readStarts(heads...)
	openStarted := 0
	for _, number := range started {
		if !slices.ContainsFunc(closed, func(head contracts.CIHead) bool { return head.Number == number }) {
			openStarted++
		}
	}
	if len(started) != reads.MaxReads || openStarted != reads.MaxReads-1 {
		t.Fatalf("%d reads started while every read was held, %d of open heads; want %d, %d of open heads", len(started), openStarted, reads.MaxReads, reads.MaxReads-1)
	}
	// The clock stands still within each second: once the second's requests reached GitHub and a
	// read waits for the next second, the test moves the clock on by one.
	hold.releaseAll()
	total := 3 * len(heads)
	for second := 1; ; second++ {
		want := min(second*reads.ReadsPerSecond, total)
		testwait.Until(t, fmt.Sprintf("%d requests within %d seconds", want, second), func() (int, bool) {
			received := len(r.github.Received())
			return received, received >= want
		})
		if want == total {
			break
		}
		r.clock.AwaitArmedAt(t, "a read's wait for the next second", r.clock.Now().Add(time.Second))
		if received := len(r.github.Received()); received != want {
			t.Fatalf("GitHub received %d requests within %d seconds, want %d", received, second, want)
		}
		r.clock.Advance(time.Second)
	}
	testwait.Until(t, "every request answered", func() (int, bool) {
		pending := 0
		for _, head := range heads {
			if r.verifyPending(head) {
				pending++
			}
		}
		return pending, pending == 0
	})
	if _, most := hold.counts(); most > reads.MaxReads {
		t.Fatalf("%d reads were held at once, want at most %d", most, reads.MaxReads)
	}
	var at []time.Time
	for _, request := range r.github.Received() {
		at = append(at, request.At)
	}
	sort.Slice(at, func(i, j int) bool { return at[i].Before(at[j]) })
	for i := range at {
		within := 0
		for j := i; j < len(at) && at[j].Sub(at[i]) < time.Second; j++ {
			within++
		}
		if within > reads.ReadsPerSecond {
			t.Fatalf("%d requests in the second from %s, want at most %d", within, at[i], reads.ReadsPerSecond)
		}
	}
	for _, head := range heads {
		for _, path := range []string{runPathOf(head), suitePathOf(head), statusPathOf(head)} {
			if got := r.github.Count(path); got != 1 {
				t.Fatalf("GitHub received %d requests for %s, want 1", got, path)
			}
		}
	}
}

// A verify request the reads answered and deleted is not read from GitHub again by a pass whose
// listing still holds it: the watch's copy of the bucket takes the delete in some time after it
// lands, and a pass in between lists the answered request at the same revision. The second pass
// here lists exactly what the first did.
func TestAnAnsweredVerifyRequestIsNotReadAgainFromAListingTakenBeforeItsDelete(t *testing.T) {
	t.Parallel()
	r := newRig(t, 0)
	head := rigHead("widgets", 1)
	r.writeVerify(head)
	r.awaitListed(head)
	open := r.open
	var listed []contracts.CIVerifyRequest
	r.open = func() (reads.Writer, error) {
		writer, err := open()
		if err != nil {
			return nil, err
		}
		return firstListing{Writer: writer, listed: &listed}, nil
	}
	r.reads.Pass(r.ctx)
	if r.verifyPending(head) {
		t.Fatalf("the first pass left the verify request of %+v in the bucket; log:\n%s", head, r.logs.String())
	}
	r.reads.Pass(r.ctx)
	if len(listed) != 1 {
		t.Fatalf("the passes listed %d verify requests, want the one of %+v", len(listed), head)
	}
	for _, path := range []string{runPathOf(head), suitePathOf(head), statusPathOf(head)} {
		if got := r.github.Count(path); got != 1 {
			t.Fatalf("GitHub received %d requests for %s, want 1", got, path)
		}
	}
}

// firstListing is a writer whose every listing of the verify requests is its first one, as the
// watch's copy lists a request before it takes in the request's delete.
type firstListing struct {
	reads.Writer
	listed *[]contracts.CIVerifyRequest
}

func (w firstListing) VerifyRequests(ctx context.Context) ([]contracts.CIVerifyRequest, error) {
	if *w.listed == nil {
		listed, err := w.Writer.VerifyRequests(ctx)
		if err != nil {
			return nil, err
		}
		*w.listed = listed
	}
	return *w.listed, nil
}

// A read request of a head the fold holds no record of, a merged head at any age, is answered
// with a whole read (R10): the read request of cybermonklabs/legion#5874's merged head, which the
// processor's record names closed, its check runs, check suites and statuses served from GitHub's
// captured answers, is read whole, written through the fold, and deleted. The real revision loop
// publishes that read's complete revision on the provisioned ENVOY_CI_REVISIONS stream.
func TestAReadOfAnUnknownHeadIsAnsweredByARevisionMarkedComplete(t *testing.T) {
	t.Parallel()
	r := newRig(t, 0)
	head := contracts.CIHead{Owner: legionOwner, Repo: "legion", Number: "5874", SHA: "1fd857bf3fa19f73c0aa61a2ac7b0a46a3c0294b"}
	proctest.ProvisionCIRevisions(t, r.conn, 1)
	evidence, err := cistore.OpenEvidenceBucket(r.ctx, r.conn, r.js)
	if err != nil {
		t.Fatal(err)
	}
	logger := logging.New("complete-read")
	watch := cistore.NewVerifyWatch(logger)
	t.Cleanup(func() { watch.End(testwait.Context(t)) })
	// Keep the read's fake timestamps, but let the fold's CAS retries and loop timers run
	// without advancing the reads' request pacing and backoff clock.
	stamps := clocktest.WithNow(clock.Real(), r.clock.Now)
	r.open = func() (reads.Writer, error) {
		return cistore.OpenWriter(r.conn, r.js, logger, watch,
			cistore.WithWriterClock(stamps), cistore.WithWriterEvidenceBucket(evidence))
	}
	fold, err := cistore.Open(r.ctx, r.conn, logger, cistore.WithReplicas(1),
		cistore.WithClock(stamps), cistore.WithEvidenceBucket(evidence))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fold.StopWatch)
	js, err := jetstream.New(r.conn)
	if err != nil {
		t.Fatal(err)
	}
	send, err := cistore.CIRevisionsSetting("on")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	loop, err := cistore.StartRevisionLoop(ctx, fold, cistore.RevisionLoopConfig{Revisions: js, Send: send})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the revision loop to stop", loop.Done())
	})
	commits := "/repos/" + head.Owner + "/" + head.Repo + "/commits/" + head.SHA
	r.github.Capture(commits+"/check-runs", 1, "head-merged-check-runs.txt")
	r.github.Capture(commits+"/check-suites", 1, "head-merged-check-suites.txt")
	r.github.Capture(commits+"/statuses", 1, "head-merged-statuses.txt")
	r.pulls.Listed(head.Owner, head.Repo, []reads.Pull{{Number: head.Number, SHA: head.SHA}})
	if r.pulls.Open(head) {
		t.Fatal("the merged head counts as open")
	}
	r.writeRead(head)
	r.reads.Pass(r.ctx)
	if r.readPending(head) {
		t.Fatal("the merged head's read request is still pending: the reads dropped it")
	}
	for _, list := range []string{"/check-runs", "/check-suites", "/statuses"} {
		if got := r.github.Count(commits + list); got != 1 {
			t.Fatalf("GitHub received %d reads of the merged head's %s, want one", got, list)
		}
	}
	entry, err := r.ci.Get(cistore.Key(head.Owner, head.Repo, head.Number, head.SHA))
	if err != nil {
		t.Fatalf("the fold holds no record of the merged head: %v", err)
	}
	var state cistore.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		t.Fatal(err)
	}
	if want := capturedRunNames(t, "head-merged-check-runs.txt"); len(state.Checks) != want {
		t.Fatalf("the record holds %d checks, want the %d names GitHub's runs hold", len(state.Checks), want)
	}
	t.Run("a revision marked complete", func(t *testing.T) {
		consumer, err := js.Consumer(testwait.Context(t), cievidence.RevisionsStream, cievidence.DispatchDurable)
		if err != nil {
			t.Fatal(err)
		}
		for {
			batch, err := consumer.Fetch(1, jetstream.FetchContext(testwait.Context(t)))
			if err != nil {
				t.Fatal(err)
			}
			for msg := range batch.Messages() {
				revision, err := cievidence.DecodeRevision(msg.Subject(), msg.Data())
				if err != nil {
					t.Fatal(err)
				}
				if err := msg.DoubleAck(testwait.Context(t)); err != nil {
					t.Fatal(err)
				}
				if revision.Head() != (cievidence.Head{Owner: head.Owner, Repo: head.Repo, SHA: head.SHA}) || !revision.Complete {
					continue
				}
				if !revision.AnswersRead || len(revision.Record.CheckRuns) < len(state.Checks) {
					t.Fatalf("the complete revision does not carry the whole read: %+v", revision)
				}
				return
			}
			if err := batch.Error(); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// capturedRunNames is how many check names the check runs of a captured answer hold.
func capturedRunNames(t *testing.T, file string) int {
	t.Helper()
	response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(proctest.GitHubCapture(file))), nil)
	if err != nil {
		t.Fatalf("read the capture %s: %v", file, err)
	}
	defer response.Body.Close()
	var list struct {
		CheckRuns []struct {
			Name string `json:"name"`
		} `json:"check_runs"`
	}
	if err := json.NewDecoder(response.Body).Decode(&list); err != nil {
		t.Fatalf("decode the captured check runs: %v", err)
	}
	names := map[string]bool{}
	for _, run := range list.CheckRuns {
		names[run.Name] = true
	}
	return len(names)
}
