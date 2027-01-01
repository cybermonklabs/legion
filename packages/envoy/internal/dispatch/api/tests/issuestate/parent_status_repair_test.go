//go:build testhooks

package issuestate_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type repairIssue struct {
	Key    string   `json:"key"`
	Status string   `json:"status"`
	Parent *string  `json:"parent"`
	Labels []string `json:"labels"`
}

var repairSyntheticIssues = []repairIssue{
	{Key: "ACME-901", Status: "done"},
	{Key: "ACME-902", Status: "backlog", Parent: new("ACME-901")},
	{Key: "ACME-903", Status: "triage", Parent: new("ACME-902")},
	{Key: "ACME-911", Status: "icebox"},
	{Key: "ACME-912", Status: "triage", Parent: new("ACME-911")},
	{Key: "ACME-913", Status: "backlog", Parent: new("ACME-912")},
	{Key: "ACME-914", Status: "in_progress", Parent: new("ACME-913")},
	{Key: "ACME-921", Status: "done"},
	{Key: "ACME-922", Status: "done", Parent: new("ACME-921")},
	{Key: "ACME-923", Status: "todo", Parent: new("ACME-922")},
	{Key: "ACME-931", Status: "done"},
	{Key: "ACME-932", Status: "done", Parent: new("ACME-931")},
	{Key: "ZETA-2001", Status: "done"},
	{Key: "ACME-941", Status: "todo", Parent: new("ZETA-2001")},
	{Key: "ACME-951", Status: "done"},
	{Key: "ZETA-2002", Status: "todo", Parent: new("ACME-951")},
	{Key: "ACME-961", Status: "icebox"},
	{Key: "ACME-962", Status: "done", Parent: new("ACME-961")},
	{Key: "ACME-963", Status: "todo", Parent: new("ACME-962")},
}

var repairMoved = []string{"ACME-22", "ACME-901", "ACME-921", "ACME-922", "ACME-951", "ACME-962", "ZETA-1407", "ZETA-1473", "ZETA-2001", "ZETA-60"}

func repairMovedIn(projects ...string) []string {
	var moved []string
	for _, key := range repairMoved {
		project, _, _ := strings.Cut(key, "-")
		if slices.Contains(projects, project) {
			moved = append(moved, key)
		}
	}
	return moved
}

type repairRig struct {
	testserver.RuleRig
	loaded map[string]repairIssue
	keys   []string
}

func newRepairRig(t *testing.T) repairRig {
	t.Helper()
	ctx := context.Background()
	rig := testserver.NewRuleRig(t, false)
	apitest.CreateTestProject(t, rig.Handler, "ZETA")
	data, err := os.ReadFile(filepath.Join("../../testdata", "parent-status-repair", "chains.jsonl"))
	if err != nil {
		t.Fatalf("read the captured chains: %v", err)
	}
	var issues []repairIssue
	for line := range strings.Lines(string(data)) {
		var issue repairIssue
		if err := json.Unmarshal([]byte(line), &issue); err != nil {
			t.Fatalf("decode the captured issue %q: %v", line, err)
		}
		issues = append(issues, issue)
	}
	issues = append(issues, repairSyntheticIssues...)
	loaded := make(map[string]repairIssue, len(issues))
	for _, issue := range issues {
		if issue.Labels == nil {
			issue.Labels = []string{}
		}
		loaded[issue.Key] = issue
	}
	batch := &pgx.Batch{}
	for inserted := map[string]bool{}; len(inserted) < len(issues); {
		progressed := false
		for _, issue := range issues {
			if inserted[issue.Key] || (issue.Parent != nil && !inserted[*issue.Parent]) {
				continue
			}
			project, digits, _ := strings.Cut(issue.Key, "-")
			number, err := strconv.Atoi(digits)
			if err != nil {
				t.Fatalf("the fixture's key %s has no number: %v", issue.Key, err)
			}
			batch.Queue(`
				insert into issues (key, project_key, number, title, status, parent_key, labels, created_by, rank, closed_at)
				values ($1, $2, $3, $4, $5::text, $6, $7, '{"kind":"user","id":"alice"}', $8, case when $5::text = 'done' then now() end)
			`, issue.Key, project, number, "Issue "+issue.Key, issue.Status, issue.Parent, loaded[issue.Key].Labels, fmt.Sprintf("U%06d", number))
			inserted[issue.Key], progressed = true, true
		}
		if !progressed {
			t.Fatalf("the fixture names a parent it does not hold: %d of %d issues loaded", len(inserted), len(issues))
		}
	}
	batch.Queue(`update projects set next_number = (select max(number) + 1 from issues where project_key = projects.key) where key in ('ACME', 'ZETA')`)
	if err := rig.Database.Pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("load the fixture: %v", err)
	}
	return repairRig{RuleRig: rig, loaded: loaded, keys: slices.Sorted(maps.Keys(loaded))}
}

