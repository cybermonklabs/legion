//go:build testhooks

package access_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/credentialform/credentialformtest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	namedSession = "session-the-request-names"
	pathSession  = "session-the-path-names"
	bodySession  = "session-the-body-names"
)

type sharesRig struct {
	logged  *apitest.LogBuffer
	charged *apitest.ChargeLog
	options testserver.TestServerOptions
}

func newSharesRig(t *testing.T) sharesRig {
	t.Helper()
	return newSharesRigOn(t, apitest.FlooredStore(t))
}

func newSharesRigOn(t *testing.T, database *store.Store) sharesRig {
	t.Helper()
	logged := apitest.CaptureLog(t)
	fake := clocktest.New(callerShareStartMinute)
	registry := metrics.New()
	shares, charged := apitest.NewObservedShares(registry, fake)
	return sharesRig{logged: logged, charged: charged,
		options: testserver.TestServerOptions{Store: database, Clock: fake, Metrics: registry, Shares: shares}}
}

type chargeIssue struct{ Key, PrimaryArtifactID string }

func newSharesIssueRig(t *testing.T, tracers ...pgx.QueryTracer) (sharesRig, chargeIssue) {
	t.Helper()
	const project = "ACT"
	issue := chargeIssue{Key: project + "-1"}
	accessOpenStart := time.Now()
	database := storetest.OpenFilled(t, storetest.Filled{
		Key: "access/charge-issue",
		Fill: func(_ context.Context, database *store.Store) error {
			handler, _, served, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{
				Store: database, Clock: clocktest.New(callerShareStartMinute),
			})
			defer stop()
			written := apitest.CreateInteractionIssue(t, handler, project, "An issue whose requests are charged", "A spec")
			if written.Key != issue.Key || written.PrimaryArtifactID == "" {
				return fmt.Errorf("seeded charge issue %+v, want %s with a primary artifact", written, issue.Key)
			}
			testserver.AwaitBackgroundWrites(t, served)
			return nil
		},
	})
	t.Logf("access-rig-phase open-filled ns=%d", time.Since(accessOpenStart).Nanoseconds())
	accessReadStart := time.Now()
	if err := database.Pool.QueryRow(t.Context(),
		`select id::text from artifacts where issue_key = $1 and is_primary`, issue.Key,
	).Scan(&issue.PrimaryArtifactID); err != nil {
		t.Fatalf("read primary artifact of seeded charge issue %s: %v", issue.Key, err)
	}
	t.Logf("access-rig-phase read-primary ns=%d", time.Since(accessReadStart).Nanoseconds())
	accessReopenStart := time.Now()
	defer func() {
		t.Logf("access-rig-phase reopen-and-observe ns=%d", time.Since(accessReopenStart).Nanoseconds())
	}()
	return newSharesRigOn(t, tracedStore(t, database, tracers...)), issue
}

func chargedRequest(t *testing.T, method, target, token string, body any) *http.Request {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode %s %s: %v", method, target, err)
		}
		reader = bytes.NewReader(encoded)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, target, reader)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func multipartUpload(t *testing.T, target string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.SetBoundary("a-keyed-upload-boundary"); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteField("name", "notes.bin"); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteField("actor", `{"kind":"session","id":"`+namedSession+`"}`); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("file", "notes.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte("the notes of a keyed upload")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, target, &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer agent-token")
	req.Header.Set("Idempotency-Key", "a-keyed-multipart-upload")
	return req
}

