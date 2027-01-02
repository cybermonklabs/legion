//go:build testhooks

package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// seedOwnerlessEventItems makes one item of each kind that an event without an owner can be about, in SEEDA and in SEEDB.
func seedOwnerlessEventItems(t *testing.T, database *Store) {
	t.Helper()
	seedContentProjects(t, database)
	for _, statement := range []string{
		`insert into messages (id, issue_key, author, body) values
			('7a000000-0000-4000-8000-000000000001', 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'a word'),
			('7a000000-0000-4000-8000-000000000002', 'KEYCASE-2', '{"kind":"user","id":"dave"}', 'a word')`,
		`insert into agent_sessions (id, person, project_key, placed_by_broker) values ('side-1', 'carol', 'SEEDA', true), ('side-2', 'dave', 'SEEDB', true)`,
		`insert into artifacts (id, project_key, slug, name, kind, created_by) values
			('7b000000-0000-4000-8000-000000000001', 'SEEDA', 'notes', 'Notes', 'file', '{"kind":"user","id":"carol"}'),
			('7b000000-0000-4000-8000-000000000002', 'SEEDB', 'notes', 'Notes', 'file', '{"kind":"user","id":"dave"}')`,
		`insert into artifact_versions (artifact_id, number, authors) values
			('7b000000-0000-4000-8000-000000000001', 1, '[]'), ('7b000000-0000-4000-8000-000000000002', 1, '[]')`,
		`update projects set visibility = 'private', owner = 'dave@example.com' where key = 'SEEDB'`,
	} {
		changeRow(t, database, statement)
	}
}

func readEventTypes(t *testing.T, database *Store, viewer Viewer) []string {
	t.Helper()
	var read []string
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
			return err
		}
		if err := SetViewer(t.Context(), tx, viewer); err != nil {
			return err
		}
		read = readNames(t, tx, `select type || ' ' || coalesce(payload ->> 'side', '') from events`)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return read
}

const dispatchActor = `{"kind":"system","id":"dispatch"}`

var (
	outsideSEEDB = Viewer{Person: "carol", Sees: []string{"SEEDA", "ALPHA", "BETA", "GAMMA"}, Open: true}
	limitedSEEDA = Viewer{Person: "erin", Sees: []string{"SEEDA"}}
	everyProject = Viewer{Person: "dave", Sees: []string{"SEEDA", "SEEDB", "ALPHA", "BETA", "GAMMA"}, Open: true}
)

func changeEventsStamp(t *testing.T, database *Store, change func(events *RowSecurityTable)) {
	t.Helper()
	classes := maps.Clone(RowSecurityClasses)
	events := classes["events"]
	change(&events)
	classes["events"] = events
	stamp, err := classes.stampSQL("events")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, stamp)
}

// TestAnEventWithoutAnOwnerIsReadWithItsItem: Dispatch writes one event of each type that may stand without an owner about
// an item of each project. Whoever does not see SEEDB reads the first alone. Three types are about no project, and every
// full member reads them.
func TestAnEventWithoutAnOwnerIsReadWithItsItem(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LetRowsDiffer(t, database.Pool)
	seedOwnerlessEventItems(t, database)
	aboutNoProject := []string{"access_group.changed", "github_repository.invalidated", "priority.updated"}
	write := func(t *testing.T, eventType string, side int) {
		t.Helper()
		about := ``
		switch {
		case strings.HasPrefix(eventType, "message."):
			about = fmt.Sprintf(`, "message_id": "7a000000-0000-4000-8000-00000000000%d"`, side)
		case eventType == "step.recorded" || eventType == "plan.recorded" || eventType == "check_in.reminded":
			about = fmt.Sprintf(`, "issue": "KEYCASE-%d"`, side)
		case eventType == "references.published":
			about = fmt.Sprintf(`, "artifact_id": "7b000000-0000-4000-8000-00000000000%d", "version": 1`, side)
		case eventType == "user_agent_state.updated":
			about = fmt.Sprintf(`, "login": "somebody", "session_id": "side-%d"`, side)
		case !slices.Contains(aboutNoProject, eventType):
			t.Fatalf("no case says what an event of the type %s is about", eventType)
		}
		changeRow(t, database, `insert into events (type, actor, payload, notify, seq) values ($1, $2, $3, false, 0)`,
			eventType, dispatchActor, fmt.Sprintf(`{"side": %d%s}`, side, about))
	}
	var all, outside, limited []string
	for _, eventType := range ownerlessEventTypes {
		write(t, eventType, 1)
		write(t, eventType, 2)
		seen, hidden := eventType+" 1", eventType+" 2"
		all = append(all, seen, hidden)
		outside = append(outside, seen)
		if slices.Contains(aboutNoProject, eventType) {
			outside = append(outside, hidden)
		} else if eventType != "user_agent_state.updated" {
			// That mark is the deployment's own row, which names a session: a limited member reads no row of the deployment.
			limited = append(limited, seen)
		}
	}
	for _, reader := range []struct {
		name   string
		viewer Viewer
		want   []string
	}{
		{"a full member who sees SEEDB", everyProject, all},
		{"a full member outside SEEDB", outsideSEEDB, outside},
		{"a limited member of SEEDA", limitedSEEDA, limited},
	} {
		slices.Sort(reader.want)
		if got := readEventTypes(t, database, reader.viewer); !slices.Equal(got, reader.want) {
			t.Errorf("%s reads %q, want %q", reader.name, got, reader.want)
		}
	}

	changeEventsStamp(t, database, func(events *RowSecurityTable) {
		shorter := strings.Replace(events.EveryProjectWhen, "'plan.recorded'", "'nobody.declared'", 1)
		if shorter == events.EveryProjectWhen {
			t.Fatal("the rule of events names no plan.recorded")
		}
		events.EveryProjectWhen = shorter
	})
	changeRow(t, database, `delete from events`)
	write(t, "plan.recorded", 1)
	if got := readEventTypes(t, database, outsideSEEDB); len(got) != 0 {
		t.Errorf("control: with plan.recorded off the list a member outside SEEDB still reads %q", got)
	}
}

