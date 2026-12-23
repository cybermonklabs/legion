package telemetry_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The versions, prompts, releases and blockers fixture, in project TL, published through each
// producer's own route (Dispatch's outbox, the listener's publish route for the worker lane), every
// time set by hand so each number below is a hand count:
//
//   - TL-7, 2026-12-13: its spec's first version with the issue at 09:00, two later spec versions
//     (09:30, and 10:00 by two authors, which a second event at 10:05 names again), its plan
//     created at 10:30 and changed at 11:00, and a Verification document, which is neither. Its
//     implementer session ses_i7 gets five deliveries: dA sent twice, each send answered sent (the
//     shim answers a re-send from its record); dB accepted then refused, sent again, unanswered and
//     then confirmed by the worker's result; dC unanswered (unknown); dD refused; dE a send error.
//     Launched fresh under legion-v60.0.0 at 11:50, its pod released at 13:30 and 15:00, resumed
//     under its own id at 14:00 (legion-v61.0.0) and ended at 15:30; ses_i7b resumes it at 16:00,
//     and ses_i7c resumes ses_i7b at 17:00, both under legion-v61.0.0. A tester (12:10) and a
//     reviewer (16:30) launch fresh under legion-v61.0.0; ses_r7 resumes the tester at 18:00 under
//     legion-v62.0.0, and ses_x7 at 19:00 resumes ses_gone, which the lane never saw launched.
//   - TL-8, whose creation is older than the store: two spec versions known by the document's
//     name, and a notes document, which is neither.
//   - TL-9 to TL-15, 2026-12-14: TL-9 is done at 15:00. TL-10 waits on it 09:00-12:00 and
//     13:00-15:00 (it is out of the set 12:00-13:00, and in it still while TL-9 is done until
//     TL-10's own done at 16:00): 5 hours. TL-11, filed at 10:00 blocked by TL-9 and TL-12 (an
//     issue the store holds no event of), is done 14:00-14:30 and done again at 15:30: 4.5 hours on
//     TL-9 and 5 on TL-12. TL-14 waits on TL-12 from 09:00 and is never done. TL-15 waits on PV-1,
//     an issue of a project not marked public.
func versionsBlockersIssues(t *testing.T) *timelineFixture {
	f := newTimelineFixture(t)
	d := func(day, hm string) string { return "2026-12-" + day + "T" + hm + ":00Z" }
	arch, plan := session("ses_arch7"), session("ses_plan7")
	version := func(issue, when string, actor model.Actor, artifact, name string, number int, authors ...model.Actor) {
		f.dispatch(issue, "artifact.version", when, actor, map[string]any{"artifact_id": artifact, "name": name,
			"version": model.Version{Number: number, Authors: authors, CreatedAt: f.at(when)}})
	}
	created := func(issue, when string, actor model.Actor, artifact, name, slug, role string) {
		f.dispatch(issue, "artifact.created", when, actor, map[string]any{"artifact": model.Artifact{ID: artifact, IssueKey: &issue,
			Project: timelineProject, RefKey: issue + "/artifact/" + slug, Slug: slug, Name: name, Kind: "doc", Role: role,
			CreatedBy: actor, CreatedAt: f.at(when), Versions: []model.Version{{Number: 1, Authors: []model.Actor{actor}, CreatedAt: f.at(when)}}}})
	}
	proof := []string{"type:proof"}

	// TL-7's documents. issue.created carries the whole issue, its spec named as primary_artifact_id.
	f.dispatch("TL-7", "issue.created", d("13", "09:00"), person, map[string]any{"key": "TL-7", "title": "TL-7 title", "status": "todo",
		"labels": proof, "blocked_by": []string{}, "assignee": "ann@example.com", "created_at": d("13", "09:00"), "primary_artifact_id": "spec-7"})
	version("TL-7", d("13", "09:30"), arch, "spec-7", "spec.md", 2, arch)
	version("TL-7", d("13", "10:00"), person, "spec-7", "spec.md", 3, person, arch)
	version("TL-7", d("13", "10:05"), person, "spec-7", "spec.md", 3, person, arch)
	created("TL-7", d("13", "10:30"), plan, "plan-7", "plan.md", "plan-md", model.ArtifactRolePlan)
	created("TL-7", d("13", "10:40"), plan, "verif-7", "verification.md", "verification-md", model.ArtifactRoleVerification)
	version("TL-7", d("13", "11:00"), plan, "plan-7", "plan.md", 2, plan)
	version("TL-7", d("13", "11:10"), plan, "verif-7", "verification.md", 2, plan)
	version("TL-8", d("13", "09:00"), arch, "spec-8", "spec.md", 4, arch)
	version("TL-8", d("13", "09:10"), arch, "spec-8", "spec.md", 5, arch)
	version("TL-8", d("13", "09:20"), arch, "notes-8", "notes.md", 2, arch)

	// TL-7's worker lane.
	lane := func(kind, session, role string, fields ...any) map[string]any {
		event := map[string]any{"kind": kind, "issue": "TL-7", "role": role, "session": session}
		for i := 0; i+1 < len(fields); i += 2 {
			event[fields[i].(string)] = fields[i+1]
		}
		return event
	}
	launch := func(session, role, release, start, resumes string) map[string]any {
		event := lane("launch", session, role, "model", "@default", "release", release, "start", start)
		if resumes != "" {
			event["resumes"] = resumes
		}
		return event
	}
	prompt := func(kind, delivery, send string, fields ...any) map[string]any {
		return lane(kind, "ses_i7", "implementer", append([]any{"delivery", delivery, "send", send}, fields...)...)
	}
	f.worker(d("13", "11:50"), launch("ses_i7", "implementer", "legion-v60.0.0", "fresh", ""))
	f.worker(d("13", "12:00"), prompt("prompt", "dA", "dA.s1", "reason", "implementer start"), prompt("prompt_result", "dA", "dA.s1", "outcome", "sent"))
	f.worker(d("13", "12:01"), prompt("prompt", "dA", "dA.s2", "reason", "retry of implementer start"), prompt("prompt_result", "dA", "dA.s2", "outcome", "sent"))
	f.worker(d("13", "12:10"), launch("ses_t7", "tester", "legion-v61.0.0", "fresh", ""))
	f.worker(d("13", "12:30"), prompt("prompt", "dB", "dB.s1", "reason", "wait due: w1"), prompt("prompt_result", "dB", "dB.s1", "outcome", "sent"))
	f.worker(d("13", "12:31"), prompt("prompt_refused", "dB", "dB.s1", "reason", "agent_busy"))
	f.worker(d("13", "12:40"), prompt("prompt", "dB", "dB.s2", "reason", "retry of wait due: w1"))
	f.worker(d("13", "12:41"), prompt("prompt_result", "dB", "dB.s2", "outcome", "timeout"))
	f.worker(d("13", "12:45"), prompt("prompt_confirmed", "dB", "dB.s2"))
	f.worker(d("13", "13:00"), prompt("prompt", "dC", "dC.s1", "reason", "implementing phase task"), prompt("prompt_result", "dC", "dC.s1", "outcome", "timeout"))
	f.worker(d("13", "13:10"), prompt("prompt", "dD", "dD.s1", "reason", "implementing phase task"), prompt("prompt_result", "dD", "dD.s1", "outcome", "refused"))
	f.worker(d("13", "13:20"), prompt("prompt", "dE", "dE.s1", "reason", "implementing phase task"), prompt("prompt_result", "dE", "dE.s1", "outcome", "context canceled"))
	f.worker(d("13", "13:30"), lane("release", "ses_i7", "implementer", "pod", "pod-1"))
	f.worker(d("13", "14:00"), launch("ses_i7", "implementer", "legion-v61.0.0", "resume", "ses_i7"))
	f.worker(d("13", "15:00"), lane("release", "ses_i7", "implementer", "pod", "pod-2"))
	f.worker(d("13", "15:30"), lane("end", "ses_i7", "implementer"))
	f.worker(d("13", "16:00"), launch("ses_i7b", "implementer", "legion-v61.0.0", "resume", "ses_i7"))
	f.worker(d("13", "16:30"), launch("ses_rev7", "reviewer", "legion-v61.0.0", "fresh", ""))
	f.worker(d("13", "17:00"), launch("ses_i7c", "implementer", "legion-v61.0.0", "resume", "ses_i7b"))
	f.worker(d("13", "18:00"), launch("ses_r7", "tester", "legion-v62.0.0", "resume", "ses_t7"))
	f.worker(d("13", "19:00"), launch("ses_x7", "implementer", "legion-v62.0.0", "resume", "ses_gone"))

	// The blockers.
	f.issue("TL-9", "issue.created", d("14", "08:00"), d("14", "08:00"), "todo", proof, []string{}, "")
	f.issue("TL-9", "issue.updated", d("14", "09:00"), d("14", "08:00"), "in_progress", proof, []string{}, "")
	f.issue("TL-9", "issue.closed", d("14", "15:00"), d("14", "08:00"), "done", proof, []string{}, "")
	f.issue("TL-10", "issue.created", d("14", "08:00"), d("14", "08:00"), "todo", proof, []string{}, "")
	f.issue("TL-10", "issue.updated", d("14", "09:00"), d("14", "08:00"), "todo", proof, []string{"TL-9"}, "")
	f.issue("TL-10", "issue.updated", d("14", "12:00"), d("14", "08:00"), "todo", proof, []string{}, "")
	f.issue("TL-10", "issue.updated", d("14", "13:00"), d("14", "08:00"), "todo", proof, []string{"TL-9"}, "")
	f.issue("TL-10", "issue.closed", d("14", "16:00"), d("14", "08:00"), "done", proof, []string{"TL-9"}, "")
	f.issue("TL-11", "issue.created", d("14", "10:00"), d("14", "10:00"), "todo", proof, []string{"TL-12", "TL-9"}, "")
	f.issue("TL-11", "issue.updated", d("14", "14:00"), d("14", "10:00"), "done", proof, []string{"TL-12", "TL-9"}, "")
	f.issue("TL-11", "issue.updated", d("14", "14:30"), d("14", "10:00"), "in_progress", proof, []string{"TL-12", "TL-9"}, "")
	f.issue("TL-11", "issue.updated", d("14", "15:30"), d("14", "10:00"), "done", proof, []string{"TL-12", "TL-9"}, "")
	f.issue("TL-14", "issue.created", d("14", "09:00"), d("14", "09:00"), "todo", proof, []string{"TL-12"}, "")
	f.issue("TL-15", "issue.created", d("14", "09:00"), d("14", "09:00"), "todo", proof, []string{"PV-1"}, "")
	f.issue("TL-15", "issue.closed", d("14", "10:00"), d("14", "09:00"), "done", proof, []string{"PV-1"}, "")
	return f
}

