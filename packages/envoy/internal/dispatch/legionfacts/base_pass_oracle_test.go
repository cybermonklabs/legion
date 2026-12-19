package legionfacts

// This file holds the base's pass under test: every issue_facts and issue_filings row after
// the base's whole pass and four narrow passes on one fixed history, at one fixed clock.
// testdata/fa1a7917-pass.json was recorded by main's own code at fa1a7917, not by this head.
// Only this test file was copied into a copy of that commit; its existing test helpers supply
// the seed, consumer, table reads, comparison and JSON encoding. No production file changed:
//
//	d=$(mktemp -d "$TMPDIR/base-fa1a7917.XXXXXX") && git archive fa1a7917 | tar -x -C "$d"
//	cp packages/envoy/internal/dispatch/legionfacts/base_pass_oracle_test.go "$d/packages/envoy/internal/dispatch/legionfacts/"
//	(cd "$d/packages/envoy" && DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" LEGIONFACTS_RECORD_BASE_PASS=1 \
//		go test -tags testhooks -count=1 -run '^TestAPassWritesTheBasesFactsAndFilings$' -v ./internal/dispatch/legionfacts/)
//	cp "$d/packages/envoy/internal/dispatch/legionfacts/testdata/fa1a7917-pass.json" packages/envoy/internal/dispatch/legionfacts/testdata/
//
// Run from the workspace root. A second recording must write the same bytes. All timestamps
// that reach a stored row come from the fixed history or the consumer's clock (oneTreeNow),
// including updated_at and as_of; no column is removed or rounded for the comparison.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	recordBasePass = "LEGIONFACTS_RECORD_BASE_PASS"
	basePassCommit = "fa1a7917626a5fdea86a48cc8f87701ec4958b0d"
)

var basePassFile = filepath.Join("testdata", "fa1a7917-pass.json")

// basePassCases names the inputs of the four pages beyond SeedOneTree's history.
// The retitled session's old issue is outside that tree: an event inside the tree must not
// hide a missing worked-issues answer by recomputing its old issue through the tree scope.
type basePassCases struct {
	child, waiting, blocked, left, filed, unfiled, runIssue string
	plan                                                    workflowstore.PlanWrite
}