// A session that a request names, and that the server accepts, is charged the request's database
// time at the first call of a keyed write and at its replay, whether the run writes or is refused.
// Where the path, the body and the session parameter name different sessions, the one that the server
// takes as the actor is charged. A request that is refused before the server takes a session, and a
// used key sent with another body, are charged to their own token.
//
//nolint:paralleltest // it swaps the default logger (captureLog).
func TestASessionThatARequestNamesIsChargedOnceTheServerAcceptsIt(t *testing.T) {
	namedActor := map[string]any{"kind": "session", "id": namedSession}
	t.Run("both calls of a keyed write with its session parameter", func(t *testing.T) {
		defer markAccessCleanup(t, 160)()
		accessStarted160 := time.Now()
		rig, issue := newSharesIssueRig(t)
		t.Logf("access-phase filled-issue-rig site=160 ns=%d", time.Since(accessStarted160).Nanoseconds())
		accessStarted161 := time.Now()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=161 ns=%d", time.Since(accessStarted161).Nanoseconds())
		accessStarted162 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
		t.Logf("access-phase personal-token site=162 ns=%d", time.Since(accessStarted162).Nanoseconds())
		write := func() *http.Request {
			req := chargedRequest(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews?session="+namedSession, token.Token,
				map[string]any{"state": "changes_requested", "reason": "Keep the reason"})
			req.Header.Set("Idempotency-Key", "keyed-write-with-a-named-session")
			return req
		}
		measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated)
		accessStarted170 := time.Now()
		measured.Send(t, write(), namedSession)
		t.Logf("access-phase measured-request site=170 ns=%d", time.Since(accessStarted170).Nanoseconds())
		accessStarted171 := time.Now()
		measured.Send(t, write(), namedSession)
		t.Logf("access-phase measured-request site=171 ns=%d", time.Since(accessStarted171).Nanoseconds())
	})

	t.Run("a used key sent with another body, between both calls of a keyed write", func(t *testing.T) {
		defer markAccessCleanup(t, 175)()
		accessStarted175 := time.Now()
		rig, issue := newSharesIssueRig(t)
		t.Logf("access-phase filled-issue-rig site=175 ns=%d", time.Since(accessStarted175).Nanoseconds())
		accessStarted176 := time.Now()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=176 ns=%d", time.Since(accessStarted176).Nanoseconds())
		accessStarted177 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
		t.Logf("access-phase personal-token site=177 ns=%d", time.Since(accessStarted177).Nanoseconds())
		write := func(body map[string]any) *http.Request {
			req := chargedRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", token.Token, body)
			req.Header.Set("Idempotency-Key", "a-used-key-sent-with-another-body")
			return req
		}
		original := map[string]any{"body": "The harbor opens at noon.", "actor": namedActor}
		accessStarted184 := time.Now()
		apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated).Send(t, write(original), namedSession)
		t.Logf("access-phase measured-request site=184 ns=%d", time.Since(accessStarted184).Nanoseconds())
		apitest.MeasureCharges(handler, rig.logged, rig.charged, "token", http.StatusUnprocessableEntity).
			Send(t, write(map[string]any{"body": "It opens at one."}), token.ID)
		accessStarted187 := time.Now()
		apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated).Send(t, write(original), namedSession)
		t.Logf("access-phase measured-request site=187 ns=%d", time.Since(accessStarted187).Nanoseconds())
	})

	t.Run("both calls of a refused keyed write whose session parameter names the session", func(t *testing.T) {
		defer markAccessCleanup(t, 191)()
		accessStarted191 := time.Now()
		rig, issue := newSharesIssueRig(t)
		t.Logf("access-phase filled-issue-rig site=191 ns=%d", time.Since(accessStarted191).Nanoseconds())
		accessStarted192 := time.Now()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=192 ns=%d", time.Since(accessStarted192).Nanoseconds())
		accessStarted193 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
		t.Logf("access-phase personal-token site=193 ns=%d", time.Since(accessStarted193).Nanoseconds())
		accessStarted194 := time.Now()
		askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option?")
		t.Logf("access-phase open-ask site=194 ns=%d", time.Since(accessStarted194).Nanoseconds())
		answer := func() *http.Request {
			req := chargedRequest(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer?session="+namedSession, token.Token,
				map[string]any{"selected": []string{"Yes"}, "expected_edited_at": "2000-01-01T00:00:00Z"})
			req.Header.Set("Idempotency-Key", "a-keyed-refused-answer")
			return req
		}
		measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusConflict)
		accessStarted202 := time.Now()
		measured.Send(t, answer(), namedSession)
		t.Logf("access-phase measured-request site=202 ns=%d", time.Since(accessStarted202).Nanoseconds())
		accessStarted203 := time.Now()
		measured.Send(t, answer(), namedSession)
		t.Logf("access-phase measured-request site=203 ns=%d", time.Since(accessStarted203).Nanoseconds())
	})

	for _, route := range []struct {
		name     string
		method   string
		accepted int
		listener bool
		target   func(issueKey, askID string) string
	}{
		{"follower write", http.MethodPut, http.StatusOK, false, func(_, askID string) string {
			return "/api/v2/asks/" + askID + "/followers/" + pathSession
		}},
		{"subscriber removal", http.MethodDelete, http.StatusAccepted, true, func(issueKey, _ string) string {
			return "/api/v2/issues/" + issueKey + "/subscribers/" + pathSession
		}},
	} {
		key := strings.ReplaceAll(route.name, " ", "-")
		pathWrite := func(t *testing.T, target, token, idempotencyKey string) *http.Request {
			t.Helper()
			req := chargedRequest(t, route.method, target, token, map[string]any{"actor": map[string]any{"kind": "session", "id": bodySession}})
			req.Header.Set("Idempotency-Key", idempotencyKey)
			return req
		}
		t.Run("both calls of a refused keyed "+route.name+" whose body names another session than its session parameter", func(t *testing.T) {
			defer markAccessCleanup(t, 228)()
			accessStarted228 := time.Now()
			rig, issue := newSharesIssueRig(t)
			t.Logf("access-phase filled-issue-rig site=228 ns=%d", time.Since(accessStarted228).Nanoseconds())
			accessStarted229 := time.Now()
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
			t.Logf("access-phase registered-server site=229 ns=%d", time.Since(accessStarted229).Nanoseconds())
			accessStarted230 := time.Now()
			token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
			t.Logf("access-phase personal-token site=230 ns=%d", time.Since(accessStarted230).Nanoseconds())
			accessStarted231 := time.Now()
			askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option?")
			t.Logf("access-phase open-ask site=231 ns=%d", time.Since(accessStarted231).Nanoseconds())
			target := route.target(issue.Key, askID) + "?session=" + namedSession
			measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusForbidden)
			accessStarted234 := time.Now()
			measured.Send(t, pathWrite(t, target, token.Token, "a-refused-"+key), namedSession)
			t.Logf("access-phase measured-request site=234 ns=%d", time.Since(accessStarted234).Nanoseconds())
			accessStarted235 := time.Now()
			measured.Send(t, pathWrite(t, target, token.Token, "a-refused-"+key), namedSession)
			t.Logf("access-phase measured-request site=235 ns=%d", time.Since(accessStarted235).Nanoseconds())
		})
		t.Run("both calls of a keyed "+route.name+" whose body names another session than its path", func(t *testing.T) {
			defer markAccessCleanup(t, 238)()
			accessStarted238 := time.Now()
			rig, issue := newSharesIssueRig(t)
			t.Logf("access-phase filled-issue-rig site=238 ns=%d", time.Since(accessStarted238).Nanoseconds())
			var listener *apitest.FakeListener
			if route.listener {
				rig.options.EnvoyURL, listener = testserver.NewFakeListener(t, nil, nil)
			}
			accessStarted243 := time.Now()
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
			t.Logf("access-phase registered-server site=243 ns=%d", time.Since(accessStarted243).Nanoseconds())
			if listener != nil {
				listener.Mu.Lock()
				listener.Interests[pathSession] = []string{contracts.LegacyDispatchIssueSubject(issue.Key, ">")}
				listener.Mu.Unlock()
			}
			accessStarted249 := time.Now()
			token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
			t.Logf("access-phase personal-token site=249 ns=%d", time.Since(accessStarted249).Nanoseconds())
			accessStarted250 := time.Now()
			askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option?")
			t.Logf("access-phase open-ask site=250 ns=%d", time.Since(accessStarted250).Nanoseconds())
			target := route.target(issue.Key, askID)
			measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", route.accepted)
			accessStarted253 := time.Now()
			measured.Send(t, pathWrite(t, target, token.Token, "an-accepted-"+key), bodySession)
			t.Logf("access-phase measured-request site=253 ns=%d", time.Since(accessStarted253).Nanoseconds())
			accessStarted254 := time.Now()
			measured.Send(t, pathWrite(t, target, token.Token, "an-accepted-"+key), bodySession)
			t.Logf("access-phase measured-request site=254 ns=%d", time.Since(accessStarted254).Nanoseconds())
		})
		t.Run("both calls of a refused keyed "+route.name+" by a token without the person scope whose body names another session than its path", func(t *testing.T) {
			defer markAccessCleanup(t, 257)()
			accessStarted257 := time.Now()
			rig, issue := newSharesIssueRig(t)
			t.Logf("access-phase filled-issue-rig site=257 ns=%d", time.Since(accessStarted257).Nanoseconds())
			accessStarted258 := time.Now()
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
			t.Logf("access-phase registered-server site=258 ns=%d", time.Since(accessStarted258).Nanoseconds())
			accessStarted259 := time.Now()
			token := apitest.MintPersonalToken(t, handler, "alice", "session-only", []string{model.ScopeIssueCreate})
			t.Logf("access-phase personal-token site=259 ns=%d", time.Since(accessStarted259).Nanoseconds())
			accessStarted260 := time.Now()
			askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option?")
			t.Logf("access-phase open-ask site=260 ns=%d", time.Since(accessStarted260).Nanoseconds())
			target := route.target(issue.Key, askID)
			measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "token", http.StatusForbidden)
			accessStarted263 := time.Now()
			measured.Send(t, pathWrite(t, target, token.Token, "a-gated-"+key), token.ID)
			t.Logf("access-phase measured-request site=263 ns=%d", time.Since(accessStarted263).Nanoseconds())
			accessStarted264 := time.Now()
			measured.Send(t, pathWrite(t, target, token.Token, "a-gated-"+key), token.ID)
			t.Logf("access-phase measured-request site=264 ns=%d", time.Since(accessStarted264).Nanoseconds())
		})
	}

	t.Run("both calls of a keyed follower write by the session its path names", func(t *testing.T) {
		defer markAccessCleanup(t, 269)()
		accessStarted269 := time.Now()
		rig, issue := newSharesIssueRig(t)
		t.Logf("access-phase filled-issue-rig site=269 ns=%d", time.Since(accessStarted269).Nanoseconds())
		accessStarted270 := time.Now()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=270 ns=%d", time.Since(accessStarted270).Nanoseconds())
		accessStarted271 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
		t.Logf("access-phase personal-token site=271 ns=%d", time.Since(accessStarted271).Nanoseconds())
		accessStarted272 := time.Now()
		askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option?")
		t.Logf("access-phase open-ask site=272 ns=%d", time.Since(accessStarted272).Nanoseconds())
		follow := func() *http.Request {
			req := chargedRequest(t, http.MethodPut, "/api/v2/asks/"+askID+"/followers/"+pathSession, token.Token,
				map[string]any{"actor": map[string]any{"kind": "session", "id": pathSession}})
			req.Header.Set("Idempotency-Key", "a-session-follows-itself")
			return req
		}
		measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
		accessStarted280 := time.Now()
		measured.Send(t, follow(), pathSession)
		t.Logf("access-phase measured-request site=280 ns=%d", time.Since(accessStarted280).Nanoseconds())
		accessStarted281 := time.Now()
		measured.Send(t, follow(), pathSession)
		t.Logf("access-phase measured-request site=281 ns=%d", time.Since(accessStarted281).Nanoseconds())
	})

	for _, version := range []string{"v1", "v2"} {
		t.Run("both calls of a keyed "+version+" ask whose body names the session that asks", func(t *testing.T) {
			defer markAccessCleanup(t, 286)()
			accessStarted286 := time.Now()
			rig, issue := newSharesIssueRig(t)
			t.Logf("access-phase filled-issue-rig site=286 ns=%d", time.Since(accessStarted286).Nanoseconds())
			accessStarted287 := time.Now()
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
			t.Logf("access-phase registered-server site=287 ns=%d", time.Since(accessStarted287).Nanoseconds())
			accessStarted288 := time.Now()
			token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
			t.Logf("access-phase personal-token site=288 ns=%d", time.Since(accessStarted288).Nanoseconds())
			ask := func(query, asking, key string) *http.Request {
				req := chargedRequest(t, http.MethodPost, "/api/"+version+"/issues/"+issue.Key+"/asks"+query, token.Token, map[string]any{
					"question": "Which option?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
					"actor": map[string]any{"kind": "session", "id": asking},
				})
				req.Header.Set("Idempotency-Key", key)
				return req
			}
			measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated)
			accessStarted298 := time.Now()
			measured.Send(t, ask("", namedSession, "a-keyed-ask"), namedSession)
			t.Logf("access-phase measured-request site=298 ns=%d", time.Since(accessStarted298).Nanoseconds())
			accessStarted299 := time.Now()
			measured.Send(t, ask("", namedSession, "a-keyed-ask"), namedSession)
			t.Logf("access-phase measured-request site=299 ns=%d", time.Since(accessStarted299).Nanoseconds())
			accessStarted300 := time.Now()
			measured.Send(t, ask("", " "+namedSession+" ", "a-padded-session"), namedSession)
			t.Logf("access-phase measured-request site=300 ns=%d", time.Since(accessStarted300).Nanoseconds())
			accessStarted301 := time.Now()
			measured.Send(t, ask("?session="+url.QueryEscape(namedSession), " "+namedSession+" ", "a-padded-session-and-its-parameter"), namedSession)
			t.Logf("access-phase measured-request site=301 ns=%d", time.Since(accessStarted301).Nanoseconds())
		})
	}

	t.Run("both calls of a keyed unsubscribe report by a token without the person scope", func(t *testing.T) {
		defer markAccessCleanup(t, 306)()
		accessStarted306 := time.Now()
		rig := newSharesRig(t)
		t.Logf("access-phase plain-rig site=306 ns=%d", time.Since(accessStarted306).Nanoseconds())
		accessStarted307 := time.Now()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=307 ns=%d", time.Since(accessStarted307).Nanoseconds())
		accessStarted308 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", "session-only", []string{model.ScopeIssueCreate})
		t.Logf("access-phase personal-token site=308 ns=%d", time.Since(accessStarted308).Nanoseconds())
		report := func(actor, idempotencyKey string) *http.Request {
			req := chargedRequest(t, http.MethodPut, "/api/v2/agents/"+pathSession+"/unsubscribe-requests/no-such-request/report", token.Token,
				map[string]any{"actor": map[string]any{"kind": "session", "id": actor}})
			req.Header.Set("Idempotency-Key", idempotencyKey)
			return req
		}
		refused := apitest.MeasureCharges(handler, rig.logged, rig.charged, "token", http.StatusForbidden)
		accessStarted316 := time.Now()
		refused.Send(t, report(bodySession, "a-gated-report"), token.ID)
		t.Logf("access-phase measured-request site=316 ns=%d", time.Since(accessStarted316).Nanoseconds())
		accessStarted317 := time.Now()
		refused.Send(t, report(bodySession, "a-gated-report"), token.ID)
		t.Logf("access-phase measured-request site=317 ns=%d", time.Since(accessStarted317).Nanoseconds())
		accepted := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusNotFound)
		accessStarted319 := time.Now()
		accepted.Send(t, report(pathSession, "an-accepted-report"), pathSession)
		t.Logf("access-phase measured-request site=319 ns=%d", time.Since(accessStarted319).Nanoseconds())
		accessStarted320 := time.Now()
		accepted.Send(t, report(pathSession, "an-accepted-report"), pathSession)
		t.Logf("access-phase measured-request site=320 ns=%d", time.Since(accessStarted320).Nanoseconds())
	})

	const unsubscribeRequests = "/api/v2/agents/%s/unsubscribe-requests"

	t.Run("the list of unsubscribe requests read by a token without the person scope", func(t *testing.T) {
		defer markAccessCleanup(t, 326)()
		accessStarted326 := time.Now()
		rig := newSharesRig(t)
		t.Logf("access-phase plain-rig site=326 ns=%d", time.Since(accessStarted326).Nanoseconds())
		accessStarted327 := time.Now()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=327 ns=%d", time.Since(accessStarted327).Nanoseconds())
		accessStarted328 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", "session-only", []string{model.ScopeIssueCreate})
		t.Logf("access-phase personal-token site=328 ns=%d", time.Since(accessStarted328).Nanoseconds())
		target := fmt.Sprintf(unsubscribeRequests, pathSession)
		accepted := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
		accessStarted331 := time.Now()
		accepted.Send(t, chargedRequest(t, http.MethodGet, target, token.Token, nil), pathSession)
		t.Logf("access-phase measured-request site=331 ns=%d", time.Since(accessStarted331).Nanoseconds())
		refused := apitest.MeasureCharges(handler, rig.logged, rig.charged, "token", http.StatusForbidden)
		accessStarted333 := time.Now()
		refused.Send(t, chargedRequest(t, http.MethodGet, target+"?session="+namedSession, token.Token, nil), token.ID)
		t.Logf("access-phase measured-request site=333 ns=%d", time.Since(accessStarted333).Nanoseconds())
	})

	t.Run("the list of unsubscribe requests read by a credential that proves its session", func(t *testing.T) {
		defer markAccessCleanup(t, 337)()
		accessStarted337 := time.Now()
		rig := newSharesRig(t)
		t.Logf("access-phase plain-rig site=337 ns=%d", time.Since(accessStarted337).Nanoseconds())
		accessStarted338 := time.Now()
		broker := testserver.NewBrokerTokenRigOn(t, rig.options)
		t.Logf("access-phase broker-server site=338 ns=%d", time.Since(accessStarted338).Nanoseconds())
		accessStarted339 := time.Now()
		caller := testserver.NewBrokerCaller(t)
		t.Logf("access-phase broker-caller site=339 ns=%d", time.Since(accessStarted339).Nanoseconds())
		const token = "a-dev-box-token-that-lists-its-unsubscribe-requests"
		broker.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
		list := func(session string) *http.Request {
			return caller.Presenting(t, http.MethodGet, fmt.Sprintf(unsubscribeRequests, session), token, nil)
		}
		accepted := apitest.MeasureCharges(broker.Handler, rig.logged, rig.charged, "session", http.StatusOK)
		accessStarted346 := time.Now()
		accepted.Send(t, list(apitest.BrokerTestSession), apitest.BrokerTestSession)
		t.Logf("access-phase measured-request site=346 ns=%d", time.Since(accessStarted346).Nanoseconds())
		refused := apitest.MeasureCharges(broker.Handler, rig.logged, rig.charged, "session", http.StatusForbidden)
		accessStarted348 := time.Now()
		refused.Send(t, list(pathSession), apitest.BrokerTestSession)
		t.Logf("access-phase measured-request site=348 ns=%d", time.Since(accessStarted348).Nanoseconds())
	})
}

