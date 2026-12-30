package telemetry_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const (
	issueLaneOfAA    = "notifications.dispatch.issue.AA.AA-1.issue.updated"
	documentLaneOfAA = "notifications.dispatch.document.AA.design.artifact.version"
	deployLaneOfAA   = "notifications.dispatch.project.AA.deploy.written"
)

func issueFrameOfAA() map[string]any {
	return map[string]any{"project": "AA", "issue_key": "AA-1", "artifact_id": nil, "type": "issue.updated", "payload": map[string]any{"status": "todo"}}
}

func documentFrameOfAA() map[string]any {
	return map[string]any{"project": "AA", "issue_key": nil, "artifact_id": "doc-1", "type": "artifact.version", "payload": map[string]any{"name": "design"}}
}

func deployFrameOfAA(deploy int64, at time.Time) map[string]any {
	return map[string]any{"project": "AA", "issue_key": nil, "artifact_id": nil, "type": "deploy.written", "payload": displaymodel.Deploy{
		ID: deploy, Repo: "acme/widgets", Program: "worker", Commit: strings.Repeat(fmt.Sprint(deploy), 40), DeployedAt: at, Source: "route",
		RecordedAt: at, RecordedBy: person}}
}

func deployFrameOf(project string, deploy int64, at time.Time) map[string]any {
	frame := deployFrameOfAA(deploy, at)
	frame["project"] = project
	return frame
}

func eventLaneRow(t *testing.T, id int64, subject string, frame map[string]any) map[string]string {
	t.Helper()
	event := map[string]any{"id": id, "actor": person}
	maps.Copy(event, frame)
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	identity := fmt.Sprintf("dispatch-%d", id)
	body, err := json.Marshal(contracts.Envelope{EventID: identity, Source: "dispatch", SourceEventID: fmt.Sprint(id), Topic: subject,
		DedupeKey: identity, IssuedAt: 1700000000000, Payload: string(payload)})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"stream": "ENVOY_NOTIFICATIONS", "subject": subject, "body": string(body)}
}

