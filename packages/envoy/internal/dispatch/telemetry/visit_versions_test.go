package telemetry_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// visitVersionsMigration is the migration that makes events.stage_visit_versions.
const visitVersionsMigration = "schema/20261222063453_stage_visit_versions.up.sql"

// versionsQuery reads the workflow version of each visit of one issue of project TL.
const versionsQuery = "SELECT stage, visit, start_record, workflow_version, base, version_source, missing_reason " +
	"FROM events.stage_visit_versions WHERE project = 'TL' AND issue_key = '%s' ORDER BY started_at, vid"

// Each stage visit's workflow version, against a hand count: TL-71, a farm-run spec-change, has
// five `Stage started` comments: the first with a Role files and a Base line, the second with an
// empty Base line, the third with neither line, the fourth (still open) with an empty Role files
// line and the fifth with a Role files line and no Base line; TL-72, a proof with a Legion step
// record, has a visit no record of which names the role files. A visit whose comment gives both
// commits reads role_files; each other reads missing, with a reason naming each line absent or
// empty, and keeps whichever commit its comment names. The controls: the view made again reading
// the Base line as the version, and the view made again that takes a visit with no Base commit as
// complete, each give another answer; and legion_reader reads no row of TL until a stream event
// marks TL public, then each of them.
func TestEachVisitNamesItsWorkflowVersion(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-14T" + hm + ":00Z" }
	spec, proof := []string{"type:spec-change"}, []string{"type:proof"}
	f.issue("TL-71", "issue.created", d("08:00"), d("08:00"), "todo", spec, []string{}, "")
	f.comment("TL-71", d("08:10"), farm, "Stage started: implementer tl-71-implementer\nSession: ses_i71\nModel: model-a\n"+
		"Role files: aaaa1111aaaa\nBase: bbbb2222bbbb")
	f.comment("TL-71", d("09:00"), farm, "Stage ended: tl-71-implementer, exit 0")
	f.comment("TL-71", d("09:10"), farm, "Stage started: tester tl-71-tester\nSession: ses_t71\nModel: model-a\nRole files: cccc3333cccc\nBase: ")
	f.comment("TL-71", d("09:40"), farm, "Stage ended: tl-71-tester, exit 0")
	f.comment("TL-71", d("09:50"), farm, "Stage started: reviewer tl-71-reviewer\nSession: ses_r71\nModel: model-a")
	f.comment("TL-71", d("10:20"), farm, "Stage ended: tl-71-reviewer, exit 0")
	f.comment("TL-71", d("10:30"), farm, "Stage started: architect tl-71-architect\nSession: ses_a71\nModel: model-a\nRole files: \nBase: bbbb2222bbbb")
	f.comment("TL-71", d("10:40"), farm, "Stage started: merger tl-71-merger\nSession: ses_m71\nModel: model-a\nRole files: dddd4444dddd")
	f.comment("TL-71", d("10:50"), farm, "Stage ended: tl-71-merger, exit 0")
	f.issue("TL-72", "issue.created", d("11:00"), d("11:00"), "todo", proof, []string{}, "")
	f.record("TL-72", d("11:40"), map[string]any{"id": "step-71", "kind": "step", "role": "implementer", "started_at": d("11:05"),
		"ended_at": d("11:40"), "result": "passed", "session": "ses_i72", "attempt": 1})
	f.send(store)
	refreshTimeline(t, store)

	wantFarm := strings.Join([]string{
		"implementer\t1\tstage_started\taaaa1111aaaa\tbbbb2222bbbb\trole_files\t",
		"tester\t1\tstage_started\tcccc3333cccc\t\tmissing\tits Stage started comment has an empty Base line",
		"reviewer\t1\tstage_started\t\t\tmissing\tits Stage started comment has no Role files line and no Base line",
		"architect\t1\tstage_started\t\tbbbb2222bbbb\tmissing\tits Stage started comment has an empty Role files line",
		"merger\t1\tstage_started\tdddd4444dddd\t\tmissing\tits Stage started comment has no Base line",
	}, "\n")
	if got := timelineRows(t, store, on(versionsQuery, "TL-71")); got != wantFarm {
		t.Errorf("events.stage_visit_versions of TL-71:\n got %s\nwant %s", got, wantFarm)
	}
	const wantStep = "implementer\t1\tstep\t\t\tmissing\tno record of the visit names the role files"
	if got := timelineRows(t, store, on(versionsQuery, "TL-72")); got != wantStep {
		t.Errorf("events.stage_visit_versions of TL-72: got %q, want %q", got, wantStep)
	}

	restore := changedVersionsView(t, store, `extract(body, '(?m)^Role files:[ \\t]*(\\S*)')`, `extract(body, '(?m)^Base:[ \\t]*(\\S*)')`)
	if got := timelineRows(t, store, on(versionsQuery, "TL-71")); got == wantFarm {
		t.Errorf("control: events.stage_visit_versions that reads the Base line as the version still gives TL-71's versions")
	}
	restore()
	restore = changedVersionsView(t, store, "s.vid != '' AND role_gap = '' AND base_gap = ''", "s.vid != '' AND role_gap = ''")
	if got := timelineRows(t, store, on(versionsQuery, "TL-71")); got == wantFarm {
		t.Errorf("control: events.stage_visit_versions that takes a visit with no Base commit as complete still gives TL-71's versions")
	}
	restore()

	const public = "SELECT count() FROM events.stage_visit_versions_public WHERE project = 'TL'"
	if got := store.Query(t, telemetrytest.Reader, public); got != "0" {
		t.Errorf("legion_reader reads %s visits of TL before TL is marked public, want none", got)
	}
	if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events.stage_visit_versions"); !telemetry.IsCode(err, accessDenied) {
		t.Errorf("legion_reader reading events.stage_visit_versions = %v, want ACCESS_DENIED", err)
	}
	f = newTimelineFixture(t)
	f.event = 90000
	f.dispatch("", "project.access_changed", d("12:00"), person, map[string]any{"visibility": "public"})
	f.send(store)
	if got := store.Query(t, telemetrytest.Reader, public); got != "6" {
		t.Errorf("control: legion_reader reads %s visits of TL once a stream event marks TL public, want its 6", got)
	}
}

// changedVersionsView makes events.stage_visit_versions again with old replaced by new, as the
// schema login; the replacement must change the text, so a control cannot pass because its rule
// moved. restore makes the view as the migration writes it.
func changedVersionsView(t *testing.T, store *telemetrytest.Store, old, new string) (restore func()) {
	t.Helper()
	text, err := telemetry.SchemaFiles.ReadFile(visitVersionsMigration)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := telemetry.Statements(string(text))
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(statements, func(s string) bool {
		return strings.Contains(s, "CREATE OR REPLACE VIEW events.stage_visit_versions\n")
	})
	if index < 0 {
		t.Fatalf("%s holds no statement making events.stage_visit_versions", visitVersionsMigration)
	}
	original := statements[index]
	if !strings.Contains(original, old) {
		t.Fatalf("control: events.stage_visit_versions' statement holds no %q", old)
	}
	schema := store.Client(telemetrytest.Schema)
	if err := schema.Exec(t.Context(), strings.ReplaceAll(original, old, new)); err != nil {
		t.Fatalf("control: make events.stage_visit_versions with %q: %v", new, err)
	}
	return func() {
		t.Helper()
		if err := schema.Exec(t.Context(), original); err != nil {
			t.Fatalf("restore events.stage_visit_versions: %v", err)
		}
	}
}
