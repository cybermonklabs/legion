//go:build testhooks

package delivery_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolefence"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	formerHolder = "s-role-former"
	laterHolder  = "s-role-later"
)

func (rig *roleSendRig) deliver(t *testing.T, kind, session string, epoch uint64) listenerwire.DispatchPost {
	t.Helper()
	rig.reads.setAt(holds(session, "steer"), epoch)
	rig.sender.tell(rolesend.Answer{Outcome: rolesend.Delivered, Holder: session, HolderEpoch: epoch})
	post := rig.seed(t, kind)
	requireRelayed(t, rig.server, post.ID)
	if got := attemptOfPost(t, rig.database, post, 1); got.state != model.DeliveryStateSent || got.session != session {
		t.Fatalf("the %s's attempt is %+v, want it sent to %s", kind, got, session)
	}
	return post
}

func (rig *roleSendRig) acts(t *testing.T, session string, epoch uint64) {
	t.Helper()
	rig.reads.setAt(holds(session, "steer"), epoch)
	if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		return rolefence.Raise(t.Context(), tx, servedRole, epoch)
	}); err != nil {
		t.Fatalf("raise the role's epoch to %d: %v", epoch, err)
	}
}

func (rig *roleSendRig) requireEpoch(t *testing.T, want uint64) {
	t.Helper()
	var got uint64
	if err := rig.database.Pool.QueryRow(t.Context(), `select holder_epoch from role_epochs where role = $1`, servedRole).Scan(&got); err != nil {
		t.Fatalf("read the role's epoch: %v", err)
	}
	if got != want {
		t.Errorf("the role's epoch is %d, want %d", got, want)
	}
}

func (rig *roleSendRig) reply(t *testing.T, post listenerwire.DispatchPost, session string, attempt int, answer map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	path := "/api/v2/comments/" + post.ID + "/replies"
	if post.Kind == listenerwire.DispatchPostMessage {
		path = "/api/v2/messages/" + post.ID + "/replies?follow_up=true"
	}
	body := map[string]any{"actor": map[string]any{"kind": "session", "id": session}, "attempt": attempt}
	maps.Copy(body, answer)
	return apitest.BearerRequest(t, rig.handler, http.MethodPost, path, body)
}

func requireAnswer(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || code != "" && !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
		t.Errorf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
}

func (rig *roleSendRig) requireSuperseded(t *testing.T, post listenerwire.DispatchPost, session string, attempt int) {
	t.Helper()
	testwait.Returns(t, "the display-tree stores that the answers detached to end", api.ServerDetachedForTest(rig.served).Wait)
	before := apitest.DatabaseFingerprint(t, rig.database)
	for what, answer := range map[string]map[string]any{
		"a reply":         {"body": "Done."},
		"an error report": {"error": "No tool for it on this host"},
	} {
		requireAnswer(t, what+" of a former holder", rig.reply(t, post, session, attempt, answer), http.StatusConflict, "ROLE_HOLDER_SUPERSEDED")
	}
	after := apitest.DatabaseFingerprint(t, rig.database)
	for _, told := range []map[string]string{before, after} {
		delete(told, "agent_sessions")
	}
	if !maps.Equal(before, after) {
		for table := range after {
			if before[table] != after[table] {
				t.Errorf("a refused answer of a former holder wrote to %s", table)
			}
		}
	}
}

