package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
)

func openEventSessionTargetStore(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	stamp, err := RowSecurityClasses.stampSQL("events")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, stamp)
	var installed []string
	for name, table := range RowSecurityClasses {
		if table.installed() && len(table.CustomKeyColumns) == 0 {
			installed = append(installed, name)
		}
	}
	propagation, err := RowSecurityClasses.propagateSQL("agent_sessions", installed)
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, propagation)
	policies, err := rowSecurityPolicySQL(RowSecurityClasses, "events")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `drop policy if exists dispatch_row_security on public.events;
		drop policy if exists dispatch_other_roles on public.events;
		drop policy if exists dispatch_own_agent_mark_read on public.events;`+policies)
	plant(t, database, "projects", map[string]any{"key": "EVENTHOME"})
	plant(t, database, "projects", map[string]any{"key": "EVENTPRIV", "visibility": "private", "owner": "alice"})
	return database
}

func eventSessionRequestCount(t *testing.T, database *Store, viewer Viewer, query string, args ...any) int {
	t.Helper()
	var role string
	var count int
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
			return err
		}
		if err := SetViewer(t.Context(), tx, viewer); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `select current_user::text, (`+query+`)`, args...).Scan(&role, &count)
	})
	if err != nil || role != RequestRole {
		t.Fatalf("read as request role: role=%q error=%v, want %s", role, err, RequestRole)
	}
	return count
}

const appendSessionTargetEvent = `insert into events (type, actor, payload, notify, seq)
	values ($1, '{"kind":"user","id":"carol","project":"EVENTHOME"}',
		jsonb_build_object('login', 'carol', 'session_id', $2::text), false, 1)
	returning id`

func insertSessionTargetEvent(t *testing.T, database *Store, session, kind string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(t.Context(), appendSessionTargetEvent, kind, session).Scan(&id); err != nil {
		t.Fatalf("append %s naming %s: %v", kind, session, err)
	}
	return id
}

