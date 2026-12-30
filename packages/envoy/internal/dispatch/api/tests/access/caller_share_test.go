//go:build testhooks

package access_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var callerShareStartMinute = time.Date(2026, time.December, 2, 10, 0, 0, 0, time.UTC)

type databaseTimeFloor struct{}

func (databaseTimeFloor) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (databaseTimeFloor) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	accesslog.TimingOf(ctx).AddDatabase(time.Millisecond, 0)
}

func (databaseTimeFloor) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (databaseTimeFloor) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (databaseTimeFloor) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	accesslog.TimingOf(ctx).AddDatabase(time.Millisecond, 0)
}

func flooredStore(t *testing.T) *store.Store {
	t.Helper()
	return storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, databaseTimeFloor{})
	})
}

func startShareLedger(t *testing.T, shares *accesslog.Shares, fake *clocktest.Fake) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		shares.Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
	})
	fake.AwaitArmedAt(t, "the share loop to arm the first minute boundary", fake.Now().UTC().Truncate(time.Minute).Add(time.Minute))
}

func advanceShareMinute(t *testing.T, fake *clocktest.Fake) time.Time {
	t.Helper()
	next := fake.Now().UTC().Truncate(time.Minute).Add(time.Minute)
	fake.Set(next)
	fake.AwaitArmedAt(t, "the share loop to arm the next minute boundary", next.Add(time.Minute))
	return next
}

func formatShareLine(minute time.Time, kind, caller string, milliseconds int64, total int64) string {
	return accesslogtest.ShareLine(minute, kind, caller, milliseconds, fmt.Sprintf("%.3f", float64(milliseconds)/float64(total)), total)
}

var callerCounterPattern = regexp.MustCompile(`^` + regexp.QuoteMeta(accesslog.CallerDatabaseSeconds) + `\{caller_kind="([^"]+)"\} (\d+)\.(\d{3})$`)

func counterMilliseconds(t *testing.T, registry *metrics.Registry, kind string) int64 {
	t.Helper()
	text := string(registry.Text(accesslog.CallerDatabaseSeconds))
	for _, line := range strings.Split(text, "\n") {
		match := callerCounterPattern.FindStringSubmatch(line)
		if match == nil || match[1] != kind {
			continue
		}
		seconds, err := strconv.ParseInt(match[2], 10, 64)
		if err != nil {
			t.Fatalf("parse seconds in %q: %v", line, err)
		}
		millis, err := strconv.ParseInt(match[3], 10, 64)
		if err != nil {
			t.Fatalf("parse milliseconds in %q: %v", line, err)
		}
		return seconds*1000 + millis
	}
	t.Fatalf("counter %s for caller_kind=%q not found in:\n%s", accesslog.CallerDatabaseSeconds, kind, text)
	return 0
}

func serveAndReadDBms(t *testing.T, handler http.Handler, logged *apitest.LogBuffer, request *http.Request, wantStatus int) int64 {
	t.Helper()
	before := len(apitest.AccessLines(t, logged))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code == http.StatusTooManyRequests {
		t.Fatalf("%s %s answered 429 Too Many Requests; a caller's share never refuses a request: %s",
			request.Method, request.URL.Path, response.Body.String())
	}
	if response.Code != wantStatus {
		t.Fatalf("%s %s = %d, want %d: %s", request.Method, request.URL.Path, response.Code, wantStatus, response.Body.String())
	}
	lines := apitest.AccessLines(t, logged)
	if len(lines) != before+1 {
		t.Fatalf("%s %s wrote %d access-log lines, want 1", request.Method, request.URL.Path, len(lines)-before)
	}
	return accesslogtest.Timings(t, lines[before])[0]
}

func seedShareProject(t *testing.T, handler http.Handler) string {
	t.Helper()
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "SHARE", "name": "Share",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project SHARE: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "SHARE", "title": "An issue for caller share",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue in SHARE: status=%d body=%s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}