// A resolve by the session that asked, or by a token without the person scope, is charged to the
// session its body names, whatever the session parameter names. A refused resolve or reword is
// charged to the session that the parameter names. A session id longer than the access line keeps is
// stored, and charged, cut to that length, and each line of its write shows it masked and then cut. A
// keyed write whose gate refuses the session it names is charged to its credential.
//
//nolint:paralleltest // it swaps the default logger (captureLog).
func TestARefusedOrResolvingKeyedWriteIsChargedAlikeAtBothCalls(t *testing.T) {
	for _, route := range []struct {
		name       string
		method     string
		target     string
		askerWrite bool
		body       map[string]any
	}{
		{"v2 resolve", http.MethodPut, "/api/v2/asks/{id}/state", true, map[string]any{"state": "resolved", "reason": "Settled in the thread."}},
		{"v1 resolve", http.MethodPost, "/api/v1/asks/{id}/resolve", true, map[string]any{"kind": "resolved", "reason": "Settled in the thread."}},
		{"v2 reword", http.MethodPatch, "/api/v2/asks/{id}", false, map[string]any{"question": "Which of the two options?"}},
		{"v1 reword", http.MethodPatch, "/api/v1/asks/{id}", false, map[string]any{"question": "Which of the two options?"}},
	} {
		askWrite := func(t *testing.T, askID, token, actor string) *http.Request {
			t.Helper()
			body := maps.Clone(route.body)
			body["actor"] = map[string]any{"kind": "session", "id": actor}
			req := chargedRequest(t, route.method, strings.Replace(route.target, "{id}", askID, 1)+"?session="+namedSession, token, body)
			req.Header.Set("Idempotency-Key", "a-keyed-ask-write")
			return req
		}
		t.Run("both calls of a refused keyed "+route.name+" whose body names another session than its session parameter", func(t *testing.T) {
			defer markAccessCleanup(t, 381)()
			accessStarted381 := time.Now()
			rig, issue := newSharesIssueRig(t)
			t.Logf("access-phase filled-issue-rig site=381 ns=%d", time.Since(accessStarted381).Nanoseconds())
			accessStarted382 := time.Now()
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
			t.Logf("access-phase registered-server site=382 ns=%d", time.Since(accessStarted382).Nanoseconds())
			accessStarted383 := time.Now()
			token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
			t.Logf("access-phase personal-token site=383 ns=%d", time.Since(accessStarted383).Nanoseconds())
			accessStarted384 := time.Now()
			askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option?")
			t.Logf("access-phase open-ask site=384 ns=%d", time.Since(accessStarted384).Nanoseconds())
			measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusForbidden)
			accessStarted386 := time.Now()
			measured.Send(t, askWrite(t, askID, token.Token, bodySession), namedSession)
			t.Logf("access-phase measured-request site=386 ns=%d", time.Since(accessStarted386).Nanoseconds())
			accessStarted387 := time.Now()
			measured.Send(t, askWrite(t, askID, token.Token, bodySession), namedSession)
			t.Logf("access-phase measured-request site=387 ns=%d", time.Since(accessStarted387).Nanoseconds())
		})
		if !route.askerWrite {
			continue
		}
		t.Run("both calls of a keyed "+route.name+" by a token without the person scope whose body names another session than its session parameter", func(t *testing.T) {
			defer markAccessCleanup(t, 393)()
			accessStarted393 := time.Now()
			rig, issue := newSharesIssueRig(t)
			t.Logf("access-phase filled-issue-rig site=393 ns=%d", time.Since(accessStarted393).Nanoseconds())
			accessStarted394 := time.Now()
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
			t.Logf("access-phase registered-server site=394 ns=%d", time.Since(accessStarted394).Nanoseconds())
			accessStarted395 := time.Now()
			token := apitest.MintPersonalToken(t, handler, "alice", "session-only", []string{model.ScopeIssueCreate})
			t.Logf("access-phase personal-token site=395 ns=%d", time.Since(accessStarted395).Nanoseconds())
			accessStarted396 := time.Now()
			askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option?")
			t.Logf("access-phase open-ask site=396 ns=%d", time.Since(accessStarted396).Nanoseconds())
			measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
			accessStarted398 := time.Now()
			measured.Send(t, askWrite(t, askID, token.Token, bodySession), bodySession)
			t.Logf("access-phase measured-request site=398 ns=%d", time.Since(accessStarted398).Nanoseconds())
			accessStarted399 := time.Now()
			measured.Send(t, askWrite(t, askID, token.Token, bodySession), bodySession)
			t.Logf("access-phase measured-request site=399 ns=%d", time.Since(accessStarted399).Nanoseconds())
		})
		t.Run("both calls of a keyed "+route.name+" by the asking session its body names beside another session parameter", func(t *testing.T) {
			defer markAccessCleanup(t, 402)()
			accessStarted402 := time.Now()
			rig, issue := newSharesIssueRig(t)
			t.Logf("access-phase filled-issue-rig site=402 ns=%d", time.Since(accessStarted402).Nanoseconds())
			accessStarted403 := time.Now()
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
			t.Logf("access-phase registered-server site=403 ns=%d", time.Since(accessStarted403).Nanoseconds())
			accessStarted404 := time.Now()
			token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
			t.Logf("access-phase personal-token site=404 ns=%d", time.Since(accessStarted404).Nanoseconds())
			accessStarted405 := time.Now()
			askID := testserver.OpenAskAs(t, handler, issue.Key, bodySession, "Which option?")
			t.Logf("access-phase open-ask site=405 ns=%d", time.Since(accessStarted405).Nanoseconds())
			measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
			accessStarted407 := time.Now()
			measured.Send(t, askWrite(t, askID, token.Token, bodySession), bodySession)
			t.Logf("access-phase measured-request site=407 ns=%d", time.Since(accessStarted407).Nanoseconds())
			accessStarted408 := time.Now()
			measured.Send(t, askWrite(t, askID, token.Token, bodySession), bodySession)
			t.Logf("access-phase measured-request site=408 ns=%d", time.Since(accessStarted408).Nanoseconds())
		})
	}

	longest, upToAToken := strings.Repeat("s", 1024), strings.Repeat("s", 230)+" "
	for name, session := range map[string]struct{ id, shown string }{
		"longer than the line keeps":           {longest, longest[:256]},
		"with a token across the 256-byte cut": {upToAToken + credentialformtest.Named(t, "a classic GitHub token").Text, upToAToken + credentialform.Mark},
	} {
		t.Run("both calls of a refused keyed upload whose body names a session "+name, func(t *testing.T) {
			defer markAccessCleanup(t, 418)()
			accessStarted418 := time.Now()
			rig, issue := newSharesIssueRig(t)
			t.Logf("access-phase filled-issue-rig site=418 ns=%d", time.Since(accessStarted418).Nanoseconds())
			accessStarted419 := time.Now()
			handler, stored, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
			t.Logf("access-phase registered-server site=419 ns=%d", time.Since(accessStarted419).Nanoseconds())
			measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusBadRequest)
			for _, call := range []string{"first", "second"} {
				upload := chargedRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", "agent-token",
					map[string]any{"name": "", "content": "# Notes\n", "actor": map[string]any{"kind": "session", "id": session.id}})
				upload.Header.Set("Idempotency-Key", "a-keyed-upload-by-an-overlong-session")
				accessStarted425 := time.Now()
				measured.Send(t, upload, session.id[:256])
				t.Logf("access-phase measured-request site=425 ns=%d", time.Since(accessStarted425).Nanoseconds())
				lines := apitest.AccessLines(t, rig.logged)
				if got := accesslogtest.Field(lines[len(lines)-1], "caller"); got != session.shown {
					t.Errorf("the line of the %s call shows the caller %q, want %q", call, got, session.shown)
				}
				var kept string
				if err := stored.Pool.QueryRow(context.Background(),
					`select left(charged_session, 1000) from request_keys where idempotency_key = $1`, "a-keyed-upload-by-an-overlong-session").Scan(&kept); err != nil {
					t.Fatalf("read the session stored with the key: %v", err)
				}
				if kept != session.id[:256] {
					t.Fatalf("after the %s call the key keeps %d or more bytes of the session it was charged to, want the 256 the share keeps", call, len(kept))
				}
			}
		})
	}

	t.Run("both calls of a keyed role-holder write its daemon gate refuses, by the shared token naming a session", func(t *testing.T) {
		defer markAccessCleanup(t, 443)()
		accessStarted443 := time.Now()
		rig, issue := newSharesIssueRig(t)
		t.Logf("access-phase filled-issue-rig site=443 ns=%d", time.Since(accessStarted443).Nanoseconds())
		accessStarted444 := time.Now()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=444 ns=%d", time.Since(accessStarted444).Nanoseconds())
		write := func() *http.Request {
			req := chargedRequest(t, http.MethodPut, "/api/v2/issues/"+issue.Key+"/role-holder-set", "agent-token",
				map[string]any{"holders": []any{}, "actor": map[string]any{"kind": "session", "id": bodySession}})
			req.Header.Set("Idempotency-Key", "a-gated-role-holder-write")
			return req
		}
		measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "address", http.StatusForbidden)
		accessStarted452 := time.Now()
		measured.Send(t, write(), "192.0.2.1")
		t.Logf("access-phase measured-request site=452 ns=%d", time.Since(accessStarted452).Nanoseconds())
		accessStarted453 := time.Now()
		measured.Send(t, write(), "192.0.2.1")
		t.Logf("access-phase measured-request site=453 ns=%d", time.Since(accessStarted453).Nanoseconds())
	})

	for _, plan := range []struct {
		form string
		task map[string]any
	}{
		{"positional plan", map[string]any{"id": "work", "steps": []string{"implementer"}}},
		{"task plan", map[string]any{"id": "work", "role": "implementer"}},
	} {
		t.Run("both calls of a keyed "+plan.form+" its gate refuses, by a token without the person scope naming a session", func(t *testing.T) {
			defer markAccessCleanup(t, 464)()
			accessStarted464 := time.Now()
			rig, issue := newSharesIssueRig(t)
			t.Logf("access-phase filled-issue-rig site=464 ns=%d", time.Since(accessStarted464).Nanoseconds())
			accessStarted465 := time.Now()
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
			t.Logf("access-phase registered-server site=465 ns=%d", time.Since(accessStarted465).Nanoseconds())
			accessStarted466 := time.Now()
			token := apitest.MintPersonalToken(t, handler, "alice", "session-only", []string{model.ScopeIssueCreate})
			t.Logf("access-phase personal-token site=466 ns=%d", time.Since(accessStarted466).Nanoseconds())
			write := func() *http.Request {
				req := chargedRequest(t, http.MethodPut, "/api/v2/issues/"+issue.Key+"/plans/6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d12", token.Token, map[string]any{
					"generation": 1, "source": "default", "tasks": []any{plan.task},
					"actor": map[string]any{"kind": "session", "id": bodySession},
				})
				req.Header.Set("Idempotency-Key", "a-gated-plan")
				return req
			}
			measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "token", http.StatusForbidden)
			accessStarted476 := time.Now()
			measured.Send(t, write(), token.ID)
			t.Logf("access-phase measured-request site=476 ns=%d", time.Since(accessStarted476).Nanoseconds())
			accessStarted477 := time.Now()
			measured.Send(t, write(), token.ID)
			t.Logf("access-phase measured-request site=477 ns=%d", time.Since(accessStarted477).Nanoseconds())
		})
	}

	t.Run("both calls of a keyed controller write its gate refuses, by a token without the person scope naming a session", func(t *testing.T) {
		defer markAccessCleanup(t, 482)()
		accessStarted482 := time.Now()
		rig, _ := newSharesIssueRig(t)
		t.Logf("access-phase filled-issue-rig site=482 ns=%d", time.Since(accessStarted482).Nanoseconds())
		accessStarted483 := time.Now()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=483 ns=%d", time.Since(accessStarted483).Nanoseconds())
		accessStarted484 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", "session-only", []string{model.ScopeIssueCreate})
		t.Logf("access-phase personal-token site=484 ns=%d", time.Since(accessStarted484).Nanoseconds())
		write := func() *http.Request {
			req := chargedRequest(t, http.MethodPut, "/api/v2/projects/ACT/controller", token.Token,
				map[string]any{"session": "controller-session", "actor": map[string]any{"kind": "session", "id": bodySession}})
			req.Header.Set("Idempotency-Key", "a-gated-controller-write")
			return req
		}
		measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "token", http.StatusForbidden)
		accessStarted492 := time.Now()
		measured.Send(t, write(), token.ID)
		t.Logf("access-phase measured-request site=492 ns=%d", time.Since(accessStarted492).Nanoseconds())
		accessStarted493 := time.Now()
		measured.Send(t, write(), token.ID)
		t.Logf("access-phase measured-request site=493 ns=%d", time.Since(accessStarted493).Nanoseconds())
	})
}