// basePassFixture adds observations whose two fields interleave, with each field's older mark
// inserted after its newer one; a second-generation plan with several versions, a tasks tuple
// with no version, two versions at one moment and a version with no tasks; and sessions whose
// old filings do and do not have stored rows after the whole read.
func basePassFixture(t *testing.T) (*consumer, basePassCases) {
	t.Helper()
	run, oneTree := newOneTree(t)
	cases := basePassCases{
		child:    oneTree.Child,
		waiting:  treeIssue(run.fixture, 1, openChild),
		blocked:  treeIssue(run.fixture, 2, openChild),
		left:     run.fixture.Project + "-951",
		runIssue: treeIssue(run.fixture, 8, openChild),
	}
	treeAt := func(tree int, hours float64) time.Time {
		return run.now.Add(-time.Duration(60+tree)*time.Hour + time.Duration(hours*float64(time.Hour)))
	}
	observed := treeIssue(run.fixture, 3, openChild)
	run.observe(t, observed, legion.ClaimFieldPrefix+"reviewer", "idle", treeAt(3, 43))
	run.observe(t, observed, legion.FieldPhase, legion.PhaseReviewing, treeAt(3, 41))
	run.observe(t, observed, legion.ClaimFieldPrefix+"reviewer", "working", treeAt(3, 41))
	for _, key := range []string{cases.waiting, cases.blocked} {
		run.observe(t, key, legion.FieldPhase, legion.PhaseAdmitted, run.now.Add(-time.Hour))
	}
	run.observe(t, legion.AdmissionKey, legion.FieldAdmission, legion.Admission{
		Waiting: []string{cases.waiting},
		Blocked: []legion.BlockedIssue{{Issue: cases.blocked, BlockedBy: []string{cases.waiting}}},
	}, run.now.Add(-time.Hour))

	planned := treeIssue(run.fixture, plannedTree, 1)
	cases.plan = ownerPlan(run, planned, 2, "implementer", "reviewer", "acceptance:owner")
	cases.plan.ID = "6e590c78-cc60-4bf1-9d3a-af33d18cdcb4"
	cases.plan.Document.ArtifactID = "5cf46f2b-f701-4cb6-910c-c9a0db073dc9"
	writePlan(t, run, cases.plan, treeAt(plannedTree, 11))
	tasks, err := json.Marshal([]workflowstore.PlanTask{{ID: "work", Steps: []string{"implementer", "tester", "reviewer", "acceptance:owner"}}})
	if err != nil {
		t.Fatalf("encode the tasks without a document version: %v", err)
	}
	appendBasePlanTuple(t, run, cases.plan.ID, workflowstore.AttributeTasks, string(tasks), treeAt(plannedTree, 11.5))
	cases.plan.Document.Version = 2
	cases.plan.Tasks[0].Steps = []string{"implementer", "tester", "acceptance:owner"}
	writePlan(t, run, cases.plan, treeAt(plannedTree, 14.5))
	appendBasePlanTuple(t, run, cases.plan.ID, workflowstore.AttributeVersion, "3", treeAt(plannedTree, 14.5))
	appendBasePlanTuple(t, run, cases.plan.ID, workflowstore.AttributeVersion, "4", treeAt(plannedTree, 16))

	run.exec(t, "write the retitled session's standalone issue", `
		insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		values ($1, $2, 951, 'A session later leaves this issue', 'in_progress', '00000951',
		        '{"kind":"user","id":"alice"}', $3)
	`, cases.left, run.fixture.Project, treeAt(0, 9))
	run.writeEventAs(t, cases.left, `{"kind":"user","id":"alice"}`, "issue.updated", `{"status":"todo"}`, treeAt(0, 9))
	actor := basePassActor("s-base-retitled", "Legion implementer · "+cases.left)
	run.writeEventAs(t, cases.left, actor, "comment.created", `{}`, treeAt(0, 10))
	cases.filed = run.fileIssue(t, run.fixture.Project, 952, "", actor, treeAt(0, 11))
	cases.unfiled = run.fileIssue(t, run.fixture.Project, 953, "",
		basePassActor("s-base-unfiled", "Notes before a Legion title"), treeAt(0, 12))
	return run, cases
}

// basePassActor is a fixed session and title, including the titles that the retitle page changes.
func basePassActor(session, title string) string {
	return fmt.Sprintf(`{"kind":"session","id":%q,"origin":{"session_title":%q}}`, session, title)
}

// appendBasePlanTuple writes the historical tuple shapes PutPlan does not itself make.
// Both reads must preserve these shapes, not assume every tasks tuple has exactly one version.
func appendBasePlanTuple(t *testing.T, run *consumer, plan, kind, value string, at time.Time) {
	t.Helper()
	run.exec(t, "append the plan's "+kind+" tuple", `
		insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('plan', $1, $2, 'value', $3, $4, $5::jsonb, 0, true)
	`, plan, kind, value, at, fmt.Sprintf(`{"kind":"session","id":%q}`, "legion-daemon:"+run.fixture.Project))
}