// TestEachCallersShareOfDatabaseTimeIsChargedCountedAndLoggedAndNoneIsRefused checks every caller
// kind (person, session named in the actor, session a broker token proves, personal token by its
// id with two tokens of one owner, service-account token by its jti, and address for the shared
// token with no session and for a request with no credential): caller A holds more than 10% of the
// minute's database time and caller B holds less;
// after the clock passes the minute, one share line names A's kind, key, db_ms and share (two
// lines carrying two keys for two tokens of one owner), no share line names B, the /metrics counter
// of A's kind rose by the sum of db_ms on that kind's access lines to within 1 ms a line, and every
// answer keeps the route's own status with no 429.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestEachCallersShareOfDatabaseTimeIsChargedCountedAndLoggedAndNoneIsRefused(t *testing.T) {
	type singleRig struct {
		handler    http.Handler
		logged     *apitest.LogBuffer
		fake       *clocktest.Fake
		registry   *metrics.Registry
		kind       string
		keyA       string
		keyB       string
		wantStatus int
		requestA   func() *http.Request
		requestB   func() *http.Request
		forbidKey  string
	}

	runSingle := func(t *testing.T, rig singleRig) {
		t.Helper()
		measureMinute := advanceShareMinute(t, rig.fake)
		beforeCounter := counterMilliseconds(t, rig.registry, rig.kind)
		beforeShares := len(accesslogtest.ShareLines(rig.logged.String()))

		bMS := serveAndReadDBms(t, rig.handler, rig.logged, rig.requestB(), rig.wantStatus)
		var aMS int64
		var aCount int64
		driveCtx := testwait.Context(t)
		for aCount < 3 || aMS <= 0 || aMS <= 10*bMS {
			if aCount > 10*bMS+3 {
				t.Fatalf("%s caller A's %d requests were charged %d ms in all, not past 10 times caller B's %d ms, though databaseTimeFloor charges each of them at least 1 ms",
					rig.kind, aCount, aMS, bMS)
			}
			if err := driveCtx.Err(); err != nil {
				t.Fatalf("%s caller A did not reach >90%% of the minute's db_ms (a=%d ms in %d reqs, b=%d ms): %v",
					rig.kind, aMS, aCount, bMS, err)
			}
			aMS += serveAndReadDBms(t, rig.handler, rig.logged, rig.requestA(), rig.wantStatus)
			aCount++
		}
		total := aMS + bMS
		lineCount := aCount + 1

		advanceShareMinute(t, rig.fake)

		gotShares := accesslogtest.ShareLines(rig.logged.String())[beforeShares:]
		wantLine := formatShareLine(measureMinute, rig.kind, rig.keyA, aMS, total)
		if len(gotShares) != 1 || !strings.HasSuffix(gotShares[0], wantLine) {
			t.Errorf("share lines for %s:\n%s\nwant one line ending with:\n%s",
				rig.kind, strings.Join(gotShares, "\n"), wantLine)
		}
		for _, line := range gotShares {
			if strings.Contains(line, "caller="+rig.keyB+" ") {
				t.Errorf("share line %q names caller B (%s), whose share was %d/%d", line, rig.keyB, bMS, total)
			}
			if rig.forbidKey != "" && strings.Contains(line, "caller="+rig.forbidKey+" ") {
				t.Errorf("share line %q names %q instead of the token's own id %q", line, rig.forbidKey, rig.keyA)
			}
		}

		afterCounter := counterMilliseconds(t, rig.registry, rig.kind)
		rise := afterCounter - beforeCounter
		diff := rise - total
		if diff < 0 {
			diff = -diff
		}
		if rise <= 0 || diff > lineCount {
			t.Errorf("counter %s{caller_kind=%q} rose by %d ms (from %d to %d), want %d ms (within %d ms for %d lines)",
				accesslog.CallerDatabaseSeconds, rig.kind, rise, beforeCounter, afterCounter, total, lineCount, lineCount)
		}
	}

	t.Run("a person", func(t *testing.T) {
		logged := apitest.CaptureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares := accesslog.NewShares(registry, fake)
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: flooredStore(t), Clock: fake, Metrics: registry, Shares: shares})
		startShareLedger(t, shares, fake)
		seedShareProject(t, handler)
		personReq := func(login string) func() *http.Request {
			return func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.Header.Set("X-Dispatch-User", login)
				return req
			}
		}
		runSingle(t, singleRig{
			handler: handler, logged: logged, fake: fake, registry: registry,
			kind: "person", keyA: "alice", keyB: "bob", wantStatus: http.StatusOK,
			requestA: personReq("alice"), requestB: personReq("bob"),
		})
	})

	t.Run("a session named in the actor", func(t *testing.T) {
		logged := apitest.CaptureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares := accesslog.NewShares(registry, fake)
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: flooredStore(t), Clock: fake, Metrics: registry, Shares: shares})
		startShareLedger(t, shares, fake)
		key := seedShareProject(t, handler)
		commentReq := func(session string) func() *http.Request {
			return func() *http.Request {
				body, err := json.Marshal(map[string]any{
					"body":  "comment from " + session,
					"actor": map[string]string{"kind": "session", "id": session},
				})
				if err != nil {
					t.Fatalf("encode comment: %v", err)
				}
				req := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+key+"/comments", bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer agent-token")
				return req
			}
		}
		runSingle(t, singleRig{
			handler: handler, logged: logged, fake: fake, registry: registry,
			kind: "session", keyA: "session-alpha", keyB: "session-beta", wantStatus: http.StatusCreated,
			requestA: commentReq("session-alpha"), requestB: commentReq("session-beta"),
		})
	})

	t.Run("a session a broker token proves", func(t *testing.T) {
		logged := apitest.CaptureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares := accesslog.NewShares(registry, fake)
		rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: flooredStore(t), Clock: fake, Metrics: registry, Shares: shares})
		startShareLedger(t, shares, fake)
		testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
		if created := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": apitest.BrokerTestProject, "title": "Broker read target",
		}); created.Code != http.StatusCreated {
			t.Fatalf("seed broker issue: status=%d body=%s", created.Code, created.Body.String())
		}
		callerA, callerB := testserver.NewBrokerCaller(t), testserver.NewBrokerCaller(t)
		const tokenA, tokenB = "broker-token-a", "broker-token-b"
		const sessionA, sessionB = "ses_broker_alpha", "ses_broker_beta"
		ansA := apitest.LiveNamedToken(callerA.Jkt)
		ansA.Session = sessionA
		ansB := apitest.LiveNamedToken(callerB.Jkt)
		ansB.Session = sessionB
		rig.Broker.Says(tokenA, ansA)
		rig.Broker.Says(tokenB, ansB)

		runSingle(t, singleRig{
			handler: rig.Handler, logged: logged, fake: fake, registry: registry,
			kind: "session", keyA: sessionA, keyB: sessionB, wantStatus: http.StatusOK,
			requestA: func() *http.Request {
				return callerA.Presenting(t, http.MethodGet, "/api/v1/issues?project="+apitest.BrokerTestProject, tokenA, nil)
			},
			requestB: func() *http.Request {
				return callerB.Presenting(t, http.MethodGet, "/api/v1/issues?project="+apitest.BrokerTestProject, tokenB, nil)
			},
		})
	})

	t.Run("a personal token by its id and two tokens of one owner", func(t *testing.T) {
		logged := apitest.CaptureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares := accesslog.NewShares(registry, fake)
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: flooredStore(t), Clock: fake, Metrics: registry, Shares: shares})
		startShareLedger(t, shares, fake)
		seedShareProject(t, handler)
		tokA1 := apitest.MintPersonalToken(t, handler, "alice", "token-a1", nil)
		tokA2 := apitest.MintPersonalToken(t, handler, "alice", "token-a2", nil)
		tokB := apitest.MintPersonalToken(t, handler, "alice", "token-b", nil)
		if tokA1.ID == tokA2.ID {
			t.Fatalf("two minted tokens share an id %q", tokA1.ID)
		}
		tokenReq := func(plaintext string) *http.Request {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
			req.Header.Set("Authorization", "Bearer "+plaintext)
			return req
		}

		measureMinute := advanceShareMinute(t, fake)
		beforeCounter := counterMilliseconds(t, registry, "token")
		beforeShares := len(accesslogtest.ShareLines(logged.String()))

		bMS := serveAndReadDBms(t, handler, logged, tokenReq(tokB.Token), http.StatusOK)
		var a1MS, a2MS, largest int64
		var aCount int64
		driveCtx := testwait.Context(t)
		for {
			total := a1MS + a2MS + bMS
			if a1MS > 0 && a2MS > 0 && a1MS*10 > total && a2MS*10 > total && bMS*10 <= total {
				break
			}
			if aCount > 20*(bMS+largest)+4 {
				t.Fatalf("alice's two tokens did not both pass 10%% in %d requests (a1=%d a2=%d b=%d ms, largest request %d ms), though databaseTimeFloor charges each request at least 1 ms",
					aCount, a1MS, a2MS, bMS, largest)
			}
			if err := driveCtx.Err(); err != nil {
				t.Fatalf("alice's two tokens did not both pass 10%% (a1=%d a2=%d b=%d): %v", a1MS, a2MS, bMS, err)
			}
			var spent int64
			if a1MS <= a2MS {
				spent = serveAndReadDBms(t, handler, logged, tokenReq(tokA1.Token), http.StatusOK)
				a1MS += spent
			} else {
				spent = serveAndReadDBms(t, handler, logged, tokenReq(tokA2.Token), http.StatusOK)
				a2MS += spent
			}
			largest = max(largest, spent)
			aCount++
		}
		total := a1MS + a2MS + bMS
		lineCount := aCount + 1

		advanceShareMinute(t, fake)

		gotShares := accesslogtest.ShareLines(logged.String())[beforeShares:]
		firstID, firstMS, secondID, secondMS := tokA1.ID, a1MS, tokA2.ID, a2MS
		if secondMS > firstMS || (secondMS == firstMS && secondID < firstID) {
			firstID, firstMS, secondID, secondMS = secondID, secondMS, firstID, firstMS
		}
		wantFirst := formatShareLine(measureMinute, "token", firstID, firstMS, total)
		wantSecond := formatShareLine(measureMinute, "token", secondID, secondMS, total)
		if len(gotShares) != 2 || !strings.HasSuffix(gotShares[0], wantFirst) || !strings.HasSuffix(gotShares[1], wantSecond) {
			t.Errorf("share lines for two tokens of alice:\n%s\nwant:\n%s\n%s",
				strings.Join(gotShares, "\n"), wantFirst, wantSecond)
		}
		for _, line := range gotShares {
			if strings.Contains(line, "caller=alice ") {
				t.Errorf("share line %q names owner alice instead of the token id", line)
			}
			if strings.Contains(line, "caller="+tokB.ID+" ") {
				t.Errorf("share line %q names token B (%s), whose share was %d/%d", line, tokB.ID, bMS, total)
			}
		}

		afterCounter := counterMilliseconds(t, registry, "token")
		rise := afterCounter - beforeCounter
		diff := rise - total
		if diff < 0 {
			diff = -diff
		}
		if rise <= 0 || diff > lineCount {
			t.Errorf("counter %s{caller_kind=%q} rose by %d ms, want %d ms (within %d ms)",
				accesslog.CallerDatabaseSeconds, "token", rise, total, lineCount)
		}
	})

	t.Run("a service-account token by its jti", func(t *testing.T) {
		logged := apitest.CaptureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares := accesslog.NewShares(registry, fake)
		issuer := apitest.NewServiceTokenIssuer(t)
		options := testserver.TestServerOptions{Store: flooredStore(t), Clock: fake, Metrics: registry, Shares: shares}
		options.Oidc = issuer.DiscoveredVerifier(t)
		options.AccessAccounts = []core.ServiceSubject{{Subject: apitest.ServiceTokenSubject}}
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, options)
		startShareLedger(t, shares, fake)
		seedShareProject(t, handler)
		const jtiA, jtiB = "11111111-aaaa-4333-8444-555555555555", "22222222-bbbb-4333-8444-555555555555"
		mintWithJTI := func(jti string) string {
			claims := issuer.Claims(apitest.ServiceTokenSubject, apitest.ServiceTokenAudience)
			claims["jti"] = jti
			return issuer.Mint(t, issuer.Signing, claims)
		}
		tokA, tokB := mintWithJTI(jtiA), mintWithJTI(jtiB)
		svcReq := func(jwt string) func() *http.Request {
			return func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/access/person?person=alice@example.com", nil)
				req.Header.Set("Authorization", "Bearer "+jwt)
				return req
			}
		}
		runSingle(t, singleRig{
			handler: handler, logged: logged, fake: fake, registry: registry,
			kind: "token", keyA: jtiA, keyB: jtiB, wantStatus: http.StatusOK,
			requestA: svcReq(tokA), requestB: svcReq(tokB),
			forbidKey: apitest.ServiceTokenSubject,
		})
	})

	t.Run("an address for the shared token with no session", func(t *testing.T) {
		logged := apitest.CaptureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares := accesslog.NewShares(registry, fake)
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: flooredStore(t), Clock: fake, Metrics: registry, Shares: shares})
		startShareLedger(t, shares, fake)
		seedShareProject(t, handler)
		const addrA, addrB = "198.51.100.10", "198.51.100.20"
		sharedReq := func(addr string) func() *http.Request {
			return func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.RemoteAddr = addr + ":40001"
				req.Header.Set("Authorization", "Bearer agent-token")
				return req
			}
		}
		runSingle(t, singleRig{
			handler: handler, logged: logged, fake: fake, registry: registry,
			kind: "address", keyA: addrA, keyB: addrB, wantStatus: http.StatusOK,
			requestA: sharedReq(addrA), requestB: sharedReq(addrB),
		})
	})

	t.Run("an address for a request with no credential", func(t *testing.T) {
		logged := apitest.CaptureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares := accesslog.NewShares(registry, fake)
		database := flooredStore(t)
		cookieIdentity := identity.CookieIdentity{
			SigningKey: apitest.TestSigningKey,
			Sessions:   peoplestore.NewPgSessionStore(database.Pool),
		}
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
			Store: database, Identity: cookieIdentity,
			Clock: fake, Metrics: registry, Shares: shares,
		})
		startShareLedger(t, shares, fake)
		staleCookie := strings.SplitN(auth.IssueSessionCookie("ended@d.example", 1, apitest.TestSigningKey, false), ";", 2)[0]
		const addrA, addrB = "198.51.100.30", "198.51.100.40"
		anonReq := func(addr string) func() *http.Request {
			return func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
				req.RemoteAddr = addr + ":40001"
				req.Header.Set("Cookie", staleCookie)
				return req
			}
		}
		runSingle(t, singleRig{
			handler: handler, logged: logged, fake: fake, registry: registry,
			kind: "address", keyA: addrA, keyB: addrB, wantStatus: http.StatusUnauthorized,
			requestA: anonReq(addrA), requestB: anonReq(addrB),
		})
	})
}