// An upload whose form or body names the session, the replay of one whose answer was never stored, an
// answer that changes nothing and a read of a direct conversation are charged to the session. A name
// that the server does not take moves no charge: an actor or a session parameter that the route does
// not declare, a person's session parameter, and a body that names another session than a broker
// token proved. A key stored with no session replays charged to its credential.
//
//nolint:paralleltest // it swaps the default logger (captureLog).
func TestAnUploadAnUnchangedAnswerAndADirectReadAreChargedToTheirSession(t *testing.T) {
	namedActor := map[string]any{"kind": "session", "id": namedSession}
	t.Run("both calls of a keyed v1 multipart upload whose form names the session", func(t *testing.T) {
		defer markAccessCleanup(t, 507)()
		accessStarted507 := time.Now()
		rig, issue := newSharesIssueRig(t)
		t.Logf("access-phase filled-issue-rig site=507 ns=%d", time.Since(accessStarted507).Nanoseconds())
		accessStarted508 := time.Now()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=508 ns=%d", time.Since(accessStarted508).Nanoseconds())
		measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated)
		accessStarted510 := time.Now()
		measured.Send(t, multipartUpload(t, "/api/v1/issues/"+issue.Key+"/artifacts"), namedSession)
		t.Logf("access-phase measured-request site=510 ns=%d", time.Since(accessStarted510).Nanoseconds())
		accessStarted511 := time.Now()
		measured.Send(t, multipartUpload(t, "/api/v1/issues/"+issue.Key+"/artifacts"), namedSession)
		t.Logf("access-phase measured-request site=511 ns=%d", time.Since(accessStarted511).Nanoseconds())
	})

	t.Run("the replay of a keyed upload whose run committed and never stored its answer", func(t *testing.T) {
		defer markAccessCleanup(t, 515)()
		accessStarted515 := time.Now()
		rig, issue := newSharesIssueRig(t, settleNeverLands{})
		t.Logf("access-phase filled-issue-rig site=515 ns=%d", time.Since(accessStarted515).Nanoseconds())
		accessStarted516 := time.Now()
		handler, stored, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=516 ns=%d", time.Since(accessStarted516).Nanoseconds())
		target := "/api/v1/issues/" + issue.Key + "/artifacts"
		measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated)
		accessStarted519 := time.Now()
		measured.Send(t, multipartUpload(t, target), namedSession)
		t.Logf("access-phase measured-request site=519 ns=%d", time.Since(accessStarted519).Nanoseconds())
		lapsed, err := stored.Pool.Exec(context.Background(), `
			update request_keys set leased_at = now() - interval '2 minutes'
			where idempotency_key = $1 and status is null and committed_at is not null and recovery is not null
		`, "a-keyed-multipart-upload")
		if err != nil || lapsed.RowsAffected() != 1 {
			t.Fatalf("lapse the key of a run that committed and stored no answer: %d rows, %v; want its one row", lapsed.RowsAffected(), err)
		}
		accessStarted527 := time.Now()
		measured.Send(t, multipartUpload(t, target), namedSession)
		t.Logf("access-phase measured-request site=527 ns=%d", time.Since(accessStarted527).Nanoseconds())
	})

	t.Run("both calls of a keyed v2 upload whose body names the session", func(t *testing.T) {
		defer markAccessCleanup(t, 531)()
		accessStarted531 := time.Now()
		rig, issue := newSharesIssueRig(t)
		t.Logf("access-phase filled-issue-rig site=531 ns=%d", time.Since(accessStarted531).Nanoseconds())
		accessStarted532 := time.Now()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=532 ns=%d", time.Since(accessStarted532).Nanoseconds())
		upload := func() *http.Request {
			req := chargedRequest(t, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", "agent-token",
				map[string]any{"name": "notes.md", "content": "# Notes\n", "actor": namedActor})
			req.Header.Set("Idempotency-Key", "a-keyed-v2-upload")
			return req
		}
		measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated)
		accessStarted540 := time.Now()
		measured.Send(t, upload(), namedSession)
		t.Logf("access-phase measured-request site=540 ns=%d", time.Since(accessStarted540).Nanoseconds())
		accessStarted541 := time.Now()
		measured.Send(t, upload(), namedSession)
		t.Logf("access-phase measured-request site=541 ns=%d", time.Since(accessStarted541).Nanoseconds())
	})

	t.Run("both calls of a keyed unchanged v2 answer whose body actor names the session", func(t *testing.T) {
		defer markAccessCleanup(t, 545)()
		accessStarted545 := time.Now()
		rig, issue := newSharesIssueRig(t)
		t.Logf("access-phase filled-issue-rig site=545 ns=%d", time.Since(accessStarted545).Nanoseconds())
		accessStarted546 := time.Now()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=546 ns=%d", time.Since(accessStarted546).Nanoseconds())
		accessStarted547 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
		t.Logf("access-phase personal-token site=547 ns=%d", time.Since(accessStarted547).Nanoseconds())
		accessStarted548 := time.Now()
		askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option?")
		t.Logf("access-phase open-ask site=548 ns=%d", time.Since(accessStarted548).Nanoseconds())
		answer := func(key string) *http.Request {
			req := chargedRequest(t, http.MethodPut, "/api/v2/asks/"+askID+"/state", token.Token, map[string]any{
				"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil, "actor": namedActor,
			})
			if key != "" {
				req.Header.Set("Idempotency-Key", key)
			}
			return req
		}
		measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
		accessStarted559 := time.Now()
		measured.Send(t, answer(""), namedSession)
		t.Logf("access-phase measured-request site=559 ns=%d", time.Since(accessStarted559).Nanoseconds())
		accessStarted560 := time.Now()
		measured.Send(t, answer("a-keyed-unchanged-answer"), namedSession)
		t.Logf("access-phase measured-request site=560 ns=%d", time.Since(accessStarted560).Nanoseconds())
		accessStarted561 := time.Now()
		measured.Send(t, answer("a-keyed-unchanged-answer"), namedSession)
		t.Logf("access-phase measured-request site=561 ns=%d", time.Since(accessStarted561).Nanoseconds())
	})

	t.Run("control: a keyed v2 write whose body carries an actor its route does not declare", func(t *testing.T) {
		defer markAccessCleanup(t, 565)()
		accessStarted565 := time.Now()
		rig, issue := newSharesIssueRig(t)
		t.Logf("access-phase filled-issue-rig site=565 ns=%d", time.Since(accessStarted565).Nanoseconds())
		accessStarted566 := time.Now()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=566 ns=%d", time.Since(accessStarted566).Nanoseconds())
		accessStarted567 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
		t.Logf("access-phase personal-token site=567 ns=%d", time.Since(accessStarted567).Nanoseconds())
		mark := func() *http.Request {
			req := chargedRequest(t, http.MethodPatch, "/api/v2/me/marks", token.Token, map[string]any{
				"items": []map[string]any{{"kind": "issue", "id": issue.Key, "pinned": true}},
				"actor": namedActor,
			})
			req.Header.Set("Idempotency-Key", "a-keyed-write-with-an-undeclared-actor")
			return req
		}
		measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "token", http.StatusOK)
		accessStarted577 := time.Now()
		measured.Send(t, mark(), token.ID)
		t.Logf("access-phase measured-request site=577 ns=%d", time.Since(accessStarted577).Nanoseconds())
		accessStarted578 := time.Now()
		measured.Send(t, mark(), token.ID)
		t.Logf("access-phase measured-request site=578 ns=%d", time.Since(accessStarted578).Nanoseconds())
	})

	t.Run("control: a keyed v1 request whose route ignores its session parameter", func(t *testing.T) {
		defer markAccessCleanup(t, 582)()
		accessStarted582 := time.Now()
		rig := newSharesRig(t)
		t.Logf("access-phase plain-rig site=582 ns=%d", time.Since(accessStarted582).Nanoseconds())
		accessStarted583 := time.Now()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=583 ns=%d", time.Since(accessStarted583).Nanoseconds())
		accessStarted584 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
		t.Logf("access-phase personal-token site=584 ns=%d", time.Since(accessStarted584).Nanoseconds())
		roundTrip := func() *http.Request {
			req := chargedRequest(t, http.MethodPost, "/api/v1/markdown/round-trip?session="+namedSession, token.Token,
				map[string]any{"markdown": "# Notes\n"})
			req.Header.Set("Idempotency-Key", "a-keyed-request-that-ignores-its-session")
			return req
		}
		measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "token", http.StatusOK)
		accessStarted592 := time.Now()
		measured.Send(t, roundTrip(), token.ID)
		t.Logf("access-phase measured-request site=592 ns=%d", time.Since(accessStarted592).Nanoseconds())
		accessStarted593 := time.Now()
		measured.Send(t, roundTrip(), token.ID)
		t.Logf("access-phase measured-request site=593 ns=%d", time.Since(accessStarted593).Nanoseconds())
	})

	t.Run("control: a key stored with no session replays charged to its credential", func(t *testing.T) {
		defer markAccessCleanup(t, 597)()
		accessStarted597 := time.Now()
		rig, issue := newSharesIssueRig(t)
		t.Logf("access-phase filled-issue-rig site=597 ns=%d", time.Since(accessStarted597).Nanoseconds())
		accessStarted598 := time.Now()
		handler, stored, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=598 ns=%d", time.Since(accessStarted598).Nanoseconds())
		accessStarted599 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
		t.Logf("access-phase personal-token site=599 ns=%d", time.Since(accessStarted599).Nanoseconds())
		const key = "a-key-stored-with-no-session"
		write := func() *http.Request {
			req := chargedRequest(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews?session="+namedSession, token.Token,
				map[string]any{"state": "changes_requested", "reason": "Keep the reason"})
			req.Header.Set("Idempotency-Key", key)
			return req
		}
		first := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated)
		accessStarted608 := time.Now()
		first.Send(t, write(), namedSession)
		t.Logf("access-phase measured-request site=608 ns=%d", time.Since(accessStarted608).Nanoseconds())
		cleared, err := stored.Pool.Exec(context.Background(),
			`update request_keys set charged_session = null where idempotency_key = $1 and charged_session = $2`, key, namedSession)
		if err != nil || cleared.RowsAffected() != 1 {
			t.Fatalf("clear the session stored with the key: %d rows, %v; want the one row the first call stored with %q", cleared.RowsAffected(), err, namedSession)
		}
		replayed := apitest.MeasureCharges(handler, rig.logged, rig.charged, "token", http.StatusCreated)
		accessStarted615 := time.Now()
		replayed.Send(t, write(), token.ID)
		t.Logf("access-phase measured-request site=615 ns=%d", time.Since(accessStarted615).Nanoseconds())
	})

	for _, unchanged := range []struct {
		name string
		body map[string]any
	}{
		{"an unchanged v2 answer with a body actor", map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}},
		{"an unchanged v2 decline with a body actor", map[string]any{"state": "declined", "reason": "Not now."}},
	} {
		t.Run(unchanged.name, func(t *testing.T) {
			defer markAccessCleanup(t, 626)()
			accessStarted626 := time.Now()
			rig, issue := newSharesIssueRig(t)
			t.Logf("access-phase filled-issue-rig site=626 ns=%d", time.Since(accessStarted626).Nanoseconds())
			accessStarted627 := time.Now()
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
			t.Logf("access-phase registered-server site=627 ns=%d", time.Since(accessStarted627).Nanoseconds())
			accessStarted628 := time.Now()
			token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
			t.Logf("access-phase personal-token site=628 ns=%d", time.Since(accessStarted628).Nanoseconds())
			accessStarted629 := time.Now()
			askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option?")
			t.Logf("access-phase open-ask site=629 ns=%d", time.Since(accessStarted629).Nanoseconds())
			state := func() *http.Request {
				body := map[string]any{"actor": map[string]any{"kind": "session", "id": namedSession}}
				for field, value := range unchanged.body {
					body[field] = value
				}
				return chargedRequest(t, http.MethodPut, "/api/v2/asks/"+askID+"/state", token.Token, body)
			}
			measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
			accessStarted638 := time.Now()
			measured.Send(t, state(), namedSession)
			t.Logf("access-phase measured-request site=638 ns=%d", time.Since(accessStarted638).Nanoseconds())
			accessStarted639 := time.Now()
			measured.Send(t, state(), namedSession)
			t.Logf("access-phase measured-request site=639 ns=%d", time.Since(accessStarted639).Nanoseconds())
		})
	}

	t.Run("the shared token reading a direct conversation as its session", func(t *testing.T) {
		defer markAccessCleanup(t, 644)()
		accessStarted644 := time.Now()
		rig := newSharesRig(t)
		t.Logf("access-phase plain-rig site=644 ns=%d", time.Since(accessStarted644).Nanoseconds())
		accessStarted645 := time.Now()
		handler, _, root, _, _ := testserver.DirectConversationOn(t, "alice", rig.options)
		t.Logf("access-phase direct-conversation site=645 ns=%d", time.Since(accessStarted645).Nanoseconds())
		measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
		accessStarted647 := time.Now()
		measured.Send(t, chargedRequest(t, http.MethodGet, "/api/v1/messages/"+root.ID+"?session=s1", "agent-token", nil), "s1")
		t.Logf("access-phase measured-request site=647 ns=%d", time.Since(accessStarted647).Nanoseconds())
	})

	t.Run("a personal token without the person scope reading a direct conversation as its session", func(t *testing.T) {
		defer markAccessCleanup(t, 651)()
		accessStarted651 := time.Now()
		rig := newSharesRig(t)
		t.Logf("access-phase plain-rig site=651 ns=%d", time.Since(accessStarted651).Nanoseconds())
		accessStarted652 := time.Now()
		handler, _, root, _, _ := testserver.DirectConversationOn(t, "alice", rig.options)
		t.Logf("access-phase direct-conversation site=652 ns=%d", time.Since(accessStarted652).Nanoseconds())
		accessStarted653 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", "reader", []string{model.ScopeIssueCreate})
		t.Logf("access-phase personal-token site=653 ns=%d", time.Since(accessStarted653).Nanoseconds())
		measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
		accessStarted655 := time.Now()
		measured.Send(t, chargedRequest(t, http.MethodGet, "/api/v1/messages/"+root.ID+"?session=s1", token.Token, nil), "s1")
		t.Logf("access-phase measured-request site=655 ns=%d", time.Since(accessStarted655).Nanoseconds())
	})

	t.Run("control: a person's session parameter on a direct-conversation read is not read", func(t *testing.T) {
		defer markAccessCleanup(t, 659)()
		accessStarted659 := time.Now()
		rig := newSharesRig(t)
		t.Logf("access-phase plain-rig site=659 ns=%d", time.Since(accessStarted659).Nanoseconds())
		accessStarted660 := time.Now()
		handler, _, root, _, _ := testserver.DirectConversationOn(t, "alice", rig.options)
		t.Logf("access-phase direct-conversation site=660 ns=%d", time.Since(accessStarted660).Nanoseconds())
		read := httptest.NewRequest(http.MethodGet, "/api/v1/messages/"+root.ID+"?session=s1", nil)
		read.Header.Set("X-Dispatch-User", "alice")
		measured := apitest.MeasureCharges(handler, rig.logged, rig.charged, "person", http.StatusOK)
		accessStarted664 := time.Now()
		measured.Send(t, read, "alice")
		t.Logf("access-phase measured-request site=664 ns=%d", time.Since(accessStarted664).Nanoseconds())
	})

	t.Run("control: a body actor naming another session than a broker token proved", func(t *testing.T) {
		defer markAccessCleanup(t, 668)()
		accessStarted668 := time.Now()
		rig, issue := newSharesIssueRig(t)
		t.Logf("access-phase filled-issue-rig site=668 ns=%d", time.Since(accessStarted668).Nanoseconds())
		accessStarted669 := time.Now()
		broker := testserver.NewBrokerTokenRigOn(t, rig.options)
		t.Logf("access-phase broker-server site=669 ns=%d", time.Since(accessStarted669).Nanoseconds())
		accessStarted670 := time.Now()
		caller := testserver.NewBrokerCaller(t)
		t.Logf("access-phase broker-caller site=670 ns=%d", time.Since(accessStarted670).Nanoseconds())
		const token = "a-dev-box-token-whose-body-names-another-session"
		broker.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
		accessStarted673 := time.Now()
		askID := testserver.OpenAskAs(t, broker.Handler, issue.Key, "session-asking", "Which option?")
		t.Logf("access-phase open-ask site=673 ns=%d", time.Since(accessStarted673).Nanoseconds())
		answer := func(actor string) *http.Request {
			body := map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}
			if actor != "" {
				body["actor"] = map[string]any{"kind": "session", "id": actor}
			}
			return caller.Presenting(t, http.MethodPut, "/api/v2/asks/"+askID+"/state", token, body)
		}
		refused := apitest.MeasureCharges(broker.Handler, rig.logged, rig.charged, "session", http.StatusForbidden)
		accessStarted682 := time.Now()
		refused.Send(t, answer(namedSession), apitest.BrokerTestSession)
		t.Logf("access-phase measured-request site=682 ns=%d", time.Since(accessStarted682).Nanoseconds())
		answered := apitest.MeasureCharges(broker.Handler, rig.logged, rig.charged, "session", http.StatusOK)
		accessStarted684 := time.Now()
		answered.Send(t, answer(""), apitest.BrokerTestSession)
		t.Logf("access-phase measured-request site=684 ns=%d", time.Since(accessStarted684).Nanoseconds())
		accessStarted685 := time.Now()
		answered.Send(t, answer(namedSession), apitest.BrokerTestSession)
		t.Logf("access-phase measured-request site=685 ns=%d", time.Since(accessStarted685).Nanoseconds())
	})
}

