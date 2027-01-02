//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	searchRecipient             = "ses_fixture_target"
	listenerSearchSendRoute     = "/v1/messages/send/search-v1"
	listenerGateOffSearchAnswer = "packages/envoy/cmd/listener/testdata/search-send-gate-off-answer.json"
	listenerClaimedSearchAnswer = "packages/envoy/cmd/listener/testdata/search-send-claimed-answer.json"
	listenerMaybeStoredAnswers  = "packages/envoy/cmd/listener/testdata/send-maybe-stored-answers.json"
)

type recordedListenerAnswer struct {
	Status     int            `json:"status"`
	RetryAfter string         `json:"retry_after"`
	Body       map[string]any `json:"body"`
}

func readListenerAnswer(t *testing.T, path, row string) recordedListenerAnswer {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), path))
	if err != nil {
		t.Fatalf("read the listener's answer %s (the listener's tests write it with -update): %v", path, err)
	}
	if row == "" {
		var answer recordedListenerAnswer
		if err := json.Unmarshal(data, &answer); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return answer
	}
	var answers map[string]recordedListenerAnswer
	if err := json.Unmarshal(data, &answers); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	answer, ok := answers[row]
	if !ok {
		t.Fatalf("%s holds no row %q", path, row)
	}
	return answer
}

func serveRecordedSearchAnswer(t *testing.T, listener *apitest.ReadAsBeforeListener, answer recordedListenerAnswer, times int32) *atomic.Int32 {
	t.Helper()
	upstream, err := url.Parse(listener.Url)
	if err != nil {
		t.Fatalf("parse the listener's address: %v", err)
	}
	body, err := json.Marshal(answer.Body)
	if err != nil {
		t.Fatalf("encode the listener's recorded answer: %v", err)
	}
	forward := httputil.NewSingleHostReverseProxy(upstream)
	var served atomic.Int32
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == listenerSearchSendRoute && (times == 0 || served.Load() < times) {
			served.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Envoy-Search-Send", "1")
			if answer.RetryAfter != "" {
				w.Header().Set("Retry-After", answer.RetryAfter)
			}
			w.WriteHeader(answer.Status)
			_, _ = w.Write(body)
			return
		}
		forward.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, front.Close)
	listener.Url = front.URL
	return &served
}

type searchIntentRest struct {
	intentState, attemptState, envelope, failure string
	attempts                                     int
	scheduled                                    bool
}

func searchIntentOf(t *testing.T, rig *testserver.IntentRig, post string) searchIntentRest {
	t.Helper()
	var rest searchIntentRest
	if err := rig.Database.Pool.QueryRow(testwait.Context(t), `
		select i.state, d.state, coalesce(d.envelope_id, ''), coalesce(i.last_error, ''), i.attempt_count,
		       i.next_attempt_at is not null and i.attempt_count > 0
		from delivery_intents i
		join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
		where i.post_kind = 'comment' and i.post_id = $1`,
		post).Scan(&rest.intentState, &rest.attemptState, &rest.envelope, &rest.failure, &rest.attempts, &rest.scheduled); err != nil {
		t.Fatalf("read the delivery intent of %s: %v", post, err)
	}
	return rest
}

func settledIntent(t *testing.T, rig *testserver.IntentRig, post, reason, state string) model.DeliveryIntent {
	t.Helper()
	intents := testserver.AwaitIntentsSettled(t, rig.Database, post)
	if len(intents) != 1 || intents[0].Reason != reason || intents[0].State != state {
		t.Fatalf("intents of %s = %+v, want one %s intent in state %s", post, intents, reason, state)
	}
	return intents[0]
}

func attemptEnvelope(t *testing.T, rig *testserver.IntentRig, post string) string {
	t.Helper()
	attempts := testserver.MessageAttempts(t, rig.Database, post)
	if len(attempts) != 1 {
		t.Fatalf("attempts of %s = %+v, want one", post, attempts)
	}
	return core.Deref(attempts[0].EnvelopeID)
}

func storedOfflineCopyAt(t *testing.T, client *envoybustest.Client, recipient string, from uint64) (contracts.Envelope, string, natsgo.Header, uint64) {
	t.Helper()
	stored, err := client.NextStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(recipient), from)
	if err != nil {
		t.Fatalf("read the copy queued for %s from sequence %d: %v", recipient, from, err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatalf("decode the copy at sequence %d: %v", stored.Sequence, err)
	}
	header, err := natsgo.DecodeHeadersMsg(stored.HeaderBlock)
	if err != nil {
		t.Fatalf("decode the headers of the copy at sequence %d: %v", stored.Sequence, err)
	}
	return item, string(stored.Data), header, stored.Sequence
}