// TestAuthenticationsStatementsAreCharged: a personal token's request to a route that sends no
// statement of its own (GET /api/v1/whoami) is charged its lookup's time under kind token and its
// token id, and a refused token's request (401) is charged its lookup's time under kind address and
// its client address.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAuthenticationsStatementsAreCharged(t *testing.T) {
	logged := apitest.CaptureLog(t)
	fake := clocktest.New(callerShareStartMinute)
	registry := metrics.New()
	shares := accesslog.NewShares(registry, fake)

	var mu sync.Mutex
	var charges []accesslogtest.Charge
	shares.OnChargeForTest(func(kind, key string, milliseconds int64) {
		mu.Lock()
		charges = append(charges, accesslogtest.Charge{Kind: kind, Key: key, Milliseconds: milliseconds})
		mu.Unlock()
	})
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: flooredStore(t), Clock: fake, Metrics: registry, Shares: shares})
	tok := apitest.MintPersonalToken(t, handler, "alice", "whoami-token", nil)

	t.Run("personal token on whoami", func(t *testing.T) {
		beforeCounter := counterMilliseconds(t, registry, "token")
		beforeLines := len(apitest.AccessLines(t, logged))
		mu.Lock()
		beforeCharges := len(charges)
		mu.Unlock()

		req := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
		req.Header.Set("Authorization", "Bearer "+tok.Token)
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/whoami = %d, want 200: %s", resp.Code, resp.Body.String())
		}
		line := apitest.AccessLines(t, logged)[beforeLines]
		timings := accesslogtest.Timings(t, line)
		if timings[1] == 0 {
			t.Fatalf("GET /api/v1/whoami with a personal token wrote db_calls=0, want the lookup statement: %s", line)
		}
		if timings[0] == 0 {
			t.Fatalf("GET /api/v1/whoami with a personal token wrote db_ms=0, though databaseTimeFloor charges its lookup at least 1 ms: %s", line)
		}
		mu.Lock()
		got := charges[beforeCharges:]
		mu.Unlock()
		if len(got) != 1 || got[0] != (accesslogtest.Charge{Kind: "token", Key: tok.ID, Milliseconds: timings[0]}) {
			t.Fatalf("charges = %+v, want one charge {token %s %d}", got, tok.ID, timings[0])
		}
		if rise := counterMilliseconds(t, registry, "token") - beforeCounter; rise != timings[0] {
			t.Errorf("token counter rose by %d ms, want %d ms", rise, timings[0])
		}
	})

	t.Run("refused personal token charged to address", func(t *testing.T) {
		const clientAddr = "198.51.100.77"
		beforeCounter := counterMilliseconds(t, registry, "address")
		beforeLines := len(apitest.AccessLines(t, logged))
		mu.Lock()
		beforeCharges := len(charges)
		mu.Unlock()

		req := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
		req.RemoteAddr = clientAddr + ":40001"
		req.Header.Set("Authorization", "Bearer not-a-token")
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("GET /api/v1/whoami with unknown bearer = %d, want 401: %s", resp.Code, resp.Body.String())
		}
		line := apitest.AccessLines(t, logged)[beforeLines]
		timings := accesslogtest.Timings(t, line)
		if timings[1] == 0 {
			t.Fatalf("refused token wrote db_calls=0, want the lookup statement: %s", line)
		}
		if timings[0] == 0 {
			t.Fatalf("refused token wrote db_ms=0, though databaseTimeFloor charges its lookup at least 1 ms: %s", line)
		}
		mu.Lock()
		got := charges[beforeCharges:]
		mu.Unlock()
		if len(got) != 1 || got[0] != (accesslogtest.Charge{Kind: "address", Key: clientAddr, Milliseconds: timings[0]}) {
			t.Fatalf("charges = %+v, want one charge {address %s %d}", got, clientAddr, timings[0])
		}
		if rise := counterMilliseconds(t, registry, "address") - beforeCounter; rise != timings[0] {
			t.Errorf("address counter rose by %d ms, want %d ms", rise, timings[0])
		}
	})
}