// A personal token that repeats what a broker token's session sent is charged to that session where
// the request names it, and to itself where the request names none, also while the first run has
// committed and not stored its answer.
//
//nolint:paralleltest // it swaps the default logger (captureLog).
func TestARepeatByAnotherCredentialIsChargedToTheSessionItNames(t *testing.T) {
	provenActor := map[string]any{"kind": "session", "id": apitest.BrokerTestSession}
	for _, repeated := range []struct {
		name   string
		asker  string
		method string
		path   func(issueKey, askID string) string
		body   map[string]any
		status int
		named  bool
	}{
		{
			name: "a v2 answer whose actor names the session", method: http.MethodPut, status: http.StatusOK, named: true,
			path: func(_, askID string) string { return "/api/v2/asks/" + askID + "/state" },
			body: map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil, "actor": provenActor},
		},
		{
			name: "a comment whose actor names the session", method: http.MethodPost, status: http.StatusCreated, named: true,
			path: func(issueKey, _ string) string { return "/api/v1/issues/" + issueKey + "/comments" },
			body: map[string]any{"body": "The harbor opens at noon.", "actor": provenActor},
		},
		{
			name: "a decline whose session parameter names the session", method: http.MethodPost, status: http.StatusOK, named: true,
			path: func(_, askID string) string {
				return "/api/v1/asks/" + askID + "/decline?session=" + apitest.BrokerTestSession
			},
			body: map[string]any{"note": "Not now."},
		},
		{
			name: "a resolve of the session's own ask whose session parameter names the session", asker: apitest.BrokerTestSession,
			method: http.MethodPost, status: http.StatusOK, named: true,
			path: func(_, askID string) string {
				return "/api/v1/asks/" + askID + "/resolve?session=" + apitest.BrokerTestSession
			},
			body: map[string]any{"kind": "resolved", "reason": "Settled on the thread."},
		},
		{
			name: "control: a v2 answer that names no session", method: http.MethodPut, status: http.StatusOK,
			path: func(_, askID string) string { return "/api/v2/asks/" + askID + "/state" },
			body: map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil},
		},
	} {
		t.Run("a personal token repeats what a broker token's session sent: "+repeated.name, func(t *testing.T) {
			defer markAccessCleanup(t, 737)()
			accessStarted737 := time.Now()
			rig, issue := newSharesIssueRig(t)
			t.Logf("access-phase filled-issue-rig site=737 ns=%d", time.Since(accessStarted737).Nanoseconds())
			accessStarted738 := time.Now()
			broker := testserver.NewBrokerTokenRigOn(t, rig.options)
			t.Logf("access-phase broker-server site=738 ns=%d", time.Since(accessStarted738).Nanoseconds())
			accessStarted739 := time.Now()
			caller := testserver.NewBrokerCaller(t)
			t.Logf("access-phase broker-caller site=739 ns=%d", time.Since(accessStarted739).Nanoseconds())
			const token = "a-dev-box-token-whose-keyed-write-is-repeated"
			broker.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
			accessStarted742 := time.Now()
			personal := apitest.MintPersonalToken(t, broker.Handler, apitest.BrokerTestPerson, apitest.ActingTokenName, nil)
			t.Logf("access-phase personal-token site=742 ns=%d", time.Since(accessStarted742).Nanoseconds())
			accessStarted743 := time.Now()
			askID := testserver.OpenAskAs(t, broker.Handler, issue.Key, cmp.Or(repeated.asker, "session-asking"), "Which option?")
			t.Logf("access-phase open-ask site=743 ns=%d", time.Since(accessStarted743).Nanoseconds())
			path := repeated.path(issue.Key, askID)
			const key = "a-keyed-write-that-two-credentials-send"
			first := caller.Presenting(t, repeated.method, path, token, repeated.body)
			first.Header.Set("Idempotency-Key", key)
			accessStarted748 := time.Now()
			apitest.MeasureCharges(broker.Handler, rig.logged, rig.charged, "session", repeated.status).Send(t, first, apitest.BrokerTestSession)
			t.Logf("access-phase measured-request site=748 ns=%d", time.Since(accessStarted748).Nanoseconds())
			repeat := chargedRequest(t, repeated.method, path, personal.Token, repeated.body)
			repeat.Header.Set("Idempotency-Key", key)
			kind, charged := "token", personal.ID
			if repeated.named {
				kind, charged = "session", apitest.BrokerTestSession
			}
			accessStarted755 := time.Now()
			apitest.MeasureCharges(broker.Handler, rig.logged, rig.charged, kind, repeated.status).Send(t, repeat, charged)
			t.Logf("access-phase measured-request site=755 ns=%d", time.Since(accessStarted755).Nanoseconds())
		})
	}

	t.Run("a personal token repeats a step of the command that a broker token's session ran, and sends two that are refused", func(t *testing.T) {
		defer markAccessCleanup(t, 760)()
		accessStarted760 := time.Now()
		rig, issue := newSharesIssueRig(t)
		t.Logf("access-phase filled-issue-rig site=760 ns=%d", time.Since(accessStarted760).Nanoseconds())
		accessStarted761 := time.Now()
		broker := testserver.NewBrokerTokenRigOn(t, rig.options)
		t.Logf("access-phase broker-server site=761 ns=%d", time.Since(accessStarted761).Nanoseconds())
		accessStarted762 := time.Now()
		caller := testserver.NewBrokerCaller(t)
		t.Logf("access-phase broker-caller site=762 ns=%d", time.Since(accessStarted762).Nanoseconds())
		const token = "a-dev-box-token-whose-command-is-repeated"
		broker.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
		accessStarted765 := time.Now()
		personal := apitest.MintPersonalToken(t, broker.Handler, apitest.BrokerTestPerson, apitest.ActingTokenName, nil)
		t.Logf("access-phase personal-token site=765 ns=%d", time.Since(accessStarted765).Nanoseconds())
		path := "/api/v2/asks/" + testserver.OpenAskAs(t, broker.Handler, issue.Key, "session-asking", "Which option?") + "/state"
		body := map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil, "actor": provenActor}
		step := func(req *http.Request, digit string) *http.Request {
			req.Header.Set("Idempotency-Key", "a-step-that-two-credentials-send")
			req.Header.Set(contracts.DispatchInvocationIDHeader, "a-command-that-two-credentials-run")
			req.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat(digit, 64))
			return req
		}
		ran := apitest.MeasureCharges(broker.Handler, rig.logged, rig.charged, "session", http.StatusOK)
		accessStarted775 := time.Now()
		ran.Send(t, step(caller.Presenting(t, http.MethodPut, path, token, body), "a"), apitest.BrokerTestSession)
		t.Logf("access-phase measured-request site=775 ns=%d", time.Since(accessStarted775).Nanoseconds())
		accessStarted776 := time.Now()
		ran.Send(t, step(chargedRequest(t, http.MethodPut, path, personal.Token, body), "a"), apitest.BrokerTestSession)
		t.Logf("access-phase measured-request site=776 ns=%d", time.Since(accessStarted776).Nanoseconds())
		refused := apitest.MeasureCharges(broker.Handler, rig.logged, rig.charged, "token", http.StatusUnprocessableEntity)
		accessStarted778 := time.Now()
		refused.Send(t, step(chargedRequest(t, http.MethodPut, path, personal.Token, body), "b"), personal.ID)
		t.Logf("access-phase measured-request site=778 ns=%d", time.Since(accessStarted778).Nanoseconds())
		changed := maps.Clone(body)
		changed["selected"] = []string{"No"}
		accessStarted781 := time.Now()
		refused.Send(t, step(chargedRequest(t, http.MethodPut, path, personal.Token, changed), "a"), personal.ID)
		t.Logf("access-phase measured-request site=781 ns=%d", time.Since(accessStarted781).Nanoseconds())
	})

	for _, unsettled := range []struct {
		name  string
		body  map[string]any
		named bool
	}{
		{"names the session", map[string]any{"body": "The harbor opens at noon.", "actor": provenActor}, true},
		{"control: names no session", map[string]any{"body": "The harbor opens at noon."}, false},
	} {
		t.Run("a personal token repeats a broker token's write that committed and is still in flight: "+unsettled.name, func(t *testing.T) {
			defer markAccessCleanup(t, 793)()
			accessStarted793 := time.Now()
			rig, issue := newSharesIssueRig(t, settleNeverLands{})
			t.Logf("access-phase filled-issue-rig site=793 ns=%d", time.Since(accessStarted793).Nanoseconds())
			accessStarted794 := time.Now()
			broker := testserver.NewBrokerTokenRigOn(t, rig.options)
			t.Logf("access-phase broker-server site=794 ns=%d", time.Since(accessStarted794).Nanoseconds())
			accessStarted795 := time.Now()
			caller := testserver.NewBrokerCaller(t)
			t.Logf("access-phase broker-caller site=795 ns=%d", time.Since(accessStarted795).Nanoseconds())
			const token = "a-dev-box-token-whose-run-stores-no-answer"
			broker.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
			accessStarted798 := time.Now()
			personal := apitest.MintPersonalToken(t, broker.Handler, apitest.BrokerTestPerson, apitest.ActingTokenName, nil)
			t.Logf("access-phase personal-token site=798 ns=%d", time.Since(accessStarted798).Nanoseconds())
			const key = "a-keyed-comment-still-in-flight"
			path := "/api/v1/issues/" + issue.Key + "/comments"
			first := caller.Presenting(t, http.MethodPost, path, token, unsettled.body)
			first.Header.Set("Idempotency-Key", key)
			accessStarted803 := time.Now()
			apitest.MeasureCharges(broker.Handler, rig.logged, rig.charged, "session", http.StatusCreated).Send(t, first, apitest.BrokerTestSession)
			t.Logf("access-phase measured-request site=803 ns=%d", time.Since(accessStarted803).Nanoseconds())
			repeat := chargedRequest(t, http.MethodPost, path, personal.Token, unsettled.body)
			repeat.Header.Set("Idempotency-Key", key)
			kind, charged := "token", personal.ID
			if unsettled.named {
				kind, charged = "session", apitest.BrokerTestSession
			}
			accessStarted810 := time.Now()
			apitest.MeasureCharges(broker.Handler, rig.logged, rig.charged, kind, http.StatusConflict).Send(t, repeat, charged)
			t.Logf("access-phase measured-request site=810 ns=%d", time.Since(accessStarted810).Nanoseconds())
		})
	}
}