// TestAPassWritesTheBasesFactsAndFilings compares every column of every row with the rows the
// base's own consumer wrote on this history: a whole read, an event on one issue, an admission
// move, retitled and unchanged sessions with old filings, then a plan write and a checker run.
// Its fixture deliberately makes the changed observations, plans and session reads nonempty.
func TestAPassWritesTheBasesFactsAndFilings(t *testing.T) {
	run, cases := basePassFixture(t)
	if changed := run.pass(t); len(changed) == 0 {
		t.Fatal("the whole read changed no row, so it computed nothing to compare")
	}
	rows, filings := run.rows(t), run.filings(t)
	if _, has := rows[cases.left]; !has {
		t.Fatalf("the retitled session's old issue %s has no stored row", cases.left)
	}
	if _, has := filings[cases.filed]; !has {
		t.Fatalf("the Legion session's old filing %s has no stored row", cases.filed)
	}
	if _, has := filings[cases.unfiled]; has {
		t.Fatalf("the session without a Legion title already has a stored filing of %s", cases.unfiled)
	}
	if got := rows[cases.blocked].WaitingReason; got != legion.WaitingBlocked {
		t.Fatalf("the admission fixture leaves %s waiting for %q, want blocked", cases.blocked, got)
	}
	got := []passTables{run.tablesAfter(t, "whole")}
	computed := run.computedAt(t)
	narrow := func(name string, required ...string) {
		t.Helper()
		changed := run.pass(t)
		for _, key := range required {
			if !slices.Contains(changed, key) {
				t.Errorf("the %s pass changed %v, not %s", name, changed, key)
			}
		}
		if after := run.computedAt(t); !after.Equal(computed) {
			t.Fatalf("the %s pass read the project whole: computed_at moved from %s to %s", name, computed, after)
		}
		got = append(got, run.tablesAfter(t, name))
	}

	run.at = run.at.Add(narrowAfter)
	run.writeEvent(t, cases.child, "implementer", "issue.updated", `{"status":"in_progress"}`, run.at.Add(-time.Minute))
	narrow("event", cases.child)

	run.at = run.at.Add(narrowAfter)
	run.observe(t, legion.AdmissionKey, legion.FieldAdmission,
		legion.Admission{Waiting: []string{cases.blocked, cases.waiting}}, run.at.Add(-time.Minute))
	narrow("admission", cases.blocked)
	if reason := run.rows(t)[cases.blocked].WaitingReason; reason != legion.WaitingReady {
		t.Errorf("the moved admission block leaves %s waiting for %q, want ready", cases.blocked, reason)
	}

	run.at = run.at.Add(narrowAfter)
	run.writeEventAs(t, cases.child, basePassActor("s-base-retitled", "Legion reviewer · "+cases.child),
		"comment.created", `{}`, run.at.Add(-time.Minute))
	// The controller's old filings already have rows and its title does not change.
	run.writeEventAs(t, cases.child,
		basePassActor("s-controller-"+run.fixture.Project, "Legion controller · "+run.fixture.Project),
		"comment.created", `{}`, run.at.Add(-50*time.Second))
	// This session's old filing has no row: its first Legion title makes the page owe one.
	run.writeEventAs(t, cases.child, basePassActor("s-base-unfiled", "Legion tester · "+cases.child),
		"comment.created", `{}`, run.at.Add(-40*time.Second))
	narrow("retitle", cases.left)
	if _, has := run.rows(t)[cases.left]; has {
		t.Errorf("the retitled session's old issue %s still has a row after losing its only phase work", cases.left)
	}
	for _, key := range []string{cases.filed, cases.unfiled} {
		if filing, has := run.filings(t)[key]; !has || filing.FilerIssue != cases.child {
			t.Errorf("after the retitle %s's filing is %+v (stored %t), want filer issue %s", key, filing, has, cases.child)
		}
	}

	run.at = run.at.Add(narrowAfter)
	feed, _ := workflowFeed(t, run)
	run.deps.Workflow = feed
	beforePlan, beforeRun := run.rows(t)[cases.plan.Issue], run.rows(t)[cases.runIssue]
	cases.plan.Document.Version = 5
	cases.plan.Tasks[0].Steps = []string{"implementer", "reviewer", "acceptance:owner"}
	writePlan(t, run, cases.plan, run.at.Add(-time.Minute))
	checker := planStep(run, cases.runIssue, 2, "checker")
	checker.ID = "79a28612-5958-4302-b75a-3e8a9bed9228"
	checker.StartedAt = new(run.at.Add(-time.Minute))
	writeRun(t, run, checker, *checker.StartedAt)
	held := delivered(t, run, feed)
	if !held[cases.plan.Issue] || !held[cases.runIssue] {
		t.Fatalf("the workflow feed holds %v, want both %s and %s", held, cases.plan.Issue, cases.runIssue)
	}
	narrow("plan and deployment role", cases.plan.Issue, cases.runIssue)
	after := run.rows(t)
	if after[cases.plan.Issue].PlanTuples <= beforePlan.PlanTuples || after[cases.runIssue].RunTuples <= beforeRun.RunTuples {
		t.Error("the plan and checker writes did not raise both stored tuple counts")
	}
	if _, has := after[cases.runIssue].Bars["checker"]; !has {
		t.Errorf("%s's checker run left no checker bar", cases.runIssue)
	}
	for _, tables := range got {
		if len(tables.Facts) == 0 || len(tables.Filings) == 0 {
			t.Fatalf("after %s: %d facts and %d filings, want nonempty tables", tables.Pass, len(tables.Facts), len(tables.Filings))
		}
		t.Logf("after %s: %d issue_facts rows, %d issue_filings rows", tables.Pass, len(tables.Facts), len(tables.Filings))
	}
	if os.Getenv(recordBasePass) == "1" {
		encoded, err := encodeMainPass(mainPass{Commit: basePassCommit, Passes: got})
		if err != nil {
			t.Fatalf("encode the base's pass: %v", err)
		}
		if err := os.WriteFile(basePassFile, encoded, 0o644); err != nil {
			t.Fatalf("record the base's pass: %v", err)
		}
		t.Logf("recorded %s at %s", basePassFile, basePassCommit)
		return
	}
	if difference := passesDifference(got, readBasePass(t).Passes); difference != "" {
		t.Errorf("this head's passes differ from the base's (%s):\n%s", basePassFile, difference)
	}
}

