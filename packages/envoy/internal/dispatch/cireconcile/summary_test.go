package cireconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const summaryDebounce = 100 * time.Millisecond

var errUnexpectedSettlement = errors.New("unexpected settlement")

type scheduledRecord struct {
	revision uint64
	kind     string
	pass     uint64
}

// summaryWitness receives actual scheduling decisions from the real summary loop. Publish still
// goes through the real bus. The buffered wake is a change notification, not a clock tick.
type summaryWitness struct {
	mu        sync.Mutex
	records   map[string]scheduledRecord
	wake      chan struct{}
	completed uint64
}

var _ cistore.SummaryObserver = (*summaryWitness)(nil)

func (p *summaryWitness) SummaryScheduled(key string, revision uint64, kind string) {
	p.mu.Lock()
	p.records[key] = scheduledRecord{revision: revision, kind: kind, pass: p.completed + 1}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *summaryWitness) SummaryPassEnded() {
	p.mu.Lock()
	p.completed++
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *summaryWitness) record(key string) (scheduledRecord, bool, uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.records[key]
	return r, ok, p.completed
}

// noSettlementAt covers every durable SHA on the pull request's subject, as the subscription
// does. It waits for completed, matching decisions and rejects transient debounce/claim waits.
// An acknowledged key listing witnesses an empty subject. Transport errors are failures.
func (h *harness) noSettlementAt(sub *nats.Subscription, why, owner, repo, number string) {
	h.t.Helper()
	if _, err := h.waitForNoSettlement(sub, why, owner, repo, number); err != nil {
		h.t.Fatal(err)
	}
}

// subjectKeys lists, sorted, the key of every message the CI bucket's stream holds under one pull
// request's subject, read from the stream's own subject state (STREAM.INFO with a subjects
// filter), and is the witness's one source of keys. nats.go's Keys reads a consumer that can leave
// out a key another client writes again while it lists: a probe on nats.go v1.55.0 and
// nats-server v2.15.1 left such a key out of 1,958 of 16,451 listings through Keys, where the
// subject state named it in 41,352 of 41,352 reads. The summary loop writes a record again as it
// settles it, so a listing through Keys can leave out the very record the witness must judge, and
// the witness then judges the subject without it. The subject state also names a key whose newest
// message is a delete or purge marker, which the witness's read of the key tells apart.
func (h *harness) subjectKeys(ctx context.Context, owner, repo, number string) ([]string, error) {
	subjects := "$KV." + bus.CIStateBucket + "."
	filter := subjects + cistore.Key(owner, repo, number, "") + ">"
	info, err := h.bus.JS().StreamInfo("KV_"+bus.CIStateBucket, &nats.StreamInfoRequest{SubjectsFilter: filter}, nats.Context(ctx))
	if err != nil {
		return nil, fmt.Errorf("list the CI records %s: %w", filter, err)
	}
	keys := make([]string, 0, len(info.State.Subjects))
	for subject := range info.State.Subjects {
		keys = append(keys, strings.TrimPrefix(subject, subjects))
	}
	slices.Sort(keys)
	return keys, nil
}

// waitForNoSettlement returns the keys whose matching, completed decisions it judged. The
// regression test checks this evidence even if an unwanted settlement is already queued.
func (h *harness) waitForNoSettlement(sub *nats.Subscription, why, owner, repo, number string) ([]string, error) {
	h.t.Helper()
	kv, err := h.bus.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		return nil, fmt.Errorf("%s: open the CI bucket: %w", why, err)
	}
	prefix := cistore.Key(owner, repo, number, "")
	ctx := testwait.Context(h.t)
	for {
		keys, err := h.subjectKeys(ctx, owner, repo, number)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", why, err)
		}
		decisive := true
		var judged []string
		for _, key := range keys {
			note, reported, completed := h.summary.record(key)
			entry, err := kv.Get(key)
			if errors.Is(err, nats.ErrKeyNotFound) {
				// The key's newest message is a delete or purge marker: no record stands under it
				// now, and a listing of the live keys taken now would not name it.
				continue
			}
			if err != nil {
				return judged, fmt.Errorf("%s: read CI record %s: %w", why, key, err)
			}
			if !reported {
				decisive = false
				continue
			}
			var durable cistore.State
			if err := json.Unmarshal(entry.Value(), &durable); err != nil {
				return judged, fmt.Errorf("%s: decode CI record %s: %w", why, key, err)
			}
			// The decision was made on the durable record when the loop's row was of its revision.
			if note.revision != entry.Revision() || completed < note.pass {
				decisive = false
				continue
			}
			judged = append(judged, key)
			switch note.kind {
			case "attempt":
				return judged, fmt.Errorf("%s: the summary loop scheduled a settlement of the durable record: %+v: %w", why, durable, errUnexpectedSettlement)
			case "debounce", "claim":
				decisive = false
			case "verify", "idle", "not-ready", "retry", "held", "stuck":
				// A matching decision from a completed pass cannot publish without new evidence.
			default:
				return judged, fmt.Errorf("%s: unknown scheduler verdict %q", why, note.kind)
			}
		}
		if decisive {
			return judged, h.queuedSettlementError(sub, why)
		}
		select {
		case <-h.summary.wake:
		case <-ctx.Done():
			return judged, fmt.Errorf("%s: the summary loop never completed decisive passes for %s; last keys: %v: %w", why, prefix, keys, ctx.Err())
		}
	}
}

