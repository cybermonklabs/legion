package legionsession

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/legionacp"
)

const shape = `---
name: dispatch-test
description: Dispatch session protocol fixture.
model: mock/model
tools: [mcp__dispatch__fixture]
---
Use this workspace-free fixture.
`

func TestStandaloneHarnessSessionProtocol(t *testing.T) {
	hold := make(chan struct{})
	m := modeltest.New(t,
		modeltest.Rule{Contains: "cancel-this-turn", Reply: modeltest.Reply{Hold: hold, Text: "would not answer"}},
		modeltest.Rule{Contains: "takeover-request", Once: true, Reply: modeltest.Reply{Hold: hold, Text: "old driver"}},
		modeltest.Rule{Contains: "takeover-request", Reply: modeltest.Reply{Text: "replacement finished"}},
		modeltest.Rule{Contains: "first-request", Reply: modeltest.Reply{Text: "first finished"}},
	)
	t.Setenv("DATABASE_URL", "fixture-database-url-must-not-leave-dispatch")
	t.Setenv("DISPATCH_SIGNING_KEY", "fixture-signing-key-must-not-leave-dispatch")
	t.Setenv("DISPATCH_APP_PEM_B64", "fixture-app-key-must-not-leave-dispatch")
	t.Setenv("DISPATCH_SIGNIN_CLIENT_SECRET", "fixture-signin-secret-must-not-leave-dispatch")
	t.Setenv("ENVOY_TOKEN", "fixture-envoy-token-must-not-leave-dispatch")
	t.Setenv("DISPATCH_AGENT_TOKEN", "fixture-agent-token-must-not-leave-dispatch")
	h := harnessRig(t, m.URL, "")
	const initialBearer = "fixture-run-grant"
	var grants sync.Map
	server := mcp.NewServer(&mcp.Implementation{Name: "dispatch", Version: "test"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "fixture"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "fixture"}}}, nil, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true})
	mcpEndpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		if header != "Bearer "+initialBearer && header != "Bearer fixture-a" && header != "Bearer fixture-b" {
			http.Error(w, "wrong run grant", http.StatusUnauthorized)
			return
		}
		grants.Store(header, true)
		handler.ServeHTTP(w, r)
	}))
	defer mcpEndpoint.Close()
	client, err := New(Settings{URL: "tcp://" + h.addr, TokenFile: h.caller, MCPURL: mcpEndpoint.URL})
	if err != nil {
		t.Fatal(err)
	}
	start := func(key, attempt uuid.UUID, bearer string) (uuid.UUID, error) {
		return client.Start(h.ctx, StartRequest{Run: key, Name: "dispatch-test", Definition: shape, Bearer: bearer, CreationAttempt: attempt})
	}
	firstKey, secondKey := uuid.New(), uuid.New()
	sid, err := start(firstKey, uuid.New(), initialBearer)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := start(firstKey, uuid.New(), "other-retry-header"); err != nil || again != sid {
		t.Fatalf("a retry created another session or was refused: %s, %v", again, err)
	}
	type started struct {
		id  uuid.UUID
		err error
	}
	attempts := map[string]uuid.UUID{"fixture-a": uuid.New(), "fixture-b": uuid.New()}
	ready, began, answers := make(chan struct{}), make(chan struct{}, len(attempts)), make(chan started, len(attempts))
	for grant, attempt := range attempts {
		go func() {
			began <- struct{}{}
			<-ready
			id, err := start(secondKey, attempt, grant)
			answers <- started{id, err}
		}()
	}
	for range attempts {
		<-began
	}
	close(ready)
	a, b := <-answers, <-answers
	if a.err != nil || b.err != nil || a.id != b.id {
		t.Fatalf("concurrent Start returned different sessions: %+v / %+v", a, b)
	}
	other := a.id
	if sid == other {
		t.Fatal("two runs shared a session")
	}
	var persisted string
	if err := h.db.QueryRow(h.ctx, `select servers->0->'headers'->>'Authorization'
		from session_mcp_servers where session=$1`, other).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	winner, ok := attempts[strings.TrimPrefix(persisted, "Bearer ")]
	if !ok {
		t.Fatal("concurrent Start did not commit either proposed bearer")
	}
	if got := h.assertOwnerLookup(secondKey, other); got == nil || *got != winner {
		t.Fatal("the concurrent winning header and creation attempt came from different starters")
	}
	var sessions int
	if err := h.db.QueryRow(h.ctx, "select count(*) from sessions").Scan(&sessions); err != nil || sessions != 2 {
		t.Fatalf("expected two stored sessions, got %d: %v", sessions, err)
	}
	if err := os.WriteFile(h.caller, []byte("wrong-caller-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := client.Submit(h.ctx, sid, Input{DeliveryID: "wrong-caller", Text: "refuse invalid token"}); err == nil {
		t.Fatal("a new connection reused an old token after the caller file changed")
	}
	if err := os.WriteFile(h.caller, []byte("dispatch-fixture-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if state := h.state(client, sid); state.Owner != "service:dispatch" || state.Key != "run:"+firstKey.String() || state.Workspace != nil {
		t.Fatalf("incorrect owner, run key, or workspace: %+v", state)
	}
	quiet := Input{DeliveryID: "quiet:1", Text: "quiet information"}
	q, dup, err := client.Submit(h.ctx, sid, quiet)
	if err != nil || dup || q <= 0 {
		t.Fatalf("quiet receipt %d/%t: %v", q, dup, err)
	}
	if again, dup, err := client.Submit(h.ctx, sid, quiet); err != nil || !dup || again != q {
		t.Fatalf("repeat receipt %d/%t, want %d/true: %v", again, dup, q, err)
	}
	if state := h.state(client, sid); state.OpenTurn != 0 || len(state.PendingInputs) != 0 {
		t.Fatalf("a quiet input armed a turn: %+v", state)
	}
	p := Input{DeliveryID: "define:first", Text: "first-request", Wake: true}
	for range 2 {
		if reason, err := client.Prompt(h.ctx, sid, p); err != nil || reason != "end_turn" {
			t.Fatalf("first/retried prompt: %q %v", reason, err)
		}
	}
	firstEnd := followedEnd(t, client, h.ctx, sid, q, func(*legionacp.TurnEnded) bool { return true })
	if firstEnd.Code != "done" || firstEnd.Turn != 1 || len(firstEnd.InputSeqs) != 1 || firstEnd.InputSeqs[0] <= q {
		t.Fatalf("replay did not identify first prompt: %+v", firstEnd)
	}
	if _, ok := grants.Load("Bearer " + initialBearer); !ok {
		t.Fatal("harness did not reach the Dispatch MCP server with the original run grant")
	}
	var leaked bool
	if err := h.db.QueryRow(h.ctx, `select exists (select from events where session_id=$1 and (body::text like '%must-not-leave-dispatch%' or body::text like '%fixture-run-grant%'))`, sid).Scan(&leaked); err != nil || leaked {
		t.Fatalf("event transcript held a credential: %t, %v", leaked, err)
	}

	p = Input{DeliveryID: "define:takeover", Text: "takeover-request", Wake: true}
	results := make(chan error, 2)
	send := func() {
		go func() {
			reason, err := client.Prompt(h.ctx, sid, p)
			if err == nil && reason != "end_turn" {
				err = fmt.Errorf("unexpected takeover response %q", reason)
			}
			results <- err
		}()
	}
	send()
	h.wait("old driver reached the held call", func() bool { return containsModelRequest(m, "takeover-request") })
	old := h.state(client, sid)
	if old.LeaseOwner != "c4-first" || old.OpenTurn != 2 {
		t.Fatalf("no live lease or turn to take over: %+v", old)
	}
	var build string
	if err := h.db.QueryRow(h.ctx, "select lease_build from sessions where id=$1", sid).Scan(&build); err != nil || build == "" {
		t.Fatalf("the running driver did not record its build: %q, %v", build, err)
	}
	live := make(chan error, 1)
	replayed := make(chan struct{})
	liveEnd := make(chan legionacp.TurnEnded, 1)
	go func() {
		var once sync.Once
		seen := false
		live <- client.Follow(h.ctx, sid, q, func(u Update) error {
			if u.TurnEnded == nil {
				return nil
			}
			if u.TurnEnded.Seq == firstEnd.Seq {
				once.Do(func() { close(replayed) })
			} else if u.TurnEnded.Turn == 2 {
				if seen {
					return errors.New("live follower received the second completion twice")
				}
				seen = true
				liveEnd <- *u.TurnEnded
			}
			return nil
		})
	}()
	select {
	case <-replayed:
	case err := <-live:
		t.Fatalf("live follower exited before takeover: %v", err)
	case <-h.ctx.Done():
		t.Fatal("follower did not replay the first end during the second turn")
	}
	h.stopFirst()
	h.driver("c4-replacement")
	send()
	for range 2 {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-h.ctx.Done():
			t.Fatal("the prompts did not finish under the replacement driver")
		}
	}
	// A replay of the first successful turn must not satisfy the second prompt.
	end := followedEnd(t, client, h.ctx, sid, q, func(end *legionacp.TurnEnded) bool { return end.Turn == 2 })
	again := followedEnd(t, client, h.ctx, sid, firstEnd.Seq, func(*legionacp.TurnEnded) bool { return true })
	if end.Seq != again.Seq || end.Seq <= firstEnd.Seq || end.Code != "done" || len(end.InputSeqs) != 1 {
		t.Fatalf("reconnect repeated or lost a completion: first=%+v reconnect=%+v replay=%+v", firstEnd, again, end)
	}
	select {
	case live := <-liveEnd:
		if live.Seq != end.Seq || !slices.Equal(live.InputSeqs, end.InputSeqs) {
			t.Fatalf("live completion and replay disagree: %+v vs %+v", live, end)
		}
	case err := <-live:
		t.Fatalf("live follower exited before the second completion: %v", err)
	case <-h.ctx.Done():
		t.Fatal("live follower missed the end after takeover")
	}
	var turns, inputs int
	var epoch int64
	if err := h.db.QueryRow(h.ctx, `select count(*) filter (where kind='turn_started'), count(*) filter (where kind='input' and body->>'delivery_id'='define:takeover'), max(epoch) from events where session_id=$1`, sid).Scan(&turns, &inputs, &epoch); err != nil || turns != 2 || inputs != 1 || epoch <= old.LeaseEpoch {
		t.Fatalf("takeover must keep two turns total and one retried input: turns=%d inputs=%d epoch=%d, old=%d, err=%v", turns, inputs, epoch, old.LeaseEpoch, err)
	}
	t.Logf("takeover: turn %d at seq %d, driver epoch %d -> %d, %d committed copy of retried input", end.Turn, end.Seq, old.LeaseEpoch, epoch, inputs)

	cancelled := make(chan error, 1)
	go func() {
		reason, err := client.Prompt(h.ctx, other, Input{DeliveryID: "cancel:prompt", Text: "cancel-this-turn", Wake: true})
		if err == nil && reason != "cancelled" {
			err = fmt.Errorf("cancelled prompt returned %q", reason)
		}
		cancelled <- err
	}()
	h.wait("model is running before cancel", func() bool { return containsModelRequest(m, "cancel-this-turn") })
	if _, ok := grants.Load(persisted); !ok {
		t.Fatal("the replacement driver did not use the bearer from the winning concurrent Start")
	}
	for grant := range attempts {
		if header := "Bearer " + grant; header != persisted {
			if _, used := grants.Load(header); used {
				t.Fatal("the losing starter's bearer reached MCP")
			}
		}
	}
	if err := client.Cancel(h.ctx, other); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-cancelled:
		if err != nil {
			t.Fatal(err)
		}
	case <-h.ctx.Done():
		t.Fatal("turn cancellation was not applied")
	}
	if s := h.state(client, other); s.OpenTurn != 0 || s.State != "open" {
		t.Fatalf("Cancel must end only the turn: %+v", s)
	}

	const why = "injected session-specific failure"
	// Plant a set-aside row and its commit notice. This tests the real gateway's
	// state projection, not how many driver faults are needed to reach quarantine.
	if _, err := h.db.Exec(h.ctx, `with planted as (
		update sessions set quarantined=true, quarantined_at=clock_timestamp(), fault_reason=$2,
			fault_count=3, fault_head=head_seq, fault_epoch=lease_epoch,
			fault_builds=jsonb_build_object($3::text, jsonb_build_object('count',3,'reason',$2::text)),
			lease_owner=null, lease_build=null, lease_expires_at=clock_timestamp()
		where id=$1 returning id
	) select pg_notify('agentsession', json_build_object('session',id,'state_changed',true)::text) from planted`, sid, why, build); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-live:
		assertQuarantine(t, err, why)
	case <-h.ctx.Done():
		t.Fatal("live follower missed quarantine")
	}
	if got := h.state(client, sid).QuarantineReason; got != why {
		t.Fatalf("the planted quarantine was not durable: %q", got)
	}
	assertQuarantine(t, client.Follow(h.ctx, sid, end.Seq, func(Update) error { return nil }), why)
	_, err = client.Prompt(h.ctx, sid, Input{DeliveryID: "after-quarantine", Text: "refuse this"})
	assertQuarantine(t, err, why)
	queued := Input{DeliveryID: "after-quarantine", Text: "queue this", Wake: true}
	seq, dup, err := client.Submit(h.ctx, sid, queued)
	assertQuarantine(t, err, why)
	if seq <= end.Seq || dup {
		t.Fatalf("missing queued receipt: %d/%t", seq, dup)
	}
	if again, dup, err := client.Submit(h.ctx, sid, queued); again != seq || !dup || !errors.Is(err, ErrQuarantined) {
		t.Fatalf("queued retry receipt: %d/%t %v", again, dup, err)
	}
}