// TestAnEventOfAnUndeclaredTypeIsReadByWhoeverSeesEveryProject: nobody has said what such an event is about, so it can
// name a hidden item. The rows from before the stamp get the same keys from the fill, which has to end beside them.
func TestAnEventOfAnUndeclaredTypeIsReadByWhoeverSeesEveryProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LetRowsDiffer(t, database.Pool)
	seedOwnerlessEventItems(t, database)
	const write = `insert into events (type, actor, payload, notify, seq)
		select 'nobody.declared', actor, '{"issue": "KEYCASE-2", "title": "other source control"}', false, 0
		from unnest(array['{"kind":"system","id":"dispatch"}', '{"kind":"user","id":"carol"}', '{"kind":"session","id":"nobody"}']::jsonb[]) actor`
	require := func(when string, outside, inside int) {
		t.Helper()
		for _, reader := range []struct {
			name   string
			viewer Viewer
			want   int
		}{{"a full member outside SEEDB", outsideSEEDB, outside}, {"a limited member", limitedSEEDA, 0}, {"a full member who sees every project", everyProject, inside}} {
			if got := len(readEventTypes(t, database, reader.viewer)); got != reader.want {
				t.Errorf("%s %s reads %d of the 3 events, want %d", when, reader.name, got, reader.want)
			}
		}
	}
	changeRow(t, database, write)
	require("beside a private project", 0, 3)
	changeRow(t, database, `delete from events`)

	changeRow(t, database, `delete from key_fills`)
	changeRow(t, database, `set session_replication_role = replica; `+write+`; reset session_replication_role`)
	contentWant(t, database, `select count(*)::text from events where target_project_keys is null`, "3")
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
		t.Errorf("the key fill is done = %t (%v) beside events of an undeclared type, want true", done, err)
	}
	requireRowSecurityExpectedKeys(t, database, []string{"events"})
	require("after the key fill", 0, 3)

	changeRow(t, database, `update projects set visibility = 'public' where key = 'SEEDB'`)
	require("while every project is public", 3, 3)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)

	changeEventsStamp(t, database, func(events *RowSecurityTable) { events.EveryProjectWhen = "" })
	changeRow(t, database, `delete from events`)
	changeRow(t, database, write)
	if got := len(readEventTypes(t, database, outsideSEEDB)); got == 0 {
		t.Error("control: a member outside SEEDB reads no such event without the rule either, so the reads above show nothing about it")
	}
}

// TestANoticeIsReadByWhoeverSeesEveryProject: a notice that an event reached no role has an issue of its own, and names an
// event that can belong to another. The fill can come to the notice before it has filled that event.
func TestANoticeIsReadByWhoeverSeesEveryProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LetRowsDiffer(t, database.Pool)
	seedOwnerlessEventItems(t, database)
	named := func(first int) string {
		return fmt.Sprintf(`insert into events (id, type, issue_key, actor, payload, notify, seq) overriding system value values
			(%[1]d, 'issue.updated', 'KEYCASE-1', '%[3]s', '{"side": 1}', false, %[1]d), (%[2]d, 'issue.updated', 'KEYCASE-2', '%[3]s', '{"side": 2}', false, %[2]d)`, first+1, first+2, dispatchActor)
	}
	notices := func(first int) string {
		return fmt.Sprintf(`insert into events (id, type, issue_key, actor, payload, notify, seq) overriding system value values
			(%[1]d, 'role.undelivered', 'KEYCASE-1', '%[3]s', '{"side": 1, "event_id": %[4]d}', false, %[1]d),
			(%[2]d, 'role.undelivered', 'KEYCASE-1', '%[3]s', '{"side": 2, "event_id": %[5]d}', false, %[2]d)`, first+3, first+4, dispatchActor, first+1, first+2)
	}
	require := func(when string) {
		t.Helper()
		for _, reader := range []struct {
			name   string
			viewer Viewer
			want   []string
		}{
			{"a member outside SEEDB", outsideSEEDB, []string{"issue.updated 1"}},
			{"a member who sees SEEDB", everyProject, []string{"issue.updated 1", "issue.updated 2", "role.undelivered 1", "role.undelivered 2"}},
		} {
			if got := readEventTypes(t, database, reader.viewer); !slices.Equal(got, reader.want) {
				t.Errorf("%s %s reads %q, want %q", when, reader.name, got, reader.want)
			}
		}
	}
	changeRow(t, database, named(3000000))
	changeRow(t, database, notices(3000000))
	require("as they are written")

	changeRow(t, database, `delete from events`)
	changeRow(t, database, `delete from key_fills`)
	changeRow(t, database, `set session_replication_role = replica; `+notices(4000000)+`; `+named(4000000)+`; reset session_replication_role`)
	if err := database.fillKeys(context.Background(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	requireRowSecurityExpectedKeys(t, database, []string{"events"})
	require("after a fill that reaches the notices first")
}