// TestTheChargeSendsNoStatement: the same request with and without a Shares writes the same
// db_calls.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestTheChargeSendsNoStatement(t *testing.T) {
	logged := apitest.CaptureLog(t)
	withoutShares, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	shares := accesslog.NewShares(metrics.New(), clocktest.New(callerShareStartMinute))
	withShares, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Shares: shares})

	seedShareProject(t, withoutShares)
	seedShareProject(t, withShares)
	tokWithout := apitest.MintPersonalToken(t, withoutShares, "alice", "no-shares", nil)
	tokWith := apitest.MintPersonalToken(t, withShares, "alice", "with-shares", nil)

	callsOf := func(handler http.Handler, req *http.Request) int64 {
		before := len(apitest.AccessLines(t, logged))
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("%s %s = %d, want 200: %s", req.Method, req.URL.Path, resp.Code, resp.Body.String())
		}
		lines := apitest.AccessLines(t, logged)
		if len(lines) != before+1 {
			t.Fatalf("expected 1 access-log line, got %d", len(lines)-before)
		}
		return accesslogtest.Timings(t, lines[before])[1]
	}

	for _, pair := range []struct {
		handler http.Handler
		token   string
	}{
		{withoutShares, tokWithout.Token},
		{withShares, tokWith.Token},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
		req.Header.Set("Authorization", "Bearer "+pair.token)
		callsOf(pair.handler, req)
	}

	for _, row := range []struct {
		name    string
		without func() *http.Request
		with    func() *http.Request
	}{
		{
			name: "a person",
			without: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.Header.Set("X-Dispatch-User", "alice")
				return req
			},
			with: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.Header.Set("X-Dispatch-User", "alice")
				return req
			},
		},
		{
			name: "a personal token",
			without: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.Header.Set("Authorization", "Bearer "+tokWithout.Token)
				return req
			},
			with: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.Header.Set("Authorization", "Bearer "+tokWith.Token)
				return req
			},
		},
		{
			name: "the shared token",
			without: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.Header.Set("Authorization", "Bearer agent-token")
				return req
			},
			with: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.Header.Set("Authorization", "Bearer agent-token")
				return req
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			noSharesCalls := callsOf(withoutShares, row.without())
			withSharesCalls := callsOf(withShares, row.with())
			if noSharesCalls == 0 || withSharesCalls != noSharesCalls {
				t.Fatalf("%s: db_calls with Shares = %d, without Shares = %d (want equal and > 0)",
					row.name, withSharesCalls, noSharesCalls)
			}
		})
	}
}