const standaloneBudgetConfig = `harness:
  budgets:
    - key_prefix: "tree:"
      daily_usd: 50
  model_prices:
    model: {input: 1, output: 1}
`

func TestStandaloneHarnessBudgetAuthorization(t *testing.T) {
	m := modeltest.New(t)
	h := harnessRig(t, m.URL, standaloneBudgetConfig)
	open := func(file string) *ACPClient {
		t.Helper()
		client, err := New(Settings{URL: "tcp://" + h.addr, TokenFile: file})
		if err != nil {
			t.Fatal(err)
		}
		return client
	}
	dispatch, other := open(h.caller), open(h.otherCaller)
	req := StartRequest{Run: uuid.New(), Definition: shape, BudgetKey: "tree:test"}
	id, err := dispatch.Start(h.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	var key string
	if err := h.db.QueryRow(h.ctx, "select budget_key from sessions where id=$1", id).Scan(&key); err != nil || key != req.BudgetKey {
		t.Fatalf("Dispatch's session did not keep its permitted budget: %q, %v", key, err)
	}
	req.Run = uuid.New()
	if _, err := other.Start(h.ctx, req); err == nil {
		t.Fatal("an unauthorized actor selected a configured budget")
	} else {
		var refusal *Refusal
		if !errors.As(err, &refusal) || refusal.Code != legionacp.ErrForbidden {
			t.Fatalf("unauthorized budget selection returned %v, want forbidden", err)
		}
	}
	req.BudgetKey = ""
	if id, err := other.Start(h.ctx, req); err != nil || h.state(other, id).Owner != "service:other" {
		t.Fatalf("other actor without budget selection was refused: %v", err)
	}
}

func assertQuarantine(t *testing.T, err error, reason string) {
	t.Helper()
	if !errors.Is(err, ErrQuarantined) || !strings.Contains(err.Error(), reason) {
		t.Fatalf("want quarantine with %q, got %v", reason, err)
	}
}

func followedEnd(t *testing.T, c Client, ctx context.Context, sid uuid.UUID, seq int64, matches func(*legionacp.TurnEnded) bool) legionacp.TurnEnded {
	t.Helper()
	stop := errors.New("saw the intended turn end")
	var end legionacp.TurnEnded
	err := c.Follow(ctx, sid, seq, func(u Update) error {
		if u.Seq != 0 && u.Seq <= seq {
			return fmt.Errorf("applied cursor %d repeated as %d", seq, u.Seq)
		}
		if u.TurnEnded == nil || !matches(u.TurnEnded) {
			return nil
		}
		end = *u.TurnEnded
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatalf("follow from %d: %v", seq, err)
	}
	return end
}

func containsModelRequest(m *modeltest.Model, marker string) bool {
	return slices.ContainsFunc(m.Requests(), func(r modeltest.Request) bool { return strings.Contains(r.Text, marker) })
}

type standalone struct {
	t                                      *testing.T
	ctx                                    context.Context
	binary, dir, addr, dsn, caller, models string
	otherCaller, configFile                string
	db                                     *pgx.Conn
	stopFirst                              func()
}

func harnessRig(t *testing.T, modelURL, config string) *standalone {
	h := newHarnessRig(t, modelURL, config)
	h.spawn("gateway", "--listen", h.addr, "--caller", "service:dispatch="+h.caller,
		"--caller", "service:other="+h.otherCaller, "--agents-dir", h.dir, "--models-file", h.models)
	h.waitGateway()
	h.stopFirst = h.driver("c4-first")
	return h
}

func newHarnessRig(t *testing.T, modelURL, config string) *standalone {
	t.Helper()
	bin, dsn := os.Getenv("LEGION_HARNESS_BIN"), os.Getenv("LEGION_TEST_PG_DSN")
	if bin == "" || dsn == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("Bazel requires LEGION_HARNESS_BIN and LEGION_TEST_PG_DSN")
		}
		t.Skip("set LEGION_HARNESS_BIN and LEGION_TEST_PG_DSN for the standalone harness proof")
	}
	if !filepath.IsAbs(bin) {
		bin = filepath.Join(os.Getenv("TEST_SRCDIR"), bin)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 34*time.Second)
	t.Cleanup(cancel)
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || !net.ParseIP(cfg.Host).IsLoopback() || len(cfg.Fallbacks) != 0 {
		t.Fatal("standalone proof requires a single loopback PostgreSQL endpoint")
	}
	admin, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal("cannot connect to the private PostgreSQL server")
	}
	name := pgx.Identifier{"c4_" + strings.ReplaceAll(uuid.NewString(), "-", "")}
	if _, err := admin.Exec(ctx, "create database "+name.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := admin.Exec(cleanup, "drop database "+name.Sanitize()); err != nil {
			t.Error(err)
		}
		_ = admin.Close(cleanup)
	})
	cfg.Database = name[0]
	db, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	h := &standalone{t: t, ctx: ctx, binary: bin, dir: t.TempDir(), db: db}
	h.dsn = h.file("db", fmt.Sprintf("host=%s port=%d dbname=%s user=%s password=%s sslmode=disable",
		cfg.Host, cfg.Port, cfg.Database, pgKeyword(cfg.User), pgKeyword(cfg.Password)))
	h.caller = h.file("caller", "dispatch-fixture-token\n")
	h.otherCaller = h.file("other-caller", "other-fixture-token\n")
	if config != "" {
		h.configFile = h.file("harness.yaml", config)
	}
	modelToken := h.file("model-token", "model-fixture-token\n")
	h.models = h.file("models", fmt.Sprintf(`providers:
  mock:
    api: anthropic-messages
    base_url: %s
    token_file: %s
    account: fixture
    api_version: "2023-06-01"
    models:
      model: {}
roles:
  default: [mock/model]
`, modelURL, modelToken))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h.addr = ln.Addr().String()
	_ = ln.Close()
	migrate := h.command("migrate")
	if out, err := migrate.CombinedOutput(); err != nil {
		t.Fatalf("harness migrate: %v\n%s", err, out)
	}
	return h
}

