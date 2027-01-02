package outbox

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAcceptedSearchBackoffDoesNotHoldDeliberateDelivery(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name      string
		relayOnly bool
	}{
		{"publisher", false},
		{"relay only", true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			t.Run("Search in backoff", func(t *testing.T) {
				checkAcceptedSearchOrdering(t, mode.relayOnly, false)
			})
			t.Run("Search due in the same pass", func(t *testing.T) {
				checkAcceptedSearchOrdering(t, mode.relayOnly, true)
			})
		})
	}
}

func checkAcceptedSearchOrdering(t *testing.T, relayOnly, searchDue bool) {
	t.Helper()
	const session, otherIssue = "s-search-order", "T-2"
	const target = "session:" + session
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	var failClaims atomic.Bool
	rig := newRelayRig(t, listener, func(input *api.DepsInput) {
		input.NewIssueSession = session
		input.ControllerHolders = func(context.Context) (map[string]struct{}, error) {
			if failClaims.Load() {
				return nil, errors.New("the controller claim read is unavailable")
			}
			return nil, nil
		}
	})
	ctx := t.Context()
	execOne(t, rig, "add an issue for the independent ordering control", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'TT', 2, 'Other issue', '{"kind":"user","id":"alice"}', 'V')`, otherIssue)
	deps := rig.deps(t)
	if relayOnly {
		deps.Publisher = nil
	}
	box := New(deps)
	hold, _ := box.tryHold(ctx)
	if hold == nil {
		t.Fatal("the Search-capable publisher did not take the hold")
	}
	t.Cleanup(func() {
		if err := hold.Release(context.Background()); err != nil {
			t.Errorf("release the publisher hold: %v", err)
		}
	})
	committed := func(post, issue, reason, class string) model.DeliveryIntent {
		t.Helper()
		intent := requireCommittedIntents(t, rig.database, post, 1)[0]
		if intent.Reason != reason || intent.ControllerDelivery != class || intent.Target != target ||
			intent.EventOwner != "issue:"+issue || intent.EventID == nil || intent.DedupeID != post+":aside" {
			t.Fatalf("committed copy = %+v, want %s on issue %s to %s with its own delivery key", intent, class, issue, target)
		}
		if !relayOnly {
			execOne(t, rig, "make the writer's event eligible in the publisher's retry pass", `
				update event_delivery_state set published_at = now() where id = $1`, *intent.EventID)
		}
		return intent
	}
	pass := func() {
		t.Helper()
		if _, failed, fenced, _ := box.relayDueIntents(ctx, hold, false); failed || fenced {
			t.Fatalf("intent pass failed=%t fenced=%t", failed, fenced)
		}
	}
	searchPost := createdID(t, "automatic Search", dispatchAs(t, rig.handler, http.MethodPost,
		"/api/v2/issues/"+relayIssue+"/search-intake", map[string]string{"session": session, "body": "A Search result."}))
	search := committed(searchPost, relayIssue, model.IntentReasonSearchIntake, contracts.ControllerDeliverySearch)

	failClaims.Store(true)
	pass()
	backoff := intentByID(t, rig.database, search.ID)
	if backoff.State != model.IntentPending || backoff.AttemptCount != 1 || backoff.NextAttemptAt == nil || backoff.LastError == nil ||
		*backoff.LastError != "Dispatch could not read controller claims for this search intake message" || len(listener.sendsUnder(search.DedupeID)) != 0 {
		t.Fatalf("Search copy %s did not record backoff after reaching the claim read: %+v", search.DedupeID, backoff)
	}
	execOne(t, rig, "keep the recorded Search backoff active across the deliberate writes", `
		update delivery_intents set next_attempt_at = now() + interval '1 minute'
		where id = $1 and state = 'pending' and next_attempt_at is not null`, search.ID)

	direct := func(issue string) model.DeliveryIntent {
		t.Helper()
		post := createdID(t, "deliberate issue message", dispatchAs(t, rig.handler, http.MethodPost,
			"/api/v1/issues/"+issue+"/messages", map[string]string{"body": "A deliberate message for " + issue, "target": target, "delivery": "aside"}))
		return committed(post, issue, model.IntentReasonDirect, contracts.ControllerDeliveryDeliberate)
	}
	same, other := direct(relayIssue), direct(otherIssue)
	if search.EventSeq >= same.EventSeq {
		t.Fatalf("Search sequence %d does not precede same-issue deliberate sequence %d", search.EventSeq, same.EventSeq)
	}
	makeDue := func() {
		t.Helper()
		execOne(t, rig, "let the original Search copy retry", `
			update delivery_intents set next_attempt_at = now() where id = $1 and state = 'pending'`, search.ID)
	}
	if searchDue {
		makeDue()
	}
	selected, err := box.loadDuePassIntents(ctx, relayOnly, nil)
	if err != nil {
		t.Fatal(err)
	}
	contains := func(id string) bool {
		return slices.ContainsFunc(selected, func(intent model.DeliveryIntent) bool { return intent.ID == id })
	}
	if contains(search.ID) != searchDue || !contains(other.ID) {
		t.Fatalf("Search %s selected=%t (want %t), different-issue deliberate %s selected=%t (want true)",
			search.DedupeID, contains(search.ID), searchDue, other.DedupeID, contains(other.ID))
	}
	if !contains(same.ID) {
		t.Errorf("the selector omitted same-issue deliberate %s while Search %s was pending", same.DedupeID, search.DedupeID)
	}
	pass()
	checkSent := func(intent model.DeliveryIntent) {
		t.Helper()
		got := intentByID(t, rig.database, intent.ID)
		sends := listener.sendsUnder(intent.DedupeID)
		t.Logf("intent %s key %s state=%s requests=%v", intent.ID, intent.DedupeID, got.State, sends)
		if got.State != model.IntentSent || len(sends) != 1 || sends[0].answered != sendStored {
			t.Errorf("intent %s key %s state=%s requests=%v, want one stored send and both rows sent", intent.ID, intent.DedupeID, got.State, sends)
		}
		if attempt := messageAttempt(t, rig.database, intent.PostID, 1); attempt.state != model.DeliveryStateSent {
			t.Errorf("intent %s attempt state=%s, want sent", intent.ID, attempt.state)
		}
	}
	checkSent(other)
	checkSent(same)
	still := intentByID(t, rig.database, search.ID)
	wantTries := 1
	if searchDue {
		wantTries++
	}
	if still.State != model.IntentPending || still.AttemptCount != wantTries || len(listener.sendsUnder(search.DedupeID)) != 0 {
		t.Fatalf("Search %s settled or sent during the deliberate pass: state=%s tries=%d want=%d requests=%v",
			search.DedupeID, still.State, still.AttemptCount, wantTries, listener.sendsUnder(search.DedupeID))
	}
	t.Logf("Search intent %s key %s remained pending with %d retry records and no requests", search.ID, search.DedupeID, still.AttemptCount)
	failClaims.Store(false)
	makeDue()
	pass()
	pass()
	checkSent(search)
	checkSent(same)
	checkSent(other)
}
