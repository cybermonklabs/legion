package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func awaitSearchIntakeReader(t *testing.T, rig *intentRig) {
	t.Helper()
	testwait.Until(t, "the updated reader to take the hold", func() (string, bool) {
		token, _, err := duty.HoldToken(t.Context(), rig.database.Pool, "dispatch-outbox")
		return token, err == nil && strings.HasPrefix(token, model.SearchIntakeRelayTokenPrefix)
	})
}

func TestSearchIntakeDoesNotSendToASessionThatJustBecameController(t *testing.T) {
	const session = "s-intake-controller"
	const target = "session:" + session
	var controller atomic.Bool
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		session: {title: "Intake session", capabilities: []string{"aside"}},
	}, nil)
	rig := newIntentRig(t, "INTAKE", listener, nil, testServerOptions{
		newIssueSession: session,
		controllerHolders: func(context.Context) (map[string]struct{}, error) {
			if controller.Load() {
				return map[string]struct{}{session: {}}, nil
			}
			return nil, nil
		},
	})
	var settings newIssueSettings
	response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/settings/new-issue", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read search settings: %d %s", response.Code, response.Body.String())
	}
	settings = decodeBody[newIssueSettings](t, response)
	if settings.Session != session {
		t.Fatalf("ordinary intake setting = %q, want %q", settings.Session, session)
	}
	issue := "/api/v1/issues/" + rig.issue
	if route := dispatchRequest(t, rig.handler, http.MethodPatch, issue, map[string]string{"route": target}, "alice"); route.Code != http.StatusOK {
		t.Fatalf("assign the intake route: %d %s", route.Code, route.Body.String())
	}
	requireRelay(t, rig.served)
	runRelayBeside(t, rig.served)
	awaitSearchIntakeReader(t, rig)
	send := func(body, path string, fields map[string]string, reason, state string) {
		t.Helper()
		fields["body"] = body
		response := dispatchRequest(t, rig.handler, http.MethodPost, issue+path, fields, "alice")
		post := rig.createdMessage(t, body, response)
		intents := awaitIntentsSettled(t, rig.database, post)
		if len(intents) != 1 || intents[0].Reason != reason || intents[0].State != state {
			t.Fatalf("intent for %q = %+v, want one %s intent in state %s", body, intents, reason, state)
		}
	}
	const ordinary = "Search capture for an ordinary session"
	send(ordinary, "/search-intake", map[string]string{"session": settings.Session}, model.IntentReasonSearchIntake, model.IntentSent)
	if sends := rig.listened.sendsOf(ordinary); len(sends) != 1 || sends[0].session != session {
		t.Fatalf("ordinary search message reached %v, want exactly one send to %s", sends, session)
	}

	rig.served.beforeDeliveryCommit = func(context.Context, pgx.Tx, deliveryWrite) error {
		controller.Store(true)
		return nil
	}
	const search = "Search capture after a role acquisition"
	send(search, "/search-intake", map[string]string{"session": settings.Session}, model.IntentReasonSearchIntake, model.IntentRefused)
	if sends := rig.listened.sendsOf(search); len(sends) != 0 {
		t.Errorf("automatic search message reached the listener after the target became a controller: %v", sends)
	}
	const direct = "A person addressed this issue message"
	send(direct, "/messages", map[string]string{"delivery": "aside", "target": target}, model.IntentReasonDirect, model.IntentSent)
	if sends := rig.listened.sendsOf(direct); len(sends) != 1 || sends[0].session != session {
		t.Fatalf("addressed message reached %v, want exactly one send to %s", sends, session)
	}
}

