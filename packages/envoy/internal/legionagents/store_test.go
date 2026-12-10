package legionagents_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// registry is one test's store over its own NATS account, on a bus client's connection
// (bustest.HeldClient), with the bucket's raw handle beside it so a test can say what the bucket
// holds. clock is the store's (legionagents.WithClock), a fake the test moves: to tell a first
// write's recorded_at from a rewrite's, and past a call's ReadTimeout, which no call of the store
// meets while the test leaves it standing. scanClock is the clock a listing's scan idle bound runs
// on (legionagents.WithScanClock), a fake of its own: a test moves the caller's clock or the scan's,
// never both, so a listing ends on the one the test moved.
type registry struct {
	store     *legionagents.Store
	raw       natsgo.KeyValue
	clock     *clocktest.Fake
	scanClock *clocktest.Fake
	client    *bus.Client
}

func openRegistry(t *testing.T) *registry {
	t.Helper()
	return openRegistryAt(t, testnats.URL(t))
}

func openRegistryAt(t *testing.T, uri string) *registry {
	t.Helper()
	client := bustest.HeldClient(t, uri)
	conn := client.Conn
	c := clocktest.New(time.Date(2026, 10, 26, 4, 0, 0, 0, time.UTC))
	scan := clocktest.New(time.Date(2026, 10, 26, 4, 0, 0, 0, time.UTC))
	store, err := legionagents.Open(t.Context(), conn, legionagents.WithReplicas(1), legionagents.WithClock(c), legionagents.WithScanClock(scan))
	if err != nil {
		t.Fatalf("open the registry: %v", err)
	}
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	raw, err := js.KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	return &registry{store: store, raw: raw, clock: c, scanClock: scan, client: client}
}

// contents is every key the bucket holds and its value.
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

// agent is a valid entry of the session id on issue's role, under the Legion project token
// project, started at started.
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