// Every answer to a repeat whose key matched a committed run is charged to the session that the run
// stored as it committed. That includes each refusal and failure of a status change that the repeat
// resumes. A repeat answered before its run committed is charged to its own token, or to the person
// who sends it signed in.
//
//nolint:paralleltest // it swaps the default logger (captureLog).
func TestARepeatOfACommittedRunIsChargedToTheSessionTheRunStored(t *testing.T) {
	namedActor := map[string]any{"kind": "session", "id": namedSession}
	t.Run("a repeat answered KEY_IN_FLIGHT after its run committed, and KEY_COMMITTED once the lease lapsed", func(t *testing.T) {
		defer markAccessCleanup(t, 824)()
		accessStarted824 := time.Now()
		rig, issue := newSharesIssueRig(t, settleNeverLands{})
		t.Logf("access-phase filled-issue-rig site=824 ns=%d", time.Since(accessStarted824).Nanoseconds())
		accessStarted825 := time.Now()
		handler, stored, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=825 ns=%d", time.Since(accessStarted825).Nanoseconds())
		accessStarted826 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
		t.Logf("access-phase personal-token site=826 ns=%d", time.Since(accessStarted826).Nanoseconds())
		const key = "a-keyed-review-whose-answer-was-lost"
		write := func() *http.Request {
			req := chargedRequest(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews?session="+namedSession, token.Token,
				map[string]any{"state": "changes_requested", "reason": "Keep the reason"})
			req.Header.Set("Idempotency-Key", key)
			return req
		}
		accessStarted834 := time.Now()
		apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated).Send(t, write(), namedSession)
		t.Logf("access-phase measured-request site=834 ns=%d", time.Since(accessStarted834).Nanoseconds())
		accessStarted835 := time.Now()
		apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusConflict).Send(t, write(), namedSession)
		t.Logf("access-phase measured-request site=835 ns=%d", time.Since(accessStarted835).Nanoseconds())
		byThePerson := write()
		byThePerson.Header.Del("Authorization")
		byThePerson.Header.Set("X-Dispatch-User", "alice")
		accessStarted839 := time.Now()
		apitest.MeasureCharges(handler, rig.logged, rig.charged, "person", http.StatusConflict).Send(t, byThePerson, "alice")
		t.Logf("access-phase measured-request site=839 ns=%d", time.Since(accessStarted839).Nanoseconds())
		lapsed, err := stored.Pool.Exec(context.Background(), `
			update request_keys set leased_at = now() - interval '2 minutes'
			where idempotency_key = $1 and status is null and committed_at is not null
		`, key)
		if err != nil || lapsed.RowsAffected() != 1 {
			t.Fatalf("lapse the key of a run that committed and stored no answer: %d rows, %v; want its one row", lapsed.RowsAffected(), err)
		}
		accessStarted847 := time.Now()
		apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusConflict).Send(t, write(), namedSession)
		t.Logf("access-phase measured-request site=847 ns=%d", time.Since(accessStarted847).Nanoseconds())
	})

	t.Run("control: a repeat answered KEY_IN_FLIGHT before its run committed", func(t *testing.T) {
		held := &heldQuery{sql: "update request_keys set committed_at", reached: make(chan struct{}), release: make(chan struct{})}
		defer markAccessCleanup(t, 852)()
		accessStarted852 := time.Now()
		rig, issue := newSharesIssueRig(t, held)
		t.Logf("access-phase filled-issue-rig site=852 ns=%d", time.Since(accessStarted852).Nanoseconds())
		accessStarted853 := time.Now()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=853 ns=%d", time.Since(accessStarted853).Nanoseconds())
		accessStarted854 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
		t.Logf("access-phase personal-token site=854 ns=%d", time.Since(accessStarted854).Nanoseconds())
		write := func() *http.Request {
			req := chargedRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", token.Token,
				map[string]any{"body": "The harbor opens at noon.", "actor": namedActor})
			req.Header.Set("Idempotency-Key", "a-keyed-comment-not-committed")
			return req
		}
		held.armed.Store(true)
		release := sync.OnceFunc(func() { close(held.release) })
		testcleanup.Add(t, release)
		first, answered := httptest.NewRecorder(), make(chan struct{})
		go func() {
			defer close(answered)
			handler.ServeHTTP(first, write())
		}()
		testwait.Receive(t, "the first run to reach its commit", held.reached)
		accessStarted870 := time.Now()
		apitest.MeasureCharges(handler, rig.logged, rig.charged, "token", http.StatusConflict).Send(t, write(), token.ID)
		t.Logf("access-phase measured-request site=870 ns=%d", time.Since(accessStarted870).Nanoseconds())
		release()
		testwait.Receive(t, "the first run's answer", answered)
		if first.Code != http.StatusCreated {
			t.Fatalf("the first run answered %d %s, want 201", first.Code, first.Body.String())
		}
	})

	t.Run("a repeat of a message whose recovery point this build cannot read, answered RECOVERY_UNREADABLE", func(t *testing.T) {
		defer markAccessCleanup(t, 879)()
		accessStarted879 := time.Now()
		rig, issue := newSharesIssueRig(t)
		t.Logf("access-phase filled-issue-rig site=879 ns=%d", time.Since(accessStarted879).Nanoseconds())
		accessStarted880 := time.Now()
		handler, stored, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=880 ns=%d", time.Since(accessStarted880).Nanoseconds())
		accessStarted881 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
		t.Logf("access-phase personal-token site=881 ns=%d", time.Since(accessStarted881).Nanoseconds())
		const key = "a-keyed-message-of-a-later-build"
		write := func() *http.Request {
			req := chargedRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", token.Token,
				map[string]any{"body": "A post on the issue.", "actor": namedActor})
			req.Header.Set("Idempotency-Key", key)
			return req
		}
		change := func(query string) {
			t.Helper()
			if tag, err := stored.Pool.Exec(context.Background(), query, key); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("%s: %d rows, %v; want one", query, tag.RowsAffected(), err)
			}
		}
		accessStarted895 := time.Now()
		apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated).Send(t, write(), namedSession)
		t.Logf("access-phase measured-request site=895 ns=%d", time.Since(accessStarted895).Nanoseconds())
		change(`update request_keys set recovery = jsonb_set(recovery, '{message_id}', to_jsonb(gen_random_uuid()::text))
			where idempotency_key = $1 and status = 201`)
		accessStarted898 := time.Now()
		apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusServiceUnavailable).Send(t, write(), namedSession)
		t.Logf("access-phase measured-request site=898 ns=%d", time.Since(accessStarted898).Nanoseconds())
		change(`update request_keys set charged_session = null where idempotency_key = $1`)
		accessStarted900 := time.Now()
		apitest.MeasureCharges(handler, rig.logged, rig.charged, "token", http.StatusServiceUnavailable).Send(t, write(), token.ID)
		t.Logf("access-phase measured-request site=900 ns=%d", time.Since(accessStarted900).Nanoseconds())
	})

	t.Run("a repeat of a resolve whose person may no longer read the ask, and a first resolve there", func(t *testing.T) {
		defer markAccessCleanup(t, 904)()
		accessStarted904 := time.Now()
		rig, issue := newSharesIssueRig(t)
		t.Logf("access-phase filled-issue-rig site=904 ns=%d", time.Since(accessStarted904).Nanoseconds())
		accessStarted905 := time.Now()
		handler, stored, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=905 ns=%d", time.Since(accessStarted905).Nanoseconds())
		accessStarted906 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
		t.Logf("access-phase personal-token site=906 ns=%d", time.Since(accessStarted906).Nanoseconds())
		accessStarted907 := time.Now()
		resolved := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option?")
		t.Logf("access-phase open-ask site=907 ns=%d", time.Since(accessStarted907).Nanoseconds())
		accessStarted908 := time.Now()
		open := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which color?")
		t.Logf("access-phase open-ask site=908 ns=%d", time.Since(accessStarted908).Nanoseconds())
		resolve := func(askID, idempotencyKey string) *http.Request {
			req := chargedRequest(t, http.MethodPost, "/api/v1/asks/"+askID+"/resolve", token.Token,
				map[string]any{"kind": "resolved", "reason": "Settled in the thread.", "actor": namedActor})
			req.Header.Set("Idempotency-Key", idempotencyKey)
			return req
		}
		accessStarted915 := time.Now()
		apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK).Send(t, resolve(resolved, "a-resolve-then-hidden"), namedSession)
		t.Logf("access-phase measured-request site=915 ns=%d", time.Since(accessStarted915).Nanoseconds())
		apitest.SeedExec(t, stored, "ACT made private", `update projects set owner = 'bob', visibility = 'private' where key = 'ACT'`)
		hidden := apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusNotFound)
		accessStarted918 := time.Now()
		hidden.Send(t, resolve(resolved, "a-resolve-then-hidden"), namedSession)
		t.Logf("access-phase measured-request site=918 ns=%d", time.Since(accessStarted918).Nanoseconds())
		accessStarted919 := time.Now()
		hidden.Send(t, resolve(resolved, "a-resolve-then-hidden"), namedSession)
		t.Logf("access-phase measured-request site=919 ns=%d", time.Since(accessStarted919).Nanoseconds())
		accessStarted920 := time.Now()
		hidden.Send(t, resolve(open, "a-first-resolve-of-a-hidden-ask"), namedSession)
		t.Logf("access-phase measured-request site=920 ns=%d", time.Since(accessStarted920).Nanoseconds())
	})

	t.Run("a replay that cannot read whether a delete ended its answer", func(t *testing.T) {
		ended := &failedQuery{sql: requestkit.AnswerEndedQueryForTest}
		defer markAccessCleanup(t, 925)()
		accessStarted925 := time.Now()
		rig, issue := newSharesIssueRig(t, ended)
		t.Logf("access-phase filled-issue-rig site=925 ns=%d", time.Since(accessStarted925).Nanoseconds())
		accessStarted926 := time.Now()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=926 ns=%d", time.Since(accessStarted926).Nanoseconds())
		upload := func() *http.Request { return multipartUpload(t, "/api/v1/issues/"+issue.Key+"/artifacts") }
		accessStarted928 := time.Now()
		apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated).Send(t, upload(), namedSession)
		t.Logf("access-phase measured-request site=928 ns=%d", time.Since(accessStarted928).Nanoseconds())
		ended.armed.Store(true)
		accessStarted930 := time.Now()
		apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusInternalServerError).Send(t, upload(), namedSession)
		t.Logf("access-phase measured-request site=930 ns=%d", time.Since(accessStarted930).Nanoseconds())
	})

	t.Run("a repeat of a status change whose run committed a step and stopped", func(t *testing.T) {
		takeOver := &failedQuery{sql: "update request_keys set attempt = attempt + 1"}
		claimAgain := &failedQuery{sql: "insert into request_keys (login"}
		readAgain := &failedQuery{sql: "select request_digest, method, path, attempt"}
		lost := &lostTakeOver{}
		defer markAccessCleanup(t, 938)()
		accessStarted938 := time.Now()
		rig, issue := newSharesIssueRig(t, settleNeverLands{}, takeOver, claimAgain, readAgain, lost)
		t.Logf("access-phase filled-issue-rig site=938 ns=%d", time.Since(accessStarted938).Nanoseconds())
		accessStarted939 := time.Now()
		handler, stored, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=939 ns=%d", time.Since(accessStarted939).Nanoseconds())
		lost.pool = stored.Pool
		accessStarted941 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
		t.Logf("access-phase personal-token site=941 ns=%d", time.Since(accessStarted941).Nanoseconds())
		var run string
		facts.Row(t, stored.Pool, &run, `
			insert into going_requests (author, project, words, ends_at)
			values ('{"kind":"session","owner":"alice"}'::jsonb, 'ACT', 'Start the issue.', now() + interval '1 hour') returning id::text
		`)
		const key = "a-keyed-status-change-that-stopped"
		change := func() *http.Request {
			req := chargedRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/status-change", token.Token,
				map[string]any{"status": "todo", "actor": namedActor})
			req.Header.Set("Idempotency-Key", key)
			req.Header.Set(contracts.GoingRunHeader, run)
			return req
		}
		write := func(t *testing.T, what, query, row string) {
			t.Helper()
			if tag, err := stored.Pool.Exec(context.Background(), query, row); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("%s: %d rows, %v; want one", what, tag.RowsAffected(), err)
			}
		}
		accessStarted961 := time.Now()
		apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK).Send(t, change(), namedSession)
		t.Logf("access-phase measured-request site=961 ns=%d", time.Since(accessStarted961).Nanoseconds())
		write(t, "leave the run's changes unfinished", `
			update request_keys set recovery = jsonb_set(recovery, '{finished}', 'false')
			where idempotency_key = $1 and status is null and committed_at is not null`, key)
		repeat := func(t *testing.T, request *http.Request, status int) {
			t.Helper()
			accessStarted967 := time.Now()
			apitest.MeasureCharges(handler, rig.logged, rig.charged, "session", status).Send(t, request, namedSession)
			t.Logf("access-phase measured-request site=967 ns=%d", time.Since(accessStarted967).Nanoseconds())
		}

		t.Run("its key freed while the repeat's body arrives", func(t *testing.T) {
			drained := change()
			drained.Body = &lapsingBody{ReadCloser: drained.Body, lapse: func() {
				write(t, "lapse the key while the repeat's body arrives", `
					update request_keys set leased_at = now() - interval '2 minutes'
					where idempotency_key = $1 and status is null`, key)
			}}
			repeat(t, drained, http.StatusConflict)
		})
		t.Run("every take-over lost to another repeat", func(t *testing.T) {
			lost.armed.Store(true)
			defer lost.armed.Store(false)
			repeat(t, change(), http.StatusConflict)
			if got := lost.taken.Load(); got != requestkit.KeyedClaimTriesForTest {
				t.Errorf("the repeat lost %d take-overs, want all its %d tries", got, requestkit.KeyedClaimTriesForTest)
			}
		})
		for _, next := range []struct {
			name  string
			fails *failedQuery
		}{
			{"a take-over lost and the next claim failed", claimAgain},
			{"a take-over lost and the next read of the key failed", readAgain},
		} {
			t.Run(next.name, func(t *testing.T) {
				lost.then = next.fails
				lost.armed.Store(true)
				defer func() {
					lost.armed.Store(false)
					next.fails.armed.Store(false)
				}()
				repeat(t, change(), http.StatusInternalServerError)
			})
		}
		t.Run("a take-over whose statement fails", func(t *testing.T) {
			takeOver.armed.Store(true)
			defer takeOver.armed.Store(false)
			repeat(t, change(), http.StatusInternalServerError)
		})
		t.Run("its own run ended", func(t *testing.T) {
			facts.Exec(t, stored.Pool, `update going_requests set ends_at = now() - interval '1 second' where id = $1::uuid`, run)
			repeat(t, change(), http.StatusNotFound)
		})
	})

	t.Run("a take-over of a key that holds a session, whose own run is refused for naming none", func(t *testing.T) {
		defer markAccessCleanup(t, 1016)()
		accessStarted1016 := time.Now()
		rig, issue := newSharesIssueRig(t, settleNeverLands{})
		t.Logf("access-phase filled-issue-rig site=1016 ns=%d", time.Since(accessStarted1016).Nanoseconds())
		accessStarted1017 := time.Now()
		handler, stored, _, _ := testserver.NewRegisteredTestServer(t, rig.options)
		t.Logf("access-phase registered-server site=1017 ns=%d", time.Since(accessStarted1017).Nanoseconds())
		accessStarted1018 := time.Now()
		token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
		t.Logf("access-phase personal-token site=1018 ns=%d", time.Since(accessStarted1018).Nanoseconds())
		const key = "a-keyed-status-change-taken-over"
		change := func() *http.Request {
			req := chargedRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/status-change", token.Token, map[string]any{"status": "todo"})
			req.Header.Set("Idempotency-Key", key)
			return req
		}
		attempt := func() (attempt int) {
			t.Helper()
			if err := stored.Pool.QueryRow(context.Background(), `select attempt from request_keys where idempotency_key = $1`, key).Scan(&attempt); err != nil {
				t.Fatalf("read the key's attempt: %v", err)
			}
			return attempt
		}
		charged := apitest.MeasureCharges(handler, rig.logged, rig.charged, "token", http.StatusBadRequest)
		accessStarted1033 := time.Now()
		charged.Send(t, change(), token.ID)
		t.Logf("access-phase measured-request site=1033 ns=%d", time.Since(accessStarted1033).Nanoseconds())
		if tag, err := stored.Pool.Exec(context.Background(), `
			update request_keys set charged_session = $2, leased_at = now() - interval '2 minutes'
			where idempotency_key = $1 and status is null`, key, namedSession); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("lapse the key and leave it the session of an earlier run: %d rows, %v; want one", tag.RowsAffected(), err)
		}
		first := attempt()
		accessStarted1040 := time.Now()
		charged.Send(t, change(), token.ID)
		t.Logf("access-phase measured-request site=1040 ns=%d", time.Since(accessStarted1040).Nanoseconds())
		if again := attempt(); again != first+1 {
			t.Fatalf("the repeat left the key at attempt %d, want %d: it took nothing over", again, first+1)
		}
	})
}