func TestSearchIntakeHandoverChecksSuccessor(t *testing.T) {
	for _, path := range []struct {
		name          string
		live, gateOff bool
	}{
		{name: "live_listener", live: true},
		{name: "offline_dispatch"},
		{name: "gate_off_live", live: true, gateOff: true},
		{name: "gate_off_offline", gateOff: true},
	} {
		t.Run(path.name, func(t *testing.T) {
			const automatic, deliberate = "Automatic Search capture before handover", "A deliberately addressed message before handover"
			session := apitest.ReadAsBeforeSession{Title: "Search recipient", Capabilities: []string{"aside", "btw", "steer"}}
			if !path.live {
				session.registry = readAsBeforeGone
			}
			listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{searchRecipient: session}, nil)
			var gateOffAnswers *atomic.Int32
			if path.gateOff && path.live {
				gateOffAnswers = serveRecordedSearchAnswer(t, listener, readListenerAnswer(t, listenerGateOffSearchAnswer, ""), 0)
			}
			rig := testserver.NewIntentRig(t, "HANDOVER", listener, nil, testserver.TestServerOptions{
				IssuesTestOptions: apitest.IssuesTestOptions{
					NewIssueSession:   searchRecipient,
					ControllerHolders: func(context.Context) (map[string]struct{}, error) { return nil, nil },
				},
			})
			deps := api.ServerDepsForTest(rig.Served)
			deps.ControllerDeliveryGate = !path.gateOff
			var broker *envoybustest.Client
			if !path.live {
				broker = newOfflineSearchPublisher(t, rig.Database)
				deps.AgentPublisher = broker
			}
			testserver.RunRelayBeside(t, rig.Served)
			awaitSearchIntakeReader(t, rig)
			subject := contracts.LegacyAgentSubject(searchRecipient)

			response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, searchIntakePath(rig.Issue),
				map[string]string{"session": searchRecipient, "body": automatic}, "alice")
			post := rig.CreatedMessage(t, automatic, response)
			var searchSequence uint64
			if path.gateOff {
				rest := testwait.Until(t, "the classified Search refusal to be recorded", func() (searchIntentRest, bool) {
					rest := searchIntentOf(t, rig, post)
					return rest, rest.intentState != model.IntentPending || rest.failure != ""
				})
				if rest.intentState != model.IntentPending || rest.attemptState != model.DeliveryStatePending || !rest.scheduled || rest.envelope != "" {
					t.Fatalf("Search with the gate off left %+v, want a pending intent and attempt, a retry scheduled and no envelope", rest)
				}
				if !regexp.MustCompile(`controller delivery authority is unavailable for search Dispatch event "[^"]+"`).MatchString(rest.failure) ||
					!strings.Contains(rest.failure, " to "+strconv.Quote(subject)) {
					t.Fatalf("Search with the gate off failed with %q, want the unavailable authority named for %s", rest.failure, subject)
				}
				if path.live {
					if gateOffAnswers.Load() == 0 {
						t.Fatal("Search did not reach the listener's guarded send route, which answered the recorded refusal")
					}
				} else {
					if sends := rig.Listened.SendsOf(automatic); len(sends) != 0 {
						t.Fatalf("unresolved Search reached the listener: %v", sends)
					}
					if copies := storedOfflineSearchCopies(t, broker, searchRecipient); len(copies) != 0 {
						t.Fatalf("the refused Search created broker copies %+v", copies)
					}
				}
			} else {
				wantState := model.IntentSent
				if !path.live {
					wantState = model.IntentQueued
				}
				settledIntent(t, rig, post, model.IntentReasonSearchIntake, wantState)
				envelope := attemptEnvelope(t, rig, post)
				if envelope == "" {
					t.Fatalf("the Search attempt of %s names no envelope", post)
				}
				if path.live {
					sends := rig.Listened.SendsOf(automatic)
					if len(sends) != 1 || sends[0].Path != listenerSearchSendRoute || sends[0].Session != searchRecipient {
						t.Fatalf("Search reached the listener as %v, want one guarded Search send to %s", sends, searchRecipient)
					}
					if want := "envelope-" + searchRecipient + "-1"; envelope != want {
						t.Fatalf("the Search attempt records envelope %q, want the listener's answer %q", envelope, want)
					}
				} else {
					item, _, header, sequence := storedOfflineCopyAt(t, broker, searchRecipient, 1)
					if item.EventID != envelope || item.PayloadSummary != automatic || item.Topic != subject ||
						item.ControllerDelivery != contracts.ControllerDeliverySearch || header.Get(envoybustest.ControllerDeliveryEpochHeader) == "" {
						t.Fatalf("the queued Search copy is %+v with epoch %q, want event %s, summary %q, topic %s, class search and an epoch",
							item, header.Get(envoybustest.ControllerDeliveryEpochHeader), envelope, automatic, subject)
					}
					searchSequence = sequence
				}
			}

			posted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/messages",
				map[string]string{"target": "session:" + searchRecipient, "delivery": "aside", "body": deliberate}, "alice")
			manual := rig.CreatedMessage(t, deliberate, posted)
			wantState := model.IntentSent
			if !path.live {
				wantState = model.IntentQueued
			}
			settledIntent(t, rig, manual, model.IntentReasonMention, wantState)
			envelope := attemptEnvelope(t, rig, manual)
			if envelope == "" {
				t.Fatalf("the deliberate attempt of %s names no envelope", manual)
			}
			if path.live {
				if sends := rig.Listened.SendsOf(deliberate); len(sends) != 1 || sends[0].Path != "/v1/messages/send" || sends[0].Session != searchRecipient {
					t.Fatalf("the deliberate message reached the listener as %v, want one send to %s", sends, searchRecipient)
				}
				return
			}
			item, data, header, _ := storedOfflineCopyAt(t, broker, searchRecipient, searchSequence+1)
			if item.EventID != envelope || item.PayloadSummary != deliberate || item.DispatchDeliveryClass() != contracts.ControllerDeliveryDeliberate ||
				!strings.Contains(data, `"dispatch_deliberate":true`) || strings.Contains(data, `"controller_delivery"`) ||
				header.Get(envoybustest.ControllerDeliveryEpochHeader) != "" {
				t.Fatalf("the queued deliberate copy is %s with epoch %q, want event %s, class deliberate, dispatch_deliberate and no epoch",
					data, header.Get(envoybustest.ControllerDeliveryEpochHeader), envelope)
			}
		})
	}
}

