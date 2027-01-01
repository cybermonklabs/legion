package telemetry_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
)

const deployCurrentProject = "DC"

func projectDeploysFixture(t *testing.T) *timelineFixture {
	f := newTimelineFixture(t)
	d := func(hm string) time.Time { return f.at("2026-12-15T" + hm + ":00Z") }
	publish := func(at time.Time, actor model.Actor, payload any, projects ...string) {
		t.Helper()
		for _, project := range projects {
			f.event++
			data, err := json.Marshal(model.Event{ID: f.event, Project: project, Type: "deploy.written", Actor: actor,
				CreatedAt: at, Payload: payload})
			if err != nil {
				t.Fatal(err)
			}
			f.publish = append(f.publish, telemetrytest.Publish{Route: "dispatch-outbox", Event: data})
		}
	}
	written := func(at time.Time, deploy model.Deploy, projects ...string) {
		t.Helper()
		publish(at, deploy.RecordedBy, deploy, projects...)
	}
	selected := func(at time.Time, deploy model.Deploy, current bool) {
		t.Helper()
		data, err := json.Marshal(deploy)
		if err != nil {
			t.Fatal(err)
		}
		payload := map[string]any{}
		if err := json.Unmarshal(data, &payload); err != nil {
			t.Fatal(err)
		}
		payload["current"] = current
		publish(at, deploy.RecordedBy, payload, deployCurrentProject)
	}
	deployer, timeline := session("envoy-workflow-deploys"), model.Actor{Kind: "system", ID: "delivery-timeline"}
	commit := func(digit string) string { return strings.Repeat(digit, 40) }
	run, two, generation := int64(555), 2, int64(4)
	digest, fingerprint := "sha256:"+strings.Repeat("d", 64), "cfg-4"

	written(d("12:00"), model.Deploy{ID: 1, Repo: "acme/widgets", Program: "worker", Commit: commit("1"), DeployedAt: d("12:00"),
		Source: "route", URL: "https://example.com/worker/1", RecordedAt: d("12:00"), RecordedBy: person}, "TL", "PV")
	production := model.Deploy{ID: 2, Repo: "acme/widgets", Program: "delivery", Commit: commit("2"), DeployedAt: d("13:00"),
		Source: "delivery_run", RunID: &run, URL: "https://github.com/acme/widgets/actions/runs/555", RecordedAt: d("13:02"), RecordedBy: timeline}
	written(d("13:02"), production, "TL", "PV")
	production.DeployedAt, production.RunAttempt = d("13:30"), &two
	written(d("13:32"), production, "TL", "PV")
	written(d("14:00"), model.Deploy{ID: 3, Repo: "acme/widgets", Program: "worker", Commit: commit("3"), DeployedAt: d("14:00"),
		Source: "route", RecordedAt: d("14:00"), RecordedBy: deployer, Generation: &generation, ImageDigest: &digest,
		ConfigFingerprint: &fingerprint}, "TL", "PV")
	written(d("15:00"), model.Deploy{ID: 4, Repo: "acme/widgets", Program: "api", Commit: commit("4"), DeployedAt: d("15:00"),
		Source: "route", RecordedAt: d("15:00"), RecordedBy: deployer}, "TL", "PV")
	written(d("15:01"), model.Deploy{ID: 5, Repo: "acme/widgets", Program: "api", Commit: commit("5"), DeployedAt: d("15:00"),
		Source: "route", RecordedAt: d("15:01"), RecordedBy: deployer}, "TL", "PV")
	written(d("16:00"), model.Deploy{ID: 6, Repo: "acme/gadgets", Program: "gizmo", Commit: commit("6"), DeployedAt: d("16:00"),
		Source: "route", RecordedAt: d("16:00"), RecordedBy: deployer}, "TL")
	rocket := func(id int64, program string, deployedAt time.Time) model.Deploy {
		return model.Deploy{ID: id, Repo: "acme/rockets", Program: program, Commit: fmt.Sprintf("%040d", id),
			DeployedAt: deployedAt, Source: "route", RecordedAt: deployedAt, RecordedBy: deployer}
	}
	selected(d("17:01"), rocket(11, "booster", d("17:00")), true)
	selected(d("18:01"), rocket(12, "booster", d("18:00")), false)
	selected(d("18:02"), rocket(13, "booster", d("17:00")), false)
	written(d("19:01"), rocket(14, "lander", d("19:00")), deployCurrentProject)
	written(d("19:02"), rocket(15, "lander", d("19:00")), deployCurrentProject)
	selected(d("20:01"), rocket(16, "capsule", d("20:00")), false)
	selected(d("21:01"), rocket(17, "capsule", d("21:00")), false)
	selected(d("21:30"), rocket(16, "capsule", d("20:00")), true)
	// While a rollout serves an older release beside this one, the older release's rerun can move deploy 21
	// behind deploy 22 and append an event for deploy 21 alone, which says nothing of current; deploy 22's
	// newest event still says current false, as this release wrote it.
	selected(d("22:01"), rocket(21, "fairing", d("22:00")), true)
	selected(d("22:02"), rocket(22, "fairing", d("21:45")), false)
	written(d("22:03"), rocket(21, "fairing", d("21:30")), deployCurrentProject)
	written(d("22:31"), rocket(31, "nozzle", d("22:30")), deployCurrentProject)
	selected(d("23:01"), rocket(32, "nozzle", d("23:00")), false)
	// A write of this release that leaves another deploy current appends an event for its own row alone, with
	// current false. After the older release's rerun it must not make deploy 52's earlier false final again.
	selected(d("23:11"), rocket(51, "shroud", d("22:00")), true)
	selected(d("23:12"), rocket(52, "shroud", d("21:45")), false)
	written(d("23:13"), rocket(51, "shroud", d("21:30")), deployCurrentProject)
	selected(d("23:14"), rocket(53, "shroud", d("21:45")), false)
	// Once this release says a deploy is current after the older release's last write, earlier falses are final.
	selected(d("23:21"), rocket(44, "stage", d("22:00")), false)
	written(d("23:22"), rocket(42, "stage", d("21:00")), deployCurrentProject)
	selected(d("23:23"), rocket(43, "stage", d("22:00")), true)
	return f
}

func projectDeploysStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := migratedStore(t)
	projectDeploysFixture(t).send(store)
	return store
}

func TestEveryDeployOfAProjectsRepositories(t *testing.T) {
	store := projectDeploysStore(t)

	const deploysQuery = "SELECT repo, program, deploy_id, substring(commit_sha, 1, 4), formatDateTime(deployed_at, '%H:%i'), source, run_id, " +
		"run_attempt, url != '', recorded_by, generation, image_digest IS NOT NULL, config_fingerprint, formatDateTime(written_at, '%H:%i'), " +
		"event_id > 0, current FROM events.project_deploys WHERE project = 'TL' ORDER BY repo, program, deploy_id"
	wantDeploys := strings.Join([]string{
		"acme/gadgets\tgizmo\t6\t6666\t16:00\troute\t\\N\t\\N\t0\tsession:envoy-workflow-deploys\t\\N\t0\t\\N\t16:00\t1\t1",
		"acme/widgets\tapi\t4\t4444\t15:00\troute\t\\N\t\\N\t0\tsession:envoy-workflow-deploys\t\\N\t0\t\\N\t15:00\t1\t0",
		"acme/widgets\tapi\t5\t5555\t15:00\troute\t\\N\t\\N\t0\tsession:envoy-workflow-deploys\t\\N\t0\t\\N\t15:01\t1\t1",
		"acme/widgets\tdelivery\t2\t2222\t13:30\tdelivery_run\t555\t2\t1\tsystem:delivery-timeline\t\\N\t0\t\\N\t13:32\t1\t1",
		"acme/widgets\tworker\t1\t1111\t12:00\troute\t\\N\t\\N\t1\tuser:ann@example.com\t\\N\t0\t\\N\t12:00\t1\t0",
		"acme/widgets\tworker\t3\t3333\t14:00\troute\t\\N\t\\N\t0\tsession:envoy-workflow-deploys\t4\t1\tcfg-4\t14:00\t1\t1",
	}, "\n")
	if got := timelineRows(t, store, deploysQuery); got != wantDeploys {
		t.Errorf("events.project_deploys of TL:\n got %s\nwant %s", got, wantDeploys)
	}
	const currentQuery = "SELECT program, substring(commit_sha, 1, 4) FROM events.project_deploys " +
		"WHERE project = 'TL' AND repo = 'acme/widgets' AND current ORDER BY program"
	const wantCurrent = "api\t5555\ndelivery\t2222\nworker\t3333"
	if got := timelineRows(t, store, currentQuery); got != wantCurrent {
		t.Errorf("TL's current deploys of acme/widgets = %q, want %q", got, wantCurrent)
	}
	if got := timelineRows(t, store, "SELECT count() FROM events.project_deploys WHERE project = 'PV'"); got != "5" {
		t.Errorf("events.project_deploys of PV holds %s rows, want 5: each deploy of acme/widgets, and none of acme/gadgets", got)
	}
	currentOf := func(program string) string {
		return "SELECT deploy_id FROM events.project_deploys WHERE project = '" + deployCurrentProject + "' AND program = '" + program + "' AND current"
	}
	for _, program := range []struct{ name, want, why string }{
		{"booster", "11", "the deploy its write made current, not deploy 12 of a later time nor deploy 13 of the same time and a greater id, whose writes did not"},
		{"lander", "15", "of deploys whose events say nothing of current, the greatest deployed_at, then the greatest id"},
		{"capsule", "16", "the deploy whose newest event says current, though its first said not, and not deploy 17 of a later time, whose write did not"},
		{"fairing", "22", "the greatest deployed_at of deploys 21 and 22, as the older release reads current: deploy 22's false is older than that release's " +
			"rewrite of deploy 21, and no write has said a deploy is current since; not deploy 21, which the rewrite moved behind deploy 22"},
		{"nozzle", "31", "deploy 31, whose event says nothing of current and so counts as one the pointer may name; " +
			"not deploy 32 of a later time, whose false this release wrote after the older release's write"},
		{"shroud", "52", "the greatest deployed_at of deploys 51 and 52: deploy 52's false is older than the older release's rewrite of deploy 51, " +
			"and no write has said a deploy is current since; not deploy 51, nor deploy 53 of the same time and a greater id, whose false this " +
			"release wrote after that rewrite"},
		{"stage", "43", "the deploy this release said is current after the older release's last write, so deploy 44's earlier false stays final; " +
			"not deploy 44 of the same time and a greater id"},
	} {
		if got := timelineRows(t, store, currentOf(program.name)); got != program.want {
			t.Errorf("%s's current deploy of %s = %q, want %s: %s", deployCurrentProject, program.name, got, program.want, program.why)
		}
	}

	const pick = "argMaxIf(deploy_id, (deployed_at, deploy_id), eligible)"
	for _, control := range []struct {
		what, from, to, query, want string
	}{
		{"takes the oldest write of each deploy", "argMax(payload, event_id) AS last_payload", "argMin(payload, event_id) AS last_payload",
			deploysQuery, wantDeploys},
		{"breaks a tie of deployed_at by the smaller id", "(deployed_at, deploy_id)", "(deployed_at, -deploy_id)", currentQuery, wantCurrent},
		{"reads no selection fact", pick, "argMax(deploy_id, (deployed_at, deploy_id))", currentOf("booster"), "11"},
		{"counts a write that says nothing of current as not selected", "NOT JSONHas(last_payload, 'current') OR ", "", currentOf("nozzle"), "31"},
		{"reads the selection fact of each deploy's first write", "JSONExtractBool(last_payload, 'current')",
			"JSONExtractBool(argMin(payload, event_id), 'current')", currentOf("capsule"), "16"},
		{"keeps each false final after the older release's rerun", "last_event_id < program_legacy_event_id", "false", currentOf("shroud"), "52"},
		{"reopens a false this release wrote after the older release's last write", "last_event_id < program_legacy_event_id", "true",
			currentOf("nozzle"), "31"},
		{"reopens an earlier false after this release said a deploy is current", " AND program_current_event_id < program_legacy_event_id", "",
			currentOf("stage"), "43"},
	} {
		restore := changedView(t, store, "project_deploys", control.from, control.to)
		if got := timelineRows(t, store, control.query); got == control.want {
			t.Errorf("control: events.project_deploys that %s still answers %q", control.what, got)
		}
		restore()
	}
	if got := timelineRows(t, store, "SELECT count() FROM events.issue_deploys WHERE project = 'TL'"); got != "0" {
		t.Errorf("control: events.issue_deploys, which reads deploy.recorded alone, holds %s of TL's deploys, want none", got)
	}
}