// One entry written is read back whole by each read: by its session, its role token and its issue,
// carrying the recorded_at the store stamped at the write and no replacement.
func TestAnEntryRoundTripsThroughEveryRead(t *testing.T) {
	r := openRegistry(t)
	want := agent("infra", "INFRA-448", "tester", "ses-tester", "2026-10-26T03:15:00Z")
	want.RecordedAt = "1999-01-01T00:00:00Z" // a writer's recorded_at is not the store's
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

// Writing the same session again rewrites all three keys with the new title, harness and start,
// and keeps the recorded_at of its first write.
func TestARewriteKeepsRecordedAtAndRewritesEveryKey(t *testing.T) {
	r := openRegistry(t)
	first := agent("infra", "INFRA-448", "tester", "ses-tester", "2026-10-26T03:15:00Z")
	if _, err := r.store.Put(ctx(t), first); err != nil {
		t.Fatalf("first put: %v", err)
	}
	before := r.contents(t)
	r.clock.Advance(time.Hour)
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

// A session belongs to one issue and role for good: a write naming another Legion project, issue
// or role for a recorded session is refused, naming what it is recorded for, and writes nothing.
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

// Each entry the registry does not store is refused as invalid, by either write, and nothing is
// written.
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
		{"the controller's role", func(e *legionagents.Entry) {
			e.Role, e.RoleToken = "controller", "legion-infra-infra-448-controller"
		}, "role"},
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
		// The Dispatch project is INFRA and the Legion project token here is sjawharlegion: a token
		// built from the Dispatch project's segment is not the daemon's.
		{"a role_token built from the Dispatch project", func(e *legionagents.Entry) {
			e.LegionProject = "sjawharlegion"
		}, "role_token"},
		{"a role_token of another issue", func(e *legionagents.Entry) { e.RoleToken = "legion-infra-infra-449-tester" }, "role_token"},
		{"a role_token of another role", func(e *legionagents.Entry) { e.RoleToken = "legion-infra-infra-448-reviewer" }, "role_token"},
		{"a lower-case issue", func(e *legionagents.Entry) { e.Issue = "infra-448" }, "issue"},
		{"an issue that is not a key", func(e *legionagents.Entry) { e.Issue = "INFRA" }, "issue"},
		{"a harness outside the two", func(e *legionagents.Entry) { e.Harness = "codex" }, "harness"},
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

// A batch member that would move a recorded session refuses the batch before its first write, and
// so does one that moves a session an earlier member of the same batch records.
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

// Within one role token the session that started next replaced the one before it, at its own
// start; the newest has no replacement. The derivation is made at each read, never stored.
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

// Each listing reads only its own issue's or role token's keys, and an issue lists its agents by
// role in the order of the default steps, then newest first.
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

// A role the deployment defines in its settings is stored as the six are: its entry is valid and
// read back by its role token, and an issue lists its agents after the six, by role name. A token
// is bounded by the longest role the grammar takes, 32 bytes, not by the longest of the six.
func TestAnEntryOfADeploymentRoleIsValidAndListedAfterTheSix(t *testing.T) {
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

// A read of a session, issue or role token the registry holds nothing for is a real absence: the
// session is ErrNotFound, and a listing answers no agents.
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

// The project.<legion_project> key is the daemon's own record (INFRA-204), and no read reaches it,
// whatever it holds.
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

// A read naming a session id, issue or role token the registry could never hold is refused as
// invalid before anything is sent.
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
	if _, err := r.store.ByRoleToken(ctx(t), "legion-infra-controller"); !errors.Is(err, legionagents.ErrInvalid) {
		t.Fatalf("by the controller's token: %v", err)
	}
	if _, err := r.store.ByRoleToken(ctx(t), "legion-infra-infra-448-tester.*"); !errors.Is(err, legionagents.ErrInvalid) {
		t.Fatalf("by a token with a wildcard: %v", err)
	}
}

// The bucket is file-backed: what a store wrote is there for the store a restarted server's next
// connection opens.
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

// Reopen moves the store to a new connection, as the listener's reconnect hook does when the bus
// replaces a closed one.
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

// heldReads holds the first pending reads of key until the row releases them (release), so that
// many writes of one session all read it before any of them claims it. Each read hands the row
// what it answered as it arrives (arrived), so the row sees every read absent before it releases
// them. A read whose context ends first answers that end: nothing but the row's release lets a
// held read go on.
type heldReads struct {
	jetstream.KeyValue
	key     string
	mu      sync.Mutex
	pending int
	arrived chan error
	release chan struct{}
}

func (h *heldReads) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	entry, err := h.KeyValue.Get(ctx, key)
	if key != h.key {
		return entry, err
	}
	h.mu.Lock()
	if h.pending == 0 {
		h.mu.Unlock()
		return entry, err
	}
	h.pending--
	h.arrived <- err
	h.mu.Unlock()
	select {
	case <-h.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return entry, err
}

// keys is the bucket's keys, sorted.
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

// listsUnder requires the session lists of issue and of its role token to be want.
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

// Two writes moving one session to different issues, both reading it before either claims it,
// record it once: one is stored, the other is refused naming the winner's issue, and only the
// winner's issue and role token list the session. The row starts the second write only once the
// first's read of the session key has answered absent, and releases both reads only once the
// second has answered absent too (heldReads), so neither write claims before both have read.
//
// The subtest is the barrier's own control, on a bucket that holds nothing: a read that arrives
// and is held is not let go by any passage of time before the second read arrives, however late
// that second read is, so the row cannot pass by reading one write after the other. The negative
// controls are a barrier that lets a held read go after five seconds, which fails the subtest, and
// a claim that writes whatever the key holds, which fails the row after the barrier.
func TestConcurrentWritesOfOneSessionRecordItOnce(t *testing.T) {
	t.Run("a delayed second reader cannot release the first", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			gate := &heldReads{KeyValue: absentRegistryRead{}, key: "k", pending: 2, arrived: make(chan error, 2), release: make(chan struct{})}
			c, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			first := make(chan error, 1)
			go func() { _, err := gate.Get(c, "k"); first <- err }()
			testwait.Receive(t, "the first read to arrive at the barrier", gate.arrived)
			testwait.Idle(t, 6*time.Second, "past the five seconds after which a barrier with a timed escape would let a held read go without the second")
			select {
			case err := <-first:
				t.Fatalf("the first read went on before the second arrived at the barrier: %v", err)
			default:
			}
			second := make(chan error, 1)
			go func() { _, err := gate.Get(c, "k"); second <- err }()
			testwait.Receive(t, "the delayed second read to arrive at the barrier", gate.arrived)
			close(gate.release)
			for _, answer := range []<-chan error{first, second} {
				if err := testwait.Receive(t, "a read the barrier released", answer); !errors.Is(err, jetstream.ErrKeyNotFound) {
					t.Fatalf("a read the barrier released = %v, want %v", err, jetstream.ErrKeyNotFound)
				}
			}
		})
	})
	r := openRegistry(t)
	var held *heldReads
	r.store.WrapBucket(func(kv jetstream.KeyValue) jetstream.KeyValue {
		held = &heldReads{KeyValue: kv, key: "session.ses-raced", pending: 2, arrived: make(chan error, 2), release: make(chan struct{})}
		return held
	})
	writes := []legionagents.Entry{
		agent("infra", "INFRA-448", "tester", "ses-raced", "2026-10-26T03:15:00Z"),
		agent("infra", "INFRA-449", "tester", "ses-raced", "2026-10-26T03:15:00Z"),
	}
	c, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	errs := make([]error, len(writes))
	done := make(chan int, len(writes))
	for i, entry := range writes {
		go func() { _, errs[i] = r.store.Put(c, entry); done <- i }()
		if err := testwait.Receive(t, "the read of write "+strconv.Itoa(i)+" to arrive at the barrier", held.arrived); !errors.Is(err, jetstream.ErrKeyNotFound) {
			t.Fatalf("a first read at the concurrent-write barrier = %v, want absent", err)
		}
	}
	select {
	case i := <-done:
		t.Fatalf("write %d answered before the barrier released both reads: %v", i, errs[i])
	default:
	}
	close(held.release)
	for range writes {
		testwait.Receive(t, "the two writes to answer once the barrier released them", done)
	}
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