func TestSearchIntakeLiveSendStopsAtControllerClaim(t *testing.T) {
	const automatic, deliberate = "Automatic Search capture", "A deliberately addressed message"
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		searchRecipient: {Title: "Search recipient", Capabilities: []string{"aside", "btw", "steer"}},
	}, nil)
	claimed := serveRecordedSearchAnswer(t, listener, readListenerAnswer(t, listenerClaimedSearchAnswer, ""), 0)
	rig := testserver.NewIntentRig(t, "CLAIM", listener, nil, testserver.TestServerOptions{
		IssuesTestOptions: apitest.IssuesTestOptions{
			NewIssueSession:   searchRecipient,
			ControllerHolders: func(context.Context) (map[string]struct{}, error) { return nil, nil },
		},
	})
	api.ServerDepsForTest(rig.Served).ControllerDeliveryGate = true
	testserver.RunRelayBeside(t, rig.Served)
	awaitSearchIntakeReader(t, rig)

	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, searchIntakePath(rig.Issue),
		map[string]string{"session": searchRecipient, "body": automatic}, "alice")
	post := rig.CreatedMessage(t, automatic, response)
	settledIntent(t, rig, post, model.IntentReasonSearchIntake, model.IntentRefused)
	if envelope := attemptEnvelope(t, rig, post); envelope != "" {
		t.Fatalf("the refused Search attempt records envelope %q, want none", envelope)
	}
	if claimed.Load() != 1 {
		t.Fatalf("the listener answered %d Search sends with its recorded claim refusal, want one and no retry", claimed.Load())
	}

	posted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/messages",
		map[string]string{"target": "session:" + searchRecipient, "delivery": "aside", "body": deliberate}, "alice")
	manual := rig.CreatedMessage(t, deliberate, posted)
	settledIntent(t, rig, manual, model.IntentReasonMention, model.IntentSent)
	if envelope := attemptEnvelope(t, rig, manual); envelope != "envelope-"+searchRecipient+"-1" {
		t.Fatalf("the deliberate attempt records envelope %q, want the listener's answer", envelope)
	}
	if sends := rig.Listened.SendsOf(deliberate); len(sends) != 1 || sends[0].Session != searchRecipient {
		t.Fatalf("the deliberate message reached the listener as %v, want one send to %s", sends, searchRecipient)
	}
}