func TestAnAcceptedPlanWriteIsChargedToTheSessionItNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, key string }{
		{"under a key, and its repeat", "a-key-of-an-accepted-plan"},
		{"with no key, and once more unchanged", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logged, logger := apitest.ServerLog()
			shares, charged := apitest.NewObservedShares(metrics.New(), clock.Real())
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: apitest.FlooredStore(t), Logger: logger, Shares: shares})
			issue := apitest.CreateInteractionIssue(t, handler, "ACT", "A plan that its daemon writes", "A spec")
			body, err := json.Marshal(map[string]any{
				"actor": apitest.DaemonSessionOf("ACT"), "generation": 1, "source": "owner", "artifact_id": uuid.NewString(), "version": 1,
				"tasks": []map[string]any{{"id": "a", "block_id": uuid.NewString(), "steps": []string{"implementer"}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			target := "/api/v1/issues/" + issue.Key + "/plans/" + uuid.NewString()
			write := func() *http.Request {
				request := httptest.NewRequest(http.MethodPut, target, bytes.NewReader(body))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Authorization", "Bearer agent-token")
				if row.key != "" {
					request.Header.Set(contracts.IdempotencyKeyHeader, row.key)
				}
				return request
			}
			accepted := apitest.MeasureCharges(handler, logged, charged, "session", http.StatusOK)
			accepted.Send(t, write(), "legion-daemon:ACT")
			accepted.Send(t, write(), "legion-daemon:ACT")
		})
	}
}