func TestAgentStateEventsRequireTheirNamedSessionsProject(t *testing.T) {
	t.Parallel()
	database := openEventSessionTargetStore(t)
	for _, use := range []SessionUse{
		{Session: "private-event-session", Project: "EVENTPRIV", Projects: []string{"EVENTPRIV"}, Broker: true},
		{Session: "visible-event-session", Project: "EVENTHOME", Projects: []string{"EVENTHOME"}, Broker: true},
	} {
		if _, err := RecordSessionUse(t.Context(), database.Pool, use); err != nil {
			t.Fatal(err)
		}
	}
	hidden := insertSessionTargetEvent(t, database, "private-event-session", "user_agent_state.updated")
	visible := insertSessionTargetEvent(t, database, "visible-event-session", "user_agent_state.updated")
	otherType := insertSessionTargetEvent(t, database, "private-event-session", "user_state.updated")
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from events t where id=$1`, hidden),
		`{"subject_project":"EVENTHOME","target_project_keys":["EVENTPRIV"],"copied_project_keys":[],"target_owner_required":false}`)
	for _, reader := range []struct {
		name   string
		viewer Viewer
		want   int
	}{
		{"authorized full member", Viewer{Person: "dave", Open: true, Sees: []string{"EVENTHOME", "EVENTPRIV"}}, 1},
		{"authorized restricted member", Viewer{Person: "dave", Sees: []string{"EVENTHOME", "EVENTPRIV"}}, 1},
		{"full member outside the session project", Viewer{Person: "dave", Open: true, Sees: []string{"EVENTHOME"}}, 0},
		{"writer outside the session project", Viewer{Person: "carol", Open: true, Sees: []string{"EVENTHOME"}}, 1},
		{"restricted writer outside both projects", Viewer{Person: "carol"}, 1},
		{"another session acting for the writer", Viewer{Person: "carol", Session: "writer-device", Sees: []string{"EVENTHOME"}}, 1},
		{"restricted member outside the session project", Viewer{Person: "dave", Sees: []string{"EVENTHOME"}}, 0},
		{"session reader outside the event home", Viewer{Person: "dave", Sees: []string{"EVENTPRIV"}}, 0},
	} {
		t.Run(reader.name, func(t *testing.T) {
			if got := eventSessionRequestCount(t, database, reader.viewer, `select count(*) from events where id=$1`, hidden); got != reader.want {
				t.Errorf("reads %d private-session events, want %d", got, reader.want)
			}
		})
	}
	outsider := Viewer{Person: "dave", Open: true, Sees: []string{"EVENTHOME"}}
	for _, id := range []int64{visible, otherType} {
		if got := eventSessionRequestCount(t, database, outsider, `select count(*) from events where id=$1`, id); got != 1 {
			t.Errorf("visible-session or unrelated-type control %d reads %d events, want 1", id, got)
		}
	}
	changeRow(t, database, `insert into events (type, actor, payload, notify, seq)
		values ('user_state.updated', '{"kind":"user","id":"carol","project":"EVENTPRIV"}', '{"login":"carol"}', false, 1)`)
	writer := Viewer{Person: "carol", Open: true, Sees: []string{"EVENTHOME"}}
	if got := eventSessionRequestCount(t, database, writer,
		`select count(*) from events where type='user_state.updated' and actor->>'project'='EVENTPRIV'`); got != 0 {
		t.Errorf("the writer reads %d of their events of another type in a hidden project, want 0", got)
	}
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
			return err
		}
		if err := SetViewer(t.Context(), tx, writer); err != nil {
			return err
		}
		changed, err := tx.Exec(t.Context(), `update events set notify = true where id=$1`, hidden)
		if err != nil {
			return err
		}
		if changed.RowsAffected() != 0 {
			t.Errorf("the writer changed %d of their mark events on a hidden session, want 0", changed.RowsAffected())
		}
		_, err = tx.Exec(t.Context(), `insert into events (type, actor, payload, notify, seq)
			values ('user_agent_state.updated', '{"kind":"user","id":"carol"}',
				'{"login":"carol","session_id":"private-event-session"}', false, 1)`)
		return err
	})
	if !ReadSQLState(err).Is("42501") {
		t.Errorf("the request role's append of a mark on a hidden session = %v, want SQLSTATE 42501", err)
	}
	changeRow(t, database, `insert into user_agent_pin (login, session_id, pinned_at) values ('carol', 'private-event-session', now())`)
	for _, reader := range []struct {
		person string
		want   int
	}{{"carol", 1}, {"dave", 0}} {
		if got := eventSessionRequestCount(t, database, Viewer{Person: reader.person, Sees: []string{"EVENTHOME"}},
			`select count(*) from user_agent_pin where login='carol' and session_id='private-event-session'`); got != reader.want {
			t.Errorf("%s reads %d own-pin rows after losing session visibility, want %d", reader.person, got, reader.want)
		}
	}
	for _, grant := range []struct {
		sees []string
		want int
	}{
		{[]string{"EVENTHOME", "EVENTPRIV"}, 1},
		{[]string{"EVENTHOME"}, 0},
		{[]string{"EVENTHOME", "EVENTPRIV"}, 1},
	} {
		if got := eventSessionRequestCount(t, database, Viewer{Person: "dave", Open: true, Sees: grant.sees},
			`select count(*) from events where id=$1`, hidden); got != grant.want {
			t.Errorf("current grants %v read %d events, want %d", grant.sees, got, grant.want)
		}
	}
}

func TestAgentStateEventsFollowFirstSessionPlacement(t *testing.T) {
	t.Parallel()
	for _, initial := range []string{"absent", "unplaced", "unfilled", "unfilled before fill"} {
		t.Run(initial, func(t *testing.T) {
			database := openEventSessionTargetStore(t)
			setSessionHistory(t, database, "")
			if initial != "unfilled before fill" {
				markPropagationFill(t, database, "events", "started")
			}
			session := "event-session-" + initial
			switch initial {
			case "unplaced":
				if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: session, Person: "carol"}); err != nil {
					t.Fatal(err)
				}
			case "unfilled", "unfilled before fill":
				plant(t, database, "agent_sessions", map[string]any{"id": session, "person": "carol"})
				requireKeyCheckRefuses(t, database, "events", appendSessionTargetEvent, "user_agent_state.updated", session)
				keylesstest.DropConstraints(t, database.Pool)
			}
			id := insertSessionTargetEvent(t, database, session, "user_agent_state.updated")
			if initial == "unplaced" {
				requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from events t where id=$1`, id),
					`{"target_project_keys":[],"target_owner_required":true,"target_parties":[]}`)
				if got := eventSessionRequestCount(t, database, Viewer{Person: "dave", Sees: []string{"EVENTHOME", "EVENTPRIV"}},
					`select count(*) from events where id=$1`, id); got != 0 {
					t.Fatalf("restricted viewer reads %d events of an unplaced session with no eligible person, want 0", got)
				}
			}
			if initial == "unfilled" || initial == "unfilled before fill" {
				requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from events t where id=$1`, id),
					`{"target_project_keys":null}`)
				if got := eventSessionRequestCount(t, database, Viewer{Person: "dave", Sees: []string{"EVENTHOME", "EVENTPRIV"}},
					`select count(*) from events where id=$1`, id); got != 0 {
					t.Fatalf("restricted viewer reads %d events of an unfilled session, want 0", got)
				}
			}
			use := SessionUse{Session: session, Person: "carol", Project: "EVENTPRIV", Projects: []string{"EVENTPRIV"}, Broker: true}
			if _, err := RecordSessionUse(t.Context(), database.Pool, use); err != nil {
				t.Fatal(err)
			}
			if initial == "unfilled before fill" {
				requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from events t where id=$1`, id),
					`{"target_project_keys":null}`)
				if got := eventSessionRequestCount(t, database, Viewer{Person: "dave", Sees: []string{"EVENTHOME", "EVENTPRIV"}},
					`select count(*) from events where id=$1`, id); got != 0 {
					t.Errorf("the unstarted fill exposes %d incomplete events to a restricted reader, want 0", got)
				}
				fillPropagationTable(t, database, RowSecurityClasses, "events")
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from events t where id=$1`, id),
				`{"subject_project":"EVENTHOME","target_project_keys":["EVENTPRIV"],"target_owner_required":false,"target_parties":[],"copied_project_keys":[]}`)
			for _, reader := range []struct {
				viewer Viewer
				want   int
			}{
				{Viewer{Person: "dave", Sees: []string{"EVENTHOME", "EVENTPRIV"}}, 1},
				{Viewer{Person: "dave", Open: true, Sees: []string{"EVENTHOME"}}, 0},
			} {
				if got := eventSessionRequestCount(t, database, reader.viewer, `select count(*) from events where id=$1`, id); got != reader.want {
					t.Errorf("after %s placement viewer %+v reads %d events, want %d", initial, reader.viewer, got, reader.want)
				}
			}
		})
	}
}

func TestAgentStateEventsAndFirstSessionUseAgreeInBothOrders(t *testing.T) {
	t.Parallel()
	database := openEventSessionTargetStore(t)
	ctx := t.Context()
	for _, eventFirst := range []bool{true, false} {
		name := "use first"
		if eventFirst {
			name = "event first"
		}
		t.Run(name, func(t *testing.T) {
			session := "event-first-use-" + name
			event := beginSessionWriter(t, ctx, database, "the session state event", func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `insert into events (type, actor, payload, notify, seq)
					values ('user_agent_state.updated', '{"kind":"user","id":"carol","project":"EVENTHOME"}',
						jsonb_build_object('login', 'carol', 'session_id', $1::text), false, 1)`, session)
				return err
			})
			use := beginSessionWriter(t, ctx, database, "the session's first use", useSession(SessionUse{
				Session: session, Project: "EVENTPRIV", Projects: []string{"EVENTPRIV"}, Broker: true,
			}))
			first, second := use, event
			if eventFirst {
				first, second = event, use
			}
			first.writeNow(t, ctx)
			finish := second.writeBehind(t, ctx, database, first)
			first.commit(t, ctx)
			finish()
			second.commit(t, ctx)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from events t
				where type='user_agent_state.updated' and payload->>'session_id'=$1`, session),
				`{"subject_project":"EVENTHOME","target_project_keys":["EVENTPRIV"],"target_owner_required":false}`)
			if got := eventSessionRequestCount(t, database, Viewer{Person: "dave", Open: true, Sees: []string{"EVENTHOME"}},
				`select count(*) from events where type='user_agent_state.updated' and payload->>'session_id'=$1`, session); got != 0 {
				t.Errorf("outside viewer reads %d events after %s, want 0", got, name)
			}
		})
	}
}