func TestSearchIntakeRetainsAnUnconfirmedStoreAfterControllerClaim(t *testing.T) {
	const automatic, deliberate = "Automatic Search capture", "A deliberately addressed message"
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		searchRecipient: {Title: "Search recipient", Capabilities: []string{"aside", "btw", "steer"}},
	}, nil)
	unconfirmed := serveRecordedSearchAnswer(t, listener, readListenerAnswer(t, listenerMaybeStoredAnswers, "maybe_stored"), 1)
	var readsAfterStore atomic.Int32
	claim := make(chan struct{})
	claimedNow := sync.OnceFunc(func() { close(claim) })
	testcleanup.Add(t, claimedNow)
	rig := testserver.NewIntentRig(t, "UNSURE", listener, nil, testserver.TestServerOptions{
		IssuesTestOptions: apitest.IssuesTestOptions{
			NewIssueSession: searchRecipient,
			ControllerHolders: func(ctx context.Context) (map[string]struct{}, error) {
				if unconfirmed.Load() == 0 {
					return nil, nil
				}
				switch readsAfterStore.Add(1) {
				case 1:
					return nil, errors.New("a transient controller claim read failure after the unconfirmed store")
				default:
					select {
					case <-claim:
						return map[string]struct{}{searchRecipient: {}}, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
			},
		},
	})
	api.ServerDepsForTest(rig.Served).ControllerDeliveryGate = true
	testserver.RunRelayBeside(t, rig.Served)
	awaitSearchIntakeReader(t, rig)

	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, searchIntakePath(rig.Issue),
		map[string]string{"session": searchRecipient, "body": automatic}, "alice")
	post := rig.CreatedMessage(t, automatic, response)
	testwait.Until(t, "Dispatch to retry the unconfirmed store and then fail a controller read", func() (searchIntentRest, bool) {
		rest := searchIntentOf(t, rig, post)
		if rest.intentState != model.IntentPending {
			t.Fatalf("the Search intent settled as %+v before the claim", rest)
		}
		if rest.attempts < 2 {
			return rest, false
		}
		if rest.failure != contracts.StoreUnconfirmedCause {
			t.Fatalf("the Search intent failed with %q, want %q kept across the failed claim read", rest.failure, contracts.StoreUnconfirmedCause)
		}
		return rest, true
	})
	claimedNow()

	intent := settledIntent(t, rig, post, model.IntentReasonSearchIntake, model.IntentFailed)
	if intent.LastError == nil || *intent.LastError != contracts.StoreUnconfirmedCause {
		t.Fatalf("the failed Search intent names %v, want %q", intent.LastError, contracts.StoreUnconfirmedCause)
	}
	if envelope := attemptEnvelope(t, rig, post); envelope != "" {
		t.Fatalf("the unconfirmed Search attempt records envelope %q, want none", envelope)
	}
	if sends := rig.Listened.SendsOf(automatic); len(sends) != 1 || unconfirmed.Load() != 1 {
		t.Fatalf("Search reached the listener as %v (%d answered unconfirmed), want one send and no second store after the claim", sends, unconfirmed.Load())
	}

	posted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/messages",
		map[string]string{"target": "session:" + searchRecipient, "delivery": "aside", "body": deliberate}, "alice")
	manual := rig.CreatedMessage(t, deliberate, posted)
	settledIntent(t, rig, manual, model.IntentReasonMention, model.IntentSent)
	if sends := rig.Listened.SendsOf(deliberate); len(sends) != 1 || sends[0].Session != searchRecipient {
		t.Fatalf("the deliberate message reached the listener as %v, want one send to %s", sends, searchRecipient)
	}
}