func TestLegionReaderReadsTheDeploysOfAPublicProjectAlone(t *testing.T) {
	store := projectDeploysStore(t)

	const counts = "SELECT (SELECT count() FROM events.project_deploys{suffix} WHERE project = 'TL'), " +
		"(SELECT count() FROM events.project_deploys{suffix} WHERE project = 'PV')"
	public, own := strings.ReplaceAll(counts, "{suffix}", "_public"), strings.ReplaceAll(counts, "{suffix}", "")
	if got, want := store.Query(t, telemetrytest.DispatchReader, own), "6\t5"; got != want {
		t.Errorf("control: legion_dispatch_reader reads %q of the deploys, want %q", got, want)
	}
	if got := store.Query(t, telemetrytest.Reader, public); got != "0\t0" {
		t.Errorf("legion_reader reads %q of the public deploys before TL is marked public, want none", got)
	}
	for _, view := range projectDeploysViews {
		if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events."+view); !telemetry.IsCode(err, accessDenied) {
			t.Errorf("legion_reader reading events.%s = %v, want ACCESS_DENIED", view, err)
		}
	}
	f := newTimelineFixture(t)
	f.event = 90000
	f.dispatch("", "project.access_changed", "2026-12-16T00:00:00Z", person, map[string]any{"visibility": "public"})
	f.send(store)
	if got, want := store.Query(t, telemetrytest.Reader, public), "6\t0"; got != want {
		t.Errorf("legion_reader reads %q of the public deploys once TL is marked public, want %q: TL's and none of PV's", got, want)
	}
}