func TestAgentStateEventFillRestoresSessionTargets(t *testing.T) {
	t.Parallel()
	database := openEventSessionTargetStore(t)
	const session = "event-session-old-writer"
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{
		Session: session, Project: "EVENTPRIV", Projects: []string{"EVENTPRIV"}, Broker: true,
	}); err != nil {
		t.Fatal(err)
	}
	plant(t, database, "events", map[string]any{
		"type":    "user_agent_state.updated",
		"actor":   map[string]any{"kind": "user", "id": "carol", "project": "EVENTHOME"},
		"payload": map[string]any{"login": "carol", "session_id": session},
	})
	statement, err := RowSecurityClasses.fillStatement("events")
	if err != nil {
		t.Fatal(err)
	}
	var changed int
	if err := database.Pool.QueryRow(t.Context(), statement, "(0,0)", "(4294967295,0)").Scan(&changed); err != nil || changed != 1 {
		t.Fatalf("fill changed %d events (%v), want 1", changed, err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from events t
		where type='user_agent_state.updated' and payload->>'session_id'=$1`, session),
		`{"subject_project":"EVENTHOME","target_project_keys":["EVENTPRIV"],"target_owner_required":false}`)
	for _, reader := range []struct {
		viewer Viewer
		want   int
	}{
		{Viewer{Person: "dave", Sees: []string{"EVENTHOME", "EVENTPRIV"}}, 1},
		{Viewer{Person: "dave", Open: true, Sees: []string{"EVENTHOME"}}, 0},
	} {
		if got := eventSessionRequestCount(t, database, reader.viewer,
			`select count(*) from events where type='user_agent_state.updated' and payload->>'session_id'=$1`, session); got != reader.want {
			t.Errorf("filled event viewer %+v reads %d events, want %d", reader.viewer, got, reader.want)
		}
	}
}