func claimControllerRole(t *testing.T, client *envoybustest.Client, gate *store.ControllerDeliveryGate, role, holder string) {
	t.Helper()
	ctx := testwait.Context(t)
	change := listenerwire.ControllerClaimChange{
		ID: "claim-" + holder, Role: role, Key: role, NewHolder: holder, Revision: 1,
		Value: []byte(`{"holder_session_id":"` + holder + `"}`),
	}
	reservations, err := gate.BeginClaimChange(ctx, change)
	if err != nil {
		t.Fatalf("begin the claim of %s by %s: %v", role, holder, err)
	}
	for _, reserved := range reservations {
		result, err := client.ResolveDeliveryPermit(ctx, reserved.Permit)
		if err != nil {
			t.Fatalf("settle the held delivery %+v before the claim: %v", reserved, err)
		}
		if err := client.FinishControllerDelivery(ctx, reserved.Permit, result); err != nil {
			t.Fatalf("record the held delivery's result %v: %v", result, err)
		}
	}
	if err := gate.CompleteClaimChange(ctx, role, change.ID, holder); err != nil {
		t.Fatalf("complete the claim of %s by %s: %v", role, holder, err)
	}
}

func TestSearchIntakeOfflinePublishStopsAtControllerClaim(t *testing.T) {
	ctx := testwait.Context(t)
	const recipient, role = "ses_search_claim", "legion-test-controller"
	const automatic, deliberate = "Automatic Search capture", "A deliberately addressed message"
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		recipient: {Title: "Search recipient", Capabilities: []string{"aside", "btw", "steer"}, Registry: readAsBeforeGone},
	}, nil)
	rig := testserver.NewIntentRig(t, "OFFCLAIM", listener, nil, testserver.TestServerOptions{
		TakeoverWindow: time.Nanosecond,
		IssuesTestOptions: apitest.IssuesTestOptions{
			NewIssueSession:   recipient,
			ControllerHolders: func(context.Context) (map[string]struct{}, error) { return nil, nil },
		},
	})
	_, addr := testnats.Start(t)
	served, gate := connectOfflineSearchGate(t, rig.Database, addr)
	subject := contracts.LegacyAgentSubject(recipient)
	blocked := testnats.StartUnansweredRelayOn(t, addr, subject)
	publisher := connectOfflineSearchPublisher(t, blocked.URL())
	deps := api.ServerDepsForTest(rig.Served)
	deps.ControllerDeliveryGate = true
	deps.AgentPublisher = publisher
	testserver.RunRelayBeside(t, rig.Served)
	awaitSearchIntakeReader(t, rig)

	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	blocked.HoldNext(release)
	answered := rig.InBackground(t, http.MethodPost, searchIntakePath(rig.Issue), map[string]string{"session": recipient, "body": automatic})
	testwait.Eventually(t, "Search's real write to the recipient subject to reach the hold", func() bool { return blocked.Sent() == 1 })
	claimControllerRole(t, served, gate, role, recipient)
	state, err := served.ControllerDeliveryState(ctx, recipient)
	if err != nil || !state.Controller || state.Pending {
		t.Fatalf("after the claim %s's delivery state is %+v (%v), want a settled controller", recipient, state, err)
	}
	resume()

	post := rig.CreatedMessage(t, automatic, testwait.Receive(t, "the Search submission response", answered))
	settledIntent(t, rig, post, model.IntentReasonSearchIntake, model.IntentFailed)
	if envelope := attemptEnvelope(t, rig, post); envelope != "" {
		t.Fatalf("the Search attempt records envelope %q after the claim, want none", envelope)
	}
	if copies := storedOfflineSearchCopies(t, served, recipient); len(copies) != 0 {
		t.Errorf("Search stored one or more envelopes after the confirmed controller claim: %+v", copies)
	}

	posted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/messages",
		map[string]string{"target": "session:" + recipient, "delivery": "aside", "body": deliberate}, "alice")
	manual := rig.CreatedMessage(t, deliberate, posted)
	settledIntent(t, rig, manual, model.IntentReasonMention, model.IntentQueued)
	envelope := attemptEnvelope(t, rig, manual)
	item, _, _, sequence := storedOfflineCopyAt(t, served, recipient, 1)
	if sequence == 0 || envelope == "" || item.EventID != envelope || item.Topic != subject || item.PayloadSummary != deliberate {
		t.Fatalf("the deliberate delivery stored %+v at sequence %d, want envelope %q on %s", item, sequence, envelope, subject)
	}
	if _, err := served.NextStoredMessage(ctx, subject, sequence+1); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the deliberate delivery added more than one recipient sequence (%v)", err)
	}
}