// absentRegistryRead is a bucket that holds no key: the barrier subtest's, which needs no server.
type absentRegistryRead struct{ jetstream.KeyValue }

func (absentRegistryRead) Get(context.Context, string) (jetstream.KeyValueEntry, error) {
	return nil, jetstream.ErrKeyNotFound
}

// claimFirst runs before the first claim of key through the jetstream handle it wraps: another
// writer's claim of the same session lands between a batch's read and its write.
type claimFirst struct {
	jetstream.KeyValue
	key    string
	before func()
	once   sync.Once
}

func (c *claimFirst) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if key == c.key && revision == 0 {
		c.once.Do(c.before)
	}
	return c.KeyValue.Update(ctx, key, value, revision)
}

// A batch whose session another write claims after the batch read it is refused at that entry as a
// conflict once the entries before it are written: a *PartialWriteError naming how many, and the
// claimed session is listed under the other write's issue alone.
func TestABatchLosingASessionMidWriteNamesWhatItWrote(t *testing.T) {
	uri := testnats.URL(t)
	r := openRegistryAt(t, uri)
	other := openRegistryAt(t, uri)
	claimed := agent("infra", "INFRA-448", "tester", "ses-raced", "2026-10-26T03:15:00Z")
	r.store.WrapBucket(func(kv jetstream.KeyValue) jetstream.KeyValue {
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

// failingPuts fails every index key write through the jetstream handle it wraps after the first
// left, as a write that ends partway.
type failingPuts struct {
	jetstream.KeyValue
	mu   sync.Mutex
	left int
}

func (f *failingPuts) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.left == 0 {
		return 0, errors.New("the write ended here")
	}
	f.left--
	return f.KeyValue.Put(ctx, key, value)
}

// A write that ends after its claim leaves the session key, and no issue key, so it orphans no
// index key: a later write moving the session to another issue is refused and changes nothing, and
// the same write sent again completes the session's listings.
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
			crashed.store.WrapBucket(func(kv jetstream.KeyValue) jetstream.KeyValue { return &failingPuts{KeyValue: kv, left: tc.puts} })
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

// A write that ends after its claim leaves the role key holding the session's older entry, or none
// yet: Get answers the session key's entry all the same, replaced by the role token's later session.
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
			ended.store.WrapBucket(func(kv jetstream.KeyValue) jetstream.KeyValue { return &failingPuts{KeyValue: kv} })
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

// stalledWatchKV hands out a watch over the real bucket that delivers nothing at all: no key and
// no end-of-existing-keys marker, as a bucket whose consumer has stopped answering (the store
// package's earlyEndKV stalls a scan the same way). Only the read's own bounds end a listing
// through it. Its stop closes what it handed out, so the drain the scan leaves behind ends with
// it. It sends on watching once the bucket's own watch is subscribed, as it hands the scan the
// stalled one, so a test knows the read has come past the consumer's create: from there the scan
// waits only on the stalled watch, its idle bound and the read's context.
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

// A listing whose watch stops delivering ends with its caller, not its scan's idle bound: the scan's
// idle bound runs on openRegistryAt's scan clock, which nothing moves, so a read that ignored its
// caller's context would fail at the shared give-up.
func TestAStalledListingFailsWithinTheReadTimeout(t *testing.T) {
	uri := testnats.URL(t)
	r := openRegistryAt(t, uri)
	if _, err := r.store.Put(testwait.Context(t), agent("infra", "INFRA-448", "tester", "ses-stalled", "2026-10-26T03:15:00Z")); err != nil {
		t.Fatalf("put: %v", err)
	}
	stalled := openRegistryAt(t, uri)
	// Each subtest's read starts one watch, whose send the subtest takes before the next subtest's
	// read begins, so one slot lets the read go on without waiting for the test to take it.
	watching := make(chan struct{}, 1)
	stalled.store.WrapBucket(func(kv jetstream.KeyValue) jetstream.KeyValue {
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

// heldReplies makes each get and write the store makes through the jetstream handle it wraps and
// holds the call's answer back, as a server or a link that answers late does: for held on clk, the
// store's clock, when held is above 0, and until the call's context ends when it is 0. A call whose
// context ends while its answer is held answers that context's error, as nats.go's does. A
// listing's watch is not held.
type heldReplies struct {
	jetstream.KeyValue
	clk  *clocktest.Fake
	held time.Duration
}

// hold holds one call's answer back, and answers ctx's error when ctx ends first.
func (h heldReplies) hold(ctx context.Context) error {
	if h.held == 0 {
		<-ctx.Done()
		return ctx.Err()
	}
	return h.clk.Sleep(ctx, h.held)
}

func (h heldReplies) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	entry, err := h.KeyValue.Get(ctx, key)
	if held := h.hold(ctx); held != nil {
		return nil, held
	}
	return entry, err
}

func (h heldReplies) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	revision, err := h.KeyValue.Update(ctx, key, value, last)
	if held := h.hold(ctx); held != nil {
		return 0, held
	}
	return revision, err
}

func (h heldReplies) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	revision, err := h.KeyValue.Put(ctx, key, value)
	if held := h.hold(ctx); held != nil {
		return 0, held
	}
	return revision, err
}

// A call of the store whose reply is held stays open while the store's clock stands still, and
// fails with the store's own timeout once that clock has moved ReadTimeout past the call's start:
// each call's bound is the store's, armed on its clock (legionagents.WithClock), and no wait timed
// on the machine's clock ends it first. The held call is a write's first, its read of the session
// key, and the write it ends writes nothing.
func TestAHeldCallEndsAtTheReadTimeoutOnTheStoresClock(t *testing.T) {
	r := openRegistry(t)
	r.store.WrapBucket(func(kv jetstream.KeyValue) jetstream.KeyValue { return heldReplies{KeyValue: kv, clk: r.clock} })
	start := r.clock.Now()
	ended := make(chan error, 1)
	go func() {
		_, err := r.store.Put(testwait.Context(t), agent("acme", "ACME-448", "tester", "ses-held", "2026-10-26T03:15:00Z"))
		ended <- err
	}()
	r.clock.AwaitArmedAt(t, "the ReadTimeout of the write's read of its session key", start.Add(legionagents.ReadTimeout))
	for _, short := range []time.Duration{legionagents.ReadTimeout, time.Millisecond} {
		r.clock.Set(start.Add(legionagents.ReadTimeout - short))
		select {
		case err := <-ended:
			t.Fatalf("the held call ended with the store's clock %s short of its ReadTimeout: %v", short, err)
		default:
		}
	}
	r.clock.Set(start.Add(legionagents.ReadTimeout))
	err := testwait.Receive(t, "the held call to end at its ReadTimeout", ended)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "read legion agent ses-held") {
		t.Fatalf("the held call = %v, want the read of ses-held ended by its ReadTimeout (%v)", err, context.DeadlineExceeded)
	}
	if held := r.contents(t); len(held) != 0 {
		t.Fatalf("the write whose read ended wrote %v", held)
	}
}

// heldReply is how long the batch row below holds each call's reply on the store's clock: under
// ReadTimeout, so no one call meets its bound.
const heldReply = 1500 * time.Millisecond

// A batch whose every call's reply is held 1.5 s of the store's clock, each call under ReadTimeout
// and the batch 48 s in all, is written whole: each call the store makes is bounded on its
// own, and the batch is not. A batch of 8 new sessions makes 32 calls, each held in turn: a read of
// each session key before the first write, then each entry's claim and its two index keys.
func TestABatchWhoseCallsEachStayUnderTheReadTimeoutIsWrittenWhole(t *testing.T) {
	r := openRegistry(t)
	r.store.WrapBucket(func(kv jetstream.KeyValue) jetstream.KeyValue {
		return heldReplies{KeyValue: kv, clk: r.clock, held: heldReply}
	})
	entries := make([]legionagents.Entry, 8)
	for i := range entries {
		entries[i] = agent("acme", "ACME-448", "tester", "ses-batch-"+strconv.Itoa(i), fmt.Sprintf("2026-10-26T03:%02d:00Z", i))
	}
	calls := len(entries) * 4
	start := r.clock.Now()
	type answer struct {
		stored []legionagents.Entry
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		stored, err := r.store.PutAll(testwait.Context(t), entries)
		answered <- answer{stored: stored, err: err}
	}()
	for call := 1; call <= calls; call++ {
		due := start.Add(time.Duration(call) * heldReply)
		r.clock.AwaitArmedAt(t, fmt.Sprintf("the held reply of call %d of the batch's %d", call, calls), due)
		r.clock.Set(due)
	}
	got := testwait.Receive(t, "the batch's answer", answered)
	if got.err != nil || len(got.stored) != len(entries) {
		t.Fatalf("the batch = %d stored, %v; want all %d", len(got.stored), got.err, len(entries))
	}
	if held := r.contents(t); len(held) != 3*len(entries) {
		t.Fatalf("the bucket holds %d keys after the batch, want each entry's three: %v", len(held), held)
	}
	want := []string{
		"ses-batch-7", "ses-batch-6", "ses-batch-5", "ses-batch-4", "ses-batch-3", "ses-batch-2", "ses-batch-1", "ses-batch-0",
	}
	byIssue, err := r.store.ByIssue(ctx(t), "ACME-448")
	if err != nil {
		t.Fatalf("by issue ACME-448: %v", err)
	}
	byRole, err := r.store.ByRoleToken(ctx(t), legionclaim.RoleToken("acme", "ACME-448", "tester"))
	if err != nil {
		t.Fatalf("by role token of ACME-448 tester: %v", err)
	}
	if got := sessionIDs(byIssue); !slices.Equal(got, want) {
		t.Fatalf("ACME-448 lists %v, want %v", got, want)
	}
	if got := sessionIDs(byRole); !slices.Equal(got, want) {
		t.Fatalf("the role token of ACME-448 tester lists %v, want %v", got, want)
	}
}

// observedRegistryCalls is the store's jetstream handle, counting the reads and the claims it is
// handed. Each read reports once the store has handed it to this handle, before the handle calls
// nats.go (began), and once it has returned (ended), so a row knows the read was handed to the
// jetstream handle and joins a read its caller abandoned; began does not say that the read waits
// for nats.go's connection lock, which a row that needs it waits for after began
// (testnats.AwaitCallParkedOnLock). Each claim waits for gate when gate is set, and hands the row
// the claim's own answer (answer).
type observedRegistryCalls struct {
	jetstream.KeyValue
	reads  atomic.Int64
	claims atomic.Int64
	began  chan struct{}
	ended  chan struct{}
	gate   chan struct{}
	answer chan error
}

func (o *observedRegistryCalls) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	o.reads.Add(1)
	o.began <- struct{}{}
	defer func() { o.ended <- struct{}{} }()
	return o.KeyValue.Get(ctx, key)
}