// readBasePass reads the recording and refuses an empty recording or one from another commit.
func readBasePass(t *testing.T) mainPass {
	t.Helper()
	raw, err := os.ReadFile(basePassFile)
	if err != nil {
		t.Fatalf("read the base's pass (record it as this file's header says): %v", err)
	}
	var pass mainPass
	if err := json.Unmarshal(raw, &pass); err != nil {
		t.Fatalf("decode %s: %v", basePassFile, err)
	}
	if pass.Commit != basePassCommit || len(pass.Passes) != 5 {
		t.Fatalf("%s holds commit %q and %d passes, want %s and 5 passes", basePassFile, pass.Commit, len(pass.Passes), basePassCommit)
	}
	return pass
}

// TestThePassComparisonNamesTheRowThatDiffers checks the recorded rows, not a second model of
// the facts: removing a row and changing a column must name each project, issue and value.
func TestThePassComparisonNamesTheRowThatDiffers(t *testing.T) {
	want := readBasePass(t).Passes
	if difference := passesDifference(want, want); difference != "" {
		t.Fatalf("the recording differs from itself: %s", difference)
	}
	got := slices.Clone(want)
	var removed, changed map[string]json.RawMessage
	if err := json.Unmarshal(got[0].Facts[0], &removed); err != nil {
		t.Fatal(err)
	}
	got[0].Facts = got[0].Facts[1:]
	last := len(got) - 1
	got[last].Filings = slices.Clone(got[last].Filings)
	if err := json.Unmarshal(got[last].Filings[0], &changed); err != nil {
		t.Fatal(err)
	}
	before := changed["class"]
	changed["class"] = json.RawMessage(`"changed by the comparison test"`)
	encoded, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	got[last].Filings[0] = encoded
	key := func(row map[string]json.RawMessage) string {
		var project, issue string
		if err := json.Unmarshal(row["project_key"], &project); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(row["issue_key"], &issue); err != nil {
			t.Fatal(err)
		}
		return project + "/" + issue
	}
	expected := []string{
		fmt.Sprintf("%s pass, issue_facts: no row of %s, which main wrote", got[0].Pass, key(removed)),
		fmt.Sprintf("%s pass, issue_filings: %s's class is %s, main's is %s", got[last].Pass, key(changed), changed["class"], before),
	}
	if difference := passesDifference(got, want); difference != strings.Join(expected, "\n") {
		t.Errorf("the comparison reports:\n%s\nwant exactly:\n%s", difference, strings.Join(expected, "\n"))
	} else {
		t.Logf("the comparison names both differences:\n%s", difference)
	}
}