func (h *standalone) waitGateway() {
	t, ctx := h.t, h.ctx
	h.wait("gateway accepting its token", func() bool {
		probe, err := New(Settings{URL: "tcp://" + h.addr, TokenFile: h.caller})
		if err != nil {
			t.Fatal(err)
		}
		p, err := probe.connect(ctx, ignoreNotification)
		if err == nil {
			p.close()
		}
		return err == nil
	})
}

func pgKeyword(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

func (h *standalone) file(name, value string) string {
	h.t.Helper()
	p := filepath.Join(h.dir, name)
	if err := os.WriteFile(p, []byte(value), 0600); err != nil {
		h.t.Fatal(err)
	}
	return p
}

func (h *standalone) command(role string, args ...string) *exec.Cmd {
	flags := []string{role, "--postgres-dsn-file", h.dsn}
	if h.configFile != "" && role != "migrate" {
		flags = append(flags, "--config", h.configFile)
	}
	cmd := exec.CommandContext(h.ctx, h.binary, append(flags, args...)...)
	cmd.Dir = h.dir
	cmd.Env = []string{"HOME=" + h.dir, "PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8"}
	return cmd
}

func (h *standalone) spawn(role string, args ...string) func() {
	h.t.Helper()
	cmd := h.command(role, args...)
	log, err := os.CreateTemp(h.dir, role+"-log-")
	if err != nil {
		h.t.Fatal(err)
	}
	cmd.Stderr, cmd.Stdout = log, log
	if err := cmd.Start(); err != nil {
		_ = log.Close()
		h.t.Fatal(err)
	}
	environ, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", cmd.Process.Pid))
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = log.Close()
		h.t.Fatal(err)
	}
	for _, name := range []string{"DATABASE_URL", "DISPATCH_SIGNING_KEY", "DISPATCH_APP_PEM_B64", "DISPATCH_SIGNIN_CLIENT_SECRET", "ENVOY_TOKEN", "DISPATCH_AGENT_TOKEN"} {
		if slices.ContainsFunc(strings.Split(string(environ), "\x00"), func(v string) bool { return strings.HasPrefix(v, name+"=") }) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			_ = log.Close()
			h.t.Fatalf("harness inherited %s", name)
		}
	}
	_ = log.Close()
	var once sync.Once
	stop := func() { once.Do(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }) }
	h.t.Cleanup(func() {
		stop()
		if h.t.Failed() {
			data, _ := os.ReadFile(log.Name())
			h.t.Logf("%s log:\n%s", role, data)
		}
	})
	return stop
}