func (o *observedRegistryCalls) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	o.claims.Add(1)
	if o.gate != nil {
		select {
		case <-o.gate:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	stored, err := o.KeyValue.Update(ctx, key, value, revision)
	o.answer <- err
	return stored, err
}

// observeRegistry wraps r's bucket handle in an observedRegistryCalls whose claims wait for gate.
func observeRegistry(r *registry, gate chan struct{}) *observedRegistryCalls {
	observed := &observedRegistryCalls{began: make(chan struct{}, 8), ended: make(chan struct{}, 8), gate: gate, answer: make(chan error, 8)}
	r.store.WrapBucket(func(kv jetstream.KeyValue) jetstream.KeyValue {
		observed.KeyValue = kv
		return observed
	})
	return observed
}

// A read of the registry answers at its call's bound on the store's clock while nats.go holds its
// connection lock through a reconnect's handshake: the store's get waits for nats.go only within
// that bound (bus.KeyValue.GetWithin), however long the handshake holds the lock.
//
// The registry is on a bus client through a handshake hold. The row holds the reconnect's handshake
// until it ends it (HoldReconnectUntilEnded), then reads a session through the store (Get). Once the
// get has been handed to the jetstream handle (began), the row waits until the get waits for
// nats.go's connection lock, which the held handshake holds (testnats.AwaitCallParkedOnLock): a get
// whose context ended before nats.go's request read it would answer that end without waiting for
// the lock. It then requires no answer, moves the store's clock to the call's bound
// (legionagents.ReadTimeout), and requires context.DeadlineExceeded naming the read, within the
// handshake attempt held when the get began (HandshakeHold.AnswersWithinAttempt). It then releases
// the hold and joins the abandoned get.
//
// The negative control makes the get on the caller's goroutine: then no answer comes while the
// attempt is held, and the wait for it fails the row naming it.
func TestRegistryReturnsAtItsReadBoundDuringAHeldHandshake(t *testing.T) {
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	r := openRegistryAt(t, hold.URL())
	// Registered after the client's close, so they run before it: nats.go's Close waits for the
	// lock a held handshake holds.
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	observed := observeRegistry(r, nil)
	conn := r.client.Connection()
	hold.HoldReconnectUntilEnded(t, conn)
	answered := make(chan error, 1)
	go func() {
		_, err := r.store.Get(testwait.Context(t), "ses-held")
		answered <- err
	}()
	testwait.Receive(t, "the registry's get to be handed to the jetstream handle during the held handshake", observed.began)
	testnats.AwaitCallParkedOnLock(t, "github.com/sjawhar/envoy/internal/legionagents_test.(*observedRegistryCalls).Get")
	select {
	case err := <-answered:
		t.Fatalf("the registry's get answered before its bound: %v", err)
	default:
	}
	r.clock.Advance(legionagents.ReadTimeout)
	answers := hold.AnswersWithinAttempt(t, conn, "the registry's get at its bound", func() error { return <-answered })
	if !errors.Is(answers[0], context.DeadlineExceeded) || !strings.Contains(answers[0].Error(), "read legion agent ses-held") {
		t.Fatalf("the registry's get at its bound during the held handshake = %v, want the read of ses-held ended by its bound (%v)", answers[0], context.DeadlineExceeded)
	}
	hold.Release()
	testwait.Receive(t, "the abandoned get to return once the hold was released", observed.ended)
}

// A write whose claim the stream refuses over a delete marker, and whose create cannot read that
// marker, fails with the read's failure and claims no more: it is no conflict, so the write does
// not read the session again and claim it again as it would after another writer's claim
// (claimAttempts). A store that answered the failed read as a conflict would read and claim three
// times and fail naming a key that moved under three claims, which no writer moved.
//
// The session key holds a real delete marker. The write's read of the key answers absent; the row
// then withholds the direct get of the key at the proxy, lets the claim go, requires the stream's
// own refusal of the claim's write at revision 0 (API 10071), waits until the create's read of the
// marker is withheld, and moves the store's clock to the claim's bound. The write must answer
// context.DeadlineExceeded, no conflict, after one read and one claim.
//
// The negative control answers a failed marker read with the claim's conflict: then the write
// reads the session again, and the row fails at that read.
func TestRegistryDoesNotRetryATimedOutCreateProbe(t *testing.T) {
	proxy := testnats.StartProxy(t, testnats.URL(t))
	r := openRegistryAt(t, proxy.URL())
	const sessionKey = "session.ses-probe"
	if _, err := r.raw.Put(sessionKey, []byte(`{}`)); err != nil {
		t.Fatalf("put %s: %v", sessionKey, err)
	}
	if err := r.raw.Delete(sessionKey); err != nil {
		t.Fatalf("delete %s: %v", sessionKey, err)
	}
	gate := make(chan struct{})
	observed := observeRegistry(r, gate)
	answered := make(chan error, 1)
	go func() {
		_, err := r.store.Put(testwait.Context(t), agent("acme", "ACME-448", "tester", "ses-probe", "2026-10-26T03:15:00Z"))
		answered <- err
	}()
	testwait.Receive(t, "the write's read of its session key to begin", observed.began)
	testwait.Receive(t, "the write's read of its session key to answer", observed.ended)
	// The create's marker read is the direct get the write's read was: withheld only from here.
	probe := proxy.Withhold("$JS.API.DIRECT.GET.KV_"+bus.LegionAgentBucket+".$KV."+bus.LegionAgentBucket+"."+sessionKey, "")
	defer probe.Release()
	close(gate)
	first := testwait.Receive(t, "the stream's answer to the claim's write", observed.answer)
	var refused *jetstream.APIError
	if !errors.As(first, &refused) || refused.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequence {
		t.Fatalf("the claim's write over the delete marker = %v, want the stream's wrong-last-sequence refusal", first)
	}
	testwait.Receive(t, "the create's read of the delete marker to be withheld", probe.Held())
	r.clock.Advance(legionagents.ReadTimeout)
	err := testwait.Until(t, "the write to answer its create's failed read without reading its session again", func() (error, bool) {
		select {
		case <-observed.began:
			t.Fatal("the write read its session again after its create's read failed: it took that failure for another writer's claim")
		default:
		}
		select {
		case err := <-answered:
			return err, true
		default:
			return nil, false
		}
	})
	if !errors.Is(err, context.DeadlineExceeded) || bus.IsCASConflict(err) {
		t.Fatalf("the write whose create could not read the marker = %v, want its read's %v and no conflict", err, context.DeadlineExceeded)
	}
	if reads, claims := observed.reads.Load(), observed.claims.Load(); reads != 1 || claims != 1 {
		t.Fatalf("the write made %d reads and %d claims, want 1 and 1", reads, claims)
	}
}

// A listing of a bucket that stops delivering ends at its scan's idle bound, on the scan's own
// clock (legionagents.WithScanClock), while its caller's context is still live: the scan's bound
// and the caller's are independent, and TestAStalledListingFailsWithinTheReadTimeout ends the same
// listings at the caller's alone.
//
// Each row is a read that lists (Get, which lists its role token's keys, ByIssue and ByRoleToken)
// on a registry of its own whose watch delivers nothing (stalledWatchKV). The caller's bound is on
// the store's clock, which the row never moves, under no other deadline, so the caller's context
// stays live however long the row waits. Once the watch has started and the scan has armed its idle
// bound, the row requires no answer, moves the scan clock by ReadTimeout and requires
// kvwatch.ErrScanTimedOut, not context.DeadlineExceeded, with the caller's context live.
//
// The negative control gives the scan an idle bound it never reaches: then the listing does not end
// when the scan clock moves, and the wait for its answer fails the row; the caller's context, which
// does not end at the shared give-up, cannot answer the read in its place.
func TestAStalledListingEndsOnItsScanClock(t *testing.T) {
	for name, read := range map[string]func(*legionagents.Store, context.Context) error{
		"Get": func(s *legionagents.Store, c context.Context) error { _, err := s.Get(c, "ses-scan"); return err },
		"ByIssue": func(s *legionagents.Store, c context.Context) error {
			_, err := s.ByIssue(c, "ACME-448")
			return err
		},
		"ByRoleToken": func(s *legionagents.Store, c context.Context) error {
			_, err := s.ByRoleToken(c, legionclaim.RoleToken("acme", "ACME-448", "tester"))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := openRegistry(t)
			if _, err := r.store.Put(testwait.Context(t), agent("acme", "ACME-448", "tester", "ses-scan", "2026-10-26T03:15:00Z")); err != nil {
				t.Fatalf("put: %v", err)
			}
			watching := make(chan struct{}, 1)
			r.store.WrapBucket(func(kv jetstream.KeyValue) jetstream.KeyValue {
				return stalledWatchKV{KeyValue: kv, watching: watching}
			})
			c, cancel := clock.WithShownTimeout(r.clock, context.Background(), legionagents.ReadTimeout)
			defer cancel()
			answered := make(chan error, 1)
			go func() { answered <- read(r.store, c) }()
			testwait.Receive(t, name+" to start its watch of the stalled bucket", watching)
			r.scanClock.AwaitArmed(t, "the idle bound of "+name+"'s scan", 1)
			select {
			case err := <-answered:
				t.Fatalf("%s on a stalled watch answered before its scan's idle bound: %v", name, err)
			default:
			}
			r.scanClock.Advance(legionagents.ReadTimeout)
			err := testwait.Receive(t, name+" to answer at its scan's idle bound while its caller's context is live", answered)
			if !errors.Is(err, kvwatch.ErrScanTimedOut) || errors.Is(err, context.DeadlineExceeded) || c.Err() != nil {
				t.Fatalf("%s on a stalled watch = %v with its caller's context ended: %v; want %v at the scan's idle bound and the caller's context live",
					name, err, c.Err(), kvwatch.ErrScanTimedOut)
			}
		})
	}
}
