package legionagents_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testwait.Run(m)) }

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type registry struct {
	store *legionagents.Store
	raw   natsgo.KeyValue
	clock *clock
}

func openRegistry(t *testing.T, options ...legionagents.Option) *registry {
	t.Helper()
	return openRegistryAt(t, testnats.URL(t), options...)
}

func openRegistryAt(t *testing.T, uri string, options ...legionagents.Option) *registry {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	c := &clock{now: time.Date(2026, 10, 26, 4, 0, 0, 0, time.UTC)}
	defaults := []legionagents.Option{legionagents.WithReplicas(1), legionagents.WithClock(c.Now)}
	store, err := legionagents.Open(t.Context(), conn, append(defaults, options...)...)
	if err != nil {
		t.Fatalf("open the registry: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	raw, err := js.KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	return &registry{store: store, raw: raw, clock: c}
}

func (r *registry) contents(t *testing.T) map[string]string {
	t.Helper()
	keys, err := r.raw.Keys()
	if errors.Is(err, natsgo.ErrNoKeysFound) {
		return map[string]string{}
	}
	if err != nil {
		t.Fatalf("list the bucket's keys: %v", err)
	}
	held := map[string]string{}
	for _, key := range keys {
		entry, err := r.raw.Get(key)
		if err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		held[key] = string(entry.Value())
	}
	return held
}

func agent(project, issue, role, id, started string) legionagents.Entry {
	return legionagents.Entry{
		SessionID:     id,
		LegionProject: project,
		Issue:         issue,
		Role:          role,
		RoleToken:     "legion-" + project + "-" + strings.ToLower(issue) + "-" + role,
		Title:         "Legion " + role + " · " + issue,
		Harness:       "omp",
		StartedAt:     started,
	}
}

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return c
}

func TestAnEntryIsStoredUnderItsThreeKeys(t *testing.T) {
	r := openRegistry(t)
	want := agent("infra", "INFRA-448", "tester", "ses-tester", "2026-10-26T03:15:00Z")
	want.RecordedAt = "1999-01-01T00:00:00Z"
	stored, err := r.store.Put(ctx(t), want)
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	want.RecordedAt = "2026-10-26T04:00:00Z"
	if stored != want {
		t.Fatalf("stored = %#v, want %#v", stored, want)
	}
	held := r.contents(t)
	value, _ := json.Marshal(want)
	for _, key := range []string{"session.ses-tester", "issue.INFRA-448.ses-tester", "role.legion-infra-infra-448-tester.ses-tester"} {
		if held[key] != string(value) {
			t.Fatalf("key %s holds %q, want %q", key, held[key], value)
		}
	}
	if len(held) != 3 {
		t.Fatalf("the bucket holds %v, want the three keys", held)
	}
}

func TestAnEntryOfEachKnownHarnessIsStored(t *testing.T) {
	r := openRegistry(t)
	for i, harness := range []string{"omp", "claude", "codex"} {
		entry := agent("infra", "INFRA-448", "implementer", "ses-"+harness, "2026-10-26T03:15:00Z")
		entry.RoleToken += "-" + strconv.Itoa(i+2)
		entry.Harness = harness
		if _, err := r.store.Put(ctx(t), entry); err != nil {
			t.Fatalf("put %s: %v", harness, err)
		}
		entry.RecordedAt = "2026-10-26T04:00:00Z"
		value, _ := json.Marshal(entry)
		held := r.contents(t)
		for _, key := range []string{"role." + entry.RoleToken + "." + entry.SessionID, "issue.INFRA-448." + entry.SessionID} {
			if held[key] != string(value) {
				t.Errorf("key %s holds %q, want %q", key, held[key], value)
			}
		}
	}
}

func TestAControllerEntryIsStoredUnderItsSessionAndItsRoleToken(t *testing.T) {
	r := openRegistry(t)
	want := legionagents.Entry{
		SessionID: "ses-controller", LegionProject: "infra", Role: "controller", RoleToken: "legion-infra-controller",
		Title: "Legion controller", Harness: "omp", StartedAt: "2026-10-26T03:15:00Z",
	}
	stored, err := r.store.Put(ctx(t), want)
	if err != nil {
		t.Fatalf("put the controller: %v", err)
	}
	want.RecordedAt = "2026-10-26T04:00:00Z"
	if stored != want {
		t.Fatalf("stored = %#v, want %#v", stored, want)
	}
	value, _ := json.Marshal(want)
	held := r.contents(t)
	if len(held) != 2 || held["session.ses-controller"] != string(value) || held["role.legion-infra-controller.ses-controller"] != string(value) {
		t.Fatalf("the bucket holds %v, want the controller's entry under its session key and its role key alone", held)
	}
}

func TestABatchIsStoredInOrder(t *testing.T) {
	r := openRegistry(t)
	entries := []legionagents.Entry{
		agent("infra", "INFRA-448", "planner", "ses-planner", "2026-10-26T01:00:00Z"),
		agent("infra", "INFRA-448", "implementer", "ses-impl", "2026-10-26T02:00:00Z"),
		agent("infra", "INFRA-449", "tester", "ses-other", "2026-10-26T03:00:00Z"),
	}
	stored, err := r.store.PutAll(ctx(t), entries)
	if err != nil || len(stored) != 3 {
		t.Fatalf("put all = %v, %v; want 3 stored", stored, err)
	}
	for i := range entries {
		entries[i].RecordedAt = "2026-10-26T04:00:00Z"
		if stored[i] != entries[i] {
			t.Fatalf("stored[%d] = %#v, want %#v", i, stored[i], entries[i])
		}
		value, _ := json.Marshal(entries[i])
		if held := r.contents(t)["session."+entries[i].SessionID]; held != string(value) {
			t.Fatalf("the key of %s holds %q, want %q", entries[i].SessionID, held, value)
		}
	}
}

func TestARewriteKeepsRecordedAtAndRewritesEveryKey(t *testing.T) {
	r := openRegistry(t)
	first := agent("infra", "INFRA-448", "tester", "ses-tester", "2026-10-26T03:15:00Z")
	if _, err := r.store.Put(ctx(t), first); err != nil {
		t.Fatalf("first put: %v", err)
	}
	before := r.contents(t)
	r.clock.advance(time.Hour)
	if stored, err := r.store.Put(ctx(t), first); err != nil || stored.RecordedAt != "2026-10-26T04:00:00Z" {
		t.Fatalf("identical rewrite = %#v, %v; want the first recorded_at", stored, err)
	}
	if after := r.contents(t); !mapsEqual(before, after) {
		t.Fatalf("an identical rewrite changed the bucket: %v, then %v", before, after)
	}
	next := first
	next.Title, next.Harness, next.StartedAt = "Legion tester · INFRA-448 (resumed)", "claude", "2026-10-26T03:20:00Z"
	stored, err := r.store.Put(ctx(t), next)
	if err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	next.RecordedAt = "2026-10-26T04:00:00Z"
	if stored != next {
		t.Fatalf("rewrite stored %#v, want %#v", stored, next)
	}
	value, _ := json.Marshal(next)
	for key, held := range r.contents(t) {
		if held != string(value) {
			t.Fatalf("after the rewrite %s holds %s, want %s", key, held, value)
		}
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestARePutMovingASessionIsRefusedAndWritesNothing(t *testing.T) {
	r := openRegistry(t)
	if _, err := r.store.Put(ctx(t), agent("infra", "INFRA-448", "tester", "ses-tester", "2026-10-26T03:15:00Z")); err != nil {
		t.Fatalf("put: %v", err)
	}
	before := r.contents(t)
	for name, moved := range map[string]legionagents.Entry{
		"another issue":          agent("infra", "INFRA-449", "tester", "ses-tester", "2026-10-26T03:15:00Z"),
		"another role":           agent("infra", "INFRA-448", "reviewer", "ses-tester", "2026-10-26T03:15:00Z"),
		"another Legion project": agent("sjawharlegion", "INFRA-448", "tester", "ses-tester", "2026-10-26T03:15:00Z"),
	} {
		_, err := r.store.Put(ctx(t), moved)
		var conflict *legionagents.ConflictError
		if !errors.As(err, &conflict) {
			t.Fatalf("%s: err = %v, want a conflict", name, err)
		}
		if got := err.Error(); got != "legion agent ses-tester is recorded for INFRA-448 tester" {
			t.Fatalf("%s: err = %q", name, got)
		}
		if after := r.contents(t); !mapsEqual(before, after) {
			t.Fatalf("%s: the refused write changed the bucket: %v, then %v", name, before, after)
		}
	}
}

func TestEveryInvalidEntryIsRefusedByBothWrites(t *testing.T) {
	r := openRegistry(t)
	valid := func() legionagents.Entry {
		return agent("infra", "INFRA-448", "tester", "ses-tester", "2026-10-26T03:15:00Z")
	}
	for _, tc := range []struct {
		name  string
		edit  func(*legionagents.Entry)
		names string
	}{
		{"no session id", func(e *legionagents.Entry) { e.SessionID = "" }, "session_id"},
		{"a session id holding a dot", func(e *legionagents.Entry) { e.SessionID = "ses.tester" }, "session_id"},
		{"a session id outside the key alphabet", func(e *legionagents.Entry) { e.SessionID = "ses:tester" }, "session_id"},
		{"a session id holding a slash", func(e *legionagents.Entry) { e.SessionID = "ses/tester" }, "session_id"},
		{"a session id too long", func(e *legionagents.Entry) { e.SessionID = strings.Repeat("s", 129) }, "session_id"},
		{"the controller's role on an issue", func(e *legionagents.Entry) {
			e.Role, e.RoleToken = "controller", "legion-infra-infra-448-controller"
		}, "issue"},
		{"the controller's role with its own token, on an issue", func(e *legionagents.Entry) {
			e.Role, e.RoleToken = "controller", "legion-infra-controller"
		}, "issue"},
		{"the controller's role with another project's token", func(e *legionagents.Entry) {
			e.Issue, e.Role, e.RoleToken = "", "controller", "legion-sjawharlegion-controller"
		}, "role_token"},
		{"no issue for a role of an issue", func(e *legionagents.Entry) { e.Issue = "" }, "issue"},
		{"a role outside the grammar", func(e *legionagents.Entry) {
			e.Role, e.RoleToken = "Checker", "legion-infra-infra-448-Checker"
		}, "role"},
		{"a legion_project that is not a project token", func(e *legionagents.Entry) {
			e.LegionProject, e.RoleToken = "Sjawhar/Legion", "legion-Sjawhar/Legion-infra-448-tester"
		}, "legion_project"},
		{"no legion_project", func(e *legionagents.Entry) { e.LegionProject = "" }, "legion_project"},
		{"a role_token of another Legion project", func(e *legionagents.Entry) {
			e.RoleToken = "legion-sjawharlegion-infra-448-tester"
		}, "role_token"},
		{"a role_token built from the Dispatch project", func(e *legionagents.Entry) {
			e.LegionProject = "sjawharlegion"
		}, "role_token"},
		{"a role_token of another issue", func(e *legionagents.Entry) { e.RoleToken = "legion-infra-infra-449-tester" }, "role_token"},
		{"a role_token whose agent is no name of the grammar", func(e *legionagents.Entry) { e.RoleToken = "legion-infra-infra-448-Tester" }, "role_token"},
		{"the controller's token for a role of an issue", func(e *legionagents.Entry) { e.RoleToken = "legion-infra-controller" }, "role_token"},
		{"a numbered agent of another issue", func(e *legionagents.Entry) { e.RoleToken = "legion-infra-infra-449-tester-2" }, "role_token"},
		{"a place of another issue", func(e *legionagents.Entry) { e.RoleToken = "legion-infra-infra-449-place-1" }, "role_token"},
		{"a place of another Legion project", func(e *legionagents.Entry) { e.RoleToken = "legion-sjawharlegion-infra-448-place-1" }, "role_token"},
		{"a lower-case issue", func(e *legionagents.Entry) { e.Issue = "infra-448" }, "issue"},
		{"an issue that is not a key", func(e *legionagents.Entry) { e.Issue = "INFRA" }, "issue"},
		{"an unknown harness", func(e *legionagents.Entry) { e.Harness = "unknown-backend" }, "harness"},
		{"a started_at with an offset", func(e *legionagents.Entry) { e.StartedAt = "2026-10-26T05:15:00+02:00" }, "started_at"},
		{"a started_at that is not RFC 3339", func(e *legionagents.Entry) { e.StartedAt = "2026-10-26 03:15:00" }, "started_at"},
		{"a title too long", func(e *legionagents.Entry) { e.Title = strings.Repeat("t", 1025) }, "title"},
	} {
		entry := valid()
		tc.edit(&entry)
		_, err := r.store.Put(ctx(t), entry)
		if !errors.Is(err, legionagents.ErrInvalid) || !strings.Contains(err.Error(), tc.names) {
			t.Fatalf("%s: put err = %v, want an invalid entry naming %s", tc.name, err, tc.names)
		}
		_, err = r.store.PutAll(ctx(t), []legionagents.Entry{valid(), entry})
		var batch *legionagents.BatchError
		var partial *legionagents.PartialWriteError
		if !errors.As(err, &batch) || batch.Index != 1 || !errors.Is(err, legionagents.ErrInvalid) || errors.As(err, &partial) {
			t.Fatalf("%s: put all = %v; want entries[1] refused as invalid, nothing written", tc.name, err)
		}
		if held := r.contents(t); len(held) != 0 {
			t.Fatalf("%s: a refused write left %v", tc.name, held)
		}
	}
}

func TestANumberedAgentsEntryIsTakenUnderItsRole(t *testing.T) {
	r := openRegistry(t)
	long := "checker" + strings.Repeat("x", 25)
	fits := "checker" + strings.Repeat("y", 23)
	for _, tc := range []struct{ role, agent string }{
		{"tester", "tester-2"},
		{"tester", "tester-12"},
		{fits, fits + "-2"},
		{long, long[:30] + "-2"},
	} {
		entry := agent("infra", "INFRA-448", tc.role, "ses-"+tc.agent, "2026-10-26T03:15:00Z")
		entry.RoleToken = "legion-infra-infra-448-" + tc.agent
		if got, err := r.store.Put(ctx(t), entry); err != nil || got.Role != tc.role || got.RoleToken != entry.RoleToken {
			t.Fatalf("put the entry of %s, a numbered agent of %s = %+v, %v; want role %s and its token", tc.agent, tc.role, got, err, tc.role)
		}
	}
}

func TestAnAgentInAPlaceOrUnderAPlanNameIsTakenUnderItsRole(t *testing.T) {
	r := openRegistry(t)
	slotted := func(project, issue, role, slot, id, started string) legionagents.Entry {
		entry := agent("infra", "INFRA-448", role, id, started)
		entry.RoleToken = legionclaim.RoleToken(project, issue, slot)
		return entry
	}
	taken := []legionagents.Entry{
		slotted("infra", "INFRA-448", "retro", "place-1", "ses-retro", "2026-10-26T01:00:00Z"),
		slotted("infra", "INFRA-448", "planner", "task-7f569b224f5a3668621f69bf", "ses-planner", "2026-10-26T02:00:00Z"),
		slotted("infra", "INFRA-448", "implementer", "alice", "ses-alice", "2026-10-26T03:00:00Z"),
	}
	refused := []legionagents.Entry{
		slotted("infra", "INFRA-449", "retro", "place-1", "ses-other-issue", "2026-10-26T04:00:00Z"),
		slotted("sjawharlegion", "INFRA-448", "retro", "place-1", "ses-other-project", "2026-10-26T04:00:00Z"),
	}
	for _, entry := range taken {
		if err := legionagents.Validate(entry); err != nil {
			t.Fatalf("validate %s, role %s under %s: %v; want it valid", entry.SessionID, entry.Role, entry.RoleToken, err)
		}
	}
	for _, entry := range refused {
		if err := legionagents.Validate(entry); !errors.Is(err, legionagents.ErrInvalid) || !strings.Contains(err.Error(), "role_token") {
			t.Fatalf("validate %s under %s = %v; want it invalid, naming role_token", entry.SessionID, entry.RoleToken, err)
		}
		if _, err := r.store.Put(ctx(t), entry); !errors.Is(err, legionagents.ErrInvalid) {
			t.Fatalf("put %s under %s = %v; want it refused as invalid", entry.SessionID, entry.RoleToken, err)
		}
	}
	if _, err := r.store.PutAll(ctx(t), taken[:2]); err != nil {
		t.Fatalf("put all of an agent in a place and a task's agent: %v", err)
	}
	if _, err := r.store.Put(ctx(t), taken[2]); err != nil {
		t.Fatalf("put a plan agent: %v", err)
	}
	held := r.contents(t)
	for _, entry := range taken {
		for _, key := range []string{"session." + entry.SessionID, "issue." + entry.Issue + "." + entry.SessionID, "role." + entry.RoleToken + "." + entry.SessionID} {
			var got legionagents.Entry
			if err := json.Unmarshal([]byte(held[key]), &got); err != nil || got.Role != entry.Role || got.RoleToken != entry.RoleToken || got.Issue != entry.Issue {
				t.Fatalf("key %s holds %q, %v; want role %s under %s", key, held[key], err, entry.Role, entry.RoleToken)
			}
		}
	}
	if want := 3 * len(taken); len(held) != want {
		t.Fatalf("the bucket holds %v, want the %d keys of the entries it took", held, want)
	}
}

func TestABatchMemberMovingASessionRefusesTheWholeBatch(t *testing.T) {
	r := openRegistry(t)
	if _, err := r.store.Put(ctx(t), agent("infra", "INFRA-448", "tester", "ses-tester", "2026-10-26T03:15:00Z")); err != nil {
		t.Fatalf("put: %v", err)
	}
	before := r.contents(t)
	for name, batch := range map[string][]legionagents.Entry{
		"a recorded session": {
			agent("infra", "INFRA-448", "reviewer", "ses-reviewer", "2026-10-26T03:30:00Z"),
			agent("infra", "INFRA-449", "tester", "ses-tester", "2026-10-26T03:15:00Z"),
		},
		"a session earlier in the batch": {
			agent("infra", "INFRA-450", "planner", "ses-new", "2026-10-26T03:30:00Z"),
			agent("infra", "INFRA-450", "implementer", "ses-new", "2026-10-26T03:30:00Z"),
		},
	} {
		_, err := r.store.PutAll(ctx(t), batch)
		var refused *legionagents.BatchError
		var conflict *legionagents.ConflictError
		var partial *legionagents.PartialWriteError
		if !errors.As(err, &refused) || refused.Index != 1 || !errors.As(err, &conflict) || errors.As(err, &partial) {
			t.Fatalf("%s: put all = %v; want entries[1] refused as a conflict, nothing written", name, err)
		}
		if after := r.contents(t); !mapsEqual(before, after) {
			t.Fatalf("%s: the refused batch changed the bucket: %v, then %v", name, before, after)
		}
	}
}

func TestABatchPastTheBoundIsRefusedWhole(t *testing.T) {
	r := openRegistry(t)
	batch := make([]legionagents.Entry, legionagents.MaxBatch+1)
	for i := range batch {
		batch[i] = agent("infra", "INFRA-448", "tester", "ses-"+strconv.Itoa(i), "2026-10-26T03:15:00Z")
	}
	if _, err := r.store.PutAll(ctx(t), batch); !errors.Is(err, legionagents.ErrTooMany) {
		t.Fatalf("put all = %v; want ErrTooMany with nothing written", err)
	}
	if held := r.contents(t); len(held) != 0 {
		t.Fatalf("the refused batch left %v", held)
	}
}

func TestAnEntryOfAPlanRoleIsValid(t *testing.T) {
	r := openRegistry(t)
	if _, err := r.store.Put(ctx(t), agent("infra", "INFRA-448", "checker", "ses-checker", "2026-10-26T01:00:00Z")); err != nil {
		t.Fatalf("put a checker: %v", err)
	}
}

func TestEntriesSurviveANATSRestart(t *testing.T) {
	server, uri := testnats.Start(t)
	r := openRegistryAt(t, uri)
	want, err := r.store.Put(ctx(t), agent("infra", "INFRA-448", "tester", "ses-tester", "2026-10-26T03:15:00Z"))
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	server.Stop(t)
	server.Start(t)
	value, _ := json.Marshal(want)
	if held := openRegistryAt(t, uri).contents(t); held["session.ses-tester"] != string(value) {
		t.Fatalf("after the restart the bucket holds %v, want the session's entry %s", held, value)
	}
}

func TestReopenMovesTheStoreToANewConnection(t *testing.T) {
	uri := testnats.URL(t)
	first := testnats.Connect(t, uri)
	store, err := legionagents.Open(t.Context(), first, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	entry := agent("infra", "INFRA-448", "tester", "ses-tester", "2026-10-26T03:15:00Z")
	first.Close()
	if _, err := store.Put(ctx(t), entry); err == nil {
		t.Fatal("a put on a closed connection was taken")
	}
	second := testnats.Connect(t, uri)
	t.Cleanup(second.Close)
	if err := store.Reopen(context.Background(), second); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got, err := store.Put(ctx(t), entry); err != nil || got.SessionID != "ses-tester" {
		t.Fatalf("put after reopen = %#v, %v", got, err)
	}
}

type heldReads struct {
	natsgo.KeyValue
	key     string
	mu      sync.Mutex
	pending int
	arrived chan<- struct{}
	release chan struct{}
}

func (h *heldReads) Get(key string) (natsgo.KeyValueEntry, error) {
	entry, err := h.KeyValue.Get(key)
	_ = h.hold(context.Background(), key)
	return entry, err
}

func (h *heldReads) Watching(kv jetstream.KeyValue) jetstream.KeyValue {
	return heldWatchReads{KeyValue: kv, gate: h}
}

type heldWatchReads struct {
	jetstream.KeyValue
	gate *heldReads
}

func (h heldWatchReads) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	entry, err := h.KeyValue.Get(ctx, key)
	if waitErr := h.gate.hold(ctx, key); waitErr != nil {
		return nil, waitErr
	}
	return entry, err
}

func (h *heldReads) hold(ctx context.Context, key string) error {
	if key != h.key {
		return nil
	}
	h.mu.Lock()
	if h.pending == 0 {
		h.mu.Unlock()
		return nil
	}
	h.pending--
	if h.pending == 0 {
		close(h.release)
	}
	h.mu.Unlock()
	if h.arrived != nil {
		h.arrived <- struct{}{}
	}
	select {
	case <-h.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestRegistryReadStopsWhenItsCallerCancels(t *testing.T) {
	r := openRegistry(t)
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	r.store.WrapBucket(func(kv natsgo.KeyValue) natsgo.KeyValue {
		return &heldReads{KeyValue: kv, key: "session.ses-cancelled", pending: 2, arrived: arrived, release: release}
	})
	ctx, cancel := context.WithCancel(ctx(t))
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		_, err := r.store.Put(ctx, agent("infra", "INFRA-448", "tester", "ses-cancelled", "2026-10-26T03:15:00Z"))
		answered <- err
	}()
	testwait.Receive(t, "the registry read to reach the bucket", arrived)
	cancel()
	if err := testwait.Receive(t, "the held registry read to answer cancellation", answered); !errors.Is(err, context.Canceled) {
		t.Fatalf("registry read returned %v, want context cancellation", err)
	}
}

func (r *registry) keys(t *testing.T) []string {
	t.Helper()
	held := r.contents(t)
	keys := make([]string, 0, len(held))
	for key := range held {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func TestConcurrentWritesOfOneSessionRecordItOnce(t *testing.T) {
	r := openRegistry(t)
	r.store.WrapBucket(func(kv natsgo.KeyValue) natsgo.KeyValue {
		return &heldReads{KeyValue: kv, key: "session.ses-raced", pending: 2, release: make(chan struct{})}
	})
	writes := []legionagents.Entry{
		agent("infra", "INFRA-448", "tester", "ses-raced", "2026-10-26T03:15:00Z"),
		agent("infra", "INFRA-449", "tester", "ses-raced", "2026-10-26T03:15:00Z"),
	}
	c := ctx(t)
	errs := make([]error, len(writes))
	var wg sync.WaitGroup
	for i, entry := range writes {
		wg.Go(func() { _, errs[i] = r.store.Put(c, entry) })
	}
	wg.Wait()
	won, lost := 0, 1
	if errs[0] != nil {
		won, lost = 1, 0
	}
	var conflict *legionagents.ConflictError
	if errs[won] != nil || !errors.As(errs[lost], &conflict) || conflict.Issue != writes[won].Issue {
		t.Fatalf("the two writes = %v, %v; want one stored and the other refused naming the stored one's issue", errs[0], errs[1])
	}
	want := []string{"issue." + writes[won].Issue + ".ses-raced", "role." + writes[won].RoleToken + ".ses-raced", "session.ses-raced"}
	if got := r.keys(t); !slices.Equal(got, want) {
		t.Fatalf("the bucket holds %v, want the winner's keys %v", got, want)
	}
}

type claimFirst struct {
	natsgo.KeyValue
	key    string
	before func()
	once   sync.Once
}

func (c *claimFirst) Create(key string, value []byte) (uint64, error) {
	if key == c.key {
		c.once.Do(c.before)
	}
	return c.KeyValue.Create(key, value)
}

func (c *claimFirst) Watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return claimFirstJS{KeyValue: inner, claim: c}
}

type claimFirstJS struct {
	jetstream.KeyValue
	claim *claimFirst
}

func (c claimFirstJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	if key == c.claim.key {
		c.claim.once.Do(c.claim.before)
	}
	return c.KeyValue.Create(ctx, key, value, opts...)
}

func TestABatchLosingASessionMidWriteNamesWhatItWrote(t *testing.T) {
	uri := testnats.URL(t)
	r := openRegistryAt(t, uri)
	other := openRegistryAt(t, uri)
	claimed := agent("infra", "INFRA-448", "tester", "ses-raced", "2026-10-26T03:15:00Z")
	r.store.WrapBucket(func(kv natsgo.KeyValue) natsgo.KeyValue {
		return &claimFirst{KeyValue: kv, key: "session.ses-raced", before: func() {
			if _, err := other.store.Put(ctx(t), claimed); err != nil {
				t.Errorf("the other write: %v", err)
			}
		}}
	})
	_, err := r.store.PutAll(ctx(t), []legionagents.Entry{
		agent("infra", "INFRA-450", "reviewer", "ses-first", "2026-10-26T03:00:00Z"),
		agent("infra", "INFRA-449", "tester", "ses-raced", "2026-10-26T03:15:00Z"),
	})
	var partial *legionagents.PartialWriteError
	var batch *legionagents.BatchError
	var conflict *legionagents.ConflictError
	if !errors.As(err, &partial) || partial.Written != 1 || partial.Total != 2 || !errors.As(err, &batch) || batch.Index != 1 || !errors.As(err, &conflict) {
		t.Fatalf("put all = %v; want entries[1] refused as a conflict after 1 of 2 written", err)
	}
	if got := err.Error(); got != "wrote 1 of 2 legion agents, then entries[1]: legion agent ses-raced is recorded for INFRA-448 tester" {
		t.Fatalf("err = %q", got)
	}
	want := []string{
		"issue.INFRA-448.ses-raced", "issue.INFRA-450.ses-first", "role.legion-infra-infra-448-tester.ses-raced",
		"role.legion-infra-infra-450-reviewer.ses-first", "session.ses-first", "session.ses-raced",
	}
	if got := r.keys(t); !slices.Equal(got, want) {
		t.Fatalf("the bucket holds %v, want the other write's keys and those of the batch's first entry %v", got, want)
	}
}

type failingPuts struct {
	natsgo.KeyValue
	mu   sync.Mutex
	left int
}

func (f *failingPuts) Put(key string, value []byte) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.left == 0 {
		return 0, errors.New("the write ended here")
	}
	f.left--
	return f.KeyValue.Put(key, value)
}

func (f *failingPuts) Watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return failingPutsJS{KeyValue: inner, puts: f}
}

type failingPutsJS struct {
	jetstream.KeyValue
	puts *failingPuts
}

func (f failingPutsJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	f.puts.mu.Lock()
	defer f.puts.mu.Unlock()
	if f.puts.left == 0 {
		return 0, errors.New("the write ended here")
	}
	f.puts.left--
	return f.KeyValue.Put(ctx, key, value)
}

func TestAWriteEndingAfterItsClaimIsCompletedByItsRetry(t *testing.T) {
	for name, tc := range map[string]struct {
		puts int
		left []string
	}{
		"after the claim":    {0, []string{"session.ses-crashed"}},
		"after the role key": {1, []string{"role.legion-infra-infra-448-tester.ses-crashed", "session.ses-crashed"}},
	} {
		t.Run(name, func(t *testing.T) {
			uri := testnats.URL(t)
			crashed := openRegistryAt(t, uri)
			crashed.store.WrapBucket(func(kv natsgo.KeyValue) natsgo.KeyValue { return &failingPuts{KeyValue: kv, left: tc.puts} })
			entry := agent("infra", "INFRA-448", "tester", "ses-crashed", "2026-10-26T03:15:00Z")
			if _, err := crashed.store.Put(ctx(t), entry); err == nil || !strings.Contains(err.Error(), "the write ended here") {
				t.Fatalf("the write that ends = %v, want its failure", err)
			}
			r := openRegistryAt(t, uri)
			if got := r.keys(t); !slices.Equal(got, tc.left) {
				t.Fatalf("the ended write left %v, want %v", got, tc.left)
			}
			before := r.contents(t)
			_, err := r.store.Put(ctx(t), agent("infra", "INFRA-449", "tester", "ses-crashed", "2026-10-26T03:15:00Z"))
			var conflict *legionagents.ConflictError
			if !errors.As(err, &conflict) || conflict.Issue != "INFRA-448" {
				t.Fatalf("a move after the ended write = %v, want a conflict naming INFRA-448", err)
			}
			if after := r.contents(t); !mapsEqual(before, after) {
				t.Fatalf("the refused move changed the bucket: %v, then %v", before, after)
			}
			stored, err := r.store.Put(ctx(t), entry)
			if err != nil {
				t.Fatalf("the retried write: %v", err)
			}
			value, _ := json.Marshal(stored)
			held := r.contents(t)
			if len(held) != 3 {
				t.Fatalf("after the retry the bucket holds %v, want the session's three keys", held)
			}
			for key, got := range held {
				if got != string(value) {
					t.Fatalf("after the retry %s holds %s, want %s", key, got, value)
				}
			}
		})
	}
}

type inspectedAgentWrites struct {
	jetstream.KeyValue
	key     string
	inspect func(context.Context)
}

func (w inspectedAgentWrites) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	if key == w.key {
		w.inspect(ctx)
	}
	return w.KeyValue.Create(ctx, key, value, opts...)
}

func (w inspectedAgentWrites) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if key == w.key {
		w.inspect(ctx)
	}
	return w.KeyValue.Update(ctx, key, value, last)
}

func (w inspectedAgentWrites) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	if key == w.key {
		w.inspect(ctx)
	}
	return w.KeyValue.Put(ctx, key, value)
}