func TestARoleReplyRaisesTheEpoch(t *testing.T) {
	t.Parallel()
	unavailable := rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	delivered := rolesend.Answer{Outcome: rolesend.Delivered}
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newRoleSendRig(t)
			run := func(name string, test func(t *testing.T)) {
				t.Run(name, func(t *testing.T) {
					rig.exec(t, `delete from role_epochs`)
					test(t)
				})
			}

			run("a former holder is refused", func(t *testing.T) {
				post := rig.deliver(t, kind, formerHolder, 5)
				rig.acts(t, laterHolder, 6)
				rig.requireSuperseded(t, post, formerHolder, 1)
				rig.requireEpoch(t, 6)
				rig.reads.set(nobodyHolds)
				rig.requireSuperseded(t, post, formerHolder, 1)

				rig.reads.setAt(holds(laterHolder, "steer"), 6)
				requireAnswer(t, "the answer of the role's holder now", rig.reply(t, post, laterHolder, 1, map[string]any{"body": "Done."}), http.StatusCreated, "")
				rig.requireSuperseded(t, post, formerHolder, 1)
			})

			run("a reply raises the epoch", func(t *testing.T) {
				post := rig.deliver(t, kind, formerHolder, 5)
				rig.reads.setAt(holds(laterHolder, "steer"), 6)
				requireAnswer(t, "the answer of another session that holds the role now", rig.reply(t, post, laterHolder, 1, map[string]any{"error": "Not here"}), http.StatusOK, "")
				rig.requireEpoch(t, 6)
				if got := attemptOfPost(t, rig.database, post, 1); got.session != formerHolder {
					t.Errorf("the attempt names %q, want %s, which received the message", got.session, formerHolder)
				}
				rig.requireSuperseded(t, post, formerHolder, 1)
			})

			run("a former holder is refused later on a message that was kept for nobody", func(t *testing.T) {
				rig.reads.set(nobodyHolds)
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.Stored})
				post := rig.seed(t, kind)
				requireRelayed(t, rig.server, post.ID)
				rig.reads.setAt(holds(formerHolder, "steer"), 5)
				requireAnswer(t, "the answer of the first holder", rig.reply(t, post, formerHolder, 1, map[string]any{"body": "Done."}), http.StatusCreated, "")
				rig.requireEpoch(t, 5)
				rig.acts(t, laterHolder, 6)
				rig.requireSuperseded(t, post, formerHolder, 1)
			})

			run("today's holder answers after its own restart", func(t *testing.T) {
				post := rig.deliver(t, kind, formerHolder, 5)
				rig.acts(t, formerHolder, 7)
				requireAnswer(t, "the answer of today's holder", rig.reply(t, post, formerHolder, 1, map[string]any{"body": "Done."}), http.StatusCreated, "")
				rig.requireEpoch(t, 7)
			})

			for _, answers := range []string{formerHolder, laterHolder} {
				run("the epoch of "+answers+" rises while its answer waits for the issue", func(t *testing.T) {
					post := rig.deliver(t, kind, formerHolder, 5)
					rig.reads.setAt(holds(answers, "steer"), 6)
					hold, err := rig.database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					defer hold.Rollback(context.Background())
					if _, err := rig.server.LockIssue(t.Context(), hold, rig.issue); err != nil {
						t.Fatalf("hold the issue: %v", err)
					}
					answered := make(chan *httptest.ResponseRecorder, 1)
					go func() { answered <- rig.reply(t, post, answers, 1, map[string]any{"body": "Done."}) }()
					storetest.WaitForLockWaiters(t, hold, 1)
					rig.acts(t, answers, 8)
					if err := hold.Rollback(t.Context()); err != nil {
						t.Fatalf("let the issue go: %v", err)
					}
					requireAnswer(t, "the answer of the role's holder", <-answered, http.StatusCreated, "")
					rig.requireEpoch(t, 8)
				})
			}

			for _, now := range []struct {
				holder string
				status int
				code   string
			}{
				{formerHolder, http.StatusCreated, ""},
				{laterHolder, http.StatusForbidden, "REPLY_FORBIDDEN"},
			} {
				run("a late answer takes the name off the attempt, and "+now.holder+" holds the role now", func(t *testing.T) {
					rig.reads.setAt(holds(formerHolder, "steer"), 5)
					rig.sender.tell(unavailable, rolesend.Answer{Outcome: rolesend.Delivered, Holder: formerHolder, HolderEpoch: 5})
					post := rig.seed(t, kind)
					requireRelayed(t, rig.server, post.ID)
					if got := attemptOfPost(t, rig.database, post, 1); got.state != model.DeliveryStatePending || got.session != formerHolder {
						t.Fatalf("the attempt is %+v, want it pending and naming the holder that was read", got)
					}
					rig.acts(t, now.holder, 7)
					hold, err := rig.database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					defer hold.Rollback(context.Background())
					if _, err := rig.server.LockIssue(t.Context(), hold, rig.issue); err != nil {
						t.Fatalf("hold the issue: %v", err)
					}
					relayed := make(chan error, 1)
					intent := testserver.IntentOfPost(t, rig.database, post.ID)
					go func() {
						_, err := api.ServerBackgroundForTest(rig.server).RelayIntent(context.WithoutCancel(t.Context()), intent, nil, model.Fence{})
						relayed <- err
					}()
					storetest.WaitForLockWaiters(t, hold, 1)
					answered := make(chan *httptest.ResponseRecorder, 1)
					go func() { answered <- rig.reply(t, post, formerHolder, 1, map[string]any{"body": "Done."}) }()
					apitest.AwaitMarkTurnPlaces(t, rig.database, hold, 1, 1, answered)
					if err := hold.Rollback(t.Context()); err != nil {
						t.Fatalf("let the issue go: %v", err)
					}
					if err := testwait.Receive(t, "the late answer to be recorded", relayed); err != nil {
						t.Fatalf("relay the %s again: %v", kind, err)
					}
					requireAnswer(t, "the answer of the session that the attempt named", testwait.Receive(t, "the reply to end", answered), now.status, now.code)
					rig.requireEpoch(t, 7)
				})
			}

			run("a later claim acts twice while the holder answers", func(t *testing.T) {
				post := rig.deliver(t, kind, formerHolder, 5)
				rig.acts(t, laterHolder, 8)
				rig.reads.setAt(holds(formerHolder, "steer"), 7)
				requireAnswer(t, "the answer of a session whose claim was read before the last one", rig.reply(t, post, formerHolder, 1, map[string]any{"body": "Done."}), http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
				rig.requireEpoch(t, 8)
				rig.reads.setAt(holds(formerHolder, "steer"), 9)
				requireAnswer(t, "the same answer again", rig.reply(t, post, formerHolder, 1, map[string]any{"body": "Done."}), http.StatusCreated, "")
				rig.requireEpoch(t, 9)
			})

			run("nobody can say who holds the role", func(t *testing.T) {
				post := rig.deliver(t, kind, formerHolder, 5)
				rig.acts(t, laterHolder, 6)
				rig.reads.set(readFails)
				requireAnswer(t, "an answer whose holder cannot be read", rig.reply(t, post, formerHolder, 1, map[string]any{"body": "Done."}), http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
			})

			run("a former holder's attempt was tried again", func(t *testing.T) {
				rig.reads.setAt(holds(formerHolder, "steer"), 5)
				rig.sender.tell(unavailable, delivered)
				post := rig.seed(t, kind)
				requireRelayed(t, rig.server, post.ID)
				rig.reads.setAt(holds(laterHolder, "steer"), 6)
				requireRelayed(t, rig.server, post.ID)
				if got := attemptOfPost(t, rig.database, post, 1); got.state != model.DeliveryStateSent || got.session != formerHolder {
					t.Fatalf("the attempt is %+v, want it sent to the session of its first try", got)
				}
				rig.acts(t, laterHolder, 6)
				rig.requireSuperseded(t, post, formerHolder, 1)
			})

			run("an attempt of an older build has no epoch", func(t *testing.T) {
				post := rig.deliver(t, kind, formerHolder, 5)
				rig.older = append(rig.older, post.ID)
				rig.exec(t, `update comment_deliveries set holder_epoch = null where comment_id = $1`, post.ID)
				rig.acts(t, laterHolder, 6)
				requireAnswer(t, "the answer to an older build's attempt", rig.reply(t, post, formerHolder, 1, map[string]any{"body": "Done."}), http.StatusCreated, "")
				rig.requireEpoch(t, 6)
			})
		})
	}
}

