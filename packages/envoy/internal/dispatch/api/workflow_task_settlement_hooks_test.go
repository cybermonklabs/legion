//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTaskCIFindingMailboxRetryRequiresActiveRepair(t *testing.T) {
	for _, control := range []string{"active-repair", "finished-repair"} {
		t.Run(control, func(t *testing.T) {
			f := newTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"},
				map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
			work := f.take(t, "work", f.team)
			implementer := f.worker(t, "session-mailbox-implementer")
			f.reportFor(t, work, f.confirmAt(t, work, implementer, taskWorkflowHead), implementer,
				report.Facts{Summary: "Implemented work", Commit: taskWorkflowHead, Body: "{}"})
			review := f.take(t, "review", f.team)
			reviewer := f.worker(t, "session-mailbox-reviewer")
			reviewBinding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
			f.publishAt(t, taskWorkflowHead, nil, failedBuild())
			view := f.workflow(t)
			if len(view.CIFailures) != 1 || view.CIFailures[0].Source != work || len(view.FailureRounds) != 1 {
				t.Fatalf("UNKNOWN: the provider did not start one exact repair: %+v", view.CIFailures)
			}
			fix := view.CIFailures[0].Fix
			fixer := f.worker(t, tourRecipient)
			fixBinding := f.confirmAt(t, fix, fixer, taskWorkflowHead)
			finding := f.reportFor(t, review, reviewBinding, reviewer, report.Facts{
				Summary: "Manual finding for the repair mailbox", Verdict: "fail", FailedTasks: []string{"work"}, Commit: taskWorkflowHead, Body: "{}",
			})
			intents, err := readDeliveryIntents(t.Context(), f.database.Pool, `event_id in (
				select id from events where issue_key = $1 and type = $2 and payload->>'receipt' = $3) and state = 'pending'`,
				f.issue.Key, report.Event, finding.ID)
			if err != nil || len(intents) != 1 {
				t.Fatalf("UNKNOWN: no exact automatic intent for finding %s: %+v (%v)", finding.ID, intents, err)
			}
			original := intents[0]
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+fixer.Token {
					WriteJSON(w, http.StatusOK, map[string]string{"session_id": fixer.Token, "state": dispatchenvoy.StateGone})
					return
				}
				t.Errorf("the gone-session fixture did not expect %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}))
			t.Cleanup(listener.Close)
			f.served.deps.Envoy = dispatchenvoy.New(listener.URL)
			gone, err := f.served.deps.Envoy.SessionIncludingStopped(t.Context(), fixer.Token)
			if err != nil || gone.SessionID != fixer.Token || gone.State != dispatchenvoy.StateGone {
				t.Fatalf("UNKNOWN: the real registry client did not read the target as gone: %+v (%v)", gone, err)
			}
			f.served.deps.AgentPublisher = nil
			expireFindingTakeover(t, f, original.ID)
			relaySeededIntents(t, f.served, f.database, original.PostID)
			delivery, err := loadMessageDeliveryAttempt(t.Context(), f.database.Pool, original.PostID, 1)
			if err != nil || delivery.State != model.DeliveryStateFailed || delivery.EnvelopeID != nil ||
				delivery.Error == nil || !strings.HasPrefix(*delivery.Error, contracts.NoLiveSession) {
				t.Fatalf("UNKNOWN: the original attempt did not fail without a mailbox publisher: %+v (%v)", delivery, err)
			}
			if control == "finished-repair" {
				f.reportFor(t, fix, fixBinding, fixer, report.Facts{Summary: "Finished the repair", Commit: taskWorkflowHead, Verdict: "pass", Body: "{}"})
				if after := f.workflow(t); len(after.FailureRounds) != 0 || taskAttemptIn(t, after, fix).Report == nil {
					t.Fatalf("UNKNOWN: the repair's active round did not finish: %+v", after.FailureRounds)
				}
			}
			publisher := NewAgentPublishRecorder()
			f.served.deps.AgentPublisher = publisher
			retry := decodeBody[model.MessageDelivery](t, wantStatus(t, "retry through the mounted route",
				dispatchRequest(t, f.handler, http.MethodPost, "/api/v2/messages/"+original.PostID+"/deliveries",
					map[string]string{"delivery": "aside"}, "alice"), http.StatusCreated))
			retries, err := readDeliveryIntents(t.Context(), f.database.Pool, `post_kind = 'message' and post_id = $1 and attempt = 2 and state = 'pending'`, original.PostID)
			if err != nil || retry.Attempt != 2 || len(retries) != 1 {
				t.Fatalf("UNKNOWN: no mounted retry pending for the exact finding: %+v (%v)", retries, err)
			}
			if retried := retries[0]; retried.EventID == nil || original.EventID == nil || *retried.EventID != *original.EventID ||
				retried.EventSeq != original.EventSeq || retried.DedupeID != original.DedupeID {
				t.Fatalf("UNKNOWN: the retry lost its original finding provenance: original %+v, retry %+v", original, retried)
			}
			expireFindingTakeover(t, f, retries[0].ID)
			relaySeededIntents(t, f.served, f.database, original.PostID)
			published := publisher.Published()
			delivery, err = loadMessageDeliveryAttempt(t.Context(), f.database.Pool, original.PostID, 2)
			if err != nil {
				t.Fatal(err)
			}
			if control == "active-repair" {
				if len(published) != 1 || published[0].Topic != contracts.LegacyAgentSubject(fixer.Token) ||
					published[0].DedupeKey != contracts.AgentSendDedupeKey(fixer.Token, original.DedupeID) ||
					!strings.Contains(published[0].PayloadSummary+published[0].Payload, finding.ID) ||
					delivery.State != model.DeliveryStateQueued || delivery.EnvelopeID == nil {
					t.Fatalf("UNKNOWN: the active repair's mailbox control did not publish its exact automatic finding: %+v with delivery %+v", published, delivery)
				}
			} else if len(published) != 0 || delivery.EnvelopeID != nil || delivery.State != model.DeliveryStateFailed {
				t.Fatalf("mailbox fallback published a finding after its repair finished: %+v with delivery %+v", published, delivery)
			}
		})
	}
}

func expireFindingTakeover(t *testing.T, f taskSettlementFixture, intent string) {
	t.Helper()
	var expired bool
	if err := f.database.Pool.QueryRow(t.Context(), `update delivery_intents set first_tried_at = now() - interval '1 hour'
		where id = $1 and state = 'pending' and first_tried_at is null returning first_tried_at < now() - interval '1 minute'`,
		intent).Scan(&expired); err != nil || !expired {
		t.Fatalf("UNKNOWN: the exact intent did not move past the listener takeover window: %t (%v)", expired, err)
	}
}
