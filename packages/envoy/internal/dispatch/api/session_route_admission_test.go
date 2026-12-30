package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const sessionAdmissionRecipient = "recipient-at-mutation-admission"

func sessionAdmissionFixture(t *testing.T) (*sightFixture, *broadcastListener, *atomic.Int64) {
	t.Helper()
	lookups := new(atomic.Int64)
	listener, sends := newBroadcastListener(t, `[{"session_id":"`+sessionAdmissionRecipient+`","title":"Recipient","capabilities":["steer","btw"],"last_seen":200}]`, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("view") != listenerwire.SessionAccessView {
			return false
		}
		lookups.Add(1)
		WriteJSON(w, http.StatusOK, envoybus.SessionAccessRegistration{
			SessionID:    sessionAdmissionRecipient,
			Registration: "registration-before-mutation",
			Credential:   &envoybus.SessionCredential{Person: sightOutsider, Projects: []string{sightHidden}, Broker: true},
		})
		return true
	})
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.URL}), nil)
	seedMember(t, f.rig.database, f.rig.deps, sightOutsider, "full", sightHidden)
	seedExec(t, f.rig.database, "record the receiving session", `
		insert into agent_sessions (id, person, project_key, placed_by_broker, target_project_keys)
		values ($1, $2, $3, true, array[$3::text])
	`, sessionAdmissionRecipient, sightOutsider, sightHidden)
	return f, sends, lookups
}

func sessionAdmissionClaimToken(t *testing.T, f *sightFixture, name string) string {
	t.Helper()
	minted := dispatchRequest(t, f.rig.handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
		"name": name, "scopes": []string{model.ScopePerson}, "projects": []string{sightHidden},
	}, sightControl)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint claim token: %d %s", minted.Code, minted.Body.String())
	}
	return decodeBody[agentTokenResponse](t, minted).Token
}

func sessionAdmissionEffects(t *testing.T, q store.Queryer, f *sightFixture) string {
	t.Helper()
	var effects string
	if err := q.QueryRow(t.Context(), `select jsonb_build_array(
		(select to_jsonb(i) from issues i where key = $1),
		(select coalesce(jsonb_agg(to_jsonb(e) order by id), '[]'::jsonb) from events e where issue_key = $1),
		(select coalesce(jsonb_agg(to_jsonb(d) order by target, attempt), '[]'::jsonb) from comment_deliveries d where comment_id = $2),
		(select coalesce(jsonb_agg(to_jsonb(d) order by attempt), '[]'::jsonb) from message_deliveries d where message_id = $3),
		(select coalesce(jsonb_agg(to_jsonb(d) order by id), '[]'::jsonb) from delivery_intents d where post_id in ($2::uuid, $3::uuid))
	)::text`, f.hidden.issue, f.hidden.comment, f.hidden.message).Scan(&effects); err != nil {
		t.Fatalf("read recipient admission effects: %v", err)
	}
	return effects
}

