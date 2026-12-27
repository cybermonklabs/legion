package telemetry_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// projectDeploysMigration is the migration of the views these tests read.
const projectDeploysMigration = "20261222073103_project_deploys.up.sql"

// The project deploys fixture: Dispatch's deploy.written of each write of a deploy row, published
// through its outbox on each project that names the deploy's repository, every time set by hand on
// 2026-12-15 so each answer below is a hand count. TL names acme/widgets and acme/gadgets, PV (a
// project not marked public) names acme/widgets alone.
//
//   - Deploy 1: worker at 1111…, deployed 12:00 by ann through the route (written 12:00).
//   - Deploy 2: the delivery timeline's production run 555 at 2222…, its job done at 13:00, attempt
//     unknown (written 13:02); its rerun moves the row to attempt 2, done at 13:30 (written 13:32).
//   - Deploy 3: worker at 3333…, generation 4 with its image digest and config fingerprint,
//     deployed 14:00 by the deploy workflow's session (written 14:00).
//   - Deploys 4 and 5: api at 4444… and 5555…, both deployed 15:00 (written 15:00 and 15:01).
//   - Deploy 6: gizmo at 6666… in acme/gadgets, deployed 16:00 (written on TL alone).
func projectDeploysFixture(t *testing.T) *timelineFixture {
	f := newTimelineFixture(t)
	d := func(hm string) time.Time { return f.at("2026-12-15T" + hm + ":00Z") }
	written := func(at time.Time, deploy displaymodel.Deploy, projects ...string) {
		t.Helper()
		for _, project := range projects {
			f.event++
			data, err := json.Marshal(model.Event{ID: f.event, Project: project, Type: "deploy.written", Actor: deploy.RecordedBy,
				CreatedAt: at, Payload: deploy})
			if err != nil {
				t.Fatal(err)
			}
			f.publish = append(f.publish, telemetrytest.Publish{Route: "dispatch-outbox", Event: data})
		}
	}
	deployer, timeline := session("envoy-workflow-deploys"), model.Actor{Kind: "system", ID: "delivery-timeline"}
	commit := func(digit string) string { return strings.Repeat(digit, 40) }
	run, two, generation := int64(555), 2, int64(4)
	digest, fingerprint := "sha256:"+strings.Repeat("d", 64), "cfg-4"

	written(d("12:00"), displaymodel.Deploy{ID: 1, Repo: "acme/widgets", Program: "worker", Commit: commit("1"), DeployedAt: d("12:00"),
		Source: "route", URL: "https://example.com/worker/1", RecordedAt: d("12:00"), RecordedBy: person}, "TL", "PV")
	production := displaymodel.Deploy{ID: 2, Repo: "acme/widgets", Program: "delivery", Commit: commit("2"), DeployedAt: d("13:00"),
		Source: "delivery_run", RunID: &run, URL: "https://github.com/acme/widgets/actions/runs/555", RecordedAt: d("13:02"), RecordedBy: timeline}
	written(d("13:02"), production, "TL", "PV")
	production.DeployedAt, production.RunAttempt = d("13:30"), &two
	written(d("13:32"), production, "TL", "PV")
	written(d("14:00"), displaymodel.Deploy{ID: 3, Repo: "acme/widgets", Program: "worker", Commit: commit("3"), DeployedAt: d("14:00"),
		Source: "route", RecordedAt: d("14:00"), RecordedBy: deployer, Generation: &generation, ImageDigest: &digest,
		ConfigFingerprint: &fingerprint}, "TL", "PV")
	written(d("15:00"), displaymodel.Deploy{ID: 4, Repo: "acme/widgets", Program: "api", Commit: commit("4"), DeployedAt: d("15:00"),
		Source: "route", RecordedAt: d("15:00"), RecordedBy: deployer}, "TL", "PV")
	written(d("15:01"), displaymodel.Deploy{ID: 5, Repo: "acme/widgets", Program: "api", Commit: commit("5"), DeployedAt: d("15:00"),
		Source: "route", RecordedAt: d("15:01"), RecordedBy: deployer}, "TL", "PV")
	written(d("16:00"), displaymodel.Deploy{ID: 6, Repo: "acme/gadgets", Program: "gizmo", Commit: commit("6"), DeployedAt: d("16:00"),
		Source: "route", RecordedAt: d("16:00"), RecordedBy: deployer}, "TL")
	return f
}

// projectDeploysStore is a migrated store holding the fixture above.
func projectDeploysStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := migratedStore(t)
	projectDeploysFixture(t).send(store)
	return store
}

// TL's deploys against a hand count: six deploys, the rerun's row as its second write left it
// (attempt 2, done 13:30), the newest of each program current, of api's two deployed at one time the
// greater id. So TL's current rows of acme/widgets are api at 5555…, delivery at 2222… and worker at
// 3333…, the lines `dispatch deploys --repo acme/widgets` prints, and no issue of TL needs to check
// a program live for them. The controls: the view made again with the oldest write of each deploy
// gives the rerun's first row; one that breaks a tie of deployed_at by the smaller id makes api's
// 4444… current; and events.issue_deploys, which reads deploy.recorded alone, holds none of them.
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

	for _, control := range []struct {
		what, from, to, query, want string
	}{
		{"takes the oldest write of each deploy", "argMax(payload, event_id) AS last_payload", "argMin(payload, event_id) AS last_payload",
			deploysQuery, wantDeploys},
		{"breaks a tie of deployed_at by the smaller id", "argMax(deploy_id, (deployed_at, deploy_id))",
			"argMax(deploy_id, (deployed_at, -deploy_id))", currentQuery, wantCurrent},
	} {
		restore := changedViewOf(t, store, projectDeploysMigration, "project_deploys", control.from, control.to)
		if got := timelineRows(t, store, control.query); got == control.want {
			t.Errorf("control: events.project_deploys that %s still gives TL's answer", control.what)
		}
		restore()
	}
	if got := timelineRows(t, store, "SELECT count() FROM events.issue_deploys WHERE project = 'TL'"); got != "0" {
		t.Errorf("control: events.issue_deploys, which reads deploy.recorded alone, holds %s of TL's deploys, want none", got)
	}
}

// legion_reader reads none of TL's deploys until TL is marked public, and then
// events.project_deploys_public gives TL's six rows and none of PV's. Control: legion_dispatch_reader
// reads both projects' rows before.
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