func TestALateAnswerNamesNoFormerHolder(t *testing.T) {
	t.Parallel()
	rig := newRoleSendRig(t)
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		t.Run(kind, func(t *testing.T) {
			rig.exec(t, `delete from role_epochs`)
			post := rig.seed(t, kind)
			rig.reads.setAt(holds(formerHolder, "steer"), 5)
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.Delivered, EventID: "stored-first", Holder: formerHolder, HolderEpoch: 5})
			rig.sender.during = func(rolesend.Request) { rig.acts(t, laterHolder, 6) }
			requireRelayed(t, rig.server, post.ID)
			rig.sender.during = nil

			want := recordedAttempt{state: model.DeliveryStateSent, envelope: "stored-first"}
			if got := attemptOfPost(t, rig.database, post, 1); got != want {
				t.Errorf("the attempt is %+v, want %+v: sent, and naming nobody", got, want)
			}
			if intent := testserver.IntentOfPost(t, rig.database, post.ID); intent.State != model.IntentSent {
				t.Errorf("the intent is %s, want it settled", intent.State)
			}
			var naming int
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select count(*) from events where payload->>'comment_id' = $1 and type = 'comment.delivery' and payload->>'session_id' = $2
			`, post.ID, formerHolder).Scan(&naming); err != nil {
				t.Fatalf("read the receipts of the %s: %v", kind, err)
			}
			if naming != 0 {
				t.Errorf("%d receipts name the former holder, want none", naming)
			}
			if _, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), testserver.IntentOfPost(t, rig.database, post.ID), nil, model.Fence{}); err != nil {
				t.Fatalf("relay the settled %s once more: %v", kind, err)
			}
			if sends := len(rig.sender.requests()); sends != 1 {
				t.Errorf("the %s was sent %d times, want once", kind, sends)
			}
			rig.requireEpoch(t, 6)
		})
	}
}