func revokeSessionAdmissionGrant(t *testing.T, f *sightFixture) {
	t.Helper()
	accessWrite(t, f.rig.database, "revoke the receiving person's project grant", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, f.rig.deps.Events, sightHidden, access.PrincipalPerson, sightOutsider, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}

func TestSessionRecipientAdmissionRechecksGrantAfterOwnerLock(t *testing.T) {
	t.Parallel()
	for _, write := range []string{"route", "claim", "message_retry", "comment_retry"} {
		for _, revoke := range []bool{true, false} {
			grant := "grant_kept"
			if revoke {
				grant = "grant_revoked"
			}
			t.Run(write+"/"+grant, func(t *testing.T) {
				f, sends, lookups := sessionAdmissionFixture(t)
				target := "session:" + sessionAdmissionRecipient
				method, path := http.MethodPatch, "/api/v2/issues/"+f.hidden.issue
				body := map[string]any{"route": target}
				want := http.StatusOK
				token := ""
				switch write {
				case "claim":
					method, path = http.MethodPut, path+"/claim"
					body = map[string]any{"actor": claimActorBody(sessionAdmissionRecipient, "Recipient")}
					token = sessionAdmissionClaimToken(t, f, "claim writer")
				case "message_retry":
					seedExec(t, f.rig.database, "address the existing message", `update messages set target = $2 where id = $1`, f.hidden.message, target)
					seedExec(t, f.rig.database, "record its failed delivery", `
						insert into message_deliveries (message_id, attempt, delivery, session_id, state)
						values ($1, 1, 'btw', $2, 'failed')
					`, f.hidden.message, sessionAdmissionRecipient)
					method, path = http.MethodPost, "/api/v2/messages/"+f.hidden.message+"/deliveries"
					body, want = map[string]any{"delivery": "btw"}, http.StatusCreated
				case "comment_retry":
					seedExec(t, f.rig.database, "address the existing comment", `
						insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
						values ($1, $2, 'btw', $3)
					`, f.hidden.comment, target, sessionAdmissionRecipient)
					seedExec(t, f.rig.database, "record its failed mention delivery", `
						insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
						values ($1, $2, 1, 'btw', $3, 'failed')
					`, f.hidden.comment, target, sessionAdmissionRecipient)
					method, path = http.MethodPost, "/api/v2/comments/"+f.hidden.comment+"/deliveries"
					body, want = map[string]any{"delivery": "btw", "target": target}, http.StatusCreated
				}
				callHandler, pid := oneConnectionHandler(t, f.rig.deps)
				request := newDispatchRequest(t, method, path, body, sightControl)
				if token != "" {
					request.Header.Del("X-Dispatch-User")
					request.Header.Set("Authorization", "Bearer "+token)
				}
				before := sessionAdmissionEffects(t, f.rig.database.Pool, f)
				capturedBefore := lookups.Load()
				hold, err := f.rig.database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer hold.Rollback(context.Background())
				if err := store.LockOwner(t.Context(), hold, store.IssueOwner(f.hidden.issue)); err != nil {
					t.Fatal(err)
				}
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					response := httptest.NewRecorder()
					callHandler.ServeHTTP(response, request)
					answered <- response
				}()
				if response, early := storetest.WaitForQueuedBehind(t, hold, pid, answered); early {
					t.Fatalf("%s answered before mutation admission waited: %d %s", write, response.Code, response.Body.String())
				}
				if lookups.Load() <= capturedBefore {
					t.Fatal("the request reached its mutation lock without capturing the receiving credential")
				}
				if revoke {
					revokeSessionAdmissionGrant(t, f)
					want = http.StatusForbidden
				}
				if err := hold.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				response := testwait.Receive(t, write+" after mutation admission resumed", answered)
				if response.Code != want {
					t.Fatalf("%s after %s: %d %s; want %d", write, grant, response.Code, response.Body.String(), want)
				}
				if revoke {
					if code := gateRefusalOf(response).Code; code != "SESSION_OUTSIDE_PROJECT" {
						t.Errorf("%s refusal code = %s; want SESSION_OUTSIDE_PROJECT", write, code)
					}
					if after := sessionAdmissionEffects(t, f.rig.database.Pool, f); after != before {
						t.Errorf("%s refusal changed the issue, events, attempts or intents:\nbefore=%s\nafter=%s", write, before, after)
					}
					if targets := sends.targets(); len(targets) != 0 {
						t.Errorf("%s refusal sent to listener sessions %v", write, targets)
					}
					return
				}
				if after := sessionAdmissionEffects(t, f.rig.database.Pool, f); after == before {
					t.Errorf("%s live-grant control changed no durable state", write)
				}
				switch write {
				case "route":
					if issue := decodeBody[model.Issue](t, response); issue.Route == nil || *issue.Route != target {
						t.Errorf("route control returned route %v; want %s", issue.Route, target)
					}
				case "claim":
					if issue := decodeBody[claimedIssue](t, response); issue.Claim == nil || issue.Claim.Actor.ID != sessionAdmissionRecipient {
						t.Errorf("claim control returned %+v; want recipient holder", issue.Claim)
					}
					beforeNoop := sessionAdmissionEffects(t, f.rig.database.Pool, f)
					noop := tokenRequest(t, callHandler, method, path, body, token, "")
					if noop.Code != http.StatusOK {
						t.Errorf("same-holder claim: %d %s; want 200", noop.Code, noop.Body.String())
					}
					if after := sessionAdmissionEffects(t, f.rig.database.Pool, f); after != beforeNoop {
						t.Errorf("same-holder claim changed durable state:\nbefore=%s\nafter=%s", beforeNoop, after)
					}
				default:
					if attempt := decodeBody[struct{ Attempt int }](t, response).Attempt; attempt != 2 {
						t.Errorf("retry control returned attempt %d; want 2", attempt)
					}
				}
			})
		}
	}
}