func TestAPrivateLaneEventReachesNoPublicViewOfTheEvents(t *testing.T) {
	store := migratedStore(t)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "AA", Visibility: model.ProjectPublic, EventID: 1},
		{Project: "BB", Visibility: model.ProjectPublic, EventID: 2},
		{Project: "CC", Visibility: model.ProjectPublic, EventID: 3},
		{Project: "DD", Visibility: model.ProjectPublic, EventID: 4},
	}); err != nil {
		t.Fatalf("store the snapshot of AA, BB, CC and DD: %v", err)
	}
	t.Run("while the store still holds its project as public", func(t *testing.T) {
		first := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
		insertPrivateIssueRows(t, store,
			eventLaneRow(t, 99201, issueLaneOfAA, issueFrameOfAA()),
			eventLaneRow(t, 99202, documentLaneOfAA, documentFrameOfAA()),
			eventLaneRow(t, 99203, deployLaneOfAA, deployFrameOfAA(1, first)),
			eventLaneRow(t, 99204, contracts.PrivateSubject("AA", issueLaneOfAA), issueFrameOfAA()),
			eventLaneRow(t, 99205, contracts.PrivateSubject("AA", documentLaneOfAA), documentFrameOfAA()),
			eventLaneRow(t, 99206, contracts.PrivateSubject("AA", deployLaneOfAA), deployFrameOfAA(2, first.Add(time.Hour))),
		)
		const (
			events  = "SELECT event_id FROM events.dispatch_events%s WHERE project_key = 'AA' ORDER BY event_id"
			deploys = "SELECT deploy_id, current FROM events.project_deploys%s WHERE project = 'AA' ORDER BY deploy_id"
			fresh   = "SELECT sum(row_count) FROM events.bus_freshness WHERE stream = 'ENVOY_NOTIFICATIONS' AND lane = 'dispatch'"
		)
		if got, want := store.Query(t, telemetrytest.DispatchReader, fmt.Sprintf(events, "")), "99201\n99202\n99203\n99204\n99205\n99206"; got != want {
			t.Fatalf("the store holds events %q of AA, want each event of both lanes, %q", got, want)
		}
		if got, want := store.Query(t, telemetrytest.DispatchReader, fmt.Sprintf(deploys, "")), "1\t0\n2\t1"; got != want {
			t.Fatalf("the store holds deploys %q of AA, want both, with the private lane's current, %q", got, want)
		}
		for _, view := range []struct{ name, rule, without, read, want string }{
			{"dispatch_events_public", "\n    AND NOT startsWith(subject, 'private.')", "", fmt.Sprintf(events, "_public"), "99201\n99202\n99203"},
			{"dispatch_events_public", "\n    AND NOT startsWith(subject, 'private.')", "", fresh, "3"},
			{"project_deploys_public", "NOT hidden", "1", fmt.Sprintf(deploys, "_public"), "1\t0"},
		} {
			if got := store.Query(t, telemetrytest.Reader, view.read); got != view.want {
				t.Errorf("legion_reader's %s = %q, want the public lane's rows alone, %q", view.read, got, view.want)
			}
			restore := changedView(t, store, view.name, view.rule, view.without)
			if got := store.Query(t, telemetrytest.Reader, view.read); got == view.want {
				t.Errorf("control: with events.%s made without its rule on the subject, %s still answers %q", view.name, view.read, got)
			}
			restore()
		}
	})
	t.Run("as the newest write of a deploy with an earlier public one", func(t *testing.T) {
		const lane = "notifications.dispatch.project.CC.deploy.written"
		first := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
		insertPrivateIssueRows(t, store,
			eventLaneRow(t, 99211, lane, deployFrameOf("CC", 1, first)),
			eventLaneRow(t, 99212, lane, deployFrameOf("CC", 2, first.Add(time.Hour))),
			eventLaneRow(t, 99213, contracts.PrivateSubject("CC", lane), deployFrameOf("CC", 2, first.Add(time.Hour))),
		)
		if got, want := store.Query(t, telemetrytest.DispatchReader, "SELECT deploy_id, event_id, current FROM events.project_deploys WHERE project = 'CC' ORDER BY deploy_id"), "1\t99211\t0\n2\t99213\t1"; got != want {
			t.Fatalf("the store holds deploys %q of CC, want deploy 2 current as its private write left it, %q", got, want)
		}
		for _, control := range []struct{ what, from, to, read, want string }{
			{"picks each deploy's newest write among the public ones alone", "WHERE issue_key = ''", "WHERE NOT startsWith(subject, 'private.') AND issue_key = ''",
				"SELECT count() FROM events.project_deploys_public WHERE project = 'CC' AND deploy_id = 2", "0"},
			{"picks the current deploy among the shown ones alone", "argMax(deploy_id, (deployed_at, deploy_id))", "argMaxIf(deploy_id, (deployed_at, deploy_id), NOT hidden)",
				"SELECT deploy_id, current FROM events.project_deploys_public WHERE project = 'CC' AND deploy_id = 1", "1\t0"},
		} {
			if got := store.Query(t, telemetrytest.Reader, control.read); got != control.want {
				t.Errorf("legion_reader's %s = %q, want %q", control.read, got, control.want)
			}
			restore := changedView(t, store, "project_deploys_public", control.from, control.to)
			if got := store.Query(t, telemetrytest.Reader, control.read); got == control.want {
				t.Errorf("control: events.project_deploys_public that %s still answers %q to %s", control.what, got, control.read)
			}
			restore()
		}
	})
	t.Run("in the later of its two copies, before and after a merge", func(t *testing.T) {
		const (
			lane = "notifications.dispatch.project.DD.deploy.written"
			read = "SELECT deploy_id, current FROM events.project_deploys_public WHERE project = 'DD' ORDER BY deploy_id"
			want = "1\t0"
			rule = "PREWHERE project IN (SELECT project_key FROM events.public_projects)"
		)
		exec := func(statement string) {
			t.Helper()
			if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		exec("SYSTEM STOP MERGES events.dispatch_events")
		private := contracts.PrivateSubject("DD", lane)
		older := deployFrameOf("DD", 1, time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC))
		newer := deployFrameOf("DD", 2, time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC))
		insertPrivateIssueRows(t, store, eventLaneRow(t, 99221, private, older), eventLaneRow(t, 99222, lane, newer))
		insertPrivateIssueRows(t, store, eventLaneRow(t, 99221, lane, older), eventLaneRow(t, 99222, private, newer))
		readWithStored := func(rows string) {
			t.Helper()
			if got := store.Query(t, telemetrytest.DispatchReader, "SELECT count() FROM events.dispatch_events WHERE project = 'DD'"); got != rows {
				t.Fatalf("the store holds %s rows of DD's two events, want %s", got, rows)
			}
			if got := store.Query(t, telemetrytest.Reader, read); got != want {
				t.Errorf("with %s rows of DD's two events, legion_reader's %s = %q, want %q", rows, read, got, want)
			}
		}
		readWithStored("4")
		restore := changedView(t, store, "project_deploys_public", rule, rule+"\n            AND NOT startsWith(subject, 'private.')")
		if got := store.Query(t, telemetrytest.Reader, read); got == want {
			t.Errorf("control: events.project_deploys_public that drops a private copy before FINAL still answers %q to %s", got, read)
		}
		restore()
		exec("SYSTEM START MERGES events.dispatch_events")
		exec("OPTIMIZE TABLE events.dispatch_events FINAL")
		readWithStored("2")
	})
	t.Run("once the store holds its project's switch to private", func(t *testing.T) {
		const read = "SELECT count() FROM events.issue_events_public WHERE project = 'BB'"
		issueOfBB := issueFrameOfAA()
		issueOfBB["project"], issueOfBB["issue_key"] = "BB", "BB-1"
		insertPrivateIssueRows(t, store, eventLaneRow(t, 99601, "notifications.dispatch.issue.BB.BB-1.issue.updated", issueOfBB))
		if got := store.Query(t, telemetrytest.Reader, read); got != "1" {
			t.Fatalf("control: legion_reader reads %s events of public BB, want 1", got)
		}
		insertPrivateIssueRows(t, store, eventLaneRow(t, 99602, contracts.PrivateSubject("BB", "notifications.dispatch.project.BB.project.access_changed"),
			map[string]any{"project": "BB", "issue_key": nil, "artifact_id": nil, "type": "project.access_changed", "payload": map[string]any{"visibility": "private"}}))
		if got := store.Query(t, telemetrytest.Reader, read); got != "0" {
			t.Errorf("legion_reader reads %s events of BB once its switch to private is stored, want none", got)
		}
	})
}