// A run's report is charged to the session that the worker's token proves: at its first call, at a
// repeat that its key answers, and once more after the key was swept, when the run's own record
// answers it.
func TestARunReportRepeatedPastItsKeyIsChargedToTheSessionItsTokenProves(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	shares, charged := apitest.NewObservedShares(metrics.New(), clock.Real())
	rig := testserver.NewLegionStatusRigOn(t, testserver.TestServerOptions{TestHooks: true, Store: apitest.FlooredStore(t), Logger: logger, Shares: shares})
	issue := rig.Issue(t, nil, "", "")
	daemon := rig.Credential(t, apitest.LegionDaemonToken)
	const session, run = "ses-reporting-worker", "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	worker := testserver.NewBrokerCaller(t)
	token := apitest.LiveNamedToken(worker.Jkt)
	token.Session = session
	rig.Broker.Says("reporting-worker", token)
	prefix := "/api/v2/issues/" + issue
	apitest.WantStatus(t, "start the step", daemon.Send(t, http.MethodPut, prefix+"/steps/"+run, apitest.ImplementerStart(apitest.DaemonSessionOf(apitest.BrokerTestProject))), http.StatusOK)
	binding := uuid.NewString()
	apitest.WantStatus(t, "bind the launch", daemon.Send(t, http.MethodPut, prefix+"/runs/"+run+"/launches/1"+apitest.DurableReportBind,
		map[string]any{"session": session, "start": 1, "binding_id": binding}), http.StatusOK)
	report := map[string]any{"launch": 1, "binding_id": binding, "summary": "Ready for review", "commit": "0123456789abcdef0123456789abcdef01234567", "body": "{}"}
	for _, row := range []struct {
		name   string
		body   map[string]any
		status int
	}{
		{"a refused report", apitest.WithFields(report, map[string]any{"binding_id": uuid.NewString()}), http.StatusConflict},
		{"an accepted report", report, http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			key := uuid.NewString()
			write := func() *http.Request {
				return testserver.SignedRunReport(t, worker, "reporting-worker", prefix+"/runs/"+run+"/reports", row.body, key)
			}
			measured := apitest.MeasureCharges(rig.Handler, logged, charged, "session", row.status)
			measured.Send(t, write(), session)
			measured.Send(t, write(), session)
			if swept, err := rig.Database.Pool.Exec(t.Context(), `delete from request_keys where idempotency_key = $1`, key); err != nil || swept.RowsAffected() != 1 {
				t.Fatalf("sweep the report's key: %d rows, %v; want its one", swept.RowsAffected(), err)
			}
			measured.Send(t, write(), session)
		})
	}
}

func tracedStore(t *testing.T, database *store.Store, tracers ...pgx.QueryTracer) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(append([]pgx.QueryTracer{config.ConnConfig.Tracer, apitest.DatabaseTimeFloor{}}, tracers...)...)
	})
}

type failedQuery struct {
	sql   string
	armed atomic.Bool
}

func (failed *failedQuery) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !failed.armed.Load() || !strings.Contains(data.SQL, failed.sql) {
		return ctx
	}
	ended, end := context.WithCancel(ctx)
	end()
	return ended
}

func (*failedQuery) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type heldQuery struct {
	sql              string
	armed            atomic.Bool
	reached, release chan struct{}
}

func (held *heldQuery) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, held.sql) && held.armed.CompareAndSwap(true, false) {
		close(held.reached)
		<-held.release
	}
	return ctx
}

func (*heldQuery) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type lostTakeOver struct {
	pool  *store.Pool
	armed atomic.Bool
	taken atomic.Int64
	then  *failedQuery
}

func (lost *lostTakeOver) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if lost.armed.Load() && strings.Contains(data.SQL, "update request_keys set attempt = attempt + 1") {
		if tag, err := lost.pool.Exec(context.Background(), `update request_keys set attempt = 1 + attempt where status is null`); err == nil {
			lost.taken.Add(tag.RowsAffected())
		}
		if lost.then != nil {
			lost.then.armed.Store(true)
		}
	}
	return ctx
}

func (*lostTakeOver) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type lapsingBody struct {
	io.ReadCloser
	lapse func()
}

func (body *lapsingBody) Read(p []byte) (int, error) {
	if body.lapse != nil {
		body.lapse()
		body.lapse = nil
	}
	return body.ReadCloser.Read(p)
}

type settleNeverLands struct{}

func (settleNeverLands) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "update request_keys set status = $4") {
		return ctx
	}
	ended, end := context.WithCancel(ctx)
	end()
	return ended
}

func (settleNeverLands) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func markAccessCleanup(t *testing.T, site int) func() {
	var start time.Time
	t.Cleanup(func() {
		t.Logf("access-phase cleanup site=%d ns=%d", site, time.Since(start).Nanoseconds())
	})
	return func() { start = time.Now() }
}