func TestEveryAgentWriteKeepsItsCallersContextAndPerCallBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, key string
		rewrite   bool
	}{
		{name: "create", key: "session.ses-context"},
		{name: "update", key: "session.ses-context", rewrite: true},
		{name: "role index", key: "role.legion-acme-acme-448-tester.ses-context"},
		{name: "issue index", key: "issue.ACME-448.ses-context"},
		{name: "project", key: "project.acme", rewrite: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := openRegistry(t)
			entry := agent("acme", "ACME-448", "tester", "ses-context", "2026-10-26T03:15:00Z")
			project := legionagents.Project{Answering: true, UpdatedAt: "2026-10-26T03:15:00Z"}
			if row.rewrite {
				if row.name == "project" {
					if _, err := r.store.PutProject(ctx(t), "acme", project); err != nil {
						t.Fatalf("seed the project: %v", err)
					}
					project.Answering = false
				} else if _, err := r.store.Put(ctx(t), entry); err != nil {
					t.Fatalf("seed the entry: %v", err)
				}
				entry.Title = "the rewritten entry"
			}
			before, beforeErr := r.raw.Get(row.key)
			if beforeErr != nil && !errors.Is(beforeErr, natsgo.ErrKeyNotFound) {
				t.Fatalf("read %s before its write: %v", row.key, beforeErr)
			}
			caller, cancel := context.WithCancel(context.Background())
			defer cancel()
			inspected := 0
			r.store.WrapWatch(func(kv jetstream.KeyValue) jetstream.KeyValue {
				return inspectedAgentWrites{KeyValue: kv, key: row.key, inspect: func(given context.Context) {
					inspected++
					if deadline, ok := given.Deadline(); !ok || deadline.After(time.Now().Add(legionagents.ReadTimeout)) {
						t.Errorf("write deadline = %v (present %t), want the store's per-call ReadTimeout or sooner", deadline, ok)
					}
					cancel()
					if !errors.Is(given.Err(), context.Canceled) {
						t.Errorf("write context after its caller canceled = %v, want context.Canceled", given.Err())
					}
				}}
			})
			var err error
			if row.name == "project" {
				_, err = r.store.PutProject(caller, "acme", project)
			} else {
				_, err = r.store.Put(caller, entry)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("write canceled before its send = %v, want context.Canceled", err)
			}
			if inspected != 1 {
				t.Fatalf("inspected %d writes of %s, want one", inspected, row.key)
			}
			after, afterErr := r.raw.Get(row.key)
			if errors.Is(beforeErr, natsgo.ErrKeyNotFound) {
				if !errors.Is(afterErr, natsgo.ErrKeyNotFound) {
					t.Fatalf("read %s after the canceled write = %v, %v; want it still absent", row.key, after, afterErr)
				}
			} else if afterErr != nil || after.Revision() != before.Revision() || string(after.Value()) != string(before.Value()) {
				t.Fatalf("read %s after the canceled write = %v, %v; want its previous revision %d and value", row.key, after, afterErr, before.Revision())
			}
		})
	}
}
