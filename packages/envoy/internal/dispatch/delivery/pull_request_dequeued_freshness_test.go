package delivery

import (
	"context"
	"errors"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestADequeueObservesGitHubsFreshMergeBeforeWritingTheRemoval(t *testing.T) {
	t.Parallel()
	s := newStateIntake(t)
	const number = 6602
	const repositoryID, pullID = "31", "3106602"
	const head = "00000000000000000000000000000000000019ca"
	const merge = "00000000000000000000000000000000000a19ca"
	issue := seedHeadIssue(t, s.ctx, s.pool, number)
	seedProjectRepositoryID(t, s.ctx, s.pool, deliveryProject, "acme/widgets", 31)
	opened := envelopePayload(t, pullRequestStateEvent(issue, "opened", "open", number, "2026-12-27T21:00:00Z"))
	opened["pull_repository_id"], opened["pull_request_id"] = repositoryID, pullID
	s.deliverPayload(number, opened)
	if _, err := s.pool.Exec(s.ctx, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		values ('acme/widgets', $1, $2, 'default/merge')`, number, issue); err != nil {
		t.Fatal(err)
	}
	var authorized bool
	if err := s.pool.QueryRow(s.ctx, `select exists (
		select from pull_request_heads h join workflow_task_pull_requests b using (repo, number)
		where h.repo = 'acme/widgets' and h.number = $1 and b.issue_key = $2 and b.task_key = 'default/merge'
		  and h.state = 'open' and h.head_sha = $3 and h.pull_repository_id = 31 and h.pull_request_id = 3106602
	)`, number, issue, head).Scan(&authorized); err != nil || !authorized {
		t.Fatalf("fixture has the authorized current pull = %t, %v", authorized, err)
	}

	fake := newFakeGitHub(t)
	var reads atomic.Int32
	fake.handle("GET /repos/acme/widgets/pulls/6602", func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		body := pullRequestStateEvent(issue, "closed", "merged", number, "2026-12-27T21:05:00Z")
		pull := body["pull_request"].(map[string]any)
		pull["id"] = 3106602
		pull["base"].(map[string]any)["repo"] = map[string]any{"id": 31, "full_name": "acme/widgets"}
		pull["head"].(map[string]any)["repo"] = map[string]any{"id": 31, "full_name": "acme/widgets"}
		mustEncode(t, w, pull)
	})
	fake.handle("GET /repos/acme/widgets/pulls/6602/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	s.inner.github = fake.newTestClient()

	payload := envelopePayload(t, pullRequestStateEvent(issue, "dequeued", "open", number, "2026-12-27T21:04:00Z"))
	payload["pull_repository_id"], payload["pull_request_id"], payload["reason"] = repositoryID, pullID, "CI_FAILURE"
	wire, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	envelope := &contracts.Envelope{
		Source: "github", SourceEventID: "dequeued-before-github-merged", Topic: "notifications.github.acme.widgets.pr.6602",
		Payload: string(wire),
	}
	for range 2 {
		if _, err := s.inner.route(s.ctx, nil, envelope); err != nil {
			t.Fatal(err)
		}
	}
	var removals, finalized int
	if err := s.pool.QueryRow(s.ctx, `select count(*) filter (where type = 'pull_request.dequeued'),
		count(*) filter (where type = 'pull_request.finalized' and payload->>'state' = 'merged' and payload->>'merge' = $2)
		from events where issue_key=$1`, issue, merge).Scan(&removals, &finalized); err != nil {
		t.Fatal(err)
	}
	if got := reads.Load(); got != 1 || removals != 0 || finalized != 1 {
		t.Fatalf("provider pull reads = %d, dequeue events = %d, finalized merges = %d, want 1, 0, 1 on the original receipt and its replay",
			got, removals, finalized)
	}
	if got := appliedEffects(t, s.ctx, s.pool, envelope.SourceEventID)["pull_request_head"]; got != 1 {
		t.Fatalf("Dispatch committed %d head receipts for the removal, want one", got)
	}
}

func TestADequeueReplaysItsOriginalReceiptUntilGitHubAnswersOrFiveReadsFail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		answers    []string
		reason     string
		removals   int
	}{
		{name: "recovery", answers: []string{"unavailable", "unknown", "open"}, reason: "CI_FAILURE", removals: 1},
		{name: "exhaustion", answers: []string{"unavailable", "unknown", "hidden", "unavailable", "unknown"}, reason: "CI_FAILURE", removals: 1},
		{name: "moved head", answers: []string{"moved"}, reason: "CI_FAILURE"},
		{name: "reported merge", reason: "MERGE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStateIntake(t)
			const number = 6603
			const repositoryID, pullID = "31", "3106603"
			issue := seedHeadIssue(t, s.ctx, s.pool, number)
			seedProjectRepositoryID(t, s.ctx, s.pool, deliveryProject, "acme/widgets", 31)
			opened := envelopePayload(t, pullRequestStateEvent(issue, "opened", "open", number, "2026-12-27T21:00:00Z"))
			opened["pull_repository_id"], opened["pull_request_id"] = repositoryID, pullID
			s.deliverPayload(number, opened)
			if _, err := s.pool.Exec(s.ctx, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
				values ('acme/widgets', $1, $2, 'default/merge')`, number, issue); err != nil {
				t.Fatal(err)
			}

			start := time.Date(2026, 12, 27, 21, 5, 0, 0, time.UTC)
			clock := clocktest.New(start)
			var readsMu sync.Mutex
			var readTimes []time.Time
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/pulls/6603", func(w http.ResponseWriter, _ *http.Request) {
				readsMu.Lock()
				attempt := len(readTimes)
				readTimes = append(readTimes, clock.Now())
				readsMu.Unlock()
				if attempt >= len(tc.answers) {
					http.Error(w, "unexpected extra pull read", http.StatusInternalServerError)
					return
				}
				body := pullRequestStateEvent(issue, "", "open", number, "2026-12-27T21:04:00Z")
				pull := body["pull_request"].(map[string]any)
				pull["id"] = 3106603
				pull["base"].(map[string]any)["repo"] = map[string]any{"id": 31, "full_name": "acme/widgets"}
				pull["head"].(map[string]any)["repo"] = map[string]any{"id": 31, "full_name": "acme/widgets"}
				switch tc.answers[attempt] {
				case "unavailable":
					http.Error(w, "GitHub temporarily unavailable", http.StatusServiceUnavailable)
					return
				case "hidden":
					http.Error(w, "Not Found", http.StatusNotFound)
					return
				case "unknown":
					delete(pull, "state")
					delete(pull, "merged")
				case "moved":
					pull["head"].(map[string]any)["sha"] = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
				}
				mustEncode(t, w, pull)
			})
			fake.handle("GET /repos/acme/widgets/pulls/6603/commits", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{})
			})
			github := fake.newTestClient()
			newHandler := func() *Intake {
				in := newIntake(tuningFor(t), nil, s.pool, nil, github, s.inner.events, nil, NewAttributor())
				in.clock = clock
				return in
			}
			in := newHandler()
			payload := envelopePayload(t, pullRequestStateEvent(issue, "dequeued", "open", number, "2026-12-27T21:03:00Z"))
			payload["pull_repository_id"], payload["pull_request_id"], payload["reason"] = repositoryID, pullID, tc.reason
			body, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			envelope := &contracts.Envelope{
				Source: "github", SourceEventID: "timed-dequeue-delivery", Topic: "notifications.github.acme.widgets.pr.6603",
				IssuedAt: start.UnixMilli(), Payload: string(body),
			}
			replay := func(wantRetry bool) {
				t.Helper()
				ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
				defer cancel()
				if _, err := in.route(ctx, nil, envelope); (err != nil) != wantRetry {
					t.Fatalf("at %s, receipt route returned %v, want retry %t", clock.Now().Sub(start), err, wantRetry)
				}
			}
			check := func(wantReads, wantRemovals, wantReceipts int) {
				t.Helper()
				readsMu.Lock()
				got := slices.Clone(readTimes)
				readsMu.Unlock()
				if len(got) != wantReads {
					t.Fatalf("at %s, GitHub received %d pull reads, want %d: %v", clock.Now().Sub(start), len(got), wantReads, got)
				}
				for i, at := range got {
					if want := time.Duration(i) * 30 * time.Second; at.Sub(start) != want {
						t.Fatalf("GitHub read %d arrived at %s, want %s", i+1, at.Sub(start), want)
					}
				}
				var removals int
				if err := s.pool.QueryRow(s.ctx, `select count(*) from events where issue_key = $1 and type = 'pull_request.dequeued'`, issue).Scan(&removals); err != nil || removals != wantRemovals {
					t.Fatalf("at %s, Dispatch wrote %d removals, want %d: %v", clock.Now().Sub(start), removals, wantRemovals, err)
				}
				if got := appliedEffects(t, s.ctx, s.pool, envelope.SourceEventID)["pull_request_head"]; got != wantReceipts {
					t.Fatalf("at %s, Dispatch committed %d head receipts, want %d", clock.Now().Sub(start), got, wantReceipts)
				}
			}

			for i := range len(tc.answers) - 1 {
				replay(true)
				check(i+1, 0, 0)
				in = newHandler()
				clock.Advance(29 * time.Second)
				replay(true)
				check(i+1, 0, 0)
				clock.Advance(time.Second)
			}
			replay(false)
			check(len(tc.answers), tc.removals, 1)
			clock.Advance(time.Minute)
			replay(false)
			check(len(tc.answers), tc.removals, 1)
		})
	}
}

