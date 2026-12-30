package legionagents_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logtest"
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

func sessionIDs(agents []legionagents.Agent) []string {
	ids := make([]string, len(agents))
	for i, a := range agents {
		ids[i] = a.SessionID
	}
	return ids
}

func TestAnEntryRoundTripsThroughEveryRead(t *testing.T) {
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
	got, err := r.store.Get(ctx(t), "ses-tester")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.LegionAgentEntry != want || got.ReplacedBy != nil || got.ReplacedAt != nil {
		t.Fatalf("get = %#v, want %#v with no replacement", got, want)
	}
	byRole, err := r.store.ByRoleToken(ctx(t), "legion-infra-infra-448-tester")
	if err != nil || len(byRole) != 1 || byRole[0].LegionAgentEntry != want {
		t.Fatalf("by role token = %#v, %v; want the one entry", byRole, err)
	}
	byIssue, err := r.store.ByIssue(ctx(t), "INFRA-448")
	if err != nil || len(byIssue) != 1 || byIssue[0].LegionAgentEntry != want {
		t.Fatalf("by issue = %#v, %v; want the one entry", byIssue, err)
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

func TestAKnownHarnessRoundTripsUnderItsIssueAndClaim(t *testing.T) {
	r := openRegistry(t)
	for i, harness := range []string{"omp", "claude", "codex"} {
		entry := agent("infra", "INFRA-448", "implementer", "ses-"+harness, "2026-10-26T03:15:00Z")
		entry.RoleToken += "-" + strconv.Itoa(i+2)
		entry.Harness = harness
		if _, err := r.store.Put(ctx(t), entry); err != nil {
			t.Fatalf("put %s: %v", harness, err)
		}
		entry.RecordedAt = "2026-10-26T04:00:00Z"
		byClaim, err := r.store.ByRoleToken(ctx(t), entry.RoleToken)
		if err != nil || len(byClaim) != 1 || byClaim[0].LegionAgentEntry != entry {
			t.Fatalf("claim %s holds %#v, %v; want %#v", entry.RoleToken, byClaim, err, entry)
		}
	}
	byIssue, err := r.store.ByIssue(ctx(t), "INFRA-448")
	if err != nil || len(byIssue) != 3 {
		t.Fatalf("issue holds %#v, %v; want all three sessions", byIssue, err)
	}
	got := map[string]string{}
	for _, entry := range byIssue {
		got[entry.SessionID] = entry.Harness
	}
	for _, harness := range []string{"omp", "claude", "codex"} {
		if got["ses-"+harness] != harness {
			t.Errorf("issue holds %v, want session ses-%s with harness %s", got, harness, harness)
		}
	}
}

func TestAControllerEntryIsReadByItsSessionAndItsRoleToken(t *testing.T) {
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
	if got, err := r.store.Get(ctx(t), "ses-controller"); err != nil || got.LegionAgentEntry != want {
		t.Fatalf("get = %#v, %v; want the controller's entry", got, err)
	}
	if byRole, err := r.store.ByRoleToken(ctx(t), "legion-infra-controller"); err != nil || len(byRole) != 1 || byRole[0].LegionAgentEntry != want {
		t.Fatalf("by role token = %#v, %v; want the controller's entry", byRole, err)
	}
	held := r.contents(t)
	if _, ok := held["session.ses-controller"]; !ok || len(held) != 2 {
		t.Fatalf("the bucket holds %v, want the session key and the role key alone", held)
	}
	if _, ok := held["role.legion-infra-controller.ses-controller"]; !ok {
		t.Fatalf("the bucket holds %v, want the controller under its role token", held)
	}
}

func TestABatchRoundTripsInOrder(t *testing.T) {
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
		got, err := r.store.Get(ctx(t), entries[i].SessionID)
		if err != nil || got.LegionAgentEntry != entries[i] {
			t.Fatalf("get %s = %#v, %v", entries[i].SessionID, got, err)
		}
	}
	byIssue, err := r.store.ByIssue(ctx(t), "INFRA-448")
	if err != nil {
		t.Fatalf("by issue: %v", err)
	}
	if got := sessionIDs(byIssue); !slices.Equal(got, []string{"ses-planner", "ses-impl"}) {
		t.Fatalf("by issue = %v, want the planner then the implementer", got)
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

func givesWay(answer bool, err error) legionagents.WriteOption {
	return legionagents.WithGivesWay(func(context.Context, legionagents.Entry, legionagents.Entry) (bool, error) { return answer, err })
}

func TestAnEntryThatGivesWayLeavesNoKeyOfItsOwn(t *testing.T) {
	const id = "ses-moved"
	next := agent("priv", "PRIV-7", "architect", id, "2026-10-26T03:20:00Z")
	good := agent("priv", "PRIV-8", "tester", "ses-good", "2026-10-26T03:20:00Z")
	for name, stored := range map[string]legionagents.Entry{
		"of another issue":  agent("infra", "INFRA-448", "tester", id, "2026-10-26T03:15:00Z"),
		"of the same issue": agent("infra", "PRIV-7", "tester", id, "2026-10-26T03:15:00Z"),
	} {
		for form, write := range map[string]func(*registry) (legionagents.Entry, error){
			"alone": func(r *registry) (legionagents.Entry, error) { return r.store.Put(ctx(t), next, givesWay(true, nil)) },
			"in a batch": func(r *registry) (legionagents.Entry, error) {
				entries, err := r.store.PutAll(ctx(t), []legionagents.Entry{good, next}, givesWay(true, nil))
				if err != nil {
					return legionagents.Entry{}, err
				}
				return entries[1], nil
			},
		} {
			t.Run(name+", "+form, func(t *testing.T) {
				r := openRegistry(t)
				if _, err := r.store.Put(ctx(t), stored); err != nil {
					t.Fatalf("put the entry that gives way: %v", err)
				}
				r.clock.advance(time.Hour)
				written, err := write(r)
				if err != nil {
					t.Fatalf("write over the entry that gives way: %v", err)
				}
				want := next
				want.RecordedAt = "2026-10-26T05:00:00Z"
				if written != want {
					t.Errorf("the write stored %#v, want %#v", written, want)
				}
				value, _ := json.Marshal(want)
				held := map[string]string{}
				for key, entry := range r.contents(t) {
					if strings.HasSuffix(key, "."+id) {
						held[key] = entry
					}
				}
				if all := map[string]string{"session." + id: string(value), "issue.PRIV-7." + id: string(value), "role." + next.RoleToken + "." + id: string(value)}; !mapsEqual(held, all) {
					t.Errorf("the bucket holds %v for the session, want %v", held, all)
				}
			})
		}
	}
}

func TestAnEntryThatStaysRefusesTheWriteAndKeepsEveryKey(t *testing.T) {
	r := openRegistry(t)
	const id = "ses-kept"
	if _, err := r.store.Put(ctx(t), agent("infra", "INFRA-448", "tester", id, "2026-10-26T03:15:00Z")); err != nil {
		t.Fatalf("put: %v", err)
	}
	before := r.contents(t)
	next, good := agent("priv", "PRIV-7", "architect", id, "2026-10-26T03:20:00Z"), agent("priv", "PRIV-8", "tester", "ses-good", "2026-10-26T03:20:00Z")
	unread := errors.New("the agent's record did not answer")
	for name, row := range map[string]struct {
		option legionagents.WriteOption
		failed func(error) bool
	}{
		"it does not give way": {givesWay(false, nil), func(err error) bool {
			var conflict *legionagents.ConflictError
			return errors.As(err, &conflict) && conflict.Issue == "INFRA-448"
		}},
		"nobody can tell": {givesWay(true, unread), func(err error) bool { return errors.Is(err, unread) }},
	} {
		if _, err := r.store.Put(ctx(t), next, row.option); !row.failed(err) {
			t.Errorf("%s: the write answers %v", name, err)
		}
		if _, err := r.store.PutAll(ctx(t), []legionagents.Entry{good, next}, row.option); !row.failed(err) {
			t.Errorf("%s: the batch answers %v", name, err)
		}
		if after := r.contents(t); !mapsEqual(before, after) {
			t.Errorf("%s: the refused writes changed the bucket: %v, then %v", name, before, after)
		}
	}
}

func TestAReplacementThatEndedEarlyListsTheOldEntryNowhere(t *testing.T) {
	const id = "ses-moved"
	uri := testnats.URL(t)
	stored, next := agent("infra", "INFRA-448", "tester", id, "2026-10-26T03:15:00Z"), agent("priv", "PRIV-7", "architect", id, "2026-10-26T03:20:00Z")
	ended, r := openRegistryAt(t, uri), openRegistryAt(t, uri)
	if _, err := r.store.Put(ctx(t), stored); err != nil {
		t.Fatalf("put the entry that gives way: %v", err)
	}
	ended.store.WrapBucket(func(kv natsgo.KeyValue) natsgo.KeyValue { return &failingPuts{KeyValue: kv} })
	if _, err := ended.store.Put(ctx(t), next, givesWay(true, nil)); err == nil || !strings.Contains(err.Error(), "the write ended here") {
		t.Fatalf("the write that ends = %v, want its failure", err)
	}
	r.listsUnder(t, "INFRA-448", "tester", nil)
	if _, err := r.store.Put(ctx(t), next, givesWay(true, nil)); err != nil {
		t.Fatalf("the retried write: %v", err)
	}
	if got, want := r.keys(t), []string{"issue.PRIV-7." + id, "role." + next.RoleToken + "." + id, "session." + id}; !slices.Equal(got, want) {
		t.Errorf("after the retry the bucket holds %v, want %v", got, want)
	}
}

func TestAnEntryStoredDuringAWriteIsAskedWhetherItGivesWay(t *testing.T) {
	const id = "ses-raced"
	uri := testnats.URL(t)
	r, other := openRegistryAt(t, uri), openRegistryAt(t, uri)
	claimed := agent("infra", "INFRA-448", "tester", id, "2026-10-26T03:15:00Z")
	r.store.WrapBucket(func(kv natsgo.KeyValue) natsgo.KeyValue {
		return &claimFirst{KeyValue: kv, key: "session." + id, before: func() {
			if _, err := other.store.Put(ctx(t), claimed); err != nil {
				t.Errorf("the other write: %v", err)
			}
		}}
	})
	next := agent("priv", "PRIV-7", "architect", id, "2026-10-26T03:20:00Z")
	var asked []string
	if _, err := r.store.Put(ctx(t), next, legionagents.WithGivesWay(func(_ context.Context, stored, next legionagents.Entry) (bool, error) {
		asked = append(asked, stored.Issue+" for "+next.Issue)
		return true, nil
	})); err != nil {
		t.Fatalf("write over the entry stored meanwhile: %v", err)
	}
	if !slices.Equal(asked, []string{"INFRA-448 for PRIV-7"}) {
		t.Errorf("the store asked %v, want once whether INFRA-448's entry gives way to PRIV-7's", asked)
	}
	if got, want := r.keys(t), []string{"issue.PRIV-7." + id, "role." + next.RoleToken + "." + id, "session." + id}; !slices.Equal(got, want) {
		t.Errorf("the bucket holds %v, want %v", got, want)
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
		{"a role_token of another role", func(e *legionagents.Entry) { e.RoleToken = "legion-infra-infra-448-reviewer" }, "role_token"},
		{"a numbered agent below two", func(e *legionagents.Entry) { e.RoleToken = "legion-infra-infra-448-tester-1" }, "role_token"},
		{"a numbered agent with a leading zero", func(e *legionagents.Entry) { e.RoleToken = "legion-infra-infra-448-tester-02" }, "role_token"},
		{"another role's numbered agent", func(e *legionagents.Entry) { e.RoleToken = "legion-infra-infra-448-reviewer-2" }, "role_token"},
		{"a numbered agent of another issue", func(e *legionagents.Entry) { e.RoleToken = "legion-infra-infra-449-tester-2" }, "role_token"},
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
		if _, err := r.store.Put(ctx(t), entry); err != nil {
			t.Fatalf("put the entry of %s, a numbered agent of %s: %v", tc.agent, tc.role, err)
		}
		got, err := r.store.Get(ctx(t), entry.SessionID)
		if err != nil || got.Role != tc.role || got.RoleToken != entry.RoleToken {
			t.Fatalf("get %s = %+v, %v; want role %s and its token", entry.SessionID, got, err, tc.role)
		}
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

func TestEachReadDerivesWhoReplacedASession(t *testing.T) {
	r := openRegistry(t)
	_, err := r.store.PutAll(ctx(t), []legionagents.Entry{
		agent("infra", "INFRA-448", "reviewer", "ses-new-reviewer", "2026-10-26T03:00:00Z"),
		agent("infra", "INFRA-448", "reviewer", "ses-old-reviewer", "2026-10-26T01:00:00Z"),
		agent("infra", "INFRA-448", "reviewer", "ses-mid-reviewer", "2026-10-26T02:00:00Z"),
		agent("infra", "INFRA-448", "implementer", "ses-impl", "2026-10-26T00:30:00Z"),
	})
	if err != nil {
		t.Fatalf("put all: %v", err)
	}
	byRole, err := r.store.ByRoleToken(ctx(t), "legion-infra-infra-448-reviewer")
	if err != nil {
		t.Fatalf("by role token: %v", err)
	}
	if got := sessionIDs(byRole); !slices.Equal(got, []string{"ses-new-reviewer", "ses-mid-reviewer", "ses-old-reviewer"}) {
		t.Fatalf("by role token = %v, want newest first", got)
	}
	replaced := func(a legionagents.Agent) (by, at string) {
		if (a.ReplacedBy == nil) != (a.ReplacedAt == nil) {
			t.Fatalf("%s: replaced_by %v and replaced_at %v disagree", a.SessionID, a.ReplacedBy, a.ReplacedAt)
		}
		if a.ReplacedBy == nil {
			return "", ""
		}
		return *a.ReplacedBy, *a.ReplacedAt
	}
	for _, tc := range []struct{ id, by, at string }{
		{"ses-new-reviewer", "", ""},
		{"ses-mid-reviewer", "ses-new-reviewer", "2026-10-26T03:00:00Z"},
		{"ses-old-reviewer", "ses-mid-reviewer", "2026-10-26T02:00:00Z"},
		{"ses-impl", "", ""},
	} {
		got, err := r.store.Get(ctx(t), tc.id)
		if err != nil {
			t.Fatalf("get %s: %v", tc.id, err)
		}
		if by, at := replaced(got); by != tc.by || at != tc.at {
			t.Fatalf("%s replaced by %q at %q, want %q at %q", tc.id, by, at, tc.by, tc.at)
		}
	}
	for key, value := range r.contents(t) {
		if strings.Contains(value, "replaced") {
			t.Fatalf("key %s stores a derived field: %s", key, value)
		}
	}
}

func TestListingsFilterByIssueAndRoleToken(t *testing.T) {
	r := openRegistry(t)
	_, err := r.store.PutAll(ctx(t), []legionagents.Entry{
		agent("infra", "INFRA-448", "merger", "ses-merger", "2026-10-26T05:00:00Z"),
		agent("infra", "INFRA-448", "tester", "ses-tester-1", "2026-10-26T02:00:00Z"),
		agent("infra", "INFRA-448", "tester", "ses-tester-2", "2026-10-26T03:00:00Z"),
		agent("infra", "INFRA-448", "architect", "ses-architect", "2026-10-26T01:00:00Z"),
		agent("infra", "INFRA-4480", "tester", "ses-other-issue", "2026-10-26T04:00:00Z"),
		agent("infra", "INFRA-44", "tester", "ses-shorter-issue", "2026-10-26T04:00:00Z"),
	})
	if err != nil {
		t.Fatalf("put all: %v", err)
	}
	byIssue, err := r.store.ByIssue(ctx(t), "INFRA-448")
	if err != nil {
		t.Fatalf("by issue: %v", err)
	}
	if got := sessionIDs(byIssue); !slices.Equal(got, []string{"ses-architect", "ses-tester-2", "ses-tester-1", "ses-merger"}) {
		t.Fatalf("by issue = %v, want the architect, the testers newest first, the merger", got)
	}
	byRole, err := r.store.ByRoleToken(ctx(t), "legion-infra-infra-448-tester")
	if err != nil {
		t.Fatalf("by role token: %v", err)
	}
	if got := sessionIDs(byRole); !slices.Equal(got, []string{"ses-tester-2", "ses-tester-1"}) {
		t.Fatalf("by role token = %v, want the two testers of INFRA-448", got)
	}
	other, err := r.store.ByIssue(ctx(t), "INFRA-4480")
	if err != nil || !slices.Equal(sessionIDs(other), []string{"ses-other-issue"}) {
		t.Fatalf("by issue INFRA-4480 = %v, %v", sessionIDs(other), err)
	}
}

func TestListingWarnsWhichRegistryRowItIgnored(t *testing.T) {
	var logs logtest.Buffer
	r := openRegistry(t, legionagents.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	const issue = "SAMPLE-17"
	const session = "ses-actual"
	const key = "issue.SAMPLE-17.ses-other"
	entry := agent("sample", issue, "tester", session, r.clock.Now().Format(time.RFC3339))
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.raw.Put(key, raw); err != nil {
		t.Fatal(err)
	}

	got, err := r.store.ByIssue(ctx(t), issue)
	if err != nil || len(got) != 0 {
		t.Fatalf("list returned %d entries, error %v; want the mismatched row skipped", len(got), err)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		if len(line) == 0 {
			continue
		}
		var warning struct {
			Level     string `json:"level"`
			Key       string `json:"key"`
			SessionID string `json:"session_id"`
			Issue     string `json:"issue"`
		}
		if err := json.Unmarshal([]byte(line), &warning); err != nil {
			t.Fatal("registry emitted an invalid JSON log record")
		}
		if warning.Level == "WARN" && warning.Key == key && warning.SessionID == session && warning.Issue == issue {
			return
		}
	}
	t.Fatal("no warning identified the skipped registry row by key, session ID and issue")
}

// TestARoleListPassesOverAnEntryOfAnotherIssue: whoever may read a role's agents is decided by the role
// token, so an entry stored under it that is of another issue is no agent of that role. It took over from
// none of the role's agents, and none took over from it.
func TestARoleListPassesOverAnEntryOfAnotherIssue(t *testing.T) {
	r := openRegistry(t)
	started := func(after time.Duration) string { return r.clock.Now().Add(after).Format(time.RFC3339) }
	first, last := agent("sample", "SAMPLE-17", "tester", "ses-first", started(0)), agent("sample", "SAMPLE-17", "tester", "ses-last", started(2*time.Hour))
	for _, own := range []legionagents.Entry{first, last} {
		if _, err := r.store.Put(ctx(t), own); err != nil {
			t.Fatalf("store the role's agent %s: %v", own.SessionID, err)
		}
	}
	other := agent("sample", "OTHER-3", "tester", "ses-other", started(time.Hour))
	other.RoleToken = first.RoleToken
	raw, err := json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.raw.Put("role."+first.RoleToken+"."+other.SessionID, raw); err != nil {
		t.Fatal(err)
	}
	listed, err := r.store.ByRoleToken(ctx(t), first.RoleToken)
	if err != nil || !slices.Equal(sessionIDs(listed), []string{last.SessionID, first.SessionID}) {
		t.Errorf("ByRoleToken = %v (%v), want the role's own agents alone", sessionIDs(listed), err)
	}
	if replaced, err := r.store.WithReplacement(ctx(t), first); err != nil || replaced.ReplacedBy == nil || *replaced.ReplacedBy != last.SessionID {
		t.Errorf("WithReplacement of the role's first agent = %+v (%v), want %s", replaced, err, last.SessionID)
	}
	if replaced, err := r.store.WithReplacement(ctx(t), other); err != nil || replaced.ReplacedBy != nil || replaced.SessionID != other.SessionID {
		t.Errorf("WithReplacement of the other issue's agent = %+v (%v), want it with no replacement", replaced, err)
	}
}

func TestAnEntryOfAPlanRoleIsValidAndListedAfterTheSix(t *testing.T) {
	r := openRegistry(t)
	if _, err := r.store.Put(ctx(t), agent("infra", "INFRA-448", "checker", "ses-checker", "2026-10-26T01:00:00Z")); err != nil {
		t.Fatalf("put a checker: %v", err)
	}
	byRole, err := r.store.ByRoleToken(ctx(t), "legion-infra-infra-448-checker")
	if err != nil || !slices.Equal(sessionIDs(byRole), []string{"ses-checker"}) {
		t.Fatalf("by role token legion-infra-infra-448-checker = %v, %v; want the checker", sessionIDs(byRole), err)
	}
	_, err = r.store.PutAll(ctx(t), []legionagents.Entry{
		agent("infra", "INFRA-448", "merger", "ses-merger", "2026-10-26T04:00:00Z"),
		agent("infra", "INFRA-448", "linter", "ses-linter", "2026-10-26T02:00:00Z"),
		agent("infra", "INFRA-448", "tester", "ses-tester", "2026-10-26T03:00:00Z"),
	})
	if err != nil {
		t.Fatalf("put all: %v", err)
	}
	byIssue, err := r.store.ByIssue(ctx(t), "INFRA-448")
	if err != nil {
		t.Fatalf("by issue: %v", err)
	}
	if got := sessionIDs(byIssue); !slices.Equal(got, []string{"ses-tester", "ses-merger", "ses-checker", "ses-linter"}) {
		t.Fatalf("by issue = %v, want the tester and the merger in the order of the default steps, then the checker and the linter by name", got)
	}

	project, issue := strings.Repeat("p", 64), strings.Repeat("A", 27)+"-1234"
	longest := legionclaim.RoleToken(project, issue, strings.Repeat("r", 32))
	if len(longest) != 137 {
		t.Fatalf("the longest token is %d bytes, want 137", len(longest))
	}
	if err := legionagents.ValidateRoleToken(longest); err != nil {
		t.Fatalf("the token of a 32-byte role: %v", err)
	}
	err = legionagents.ValidateRoleToken(legionclaim.RoleToken(project, issue, strings.Repeat("r", 33)))
	if !errors.Is(err, legionagents.ErrInvalid) || !strings.Contains(err.Error(), "role_token is 138 bytes, past 137") {
		t.Fatalf("the token of a 33-byte role: %v, want role_token is 138 bytes, past 137", err)
	}
}

func TestAnAbsenceIsAnsweredAsOne(t *testing.T) {
	r := openRegistry(t)
	if _, err := r.store.Put(ctx(t), agent("infra", "INFRA-448", "tester", "ses-tester", "2026-10-26T03:15:00Z")); err != nil {
		t.Fatalf("put: %v", err)
	}
	if _, err := r.store.Get(ctx(t), "ses-unknown"); !errors.Is(err, legionagents.ErrNotFound) || err.Error() != "unknown legion agent ses-unknown" {
		t.Fatalf("get an unknown session: %v, want ErrNotFound naming it", err)
	}
	if agents, err := r.store.ByIssue(ctx(t), "INFRA-1"); err != nil || len(agents) != 0 {
		t.Fatalf("by issue with none = %v, %v; want none", agents, err)
	}
	if agents, err := r.store.ByRoleToken(ctx(t), "legion-infra-infra-448-reviewer"); err != nil || len(agents) != 0 {
		t.Fatalf("by role token with none = %v, %v; want none", agents, err)
	}
}

func TestAProjectKeyIsIgnoredByEveryRead(t *testing.T) {
	r := openRegistry(t)
	if _, err := r.store.Put(ctx(t), agent("infra", "INFRA-448", "tester", "ses-tester", "2026-10-26T03:15:00Z")); err != nil {
		t.Fatalf("put: %v", err)
	}
	for _, key := range []string{"project.infra", "project.INFRA-448"} {
		if _, err := r.raw.Put(key, []byte(`{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`)); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	got, err := r.store.Get(ctx(t), "ses-tester")
	if err != nil || got.ReplacedBy != nil {
		t.Fatalf("get = %#v, %v", got, err)
	}
	if agents, err := r.store.ByIssue(ctx(t), "INFRA-448"); err != nil || !slices.Equal(sessionIDs(agents), []string{"ses-tester"}) {
		t.Fatalf("by issue = %v, %v; want the tester alone", sessionIDs(agents), err)
	}
	if agents, err := r.store.ByRoleToken(ctx(t), "legion-infra-infra-448-tester"); err != nil || !slices.Equal(sessionIDs(agents), []string{"ses-tester"}) {
		t.Fatalf("by role token = %v, %v; want the tester alone", sessionIDs(agents), err)
	}
}

func TestAReadOfAMalformedNameIsRefused(t *testing.T) {
	r := openRegistry(t)
	if _, err := r.store.Get(ctx(t), "ses.tester"); !errors.Is(err, legionagents.ErrInvalid) {
		t.Fatalf("get a session id with a dot: %v", err)
	}
	if _, err := r.store.ByIssue(ctx(t), "INFRA-448.>"); !errors.Is(err, legionagents.ErrInvalid) {
		t.Fatalf("by issue with a wildcard: %v", err)
	}
	if _, err := r.store.ByIssue(ctx(t), "infra-448"); !errors.Is(err, legionagents.ErrInvalid) {
		t.Fatalf("by a lower-case issue: %v", err)
	}
	if _, err := r.store.ByRoleToken(ctx(t), "legion-In.fra-controller"); !errors.Is(err, legionagents.ErrInvalid) {
		t.Fatalf("by a controller's token of no project token: %v", err)
	}
	if _, err := r.store.ByRoleToken(ctx(t), "legion-infra-infra-448-tester.*"); !errors.Is(err, legionagents.ErrInvalid) {
		t.Fatalf("by a token with a wildcard: %v", err)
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
	reopened := openRegistryAt(t, uri)
	got, err := reopened.store.Get(ctx(t), "ses-tester")
	if err != nil || got.LegionAgentEntry != want {
		t.Fatalf("get after the restart = %#v, %v; want %#v", got, err, want)
	}
}

func TestReopenMovesTheStoreToANewConnection(t *testing.T) {
	uri := testnats.URL(t)
	first := testnats.Connect(t, uri)
	store, err := legionagents.Open(t.Context(), first, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := store.Put(ctx(t), agent("infra", "INFRA-448", "tester", "ses-tester", "2026-10-26T03:15:00Z")); err != nil {
		t.Fatalf("put: %v", err)
	}
	first.Close()
	if _, err := store.Get(ctx(t), "ses-tester"); err == nil {
		t.Fatal("get on a closed connection answered")
	}
	second := testnats.Connect(t, uri)
	t.Cleanup(second.Close)
	if err := store.Reopen(context.Background(), second); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got, err := store.Get(ctx(t), "ses-tester"); err != nil || got.SessionID != "ses-tester" {
		t.Fatalf("get after reopen = %#v, %v", got, err)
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
		_, err := r.store.Get(ctx, "ses-cancelled")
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

func (r *registry) listsUnder(t *testing.T, issue, role string, want []string) {
	t.Helper()
	byIssue, err := r.store.ByIssue(ctx(t), issue)
	if err != nil {
		t.Fatalf("by issue %s: %v", issue, err)
	}
	byRole, err := r.store.ByRoleToken(ctx(t), legionclaim.RoleToken("infra", issue, role))
	if err != nil {
		t.Fatalf("by role token of %s %s: %v", issue, role, err)
	}
	if got := sessionIDs(byIssue); !slices.Equal(got, want) {
		t.Fatalf("%s lists %v, want %v", issue, got, want)
	}
	if got := sessionIDs(byRole); !slices.Equal(got, want) {
		t.Fatalf("the role token of %s %s lists %v, want %v", issue, role, got, want)
	}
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
	r.listsUnder(t, writes[won].Issue, "tester", []string{"ses-raced"})
	r.listsUnder(t, writes[lost].Issue, "tester", nil)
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
	r.listsUnder(t, "INFRA-448", "tester", []string{"ses-raced"})
	r.listsUnder(t, "INFRA-449", "tester", nil)
	r.listsUnder(t, "INFRA-450", "reviewer", []string{"ses-first"})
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
			r.listsUnder(t, "INFRA-449", "tester", nil)
			if got, err := r.store.Get(ctx(t), "ses-crashed"); err != nil || got.Issue != "INFRA-448" {
				t.Fatalf("get after the ended write = %#v, %v; want the session alone", got, err)
			}

			stored, err := r.store.Put(ctx(t), entry)
			if err != nil {
				t.Fatalf("the retried write: %v", err)
			}
			r.listsUnder(t, "INFRA-448", "tester", []string{"ses-crashed"})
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

func TestGetAnswersTheSessionKeyWithItsReplacementAfterAnEndedWrite(t *testing.T) {
	for name, recorded := range map[string]bool{"over an older entry": true, "with no role key yet": false} {
		t.Run(name, func(t *testing.T) {
			uri := testnats.URL(t)
			r := openRegistryAt(t, uri)
			later := agent("infra", "INFRA-448", "tester", "ses-later", "2026-10-26T04:00:00Z")
			entry := agent("infra", "INFRA-448", "tester", "ses-ended", "2026-10-26T03:15:00Z")
			first := []legionagents.Entry{later}
			if recorded {
				first = append(first, entry)
			}
			if _, err := r.store.PutAll(ctx(t), first); err != nil {
				t.Fatalf("put: %v", err)
			}
			ended := openRegistryAt(t, uri)
			ended.store.WrapBucket(func(kv natsgo.KeyValue) natsgo.KeyValue { return &failingPuts{KeyValue: kv} })
			entry.Title = "Legion tester · INFRA-448, renamed"
			if _, err := ended.store.Put(ctx(t), entry); err == nil || !strings.Contains(err.Error(), "the write ended here") {
				t.Fatalf("the write that ends = %v, want its failure", err)
			}

			got, err := r.store.Get(ctx(t), "ses-ended")
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			if got.Title != entry.Title {
				t.Fatalf("get answered title %q, want the session key's %q", got.Title, entry.Title)
			}
			if got.ReplacedBy == nil || got.ReplacedAt == nil {
				t.Fatalf("get answered no replacement, want ses-later at %s", later.StartedAt)
			}
			if *got.ReplacedBy != "ses-later" || *got.ReplacedAt != later.StartedAt {
				t.Fatalf("get answered replaced by %s at %s, want ses-later at %s", *got.ReplacedBy, *got.ReplacedAt, later.StartedAt)
			}
		})
	}
}

type stalledWatchKV struct {
	jetstream.KeyValue

	watching chan<- struct{}
}

func (k stalledWatchKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	go func() {
		for range watcher.Updates() {
		}
	}()
	k.watching <- struct{}{}
	return &stalledWatcher{KeyWatcher: watcher, updates: make(chan jetstream.KeyValueEntry)}, nil
}

type stalledWatcher struct {
	jetstream.KeyWatcher

	updates chan jetstream.KeyValueEntry
	stopped sync.Once
}

func (w *stalledWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

func (w *stalledWatcher) Stop() error {
	w.stopped.Do(func() { close(w.updates) })
	return w.KeyWatcher.Stop()
}

func TestAStalledListingFailsWithinTheReadTimeout(t *testing.T) {
	uri := testnats.URL(t)
	r := openRegistryAt(t, uri)
	if _, err := r.store.Put(testwait.Context(t), agent("infra", "INFRA-448", "tester", "ses-stalled", "2026-10-26T03:15:00Z")); err != nil {
		t.Fatalf("put: %v", err)
	}
	stalled := openRegistryAt(t, uri)
	watching := make(chan struct{}, 1)
	stalled.store.WrapWatch(func(kv jetstream.KeyValue) jetstream.KeyValue {
		return stalledWatchKV{KeyValue: kv, watching: watching}
	})
	for name, read := range map[string]func(context.Context) error{
		"Get":     func(c context.Context) error { _, err := stalled.store.Get(c, "ses-stalled"); return err },
		"ByIssue": func(c context.Context) error { _, err := stalled.store.ByIssue(c, "INFRA-448"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			c, cancel := fake.WithTimeout(context.Background(), legionagents.ReadTimeout)
			defer cancel()
			returned := make(chan error, 1)
			go func() { returned <- read(c) }()
			testwait.Until(t, name+" to start its watch of the stalled bucket", func() (bool, bool) {
				select {
				case <-watching:
					return true, true
				default:
				}
				select {
				case err := <-returned:
					t.Fatalf("%s returned (%v) before it started its watch of the stalled bucket", name, err)
				default:
				}
				return false, false
			})
			fake.Advance(legionagents.ReadTimeout)
			err := testwait.Receive(t, name+" to return once its caller's context ended", returned)
			if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, kvwatch.ErrScanTimedOut) {
				t.Fatalf("%s on a stalled watch returned %v once its caller's context ended, want that context's end (%v) and not the scan's idle bound (%v)",
					name, err, context.DeadlineExceeded, kvwatch.ErrScanTimedOut)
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