func TestAPrivateLaneEventMakesTheRowOfItsPublicCopy(t *testing.T) {
	store := migratedStore(t)
	t.Run("only on the subject that names it", func(t *testing.T) {
		deploy := deployFrameOfAA(1, time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC))
		documentOfIssue := documentFrameOfAA()
		documentOfIssue["issue_key"] = "AA-1"
		documentOfBB := documentFrameOfAA()
		documentOfBB["project"] = "BB"
		otherEvent := documentFrameOfAA()
		otherEvent["id"] = 1
		const (
			project  = "private.AA.notifications.dispatch.project."
			document = "private.AA.notifications.dispatch.document."
		)
		rows := []struct {
			what, subject string
			frame         map[string]any
			stored        bool
		}{
			{"a project event", project + "AA.deploy.written", deploy, true},
			{"a document event", document + "AA.design.artifact.version", documentFrameOfAA(), true},
			{"a document event that names an issue", document + "AA.design.artifact.version", documentOfIssue, true},
			{"a project event under another project's lane", "private.BB.notifications.dispatch.project.AA.deploy.written", deploy, false},
			{"a document event under another project's lane", "private.BB.notifications.dispatch.document.AA.design.artifact.version", documentFrameOfAA(), false},
			{"a project event on another project's subject", project + "BB.deploy.written", deploy, false},
			{"a document event on another project's subject", document + "BB.design.artifact.version", documentFrameOfAA(), false},
			{"a project event of another type", project + "AA.deploy.recorded", deploy, false},
			{"a document event of another type", document + "AA.design.artifact.created", documentFrameOfAA(), false},
			{"a document event with no slug", document + "AA..artifact.version", documentFrameOfAA(), false},
			{"a document event on the project family", project + "AA.artifact.version", documentFrameOfAA(), false},
			{"a project event on the document family", document + "AA.design.deploy.written", deploy, false},
			{"a document event whose frame names another project", document + "AA.design.artifact.version", documentOfBB, false},
			{"a document event whose frame holds another event's id", document + "AA.design.artifact.version", otherEvent, false},
		}
		const first = 99301
		inserted := make([]map[string]string, len(rows))
		for i, row := range rows {
			inserted[i] = eventLaneRow(t, int64(first+i), row.subject, row.frame)
		}
		insertPrivateIssueRows(t, store, inserted...)
		stored := strings.Fields(store.Query(t, telemetrytest.DispatchReader, "SELECT event_id FROM events.dispatch_events FINAL WHERE event_id BETWEEN 99301 AND 99399 ORDER BY event_id"))
		for i, row := range rows {
			if got := slices.Contains(stored, fmt.Sprint(first+i)); got != row.stored {
				t.Errorf("%s on %s: stored %t, want %t", row.what, row.subject, got, row.stored)
			}
		}
		if got := count(t, store, "SELECT count() FROM events.bus WHERE toUInt64OrZero(JSONExtractString(body, 'source_event_id')) BETWEEN 99301 AND 99399"); got != len(rows) {
			t.Errorf("events.bus holds %d of the %d messages, want each one, also those that make no row", got, len(rows))
		}
	})
	t.Run("in place of the public copy's", func(t *testing.T) {
		for i, event := range []struct {
			subject string
			frame   map[string]any
		}{
			{issueLaneOfAA, issueFrameOfAA()},
			{documentLaneOfAA, documentFrameOfAA()},
			{deployLaneOfAA, deployFrameOfAA(1, time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC))},
		} {
			id := int64(99401 + i)
			read := func(columns string) string {
				t.Helper()
				return store.Query(t, telemetrytest.DispatchReader, fmt.Sprintf("SELECT %s FROM events.dispatch_events FINAL WHERE event_id = %d", columns, id))
			}
			insertPrivateIssueRows(t, store, eventLaneRow(t, id, event.subject, event.frame))
			public := read("* EXCEPT (subject, written_at)")
			if public == "" {
				t.Fatalf("control: the store holds no row of %s", event.subject)
			}
			private := contracts.PrivateSubject("AA", event.subject)
			insertPrivateIssueRows(t, store, eventLaneRow(t, id, private, event.frame))
			if got := read("subject"); got != private {
				t.Fatalf("after the private copy, the store holds subjects %q of the event, want the one row of %s", got, private)
			}
			if got := read("* EXCEPT (subject, written_at)"); got != public {
				t.Errorf("the row of %s:\n got %s\nwant %s", private, got, public)
			}
		}
	})
	t.Run("with the state it was sent under", func(t *testing.T) {
		private := contracts.PrivateSubject("AA", issueLaneOfAA)
		for i, event := range []struct {
			what, subject string
			stamp         map[string]any
			want          string
		}{
			{"a project never switched", issueLaneOfAA, map[string]any{"sent_visibility": "public", "sent_revision": 0}, "public\t0"},
			{"a project switched to private", private, map[string]any{"sent_visibility": "private", "sent_revision": 4}, "private\t4"},
			{"a project private with no switch recorded", private, map[string]any{"sent_visibility": "private", "sent_revision": 0}, "private\t0"},
			{"a private lane event whose reading says public", private, map[string]any{"sent_visibility": "public", "sent_revision": 4}, "public\t4"},
			{"a project public again", issueLaneOfAA, map[string]any{"sent_visibility": "public", "sent_revision": 5}, "public\t5"},
			{"no reading", issueLaneOfAA, nil, "\t\\N"},
			{"a state with no revision", issueLaneOfAA, map[string]any{"sent_visibility": "public"}, "public\t\\N"},
			{"a revision with no state", issueLaneOfAA, map[string]any{"sent_revision": 6}, "\t\\N"},
		} {
			id := int64(99501 + i)
			frame := issueFrameOfAA()
			maps.Copy(frame, event.stamp)
			insertPrivateIssueRows(t, store, eventLaneRow(t, id, event.subject, frame))
			if got := store.Query(t, telemetrytest.DispatchReader, fmt.Sprintf("SELECT sent_visibility, sent_revision FROM events.dispatch_events FINAL WHERE event_id = %d", id)); got != event.want {
				t.Errorf("%s: the row's state and revision = %q, want %q", event.what, got, event.want)
			}
		}
	})
}