// versionsBlockersMigration is the migration of the views these tests read.
const versionsBlockersMigration = "20261222063651_versions_prompts_blockers.up.sql"

// versionsBlockersStore is a migrated store holding the fixture above, its blocker waits stored by
// a refresh after it (refreshBlockers), the refreshes' schedules held.
func versionsBlockersStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := migratedStore(t)
	holdBlockerRefreshes(t, store)
	versionsBlockersIssues(t).send(store)
	refreshBlockers(t, store)
	return store
}

// versionsRefill is what an agent runs once on a store whose events.issue_facts held rows before the
// migration (REFERENCE.md, "Document versions, prompts, releases and blockers").
var versionsRefill = []string{
	"INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at)\n" +
		"SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at\n" +
		"FROM events.dispatch_events WHERE issue_key != '' AND type IN ('issue.created', 'artifact.created', 'artifact.version')",
	"INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, source_rank)\n" +
		"SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, 0\n" +
		"FROM events.dispatch_events_history\n" +
		"WHERE issue_key != '' AND type IN ('issue.created', 'artifact.created', 'artifact.version')\n" +
		"    AND event_id NOT IN (SELECT event_id FROM events.dispatch_events)",
}

// TL-7's spec and plan versions and TL-8's, against a hand count: the spec's first version is the
// issue's creation, a version two events name counts once, the Verification and notes documents are
// neither, and a document whose creation the store lacks is known by its name. Each control is the
// view made again with one rule broken. Then the rows stored before the migration's columns: with
// the columns made again over stored rows, the versions read only the creation, and the agent's
// refill (REFERENCE.md) gives them back.
func TestTheSpecAndPlanVersionsOfAnIssue(t *testing.T) {
	store := versionsBlockersStore(t)

	const versionsQuery = "SELECT document, artifact_id, version, formatDateTime(at, '%H:%i'), name, author, authors " +
		"FROM events.document_versions WHERE project = 'TL' AND issue_key = 'TL-7' ORDER BY document DESC, version"
	wantVersions := strings.Join([]string{
		"spec\tspec-7\t1\t09:00\t\tuser:ann@example.com\t['user:ann@example.com']",
		"spec\tspec-7\t2\t09:30\tspec.md\tsession:ses_arch7\t['session:ses_arch7']",
		"spec\tspec-7\t3\t10:00\tspec.md\tuser:ann@example.com\t['user:ann@example.com','session:ses_arch7']",
		"plan\tplan-7\t1\t10:30\tplan.md\tsession:ses_plan7\t['session:ses_plan7']",
		"plan\tplan-7\t2\t11:00\tplan.md\tsession:ses_plan7\t['session:ses_plan7']",
	}, "\n")
	if got := timelineRows(t, store, versionsQuery); got != wantVersions {
		t.Errorf("events.document_versions of TL-7:\n got %s\nwant %s", got, wantVersions)
	}
	const countsQuery = "SELECT issue_key, spec_versions, plan_versions, spec_latest, plan_latest, formatDateTime(spec_changed_at, '%H:%i'), " +
		"formatDateTime(plan_changed_at, '%H:%i') FROM events.document_versions_by_issue WHERE project = 'TL' AND issue_key IN ('TL-7', 'TL-8') ORDER BY issue_key"
	const wantCounts = "TL-7\t3\t2\t3\t2\t10:00\t11:00\nTL-8\t2\t0\t5\t0\t09:10\t\\N"
	if got := timelineRows(t, store, countsQuery); got != wantCounts {
		t.Errorf("events.document_versions_by_issue of TL-7 and TL-8:\n got %q\nwant %q", got, wantCounts)
	}
	for _, control := range []struct {
		what         string
		replacements []string
	}{
		{"reads no issue.created", []string{"type IN ('issue.created', 'artifact.created', 'artifact.version')", "type IN ('artifact.created', 'artifact.version')"}},
		{"counts a version each event names", []string{"GROUP BY project, issue_key, document, artifact_id, version\n", "GROUP BY project, issue_key, document, artifact_id, version, event_id\n"}},
		{"knows no document by its name", []string{"e.4 = 'spec.md', 'spec', e.4 = 'plan.md', 'plan', ''", "''"}},
		{"finds the spec by its creation event alone", []string{"e.3 = 'issue.created' OR spec, 'spec'", "e.3 = 'issue.created', 'spec'"}},
	} {
		restore := changedView(t, store, "document_versions", control.replacements...)
		if got := timelineRows(t, store, countsQuery); got == wantCounts {
			t.Errorf("control: events.document_versions that %s still gives %q", control.what, got)
		}
		restore()
	}

	admin, schema := store.Client(telemetrytest.Admin), store.Client(telemetrytest.Schema)
	for _, statement := range []string{
		"ALTER TABLE events.issue_facts DROP COLUMN version_authors, DROP COLUMN version_number, DROP COLUMN artifact_role, " +
			"DROP COLUMN artifact_name, DROP COLUMN artifact_id SETTINGS alter_sync = 2",
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := schema.Exec(t.Context(), migrationStatement(t, versionsBlockersMigration, "ALTER TABLE events.issue_facts\n")); err != nil {
		t.Fatalf("make the document columns again over stored rows: %v", err)
	}
	const wantStored = "TL-7\t1\t0\t1\t0\t09:00\t\\N"
	if got := timelineRows(t, store, countsQuery); got != wantStored {
		t.Errorf("control: events.document_versions_by_issue over rows stored before the columns: got %q, want %q, the spec's creation alone", got, wantStored)
	}
	for _, statement := range versionsRefill {
		if err := schema.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if got := timelineRows(t, store, countsQuery); got != wantCounts {
		t.Errorf("events.document_versions_by_issue after the agent's refill: got %q, want %q", got, wantCounts)
	}
}

// One issue whose sessions upload many documents of no role (production's INFRA-7443 holds 9,805)
// reads in memory that grows with its events, not with their square: TL-90, filed with its spec and
// given 2,500 documents of no role and a second version of each, stored in events.issue_facts, reads
// as its spec's one version through events.document_versions in under 64 MiB, as the query log
// counts it (8 MiB on a dev box, 7 MiB on CI's ClickHouse 26.8.34.13). Control: the view of
// 20261222063651_versions_prompts_blockers, made again in the control database, gives the same row
// in more than 256 MiB (402 MiB on a dev box) or fails at a memory limit (code 241, as on CI's server
// of an 858,993,459-byte cap), as it looked each event's document up in a copy of the issue's every
// document id; any other failure of it fails the test.
func TestTheDocumentVersionsOfAnIssueReadInLinearMemory(t *testing.T) {
	store := versionsBlockersStore(t)
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range []string{
		"INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at) " +
			"VALUES (39999999, 'issue.created', 'TL', 'TL-90', 'user', 'ann@example.com', '2026-12-15 00:00:00', " +
			"'{\"primary_artifact_id\":\"spec-90\",\"status\":\"todo\",\"labels\":[]}', now64(3))",
		"INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at) " +
			"SELECT 40000000 + number, 'artifact.created', 'TL', 'TL-90', 'session', 'ses_e90', toDateTime64('2026-12-15 00:00:00', 3, 'UTC') + number, " +
			"concat('{\"artifact\":{\"id\":\"ev-', toString(number), '\",\"name\":\"evidence.md\",\"role\":\"\",\"versions\":[{\"number\":1,\"authors\":[]}]}}'), " +
			"now64(3) FROM numbers(2500)",
		"INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at) " +
			"SELECT 41000000 + number, 'artifact.version', 'TL', 'TL-90', 'session', 'ses_e90', toDateTime64('2026-12-16 00:00:00', 3, 'UTC') + number, " +
			"concat('{\"artifact_id\":\"ev-', toString(number), '\",\"name\":\"evidence.md\",\"version\":{\"number\":2,\"authors\":[]}}'), " +
			"now64(3) FROM numbers(2500)",
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	store.CreateControlDatabase(t)
	old := strings.Replace(migrationStatement(t, versionsBlockersMigration, "CREATE OR REPLACE VIEW events.document_versions\n"),
		"VIEW events.document_versions\n", "VIEW control.document_versions\n", 1)
	if err := admin.Exec(t.Context(), old); err != nil {
		t.Fatalf("make control.document_versions: %v", err)
	}
	// read reads TL-90's versions through view as the admin login and answers its rows and the
	// memory the query log gives the read, in MiB, which the log can take a moment after the answer:
	// each try flushes the logs and reads again. A read that fails answers its error alone.
	read := func(view string) (string, int, error) {
		t.Helper()
		comment := "document-versions-" + uuid.NewString()
		rows, err := admin.Query(t.Context(), "SELECT document, artifact_id, version FROM "+view+" WHERE project = 'TL' AND issue_key = 'TL-90' "+
			"SETTINGS log_comment = '"+comment+"', max_threads = 2, max_memory_usage = 800000000 FORMAT TabSeparated")
		if err != nil {
			return "", 0, err
		}
		return strings.TrimSuffix(rows, "\n"), testwait.Until(t, "the query log's row of the read "+comment, func() (int, bool) {
			if err := admin.Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
				t.Fatal(err)
			}
			got := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT intDiv(memory_usage, 1048576) FROM system.query_log WHERE type = 'QueryFinish' AND log_comment = '"+comment+"'"))
			if len(got) == 0 {
				return 0, false
			}
			mib, err := strconv.Atoi(got[0])
			if err != nil {
				t.Fatal(err)
			}
			return mib, true
		}), nil
	}
	const want = "spec\tspec-90\t1"
	rows, mib, err := read("events.document_versions")
	if err != nil {
		t.Fatalf("read TL-90's versions through events.document_versions: %v", err)
	}
	t.Logf("TL-90's versions read in %d MiB", mib)
	if rows != want || mib >= 64 {
		t.Errorf("events.document_versions of TL-90 gives %q in %d MiB, want %q in under 64 MiB", rows, mib, want)
	}
	// The control's read either finishes in more than 256 MiB or fails at a memory limit (the
	// query's or the server's: CI's server, capped at 858,993,459 bytes, refuses it); any other
	// failure fails the test.
	rows, mib, err = read("control.document_versions")
	switch {
	case telemetry.IsCode(err, memoryLimitExceeded):
		t.Logf("control: the view before 20261223150000_document_versions_linear fails to read TL-90's versions at a memory limit: %v", err)
	case err != nil:
		t.Errorf("control: the view before the linear one fails to read TL-90's versions with %v, want more than 256 MiB or a memory limit (code %d)", err, memoryLimitExceeded)
	default:
		t.Logf("control: the view before 20261223150000_document_versions_linear reads TL-90's versions in %d MiB", mib)
		if rows != want || mib <= 256 {
			t.Errorf("control: the view before the linear one gives %q in %d MiB, want %q in more than 256 MiB or a memory limit (code %d)", rows, mib, want, memoryLimitExceeded)
		}
	}
}

// TL-7's delivered prompts against a hand count: dA, sent twice and answered sent twice, is one
// delivery; dB, whose first send the worker refused after accepting it, is delivered by its second
// send's confirmation; dC (unknown), dD (refused) and dE (a send error) are not delivered. The
// controls: counting sends reads 2 for dA, and the view made again by send counts 3 prompts; made
// again with no refusal rule, it takes dB's refused send as delivered.
func TestThePromptsCountDeliveriesNotSends(t *testing.T) {
	store := versionsBlockersStore(t)

	const promptsQuery = "SELECT role, session, delivery, reason, formatDateTime(prompted_at, '%H:%i'), formatDateTime(delivered_at, '%H:%i'), " +
		"outcome, sends, delivered_sends FROM events.prompts WHERE project = 'TL' AND issue_key = 'TL-7' ORDER BY delivery"
	wantPrompts := strings.Join([]string{
		"implementer\tses_i7\tdA\timplementer start\t12:00\t12:00\tsent\t2\t2",
		"implementer\tses_i7\tdB\twait due: w1\t12:30\t12:45\tconfirmed\t2\t1",
	}, "\n")
	if got := timelineRows(t, store, promptsQuery); got != wantPrompts {
		t.Errorf("events.prompts of TL-7:\n got %s\nwant %s", got, wantPrompts)
	}
	const sessionQuery = "SELECT role, session, prompts, formatDateTime(first_delivered_at, '%H:%i'), formatDateTime(last_delivered_at, '%H:%i'), reasons " +
		"FROM events.prompts_by_session WHERE project = 'TL' AND issue_key = 'TL-7'"
	const wantSession = "implementer\tses_i7\t2\t12:00\t12:45\t{'implementer start':1,'wait due: w1':1}"
	if got := timelineRows(t, store, sessionQuery); got != wantSession {
		t.Errorf("events.prompts_by_session of TL-7: got %q, want %q", got, wantSession)
	}
	const sendsQuery = "SELECT uniqExact(JSONExtractString(event, 'send')) FROM events.legion_worker_events FINAL " +
		"WHERE project = 'TL' AND issue_key = 'TL-7' AND kind = 'prompt' AND JSONExtractString(event, 'delivery') = 'dA'"
	if got := timelineRows(t, store, sendsQuery); got != "2" {
		t.Errorf("control: dA's sends counted read %s, want 2 for its one delivery", got)
	}
	restore := changedViewOf(t, store, versionsBlockersMigration, "prompts", "    GROUP BY project, issue_key, delivery\n", "    GROUP BY project, issue_key, delivery, send\n")
	if got := timelineRows(t, store, sessionQuery); got == wantSession {
		t.Errorf("control: events.prompts that counts sends still gives ses_i7 %q", got)
	}
	restore()
	restore = changedViewOf(t, store, versionsBlockersMigration, "prompts",
		"countIf(kind = 'prompt_refused' OR (kind = 'prompt_result' AND outcome NOT IN ('sent', 'timeout', 'closed'))) = 0\n                AND ", "")
	if got := timelineRows(t, store, promptsQuery); got == wantPrompts {
		t.Errorf("control: events.prompts with no refusal rule still gives TL-7's prompts %q", got)
	}
	restore()
}

// TL-7's worker sessions against a hand count: ses_i7, launched fresh and resumed under its own id,
// loaded its fresh launch's legion-v60.0.0 and was released twice; ses_i7b and ses_i7c, one and two
// resumes links from it, loaded legion-v60.0.0 too, though launched under legion-v61.0.0; ses_x7's
// chain reaches no fresh launch and reads empty (the control of the rule). The release windows of
// 2026-12-13 have no row for legion-v62.0.0, under which no session launched fresh, and the window
// from 12:00 to 17:00 has none for legion-v60.0.0, whose only fresh launch (11:50) falls before it,
// though ses_i7b, resumed in it at 16:00, loaded it. The controls: a walk of one step loses
// ses_i7c's release; the windows by each session's own launch release give a row for
// legion-v62.0.0; and the windows that keep a release with no fresh launch in the window give
// legion-v60.0.0 a row from 12:00 to 17:00.
func TestTheReleaseAResumedSessionLoaded(t *testing.T) {
	store := versionsBlockersStore(t)

	const releasesQuery = "SELECT role, session, formatDateTime(launched_at, '%H:%i'), start, resumes, launch_release, loaded_release, loaded_from, " +
		"formatDateTime(loaded_at, '%H:%i'), idle_releases, arrayMap(x -> formatDateTime(x, '%H:%i'), released_at), pods, formatDateTime(ended_at, '%H:%i') " +
		"FROM events.session_releases WHERE project = 'TL' AND issue_key = 'TL-7' ORDER BY launched_at"
	wantReleases := strings.Join([]string{
		"implementer\tses_i7\t11:50\tfresh\t\tlegion-v60.0.0\tlegion-v60.0.0\tses_i7\t11:50\t2\t['13:30','15:00']\t['pod-1','pod-2']\t15:30",
		"tester\tses_t7\t12:10\tfresh\t\tlegion-v61.0.0\tlegion-v61.0.0\tses_t7\t12:10\t0\t[]\t[]\t\\N",
		"implementer\tses_i7b\t16:00\tresume\tses_i7\tlegion-v61.0.0\tlegion-v60.0.0\tses_i7\t11:50\t0\t[]\t[]\t\\N",
		"reviewer\tses_rev7\t16:30\tfresh\t\tlegion-v61.0.0\tlegion-v61.0.0\tses_rev7\t16:30\t0\t[]\t[]\t\\N",
		"implementer\tses_i7c\t17:00\tresume\tses_i7b\tlegion-v61.0.0\tlegion-v60.0.0\tses_i7\t11:50\t0\t[]\t[]\t\\N",
		"tester\tses_r7\t18:00\tresume\tses_t7\tlegion-v62.0.0\tlegion-v61.0.0\tses_t7\t12:10\t0\t[]\t[]\t\\N",
		"implementer\tses_x7\t19:00\tresume\tses_gone\tlegion-v62.0.0\t\t\t\\N\t0\t[]\t[]\t\\N",
	}, "\n")
	if got := timelineRows(t, store, releasesQuery); got != wantReleases {
		t.Errorf("events.session_releases of TL-7:\n got %s\nwant %s", got, wantReleases)
	}
	restore := changedViewOf(t, store, versionsBlockersMigration, "session_releases", "range(length(sessions)), x.1)", "range(1), x.1)")
	if got := timelineRows(t, store, releasesQuery); got == wantReleases {
		t.Errorf("control: events.session_releases that walks one resumes link still gives TL-7's sessions")
	}
	restore()

	const windowsQuery = "SELECT release, formatDateTime(first_launch_at, '%H:%i'), formatDateTime(last_launch_at, '%H:%i'), fresh_launches, sessions, sessions_by_role " +
		"FROM events.release_windows(issues = 'TL-%', since = '2026-12-13 00:00:00', until = '2026-12-14 00:00:00') ORDER BY release"
	const wantWindows = "legion-v60.0.0\t11:50\t11:50\t1\t3\t{'implementer':3}\nlegion-v61.0.0\t12:10\t16:30\t2\t3\t{'reviewer':1,'tester':2}"
	if got := timelineRows(t, store, windowsQuery); got != wantWindows {
		t.Errorf("events.release_windows of TL on 2026-12-13:\n got %q\nwant %q", got, wantWindows)
	}
	const afternoonQuery = "SELECT release, formatDateTime(first_launch_at, '%H:%i'), formatDateTime(last_launch_at, '%H:%i'), fresh_launches, sessions, sessions_by_role " +
		"FROM events.release_windows(issues = 'TL-%', since = '2026-12-13 12:00:00', until = '2026-12-13 17:00:00') ORDER BY release"
	const wantAfternoon = "legion-v61.0.0\t12:10\t16:30\t2\t2\t{'reviewer':1,'tester':1}"
	if got := timelineRows(t, store, afternoonQuery); got != wantAfternoon {
		t.Errorf("events.release_windows of TL from 12:00 to 17:00: got %q, want %q", got, wantAfternoon)
	}
	if _, err := store.Client(telemetrytest.DispatchReader).Query(t.Context(), "SELECT count() FROM events.release_windows(issues = 'TL', since = '2026-12-13 00:00:00', until = '2026-12-14 00:00:00')"); err == nil {
		t.Errorf("events.release_windows takes the pattern 'TL', which names no issue key, want a refusal")
	}
	restore = changedViewOf(t, store, versionsBlockersMigration, "release_windows", "loaded_release", "launch_release", "\nHAVING fresh_launches > 0", "")
	if got := timelineRows(t, store, windowsQuery); !strings.Contains(got, "legion-v62.0.0") {
		t.Errorf("control: events.release_windows by each session's launch release gives no row of legion-v62.0.0: %q", got)
	}
	restore()
	restore = changedViewOf(t, store, versionsBlockersMigration, "release_windows", "\nHAVING fresh_launches > 0", "")
	if got := timelineRows(t, store, afternoonQuery); !strings.Contains(got, "legion-v60.0.0") {
		t.Errorf("control: events.release_windows that keeps a release with no fresh launch in the window gives no row of legion-v60.0.0 from 12:00 to 17:00: %q", got)
	}
	restore()
}

// The hours TL-10 and TL-11 waited on TL-9, against a hand sum: TL-10's 3 + 2 hours, TL-11's 4 + 0.5,
// 9.5 in all; TL-11's 4 + 1 hours on TL-12, which the store holds no event of, TL-14's open wait on
// it, clipped to the window, and TL-15's hour on PV-1. The controls: a snapshot of rules that ignore
// the blocker's done, or the waiter's, gives TL-9 another sum. Every read is bounded by the sort key
// of the stored waits (20261223110000_blocker_waits_stored): 2,000 old issue events of another
// project, each naming a blocker, stored by a refresh, add fewer than 1,000 rows to what the summary
// reads, where the view made again to read every project's stored waits reads at least 1,000 more
// (the control).
func TestTheHoursIssuesWaitedOnABlocker(t *testing.T) {
	store := versionsBlockersStore(t)

	const waitsQuery = "SELECT issue_key, blocker_key, blocker_known, formatDateTime(from_at, '%H:%i'), formatDateTime(to_at, '%H:%i'), hours, open " +
		"FROM events.issue_blocker_waits(issues = 'TL-%') WHERE issue_key IN ('TL-10', 'TL-11') ORDER BY issue_key, blocker_key, from_at"
	wantWaits := strings.Join([]string{
		"TL-10\tTL-9\t1\t09:00\t12:00\t3\t0",
		"TL-10\tTL-9\t1\t13:00\t15:00\t2\t0",
		"TL-11\tTL-12\t0\t10:00\t14:00\t4\t0",
		"TL-11\tTL-12\t0\t14:30\t15:30\t1\t0",
		"TL-11\tTL-9\t1\t10:00\t14:00\t4\t0",
		"TL-11\tTL-9\t1\t14:30\t15:00\t0.5\t0",
	}, "\n")
	if got := timelineRows(t, store, waitsQuery); got != wantWaits {
		t.Errorf("events.issue_blocker_waits of TL-10 and TL-11:\n got %s\nwant %s", got, wantWaits)
	}
	if got, want := timelineRows(t, store, "SELECT blocker_key, sum(hours) FROM events.issue_blocker_waits(issues = 'TL-10') GROUP BY blocker_key"), "TL-9\t5"; got != want {
		t.Errorf("events.issue_blocker_waits of the one issue TL-10: got %q, want %q", got, want)
	}
	const blockerQuery = "SELECT blocker_key, waiters, waiter_hours, waiting_now " +
		"FROM events.issue_blocker_waits_summary(issues = 'TL-%', since = '2026-12-14 00:00:00', until = '2026-12-15 00:00:00') WHERE blocker_key = 'TL-9'"
	const wantBlocker = "TL-9\t2\t9.5\t0"
	if got := timelineRows(t, store, blockerQuery); got != wantBlocker {
		t.Errorf("events.issue_blocker_waits_summary of TL-9: got %q, want %q (3 + 2 + 4 + 0.5 hours)", got, wantBlocker)
	}
	const projectQuery = "SELECT blocker_key, waiters, waiter_hours, waiting_now " +
		"FROM events.issue_blocker_waits_summary(issues = 'TL-%', since = '2026-12-14 00:00:00', until = '2026-12-15 00:00:00') ORDER BY blocker_key"
	if got, want := timelineRows(t, store, projectQuery), "PV-1\t1\t1\t0\nTL-12\t2\t20\t1\nTL-9\t2\t9.5\t0"; got != want {
		t.Errorf("events.issue_blocker_waits_summary of TL's waiters: got %q, want %q (TL-12: TL-11's 5 hours and TL-14's 15 to the window's end)", got, want)
	}
	const windowQuery = "SELECT blocker_key, waiters, waiter_hours " +
		"FROM events.issue_blocker_waits_summary(issues = 'TL-%', since = '2026-12-14 11:00:00', until = '2026-12-14 13:30:00') WHERE blocker_key = 'TL-9'"
	if got, want := timelineRows(t, store, windowQuery), "TL-9\t2\t4"; got != want {
		t.Errorf("events.issue_blocker_waits_summary of TL-9 from 11:00 to 13:30: got %q, want %q (TL-10's 1 + 0.5 hours, TL-11's 2.5)", got, want)
	}
	for _, view := range []string{"issue_blocker_waits(issues = 'TL')", "issue_blocker_waits_summary(issues = 'TL', since = '2026-12-14 00:00:00', until = '2026-12-15 00:00:00')"} {
		if _, err := store.Client(telemetrytest.DispatchReader).Query(t.Context(), "SELECT count() FROM events."+view); err == nil {
			t.Errorf("events.%s takes the pattern 'TL', which names no issue key, want a refusal", view)
		}
	}
	for _, control := range []struct {
		what, from, to string
	}{
		{"ignores the blocker's done", "\n            AND NOT arrayExists(x -> x.1 <= m AND m < x.2, blocker_done)", ""},
		{"ignores the waiter's done", " AND NOT arrayExists(x -> x.1 <= m AND m < x.2, waiter_done)", ""},
	} {
		restore := changedBlockerRules(t, store, "issue_blocker_waits_rules", control.from, control.to)
		if got := timelineRows(t, store, blockerQuery); got == wantBlocker {
			t.Errorf("control: events.issue_blocker_waits that %s still gives TL-9 %q", control.what, got)
		}
		restore()
	}

	// read answers the rows one read of TL's blocker summary read, from system.query_log, which can
	// take the read's row a moment after its answer: each try flushes the logs and reads again.
	admin := store.Client(telemetrytest.Admin)
	read := func() int {
		t.Helper()
		comment := "blocker-summary-" + uuid.NewString()
		store.Query(t, telemetrytest.Admin, projectQuery+" SETTINGS log_comment = '"+comment+"', use_query_condition_cache = 0")
		return testwait.Until(t, "the query log's row of the blocker summary's read "+comment, func() (int, bool) {
			if err := admin.Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
				t.Fatal(err)
			}
			rows := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT read_rows FROM system.query_log WHERE type = 'QueryFinish' AND log_comment = '"+comment+"'"))
			if len(rows) == 0 {
				return 0, false
			}
			read, err := strconv.Atoi(rows[0])
			if err != nil {
				t.Fatal(err)
			}
			return read, true
		})
	}
	before := read()
	const unrelated = "INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at) " +
		"SELECT 30000000 + number, 'issue.created', 'ZZOLD', concat('ZZOLD-', toString(number)), 'user', 'ann@example.com', " +
		"toDateTime64('2025-01-01 00:00:00', 3, 'UTC'), '{\"status\":\"todo\",\"labels\":[],\"blocked_by\":[\"ZZOLD-1\"]}', now64(3) FROM numbers(2000)"
	if err := admin.Exec(t.Context(), unrelated); err != nil {
		t.Fatalf("%s: %v", unrelated, err)
	}
	refreshBlockers(t, store)
	after := read()
	t.Logf("TL's blocker summary read %d rows, and %d once 2,000 waits of another project are stored", before, after)
	if after-before >= 1000 {
		t.Errorf("TL's blocker summary read %d rows more once 2,000 waits of another project are stored, want fewer than 1,000", after-before)
	}
	restore := changedViewOf(t, store, blockerWaitsStoredMigration, "issue_blocker_waits",
		"AND project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String}",
		"AND lower(toString(project)) = lower(splitByChar('-', {issues:String})[1]) AND ilike(issue_key, {issues:String})")
	if unbounded := read(); unbounded-after < 1000 {
		t.Errorf("control: the blocker summary that reads every project's stored waits read %d rows, %d more than the bounded one, want at least 1,000 more", unbounded, unbounded-after)
	}
	restore()
}

// legion_reader reads none of TL's versions, prompts, releases or waits until TL is marked public,
// and then each _public view gives what its view gives, but for TL-15's wait on PV-1, an issue of a
// project not marked public, and PV-1's row of the blockers' summary. Control: legion_dispatch_reader
// reads each view before.
func TestLegionReaderReadsTheVersionsPromptsAndWaitsOfAPublicProjectAlone(t *testing.T) {
	store := versionsBlockersStore(t)

	// Each view's count of TL's rows, {suffix} standing for the view's suffix.
	const counts = "SELECT (SELECT count() FROM events.document_versions{suffix} WHERE project = 'TL'), " +
		"(SELECT count() FROM events.document_versions_by_issue{suffix} WHERE project = 'TL'), " +
		"(SELECT count() FROM events.prompts{suffix} WHERE project = 'TL'), " +
		"(SELECT count() FROM events.prompts_by_session{suffix} WHERE project = 'TL'), " +
		"(SELECT count() FROM events.session_releases{suffix} WHERE project = 'TL'), " +
		"(SELECT count() FROM events.release_windows{suffix}(issues = 'TL-%', since = '2026-12-13 00:00:00', until = '2026-12-14 00:00:00')), " +
		"(SELECT count() FROM events.issue_blocker_waits{suffix}(issues = 'TL-%')), " +
		"(SELECT count() FROM events.issue_blocker_waits_summary{suffix}(issues = 'TL-%', since = '2026-12-14 00:00:00', until = '2026-12-15 00:00:00'))"
	public, own := strings.ReplaceAll(counts, "{suffix}", "_public"), strings.ReplaceAll(counts, "{suffix}", "")
	// TL-7's 5 versions, TL-8's 2 and the first spec versions of TL-9, TL-10, TL-11, TL-14 and
	// TL-15, 12; 7 issues; 2 prompts; 1 session; 7 sessions; 2 releases; 8 waits, TL-15's on PV-1
	// among them; 3 blockers, PV-1 among them.
	const wantOwn = "12\t7\t2\t1\t7\t2\t8\t3"
	if got := store.Query(t, telemetrytest.DispatchReader, own); got != wantOwn {
		t.Errorf("control: legion_dispatch_reader reads %q of TL's views, want %q", got, wantOwn)
	}
	if got := store.Query(t, telemetrytest.Reader, public); got != "0\t0\t0\t0\t0\t0\t0\t0" {
		t.Errorf("legion_reader reads %q of TL's public views before TL is marked public, want none", got)
	}
	for _, view := range []string{"document_versions", "prompts", "session_releases", "issue_blocker_waits(issues = 'TL-%')"} {
		if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events."+view); !telemetry.IsCode(err, accessDenied) {
			t.Errorf("legion_reader reading events.%s = %v, want ACCESS_DENIED", view, err)
		}
	}
	f := newTimelineFixture(t)
	f.event = 90000
	f.dispatch("", "project.access_changed", "2026-12-15T00:00:00Z", person, map[string]any{"visibility": "public"})
	f.send(store)
	if got, want := store.Query(t, telemetrytest.Reader, public), "12\t7\t2\t1\t7\t2\t7\t2"; got != want {
		t.Errorf("legion_reader reads %q of TL's public views once TL is marked public, want %q: all but TL-15's wait on PV-1 and PV-1's summary", got, want)
	}
}