func repairAtBoot(ctx context.Context, deps core.Deps, projects []string) error {
	rule, err := apiissues.NewParentStatusRule(ctx, deps.Store.Pool, projects)
	if err != nil {
		return err
	}
	deps.ParentStatusRule = rule
	return usecases.RunParentStatusRepairAtBoot(ctx, deps)
}

func (rig repairRig) repair(t *testing.T, projects ...string) []slog.Record {
	t.Helper()
	records := &logtest.Recorder{}
	deps := rig.Deps
	deps.Logger = slog.New(records)
	if err := repairAtBoot(t.Context(), deps, projects); err != nil {
		t.Fatalf("the repair of %v at a start: %v", projects, err)
	}
	return records.Records()
}

func (rig repairRig) Stored(t *testing.T) map[string]repairIssue {
	t.Helper()
	rows, err := rig.Database.Pool.Query(context.Background(), `select key, status, parent_key, labels from issues where key = any($1)`, rig.keys)
	if err != nil {
		t.Fatalf("read the fixture's issues: %v", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowToStructByPos[repairIssue])
	if err != nil {
		t.Fatalf("read the fixture's issues: %v", err)
	}
	stored := make(map[string]repairIssue, len(issues))
	for _, issue := range issues {
		stored[issue.Key] = issue
	}
	return stored
}

func (rig repairRig) repaired(projects ...string) map[string]repairIssue {
	repaired := maps.Clone(rig.loaded)
	for _, key := range repairMovedIn(projects...) {
		issue := repaired[key]
		issue.Status = "in_progress"
		repaired[key] = issue
	}
	return repaired
}

func (rig repairRig) requireIssues(t *testing.T, want map[string]repairIssue) {
	t.Helper()
	stored := rig.Stored(t)
	for _, key := range rig.keys {
		got, wanted := stored[key], want[key]
		if got.Status != wanted.Status || !core.StringPointersEqualForTest(got.Parent, wanted.Parent) || !slices.Equal(got.Labels, wanted.Labels) {
			t.Errorf("%s is %s under %s with labels %q, want %s under %s with labels %q",
				key, got.Status, repairParentName(got.Parent), got.Labels, wanted.Status, repairParentName(wanted.Parent), wanted.Labels)
		}
	}
}

func repairParentName(parent *string) string {
	if parent == nil {
		return "no parent"
	}
	return *parent
}

func (rig repairRig) requireClosedAtCleared(t *testing.T, keys []string) {
	t.Helper()
	var closed []string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(key order by key), '{}') from issues where key = any($1) and closed_at is not null
	`, keys).Scan(&closed); err != nil {
		t.Fatalf("read closed_at: %v", err)
	}
	if len(closed) != 0 {
		t.Errorf("%v still hold a closed_at after the repair, want each reopened", closed)
	}
}

func requireLoggedReopened(t *testing.T, records []slog.Record, reopened int) {
	t.Helper()
	var counts []string
	for _, record := range records {
		record.Attrs(func(attribute slog.Attr) bool {
			if attribute.Key == "reopened" {
				counts = append(counts, record.Level.String()+" "+attribute.Value.String())
			}
			return true
		})
	}
	if want := []string{"INFO " + strconv.Itoa(reopened)}; !slices.Equal(counts, want) {
		t.Errorf("the repair logged the reopened counts %q, want one line %q", counts, want)
	}
}

func TestTheRepairMovesEachClosedIssueOverAnOpenOneToInProgress(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	records := rig.repair(t, "ACME", "ZETA")
	rig.requireIssues(t, rig.repaired("ACME", "ZETA"))
	rig.requireClosedAtCleared(t, repairMoved)
	requireLoggedReopened(t, records, len(repairMoved))
}

func TestTheBootRepairReturnsOnceItsHeldTreeStoreEnded(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	deps := rig.Deps
	deps.Store = storetest.Reopened(t, rig.Database, func(config *pgxpool.Config) { config.MaxConns = apitest.HeldTreeStorePool })
	holder := apitest.LockedTable(t, rig.Database, "text_trees")
	repaired := make(chan error, 1)
	go func() { repaired <- repairAtBoot(context.Background(), deps, []string{"ACME", "ZETA"}) }()
	storetest.WaitForLockWaiters(t, holder, 1)
	testwait.Until(t, "the repair to commit every issue it moves, its tree stores held", func() (int64, bool) {
		moved := apitest.CountRows(t, rig.Database, `select count(*) from issues where key = any($1) and status = 'in_progress'`, repairMoved)
		return moved, moved == int64(len(repairMoved))
	})
	testwait.Quiet(t, "the boot repair's return", repaired, apitest.HeldTreeStoreQuiet,
		"the repair has committed every issue, its tree stores wait on the test's lock of text_trees, and no state shows a return that the stores' end did not precede")
	apitest.ReleaseLock(t, holder)
	if err := testwait.Receive(t, "the boot repair to return once its tree store ended", repaired); err != nil {
		t.Fatalf("the repair at a start: %v", err)
	}
	if stored := apitest.CountRows(t, rig.Database, `select count(*) from text_trees`); stored == 0 {
		t.Fatal("the repair returned with no display tree stored, want its tree store ended before it returned")
	}
}

func TestTheRepairTouchesOnlyTheListedProjects(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	records := rig.repair(t, "ACME")
	rig.requireIssues(t, rig.repaired("ACME"))
	requireLoggedReopened(t, records, len(repairMovedIn("ACME")))
}

func TestReopenCommentsDoNotNameIssuesOfAnotherProject(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	apitest.SeedExec(t, rig.Database, "make ZETA private", `update projects set visibility = 'private', owner = 'alice' where key = 'ZETA'`)
	rig.repair(t, "ACME")
	named := storedComments(t, rig.Database, "ACME-901")
	if len(named) != 1 || !strings.Contains(named[0], "ACME-902") {
		t.Fatalf("same-project repair comment = %q, want it to name ACME-902", named)
	}
	checkCrossProject := func(t *testing.T, comments []string, hidden string) {
		t.Helper()
		if len(comments) != 1 || !strings.Contains(comments[0], "below it") || strings.Contains(comments[0], hidden) {
			t.Errorf("repair comment = %q, want an explanation that does not name %s", comments, hidden)
		}
	}
	checkCrossProject(t, storedComments(t, rig.Database, "ACME-951"), "ZETA-2002")

	other := newListedRuleRig(t)
	parent := other.FileIn(t, apitest.RuleProject, "Public parent", "in_progress", "")
	child := other.FileIn(t, ruleUnlistedProject, "Private child", "done", parent)
	apitest.SetIssueStatus(t, other.Handler, parent, "done")
	apitest.SeedExec(t, other.Database, "make the child's project private", `update projects set visibility = 'private', owner = 'alice' where key = $1`, ruleUnlistedProject)
	apitest.SetIssueStatus(t, other.Handler, child, "todo")
	checkCrossProject(t, storedComments(t, other.Database, parent), child)
}

func TestASecondStartRepairsNothing(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	rig.repair(t, "ACME", "ZETA")
	rig.requireIssues(t, rig.repaired("ACME", "ZETA"))
	repaired := apitest.DatabaseFingerprint(t, rig.Database)
	rig.repair(t, "ACME", "ZETA")
	apitest.AssertUnchanged(t, "a second start's repair", repaired, apitest.DatabaseFingerprint(t, rig.Database))
}

func TestTheRepairWritesWhatAReopenWrites(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	asked := rig.File(t, "Closed over its open child with an ask", "in_progress", "")
	ask := apitest.CreateSessionAsk(t, rig.Handler, asked, "Is this still needed?")
	rig.File(t, "Open child of the asked issue", "todo", asked)
	apitest.SetIssueStatus(t, rig.Handler, asked, "done")
	readAsk := func() askroutes.AskRead {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/asks/"+ask, nil, "alice")
		apitest.RequireTaken(t, "read the ask "+ask, response, http.StatusOK)
		return apitest.DecodeBody[askroutes.AskRead](t, response)
	}
	if got := readAsk().Ask; got.State == "open" {
		t.Fatalf("the close of %s left its ask %s open, want it withdrawn", asked, ask)
	}
	var after int64
	if err := rig.Database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&after); err != nil {
		t.Fatalf("read the last event: %v", err)
	}
	rig.repair(t, "ACME", "ZETA")
	if got := readAsk().Ask; got.State != "open" {
		t.Errorf("the ask %s that the close of %s withdrew is %s after the repair, want it open again", ask, asked, got.State)
	}

	moved := append(slices.Clone(repairMoved), asked)
	var want []string
	for _, key := range moved {
		parent := "null"
		if above := rig.loaded[key].Parent; above != nil {
			parent = strconv.Quote(*above)
			want = append(want, fmt.Sprintf(`child.status %s child_key="%s" from="done" to="in_progress"`, *above, key))
		}
		want = append(want, fmt.Sprintf(`issue.updated %s key="%s" status="in_progress" parent=%s changed=["status","closed_at"]`, key, key, parent))
	}
	slices.Sort(want)
	rows, err := rig.Database.Pool.Query(context.Background(), `
		select type, issue_key, actor ->> 'kind', actor ->> 'id', payload from events
		where type in ('issue.updated', 'child.status', 'child.removed') and id > $1
		order by id
	`, after)
	if err != nil {
		t.Fatalf("read the repair's events: %v", err)
	}
	type storedEvent struct {
		kind, issue, actorKind, actorID string
		payload                         map[string]json.RawMessage
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedEvent, error) {
		var event storedEvent
		err := row.Scan(&event.kind, &event.issue, &event.actorKind, &event.actorID, &event.payload)
		return event, err
	})
	if err != nil {
		t.Fatalf("read the repair's events: %v", err)
	}
	got := make([]string, 0, len(stored))
	for _, event := range stored {
		if event.actorKind != core.ParentStatusRuleActorForTest.Kind || event.actorID != core.ParentStatusRuleActorForTest.ID {
			t.Errorf("the %s of %s was written by %s:%s, want Dispatch's system actor %s:%s",
				event.kind, event.issue, event.actorKind, event.actorID, core.ParentStatusRuleActorForTest.Kind, core.ParentStatusRuleActorForTest.ID)
		}
		fields := []string{"key", "status", "parent", "changed"}
		switch event.kind {
		case "child.removed":
			fields = []string{"child_key"}
		case "child.status":
			fields = []string{"child_key", "from", "to"}
		}
		if event.kind != "issue.updated" && len(event.payload) != len(fields) {
			t.Errorf("the stored %s of %s holds the members %v, want %v and no other",
				event.kind, event.issue, slices.Sorted(maps.Keys(event.payload)), fields)
		}
		line := event.kind + " " + event.issue
		for _, field := range fields {
			compact := string(event.payload[field])
			if field == "changed" {
				var changed []string
				_ = json.Unmarshal(event.payload[field], &changed)
				encoded, _ := json.Marshal(changed)
				compact = string(encoded)
			}
			line += " " + field + "=" + compact
		}
		got = append(got, line)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the repair's events are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestTwoStartsTogetherRepairEachIssueOnce(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	second := rig.Deps
	second.Store = storetest.SecondProcess(t, rig.Database)
	starts := []core.Deps{rig.Deps, second}
	failed := make([]error, len(starts))
	begin := make(chan struct{})
	var started sync.WaitGroup
	for index, deps := range starts {
		started.Go(func() {
			<-begin
			failed[index] = repairAtBoot(t.Context(), deps, []string{"ACME", "ZETA"})
		})
	}
	close(begin)
	started.Wait()
	for index, err := range failed {
		if err != nil {
			t.Errorf("start %d of the two answered %v, want no error", index+1, err)
		}
	}
	rig.requireIssues(t, rig.repaired("ACME", "ZETA"))
	rows, err := rig.Database.Pool.Query(context.Background(), `
		select issue_key from events where type = 'issue.updated' and payload ->> 'status' = 'in_progress' and issue_key = any($1)
		order by issue_key
	`, repairMoved)
	if err != nil {
		t.Fatalf("read the repair's writes: %v", err)
	}
	written, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the repair's writes: %v", err)
	}
	if !slices.Equal(written, repairMoved) {
		t.Errorf("the two starts moved %q to in_progress, want each of %q once", written, repairMoved)
	}
}

func TestTheRepairWaitsForItsSetting(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	before := apitest.DatabaseFingerprint(t, rig.Database)
	counter := &storetest.StatementCounter{}
	deps := rig.Deps
	deps.Store = storetest.TracedStore(t, rig.Database, counter)
	sent := counter.Count()
	if err := repairAtBoot(t.Context(), deps, nil); err != nil {
		t.Fatalf("the repair with no project listed: %v", err)
	}
	if made := counter.Count() - sent; made != 0 {
		t.Errorf("the repair with no project listed sent %d statements, want none", made)
	}
	apitest.AssertUnchanged(t, "the repair with no project listed", before, apitest.DatabaseFingerprint(t, rig.Database))
	rig.requireIssues(t, rig.loaded)
}

func TestAStartRefusesAProjectNoneHas(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	before := apitest.DatabaseFingerprint(t, rig.Database)
	err := repairAtBoot(t.Context(), rig.Deps, []string{"ACME", "NOPE"})
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_PARENT_STATUS_RULE_PROJECTS") || !strings.Contains(err.Error(), "NOPE") ||
		strings.Contains(err.Error(), "ACME") {
		t.Errorf("a start listing ACME and the missing NOPE answered %v, want an error that names the setting and NOPE alone", err)
	}
	apitest.AssertUnchanged(t, "a start refused for a missing project", before, apitest.DatabaseFingerprint(t, rig.Database))
}

func TestARepairReportsFailureAfterRepairingItsOtherIssues(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		create function refuse_acme_921() returns trigger language plpgsql as $$
		begin
			if new.key = 'ACME-921' then raise exception 'the test refuses the update of ACME-921'; end if;
			return new;
		end $$;
		create trigger refuse_acme_921 before update on issues for each row execute function refuse_acme_921();
	`); err != nil {
		t.Fatalf("refuse the update of ACME-921: %v", err)
	}
	logged := &logtest.Recorder{}
	deps := rig.Deps
	deps.Logger = slog.New(logged)
	if err := repairAtBoot(t.Context(), deps, []string{"ACME", "ZETA"}); err == nil {
		t.Fatal("repair returned success while two closed issues still held an open issue")
	}
	want := rig.repaired("ACME", "ZETA")
	for _, key := range []string{"ACME-921", "ACME-922"} {
		want[key] = rig.loaded[key]
	}
	rig.requireIssues(t, want)
	var failed, reopened []string
	for _, record := range logged.Records() {
		record.Attrs(func(attribute slog.Attr) bool {
			switch attribute.Key {
			case "issue":
				if record.Level == slog.LevelError {
					failed = append(failed, attribute.Value.String())
				}
			case "failed":
				reopened = append(reopened, "failed="+attribute.Value.String())
			}
			return true
		})
	}
	if !slices.Equal(failed, []string{"ACME-922", "ACME-921"}) {
		t.Errorf("the repair logged failed reopens of %q, want ACME-922 and then ACME-921, nearest the open ACME-923 first", failed)
	}
	if !slices.Equal(reopened, []string{"failed=2"}) {
		t.Errorf("the repair's count line holds %q, want failed=2", reopened)
	}
}