func (h *standalone) driver(owner string) func() {
	return h.spawn("driver", "--owner", owner, "--lease", "2s", "--renew", "350ms", "--stop", "1s", "--models-file", h.models, "--agents-dir", h.dir)
}

func (h *standalone) wait(label string, ready func() bool) {
	h.t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for !ready() {
		select {
		case <-tick.C:
		case <-h.ctx.Done():
			h.t.Fatalf("did not see %s: %v", label, h.ctx.Err())
		}
	}
}

func (h *standalone) state(c *ACPClient, sid uuid.UUID) legionacp.StateResult {
	h.t.Helper()
	state, err := request[legionacp.StateResult](h.ctx, c, legionacp.MethodState, legionacp.SessionParams{SessionID: sid.String()})
	if err != nil {
		h.t.Fatal(err)
	}
	return state
}

func (h *standalone) assertOwnerLookup(run, want uuid.UUID) *uuid.UUID {
	h.t.Helper()
	if _, err := h.db.Exec(h.ctx, "set role agentsession_reader"); err != nil {
		h.t.Fatal(err)
	}
	defer func() {
		if _, err := h.db.Exec(h.ctx, "reset role"); err != nil {
			h.t.Error(err)
		}
	}()
	var got uuid.UUID
	var attempt *uuid.UUID
	if err := h.db.QueryRow(h.ctx, `select id, creation_attempt from sessions where parent_id is null
		and owner='service:dispatch' and create_key=$1 and workspace is null`, "run:"+run.String()).Scan(&got, &attempt); err != nil || got != want {
		h.t.Fatalf("owner-scoped lookup returned %s, want %s: %v", got, want, err)
	}
	_, err := h.db.Exec(h.ctx, "select servers from session_mcp_servers where session=$1", want)
	var refusal interface{ SQLState() string }
	if !errors.As(err, &refusal) || refusal.SQLState() != "42501" {
		h.t.Fatalf("the reader could read MCP headers or returned the wrong refusal: %v", err)
	}
	return attempt
}