func (h *harness) queuedSettlementError(sub *nats.Subscription, why string) error {
	h.t.Helper()
	if err := h.bus.Conn.Flush(); err != nil {
		return fmt.Errorf("%s: flush the settlement subscription: %w", why, err)
	}
	pending, _, err := sub.Pending()
	if err != nil {
		return fmt.Errorf("%s: read pending settlements: %w", why, err)
	}
	if pending != 0 {
		return fmt.Errorf("%s: %d settlements were published, want none: %w", why, pending, errUnexpectedSettlement)
	}
	return nil
}

func TestTheAbsenceWitnessRejectsAnotherSHAOnTheSamePullRequestSubject(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	settlements := h.subscribe()
	first := checkRun(1, "first-ci", "completed", "success", otherApp, "2026-11-05T03:01:00Z")
	h.post("check_run", webhookFor("check_run", first, 7), "subject-first")
	if got := h.settlement(settlements, "the original SHA"); got.SHA != headSHA {
		t.Fatalf("original settlement SHA=%s, want %s", got.SHA, headSHA)
	}
	h.settledRecord()

	other := head(8)
	second := runAt(other, 2, "second-ci", "completed", "success", "2026-11-05T03:02:00Z")
	h.post("check_run", webhookFor("check_run", second, 7), "subject-second")
	if state, _ := h.recordAt(gitHubRepository, 7, other.sha); state == nil {
		t.Fatal("the webhook did not create the second durable SHA on the same pull request")
	}
	// Exercise the old helper's blind case even on a fast runner: the message is already
	// queued, so only the judged-key evidence distinguishes a one-commit helper.
	testwait.Until(t, "the second SHA's queued settlement before the absence assertion", func() (int, bool) {
		pending, _, err := settlements.Pending()
		if err != nil {
			t.Fatal(err)
		}
		return pending, pending > 0
	})
	judged, err := h.waitForNoSettlement(settlements, "the whole PR subject", gitHubOwner, gitHubName, pullNumber)
	if key := cistore.Key(gitHubOwner, gitHubName, pullNumber, other.sha); !slices.Contains(judged, key) {
		t.Fatalf("the subject-wide assertion judged keys %v and returned %v, want it to include the second SHA %s", judged, err, key)
	}
	if !errors.Is(err, errUnexpectedSettlement) {
		t.Fatalf("the subject-wide assertion returned %v, want the second SHA's unexpected settlement", err)
	}
	if got := h.settlement(settlements, "the second SHA detected by the witness"); got.SHA != other.sha {
		t.Fatalf("detected settlement SHA=%s, want %s", got.SHA, other.sha)
	}
}

// whileWrittenAgain runs reads while another client writes key of the CI bucket again, with the
// bytes the bucket holds for it, in a loop on a goroutine of its own: the writes under which
// nats.go's Keys can leave a key out of a listing. The writes stop once reads returns or ends the
// test, and their goroutine's end is waited for. It fails the test where a write failed, and where
// no write landed while reads ran, since those reads then raced nothing.
func (h *harness) whileWrittenAgain(key string, reads func()) {
	h.t.Helper()
	kv, err := h.bus.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("open the CI bucket: %v", err)
	}
	stored, err := kv.Get(key)
	if err != nil {
		h.t.Fatalf("read %s: %v", key, err)
	}
	value := stored.Value()
	stop := make(chan struct{})
	ended := make(chan error, 1)
	var landed atomic.Uint64
	go func() {
		for {
			select {
			case <-stop:
				ended <- nil
				return
			default:
			}
			if _, err := kv.Put(key, value); err != nil {
				ended <- fmt.Errorf("write %s again after %d writes: %w", key, landed.Load(), err)
				return
			}
			landed.Add(1)
		}
	}()
	defer func() {
		close(stop)
		if err := testwait.Receive(h.t, "the end of the writes of "+key, ended); err != nil {
			h.t.Error(err)
		}
	}()
	before := landed.Load()
	reads()
	if landed.Load() == before {
		h.t.Fatalf("no write of %s landed while the reads ran", key)
	}
}

// The witness lists every record under the pull request's subject while another client writes one
// of them again, as the summary loop does as it settles a record: nats.go's Keys can leave such a
// key out, and the witness judges no key it does not list. Both records are settled first, and the
// record is written again with the bytes the bucket holds for it, so the summary loop finds nothing
// changed and writes nothing of its own beside the test's writes.
func TestTheWitnessListsAKeyWrittenAgainWhileItLists(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	first := checkRun(1, "first-ci", "completed", "success", otherApp, "2026-11-05T03:01:00Z")
	h.post("check_run", webhookFor("check_run", first, 7), "subject-first")
	other := head(8)
	second := runAt(other, 2, "second-ci", "completed", "success", "2026-11-05T03:02:00Z")
	h.post("check_run", webhookFor("check_run", second, 7), "subject-second")
	for _, sha := range []string{headSHA, other.sha} {
		testwait.Until(t, "the settled CI record of "+sha, func() (*cistore.State, bool) {
			state, _ := h.recordAt(gitHubRepository, 7, sha)
			return state, state != nil && state.SettledEmitted && state.Claim == nil
		})
	}
	rewritten := cistore.Key(gitHubOwner, gitHubName, pullNumber, other.sha)
	want := []string{cistore.Key(gitHubOwner, gitHubName, pullNumber, headSHA), rewritten}
	ctx := testwait.Context(t)

	h.whileWrittenAgain(rewritten, func() {
		for call := range 100 {
			listed, err := h.subjectKeys(ctx, gitHubOwner, gitHubName, pullNumber)
			if err != nil {
				t.Fatalf("call %d of the witness's listing: %v", call, err)
			}
			for _, key := range want {
				if !slices.Contains(listed, key) {
					t.Fatalf("call %d of the witness's listing left out %s, a record the bucket holds: it listed %v", call, key, listed)
				}
			}
		}
	})
}