func TestTheRepairRunsAgainAfterADeadlock(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		create sequence updates_of_acme_921;
		create function deadlock_acme_921_once() returns trigger language plpgsql as $$
		begin
			if new.key = 'ACME-921' then
				if nextval('updates_of_acme_921') = 1 then raise exception 'planted deadlock' using errcode = '40P01'; end if;
			end if;
			return new;
		end $$;
		create trigger deadlock_acme_921_once before update on issues for each row execute function deadlock_acme_921_once();
	`); err != nil {
		t.Fatalf("end the first update of ACME-921 as a deadlock: %v", err)
	}
	began := time.Now()
	records := rig.repair(t, "ACME", "ZETA")
	if took := time.Since(began); took < time.Second {
		t.Errorf("the repair ended after %s, want a pause of one second before the write runs again", took)
	}
	rig.requireIssues(t, rig.repaired("ACME", "ZETA"))
	requireLoggedReopened(t, records, len(repairMoved))
	var met []string
	for _, record := range records {
		if record.Message != "dispatch: a write met another in the database" {
			continue
		}
		line := record.Level.String()
		record.Attrs(func(attribute slog.Attr) bool {
			if attribute.Key != "error" {
				line += " " + attribute.String()
			}
			return true
		})
		met = append(met, line)
	}
	if want := []string{"WARN issue=ACME-922 attempt=1"}; !slices.Equal(met, want) {
		t.Errorf("the repair logged the deadlock as %q, want %q: the reopen of ACME-922 reopens ACME-921 above it", met, want)
	}
	var updates int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select last_value from updates_of_acme_921`).Scan(&updates); err != nil {
		t.Fatalf("read the updates of ACME-921: %v", err)
	}
	if updates < 2 {
		t.Errorf("ACME-921 was updated %d times, want the planted deadlock and an update after it", updates)
	}
}

