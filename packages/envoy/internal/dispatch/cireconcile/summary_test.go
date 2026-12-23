package cireconcile

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/testwait"
)

var errUnexpectedSettlement = errors.New("unexpected settlement")

type scheduledRecord struct {
	revision uint64
	kind     string
	pass     uint64
}

type summaryWitness struct {
	mu        sync.Mutex
	records   map[string]scheduledRecord
	completed uint64
	ended     chan struct{}
}

var _ cistore.SummaryObserver = (*summaryWitness)(nil)

func (p *summaryWitness) SummaryScheduled(key string, revision uint64, kind string) {
	p.mu.Lock()
	p.records[key] = scheduledRecord{revision: revision, kind: kind, pass: p.completed + 1}
	p.mu.Unlock()
}

func (p *summaryWitness) SummaryPassEnded() {
	p.mu.Lock()
	p.completed++
	close(p.ended)
	p.ended = make(chan struct{})
	p.mu.Unlock()
}

func (p *summaryWitness) passEnd() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ended
}

func (p *summaryWitness) record(key string) (scheduledRecord, bool, uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.records[key]
	return r, ok, p.completed
}

func decidedOn(note scheduledRecord, completed, revision uint64) bool {
	return note.revision == revision && completed >= note.pass
}

func (h *harness) noSettlementAt(sub *nats.Subscription, why, owner, repo, number string) {
	h.t.Helper()
	if _, err := h.waitForNoSettlement(sub, why, owner, repo, number); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) subjectRecords(owner, repo, number string) ([]nats.KeyValueEntry, error) {
	h.t.Helper()
	keys := cistore.Key(owner, repo, number, "") + ">"
	_, records, err := h.ci.HeldEntries(h.giveUp, keys)
	if err != nil {
		return nil, fmt.Errorf("list the CI records %s: %w", keys, err)
	}
	return records, nil
}

func (h *harness) waitForNoSettlement(sub *nats.Subscription, why, owner, repo, number string) ([]string, error) {
	h.t.Helper()
	prefix := cistore.Key(owner, repo, number, "")
	var judged []string
	var failure error
	drivenUntil(h, why+": decisive passes of the summary loop for "+prefix, func() (string, bool) {
		var keys []string
		var decisive bool
		judged, keys, decisive, failure = h.judgeSubject(why, owner, repo, number)
		if failure != nil {
			return failure.Error(), true
		}
		if decisive {
			failure = h.queuedSettlementError(sub, why)
			return fmt.Sprintf("decisive decisions of %v", judged), true
		}
		return fmt.Sprintf("no decisive passes; keys %v, judged %v", keys, judged), false
	})
	return judged, failure
}

func (h *harness) judgeSubject(why, owner, repo, number string) (judged, keys []string, decisive bool, err error) {
	h.t.Helper()
	records, err := h.subjectRecords(owner, repo, number)
	if err != nil {
		return nil, nil, false, fmt.Errorf("%s: %w", why, err)
	}
	decisive = true
	for _, entry := range records {
		key := entry.Key()
		keys = append(keys, key)
		note, reported, completed := h.summary.record(key)
		if !reported {
			decisive = false
			continue
		}
		var durable cistore.State
		if err := json.Unmarshal(entry.Value(), &durable); err != nil {
			return judged, keys, false, fmt.Errorf("%s: decode CI record %s: %w", why, key, err)
		}
		if !decidedOn(note, completed, entry.Revision()) {
			decisive = false
			continue
		}
		judged = append(judged, key)
		switch note.kind {
		case "attempt":
			return judged, keys, false, fmt.Errorf("%s: the summary loop scheduled a settlement of the durable record: %+v: %w", why, durable, errUnexpectedSettlement)
		case "debounce", "claim":
			decisive = false
		case "verify", "idle", "not-ready", "retry", "held", "stuck":
		default:
			return judged, keys, false, fmt.Errorf("%s: unknown scheduler verdict %q", why, note.kind)
		}
	}
	return judged, keys, decisive, nil
}

func (h *harness) queuedSettlementError(sub *nats.Subscription, why string) error {
	h.t.Helper()
	if err := h.bus.Conn.FlushWithContext(h.natsGiveUp); err != nil {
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
	h := newHarness(t, verdictAppID)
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
	drivenUntil(h, "the second SHA's queued settlement before the absence assertion", func() (int, bool) {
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

func (h *harness) whileWrittenAgain(key string, reads func()) {
	h.t.Helper()
	stored, err := h.ci.Get(key)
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
			if _, err := h.ci.Put(key, value); err != nil {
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