func TestADequeueKeepsItsDefinitiveReadAcrossAnOverlappingDeliveryAndFailedCommit(t *testing.T) {
	t.Parallel()
	s := newStateIntake(t)
	const number = 6604
	issue := seedHeadIssue(t, s.ctx, s.pool, number)
	seedProjectRepositoryID(t, s.ctx, s.pool, deliveryProject, "acme/widgets", 31)
	opened := envelopePayload(t, pullRequestStateEvent(issue, "opened", "open", number, "2026-12-27T21:00:00Z"))
	opened["pull_repository_id"], opened["pull_request_id"] = "31", "3106604"
	s.deliverPayload(number, opened)
	if _, err := s.pool.Exec(s.ctx, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		values ('acme/widgets', $1, $2, 'default/merge')`, number, issue); err != nil {
		t.Fatal(err)
	}
	const deliveryID = "checkpointed-current-dequeue"
	payload := envelopePayload(t, pullRequestStateEvent(issue, "dequeued", "open", number, "2026-12-27T21:03:00Z"))
	payload["pull_repository_id"], payload["pull_request_id"], payload["reason"] = "31", "3106604", "CI_FAILURE"
	wire, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	envelope := &contracts.Envelope{
		Source: "github", SourceEventID: deliveryID, Topic: "notifications.github.acme.widgets.pr.6604",
		Payload: string(wire),
	}
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	started, answer := make(chan struct{}), make(chan struct{})
	reply := sync.OnceFunc(func() { close(answer) })
	defer reply()
	fake.handle("GET /repos/acme/widgets/pulls/6604", func(w http.ResponseWriter, r *http.Request) {
		if reads.Add(1) == 1 {
			close(started)
		}
		select {
		case <-answer:
		case <-r.Context().Done():
			return
		}
		body := pullRequestStateEvent(issue, "", "open", number, "2026-12-27T21:04:00Z")
		pull := body["pull_request"].(map[string]any)
		pull["id"] = 3106604
		pull["base"].(map[string]any)["repo"] = map[string]any{"id": 31, "full_name": "acme/widgets"}
		pull["head"].(map[string]any)["repo"] = map[string]any{"id": 31, "full_name": "acme/widgets"}
		mustEncode(t, w, pull)
	})
	github := fake.newTestClient()
	s.inner.github = github
	clock := clocktest.New(time.Date(2026, 12, 27, 21, 5, 0, 0, time.UTC))
	s.inner.clock = clock
	newHandler := func() *Intake {
		in := newIntake(tuningFor(t), nil, s.pool, nil, github, s.inner.events, nil, NewAttributor())
		in.clock = clock
		return in
	}
	failure := errors.New("the event's commit was interrupted")
	firstContext := store.WithBeforeCommit(s.ctx, func(ctx context.Context, tx pgx.Tx) error {
		var claiming bool
		if err := tx.QueryRow(ctx, `select exists (select from applied_deliveries where delivery_id = $1 and effect = 'pull_request_head')`, deliveryID).Scan(&claiming); err != nil {
			return err
		}
		if claiming {
			return failure
		}
		return nil
	})
	done := make(chan error, 1)
	go func() {
		_, err := s.inner.route(firstContext, nil, envelope)
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("the original delivery settled before reaching GitHub: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("UNKNOWN: the original provider request never reached GitHub")
	}
	duplicateCtx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	if _, err := newHandler().route(duplicateCtx, nil, envelope); err == nil || duplicateCtx.Err() != nil || reads.Load() != 1 {
		t.Fatalf("overlap reached GitHub %d times, route error %v, context error %v; want a timely retry and only the first read", reads.Load(), err, duplicateCtx.Err())
	}
	reply()
	if err := <-done; !errors.Is(err, failure) {
		t.Fatalf("interrupted final write returned %v, want %v", err, failure)
	}
	if got := appliedEffects(t, s.ctx, s.pool, deliveryID)["pull_request_head"]; got != 0 {
		t.Fatalf("the failed write committed %d original head receipts, want zero", got)
	}
	if _, err := newHandler().route(s.ctx, nil, envelope); err != nil {
		t.Fatal(err)
	}
	var events int
	if err := s.pool.QueryRow(s.ctx, `select count(*) from events where issue_key = $1 and type = 'pull_request.dequeued'`, issue).Scan(&events); err != nil || events != 1 || reads.Load() != 1 {
		t.Fatalf("the replacement left %d dequeue events, %d GitHub reads, %v; want one exact event and only the original read", events, reads.Load(), err)
	}
}