func TestARepairLeavesAnIssueWhoseOpenIssueClosedSinceItsRead(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	rule, err := apiissues.NewParentStatusRule(t.Context(), rig.Database.Pool, []string{"ACME", "ZETA"})
	if err != nil {
		t.Fatalf("make the rule: %v", err)
	}
	repairs, err := usecases.ReadParentStatusRepairsForTest(t.Context(), rig.Database.Pool, rule)
	if err != nil {
		t.Fatalf("read the repair's candidates: %v", err)
	}
	index := slices.IndexFunc(repairs, func(repair usecases.ParentStatusRepairForTest) bool {
		return usecases.ParentStatusRepairKeyForTest(&repair) == "ACME-921"
	})
	if index < 0 {
		t.Fatalf("the repair's candidates %+v hold no ACME-921", repairs)
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `update issues set status = 'done', closed_at = now() where key = 'ACME-923'`); err != nil {
		t.Fatalf("close ACME-923: %v", err)
	}
	before := apitest.DatabaseFingerprint(t, rig.Database)
	deps := rig.Deps
	deps.ParentStatusRule = rule
	s := api.NewServerForTest(core.ServerFieldsForTest{Deps: deps})
	written, err := api.ServerWriteIssueForTest(s, t.Context(), usecases.ParentStatusRepairCallForTest(repairs[index], t.Context()))
	if err != nil {
		t.Fatalf("the reopen of ACME-921: %v", err)
	}
	if issuekit.IssueWriteResultWroteForTest(&written) {
		t.Errorf("the reopen of ACME-921 wrote, with no open issue below it any more")
	}
	apitest.AssertUnchanged(t, "the reopen of an issue with nothing open below it", before, apitest.DatabaseFingerprint(t, rig.Database))
}