func TestSessionClaimReleaseAndRouteClearSkipRecipientAdmission(t *testing.T) {
	t.Parallel()
	f, _, lookups := sessionAdmissionFixture(t)
	token := sessionAdmissionClaimToken(t, f, "claim holder")
	path := "/api/v2/issues/" + f.hidden.issue
	body := map[string]any{"actor": claimActorBody(sessionAdmissionRecipient, "Recipient")}
	claimed := tokenRequest(t, f.rig.handler, http.MethodPut, path+"/claim", body, token, "")
	if claimed.Code != http.StatusOK {
		t.Fatalf("claim before revocation: %d %s", claimed.Code, claimed.Body.String())
	}
	routed := dispatchRequest(t, f.rig.handler, http.MethodPatch, path, map[string]any{"route": "session:" + sessionAdmissionRecipient}, sightControl)
	if routed.Code != http.StatusOK {
		t.Fatalf("route before revocation: %d %s", routed.Code, routed.Body.String())
	}
	revokeSessionAdmissionGrant(t, f)
	capturedBefore := lookups.Load()
	released := tokenRequest(t, f.rig.handler, http.MethodDelete, path+"/claim", body, token, "")
	if released.Code != http.StatusOK || decodeBody[claimedIssue](t, released).Claim != nil {
		t.Fatalf("release after recipient revocation: %d %s; want 200 without a claim", released.Code, released.Body.String())
	}
	if captured := lookups.Load(); captured != capturedBefore {
		t.Errorf("release looked up recipient access: %d lookups; want %d", captured, capturedBefore)
	}
	cleared := dispatchRequest(t, f.rig.handler, http.MethodPatch, path, map[string]any{"route": ""}, sightControl)
	if cleared.Code != http.StatusOK || decodeBody[model.Issue](t, cleared).Route != nil {
		t.Fatalf("clear after recipient revocation: %d %s; want 200 without a route", cleared.Code, cleared.Body.String())
	}
	if captured := lookups.Load(); captured != capturedBefore {
		t.Errorf("clear looked up recipient access: %d lookups; want %d", captured, capturedBefore)
	}
}

func TestSessionMessageRetryRefusesUnpreparedStoredTarget(t *testing.T) {
	t.Parallel()
	f, _, _ := sessionAdmissionFixture(t)
	seedExec(t, f.rig.database, "address the existing message", `update messages set target = $2 where id = $1`, f.hidden.message, "session:"+sessionAdmissionRecipient)
	callHandler, pid := oneConnectionHandler(t, f.rig.deps)
	request := newDispatchRequest(t, http.MethodPost, "/api/v2/messages/"+f.hidden.message+"/deliveries", map[string]any{"delivery": "btw"}, sightControl)
	hold, err := f.rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.Background())
	if err := store.LockOwner(t.Context(), hold, store.IssueOwner(f.hidden.issue)); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		callHandler.ServeHTTP(response, request)
		answered <- response
	}()
	if response, early := storetest.WaitForQueuedBehind(t, hold, pid, answered); early {
		t.Fatalf("retry answered before the stored target changed: %d %s", response.Code, response.Body.String())
	}
	if _, err := hold.Exec(t.Context(), `update messages set target = 'session:unprepared-recipient' where id = $1`, f.hidden.message); err != nil {
		t.Fatal(err)
	}
	before := sessionAdmissionEffects(t, hold, f)
	if err := hold.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "the retry after the stored target changed", answered)
	if response.Code != http.StatusServiceUnavailable || gateRefusalOf(response).Code != "ENVOY_UNAVAILABLE" {
		t.Fatalf("retry of an unprepared stored target: %d %s; want 503 ENVOY_UNAVAILABLE", response.Code, response.Body.String())
	}
	if after := sessionAdmissionEffects(t, f.rig.database.Pool, f); after != before {
		t.Errorf("unprepared-target refusal changed durable state:\nbefore=%s\nafter=%s", before, after)
	}
}