func TestSearchIntakeRequiresAReasonCapablePublisher(t *testing.T) {
	const session = "s-intake-reader"
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		session: {title: "Intake session", capabilities: []string{"aside"}},
	}, nil)
	rig := newIntentRig(t, "READ", listener, nil, testServerOptions{
		newIssueSession:   session,
		controllerHolders: func(context.Context) (map[string]struct{}, error) { return nil, nil },
	})
	const publisher = "dispatch-outbox"
	const capable = "search-intake-v1:test/1"
	const legacy = "test/1"
	take := func(name, token string) *duty.Hold {
		t.Helper()
		hold, err := duty.TryHold(t.Context(), rig.database.Pool, name, uuid.New(), duty.HoldOptions{
			TTL: 6 * time.Second, Renew: time.Second, Margin: 2 * time.Second, Token: token,
		})
		if err != nil {
			t.Fatal(err)
		}
		if hold != nil {
			testcleanup.Add(t, func() { _ = hold.Release(context.Background()) })
		}
		return hold
	}
	issue := "/api/v1/issues/" + rig.issue
	search := func(body string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodPost, issue+"/search-intake",
			map[string]string{"session": session, "body": body}, "alice")
	}
	old := take(publisher, legacy)
	if old == nil {
		t.Fatal("an older publisher did not take the hold before any search intents")
	}
	if !t.Run("old reader blocks the new writer", func(t *testing.T) {
		const rejected = "Automatic search while the earlier reader holds the lease"
		if response := search(rejected); response.Code != http.StatusServiceUnavailable {
			t.Fatalf("a search intent went to a legacy reader: HTTP %d %s", response.Code, response.Body.String())
		}
		var stored int
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from messages where body = $1`, rejected).Scan(&stored); err != nil || stored != 0 {
			t.Fatalf("blocked search left %d messages, want zero: %v", stored, err)
		}
	}) {
		return
	}
	const direct = "Addressed message while the earlier reader owns delivery"
	directResponse := dispatchRequest(t, rig.handler, http.MethodPost, issue+"/messages",
		map[string]string{"body": direct, "target": "session:" + session, "delivery": "aside"}, "alice")
	directID := rig.createdMessage(t, direct, directResponse)
	if err := old.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
	startRelay := func(t *testing.T) func() {
		t.Helper()
		var stop func()
		runRelayBesideUntil(rig.served, &recordingOutboxPublisher{}, func(f func()) { stop = sync.OnceFunc(f) })
		testcleanup.Add(t, stop)
		awaitSearchIntakeReader(t, rig)
		return stop
	}
	if !t.Run("new reader sends ordinary traffic with no tagged intents", func(t *testing.T) {
		tx, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if _, err := tx.Exec(t.Context(), `select pg_advisory_xact_lock(1397313108, 0)`); err != nil {
			t.Fatal(err)
		}
		stop := startRelay(t)
		defer stop()
		if other := take("another-duty", legacy); other == nil {
			t.Fatal("the search-intake gate blocked an unrelated lease")
		}
		const during = "A direct message written while the search-intake gate is held"
		response := dispatchRequest(t, rig.handler, http.MethodPost, issue+"/messages",
			map[string]string{"body": during, "target": "session:" + session, "delivery": "aside"}, "alice")
		awaitIntentsSettled(t, rig.database, rig.createdMessage(t, during, response))
		if sends := rig.listened.sendsOf(during); len(sends) != 1 || sends[0].session != session {
			t.Fatalf("the ordinary message reached %v while the gate was held, want one send to %s", sends, session)
		}
		awaitIntentsSettled(t, rig.database, directID)
		if sends := rig.listened.sendsOf(direct); len(sends) != 1 || sends[0].session != session {
			t.Fatalf("the ordinary message reached %v, want one send to %s", sends, session)
		}
	}) {
		return
	}
	current := take(publisher, capable)
	if current == nil {
		t.Fatal("the reason-capable reader did not take the publisher hold")
	}
	const auto = "Automatic search while the updated reader owns delivery"
	autoID := rig.createdMessage(t, auto, search(auto))
	intents := intentsOf(t, rig.database, autoID)
	if len(intents) != 1 || intents[0].Reason != model.IntentReasonSearchIntake || intents[0].State != model.IntentPending {
		t.Fatalf("search committed %+v, want one pending search intake intent", intents)
	}
	if err := current.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !t.Run("old reader cannot take over while a tagged intent is pending", func(t *testing.T) {
		old, err := duty.TryHold(t.Context(), rig.database.Pool, publisher, uuid.New(), duty.HoldOptions{
			TTL: 6 * time.Second, Renew: time.Second, Margin: 2 * time.Second, Token: legacy,
		})
		if old != nil {
			_ = old.Release(t.Context())
			t.Fatal("an older publisher took the hold with a search intent pending")
		}
		var rejected *pgconn.PgError
		if !errors.As(err, &rejected) || rejected.ConstraintName != "search_intake_older_reader" {
			t.Fatalf("older reader takeover returned %v, want the search-intake fence refusal", err)
		}
	}) {
		return
	}
	if !t.Run("new reader drains the tagged intent", func(t *testing.T) {
		stop := startRelay(t)
		defer stop()
		awaitIntentsSettled(t, rig.database, autoID)
		if sends := rig.listened.sendsOf(auto); len(sends) != 1 || sends[0].session != session {
			t.Fatalf("the automatic message reached %v, want one send to %s", sends, session)
		}
	}) {
		return
	}
	t.Run("old reader can take over again after the tagged queue drains", func(t *testing.T) {
		if old := take(publisher, legacy); old == nil {
			t.Fatal("an older reader could not take the hold after the search intent settled")
		}
	})
}

func TestSearchIntakeDoesNotActOnAnOfferForAReplacedSession(t *testing.T) {
	const prior = "s-before-intake-change"
	const current = "s-after-intake-change"
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		prior:   {capabilities: []string{"aside"}},
		current: {capabilities: []string{"aside"}},
	}, nil)
	rig := newIntentRig(t, "STALE", listener, nil, testServerOptions{
		newIssueSession:   prior,
		controllerHolders: func(context.Context) (map[string]struct{}, error) { return nil, nil },
	})
	const settings = "/api/v1/settings/new-issue"
	old := decodeBody[newIssueSettings](t, dispatchRequest(t, rig.handler, http.MethodGet, settings, nil, "alice"))
	if old.Session != prior {
		t.Fatalf("search originally offered %q, want %q", old.Session, prior)
	}
	put := dispatchRequest(t, rig.handler, http.MethodPut, "/api/v2/settings/new-issue",
		map[string]string{"label": "", "session": current}, "alice")
	if put.Code != http.StatusOK {
		t.Fatalf("replace the intake setting: %d %s", put.Code, put.Body.String())
	}
	issue := "/api/v1/issues/" + rig.issue
	runRelayBeside(t, rig.served)
	awaitSearchIntakeReader(t, rig)
	const stale = "A search offer whose recipient changed"
	refused := dispatchRequest(t, rig.handler, http.MethodPost, issue+"/search-intake",
		map[string]string{"body": stale, "session": old.Session}, "alice")
	if refused.Code != http.StatusConflict || decodeBody[errorBody](t, refused).Code != "PRECONDITION_FAILED" {
		t.Fatalf("stale search offer: got %d %s, want 409 PRECONDITION_FAILED", refused.Code, refused.Body.String())
	}
	var stored int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from messages where body = $1`, stale).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("stale search left %d messages, want zero: %v", stored, err)
	}
	const direct = "A person still chooses the previous recipient"
	response := dispatchRequest(t, rig.handler, http.MethodPost, issue+"/messages",
		map[string]string{"body": direct, "target": "session:" + prior, "delivery": "aside"}, "alice")
	awaitIntentsSettled(t, rig.database, rig.createdMessage(t, direct, response))
	if sends := rig.listened.sendsOf(direct); len(sends) != 1 || sends[0].session != prior {
		t.Fatalf("real addressed message reached %v, want one send to %s", sends, prior)
	}
}
