package store

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

func readSessionRow(t *testing.T, database *Store, session string) string {
	t.Helper()
	var row string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((select coalesce(project_key, '-') || ' ' || case placed_by_broker when true then 'broker' when false then 'personal' else '-' end || ' ' || coalesce(person, '-') || ' ' || target_project_keys::text
				|| case when to_jsonb(held) ->> 'placed_by_edge' = 'true' then ' edge' else '' end
			from agent_sessions held where id = $1), 'no row')`, session).Scan(&row); err != nil {
		t.Fatalf("read the row of the session %s: %v", session, err)
	}
	return row
}

func TestASessionUseRecordsItsProjectAndItsOnlyUser(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "people", map[string]any{"email": "carol", "member_kind": "restricted"})
	plant(t, database, "people", map[string]any{"email": "dave", "member_kind": "full"})
	for _, reported := range []string{"", " an edge's report"} {
		plant(t, database, "events", map[string]any{"type": "issue.updated", "actor": map[string]any{"kind": "session", "id": "wrote-before" + reported}})
		plant(t, database, "events", map[string]any{"type": "issue.updated", "actor": map[string]any{"kind": "user", "id": "carol", "act": map[string]any{"session": "acted-before" + reported}}})
		plant(t, database, "session_owners", map[string]any{"session_id": "tied-before" + reported, "login": "carol"})
	}

	carol := SessionUse{Person: "carol", Projects: []string{"ALPHA"}}
	dave := SessionUse{Person: "dave", Projects: []string{"BETA"}}
	broker := func(use SessionUse) SessionUse { use.Broker = true; return use }
	edge := func(use SessionUse) SessionUse { use.AtEdge = true; return use }
	worker := func(project string) SessionUse {
		return SessionUse{Broker: true, Project: project, Projects: []string{project}}
	}
	for _, row := range []struct {
		session string
		uses    []SessionUse
		settled []bool
		want    string
	}{
		{"a worker's session", []SessionUse{worker("ALPHA")}, []bool{true}, "ALPHA broker - {ALPHA}"},
		{"a worker's session, then another project's", []SessionUse{worker("ALPHA"), worker("BETA")}, []bool{true, true}, "ALPHA broker - {ALPHA,BETA}"},
		{"a limited member's personal token", []SessionUse{carol}, []bool{true}, "ALPHA personal carol {ALPHA}"},
		{"a limited member's broker token", []SessionUse{broker(carol)}, []bool{true}, "ALPHA broker carol {ALPHA}"},
		{"a limited member's token of two projects", []SessionUse{{Person: "carol", Projects: []string{"BETA", "ALPHA"}}}, []bool{true}, "- - carol {ALPHA,BETA}"},
		{"a limited member's second token, with an incomplete history", []SessionUse{{Person: "carol"}, carol}, []bool{true, false}, "- - carol {ALPHA}"},
		{"a full member's token", []SessionUse{dave}, []bool{false}, "- - dave {BETA}"},
		{"a full member's broker token", []SessionUse{broker(dave)}, []bool{false}, "- - dave {BETA}"},
		{"a limited member after a colleague", []SessionUse{dave, carol}, []bool{false, true}, "- - - {ALPHA,BETA}"},
		{"a colleague after a limited member", []SessionUse{carol, dave, carol}, []bool{true, true, true}, "ALPHA personal - {ALPHA,BETA}"},
		{"a limited member after a credential of no person", []SessionUse{{}, carol}, []bool{true, true}, "- - - {ALPHA}"},
		{"a credential of no person after a limited member", []SessionUse{carol, {}, carol}, []bool{true, true, true}, "ALPHA personal - {ALPHA}"},
		{"a limited member after a worker", []SessionUse{worker("BETA"), carol}, []bool{true, true}, "BETA broker - {ALPHA,BETA}"},
		{"wrote-before", []SessionUse{carol}, []bool{true}, "- - - {ALPHA}"},
		{"acted-before", []SessionUse{carol}, []bool{true}, "- - - {ALPHA}"},
		{"tied-before", []SessionUse{carol}, []bool{true}, "- - - {ALPHA}"},
		{"an edge's report", []SessionUse{edge(worker("ALPHA"))}, []bool{false}, "ALPHA - - {ALPHA} edge"},
		{"an edge's report of a limited member's token", []SessionUse{edge(carol)}, []bool{false}, "ALPHA - - {ALPHA} edge"},
		{"an edge's report of a full member's token", []SessionUse{edge(dave)}, []bool{false}, "- - - {BETA} edge"},
		{"an edge's second report", []SessionUse{edge(worker("ALPHA")), edge(worker("BETA"))}, []bool{false, false}, "ALPHA - - {ALPHA,BETA} edge"},
		{"an edge's second report after one of no project", []SessionUse{edge(SessionUse{}), edge(worker("BETA"))}, []bool{true, false}, "- - - {BETA} edge"},
		{"a worker after an edge", []SessionUse{edge(worker("ALPHA")), worker("BETA")}, []bool{false, true}, "BETA broker - {ALPHA,BETA}"},
		{"a limited member's broker token after an edge", []SessionUse{edge(worker("BETA")), broker(carol)}, []bool{false, true}, "ALPHA broker carol {ALPHA,BETA}"},
		{"a full member's broker token after an edge", []SessionUse{edge(worker("ALPHA")), broker(dave)}, []bool{false, false}, "- - dave {ALPHA,BETA}"},
		{"the same credential after an edge", []SessionUse{edge(broker(carol)), broker(carol)}, []bool{false, true}, "ALPHA broker carol {ALPHA}"},
		{"a limited member's personal token after an edge", []SessionUse{edge(worker("BETA")), carol}, []bool{false, false}, "BETA - - {ALPHA,BETA} edge"},
		{"a full member's personal token after an edge", []SessionUse{edge(worker("ALPHA")), dave}, []bool{false, false}, "ALPHA - - {ALPHA,BETA} edge"},
		{"a credential of no person after an edge", []SessionUse{edge(worker("ALPHA")), {}}, []bool{false, true}, "ALPHA - - {ALPHA} edge"},
		{"a broker token after an edge and another person", []SessionUse{edge(worker("BETA")), {Person: "dave"}, broker(carol)}, []bool{false, true, true}, "ALPHA broker - {ALPHA,BETA}"},
		{"a broker token after an edge and a credential of no person", []SessionUse{edge(worker("BETA")), {}, broker(carol)}, []bool{false, true, true}, "ALPHA broker - {ALPHA,BETA}"},
		{"a broker token after two reports of an edge", []SessionUse{edge(worker("BETA")), edge(broker(dave)), broker(carol)}, []bool{false, false, true}, "ALPHA broker carol {ALPHA,BETA}"},
		{"an edge after a worker", []SessionUse{worker("BETA"), edge(worker("ALPHA"))}, []bool{true, true}, "BETA broker - {ALPHA,BETA}"},
		{"an edge after a session of no project", []SessionUse{{}, edge(worker("ALPHA"))}, []bool{true, false}, "- - - {ALPHA}"},
		{"another person at an edge", []SessionUse{{Person: "carol"}, edge(broker(SessionUse{Person: "dave"}))}, []bool{true, true}, "- - - {}"},
		{"the only person at an edge", []SessionUse{carol, edge(carol)}, []bool{true, true}, "ALPHA personal carol {ALPHA}"},
		{"wrote-before an edge's report", []SessionUse{edge(worker("ALPHA"))}, []bool{false}, "- - - {ALPHA} edge"},
		{"acted-before an edge's report", []SessionUse{edge(worker("ALPHA"))}, []bool{false}, "- - - {ALPHA} edge"},
		{"tied-before an edge's report", []SessionUse{edge(carol), broker(carol)}, []bool{false, true}, "ALPHA broker - {ALPHA}"},
	} {
		for i, use := range row.uses {
			use.Session = row.session
			if settled, err := RecordSessionUse(ctx, database.Pool, use); err != nil || settled != row.settled[i] {
				t.Fatalf("%s: use %d: settled=%t, %v, want settled=%t", row.session, i, settled, err, row.settled[i])
			}
		}
		if held := readSessionRow(t, database, row.session); held != row.want {
			t.Errorf("%s: the row holds %q, want %q", row.session, held, row.want)
		}
	}

	t.Run("a full member becomes limited", func(t *testing.T) {
		use := dave
		use.Session = "a member who becomes limited"
		for _, row := range []struct {
			name, kind, history string
			settled             bool
			want                string
		}{
			{"a full member", "full", "", false, "- - dave {BETA}"},
			{"a limited member with an incomplete history", "restricted", "", false, "- - dave {BETA}"},
			{"a limited member with a complete history", "restricted", "-infinity", true, "BETA personal dave {BETA}"},
		} {
			setSessionHistory(t, database, row.history)
			if _, err := database.Pool.Exec(ctx, `update people set member_kind = $1 where email = 'dave'`, row.kind); err != nil {
				t.Fatalf("make dave a %s member: %v", row.kind, err)
			}
			var firstRevision string
			for repeat := range 2 {
				if settled, err := RecordSessionUse(ctx, database.Pool, use); err != nil || settled != row.settled {
					t.Fatalf("%s: settled=%t, %v, want settled=%t", row.name, settled, err, row.settled)
				}
				var revision string
				if err := database.Pool.QueryRow(ctx, `select xmin::text from agent_sessions where id = $1`, use.Session).Scan(&revision); err != nil {
					t.Fatalf("read the session's revision: %v", err)
				}
				if repeat == 0 {
					firstRevision = revision
				} else if revision != firstRevision {
					t.Errorf("%s: a repeated use rewrote the row from revision %s to %s", row.name, firstRevision, revision)
				}
			}
			if held := readSessionRow(t, database, use.Session); held != row.want {
				t.Errorf("%s: the row holds %q, want %q", row.name, held, row.want)
			}
		}
	})

	for _, row := range []struct {
		name          string
		first, second SessionUse
		want          string
	}{
		{"two people", carol, dave, "ALPHA personal - {ALPHA,BETA}"},
		{"no person first", SessionUse{}, carol, "- - - {ALPHA}"},
		{"no person second", carol, SessionUse{}, "ALPHA personal - {ALPHA}"},
	} {
		t.Run("concurrent first uses by "+row.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(testwait.Context(t))
			t.Cleanup(cancel)
			first, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = first.Rollback(context.Background()) })
			row.first.Session, row.second.Session = row.name, row.name
			if settled, err := RecordSessionUse(ctx, first, row.first); err != nil || !settled {
				t.Fatalf("record the first credential's use: settled=%t, %v", settled, err)
			}
			second, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = second.Rollback(context.Background()) })
			var running sync.WaitGroup
			t.Cleanup(func() {
				cancel()
				running.Wait()
			})
			recorded := make(chan error, 1)
			running.Go(func() {
				_, err := RecordSessionUse(ctx, second, row.second)
				recorded <- err
			})
			testwait.Eventually(t, "the second credential's use to wait for the first", func() bool {
				var waiting bool
				if err := database.Pool.QueryRow(ctx, `select $1::int = any(select pid from pg_locks where not granted)`, second.Conn().PgConn().PID()).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting
			})
			if err := first.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the second credential's use", recorded); err != nil {
				t.Fatal(err)
			}
			if err := second.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if held := readSessionRow(t, database, row.name); held != row.want {
				t.Errorf("the concurrent uses left the row %q, want %q", held, row.want)
			}
		})
	}

	early := worker("LATE")
	early.Session = "a project that comes later"
	if settled, err := RecordSessionUse(ctx, database.Pool, early); err != nil || settled {
		t.Errorf("a use by a token of a project that is not there: settled=%t (%v), want it open", settled, err)
	}
	plant(t, database, "projects", map[string]any{"key": "LATE"})
	if settled, err := RecordSessionUse(ctx, database.Pool, early); err != nil || !settled {
		t.Errorf("the next use, with the project there: settled=%t (%v), want it settled", settled, err)
	}
	if held := readSessionRow(t, database, early.Session); held != "LATE broker - {LATE}" {
		t.Errorf("the session of a project that came later holds %q", held)
	}

	unplaced := edge(worker("LATER"))
	unplaced.Session = "an edge's project that comes later"
	for _, there := range []bool{false, true} {
		if there {
			plant(t, database, "projects", map[string]any{"key": "LATER"})
		}
		if _, err := RecordSessionUse(ctx, database.Pool, unplaced); err != nil {
			t.Fatalf("an edge's report with its project there %t: %v", there, err)
		}
		if held := readSessionRow(t, database, unplaced.Session); held != "- - - {LATER} edge" {
			t.Errorf("an edge's report with its project there %t left the row %q, want no project", there, held)
		}
	}

	long := carol
	long.Session = strings.Repeat("s", MaxSessionIDBytes+1)
	if settled, err := RecordSessionUse(ctx, database.Pool, long); err != nil || !settled {
		t.Errorf("a use of a session whose id no row can hold: settled=%t, %v", settled, err)
	}
	if held := readSessionRow(t, database, long.Session); held != "no row" {
		t.Errorf("a session id of %d bytes has the row %q, want none", len(long.Session), held)
	}
}

// TestALimitedMembersTokenPlacesNoSessionWhoseUseBeforeTheReleaseIsUnknown gives a session that names one person
// to each kind of credential. Only a limited member's personal token rests on that person, so the history decides
// its answer alone.
func TestALimitedMembersTokenPlacesNoSessionWhoseUseBeforeTheReleaseIsUnknown(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "people", map[string]any{"email": "carol", "member_kind": "restricted"})
	plant(t, database, "people", map[string]any{"email": "dave", "member_kind": "full"})
	const firstUse = "2026-02-01T00:00:00Z"
	for _, history := range []struct {
		name, completeFrom string
		seenBefore, proven bool
	}{
		{name: "no history is complete"},
		{name: "the history starts after the first recorded use", completeFrom: "2026-03-01T00:00:00Z"},
		{name: "a use came before the row", completeFrom: "2026-01-01T00:00:00Z", seenBefore: true},
		{name: "the history holds every use", completeFrom: "2026-01-01T00:00:00Z", proven: true},
	} {
		t.Run(history.name, func(t *testing.T) {
			setSessionHistory(t, database, history.completeFrom)
			limited := "- - carol {ALPHA}"
			if history.proven {
				limited = "ALPHA personal carol {ALPHA}"
			}
			for _, credential := range []struct {
				name, person string
				use          SessionUse
				settled      bool
				want         string
			}{
				{"a limited member's personal token", "carol", SessionUse{Person: "carol"}, history.proven, limited},
				{"a limited member's broker token", "carol", SessionUse{Person: "carol", Broker: true}, true, "ALPHA broker carol {ALPHA}"},
				{"a full member's personal token", "dave", SessionUse{Person: "dave"}, false, "- - dave {ALPHA}"},
				{"a full member's broker token", "dave", SessionUse{Person: "dave", Broker: true}, false, "- - dave {ALPHA}"},
				{"a full member's broker token of one project", "dave", SessionUse{Person: "dave", Project: "ALPHA", Broker: true}, true, "ALPHA broker dave {ALPHA}"},
				{"a worker's broker token", "carol", SessionUse{Project: "ALPHA", Broker: true}, true, "ALPHA broker - {ALPHA}"},
			} {
				use := credential.use
				use.Session, use.Projects = history.name+", "+credential.name, []string{"ALPHA"}
				changeRow(t, database, `insert into agent_sessions (id, person, first_at, seen_before) values ($1, $2, $3::timestamptz, $4)`,
					use.Session, credential.person, firstUse, history.seenBefore)
				settled, err := RecordSessionUse(t.Context(), database.Pool, use)
				if err != nil || settled != credential.settled {
					t.Errorf("%s: settled=%t (%v), want %t", credential.name, settled, err, credential.settled)
				}
				if held := readSessionRow(t, database, use.Session); held != credential.want {
					t.Errorf("%s: the row holds %q, want %q", credential.name, held, credential.want)
				}
			}
		})
	}
}

func TestAFirstUseHeldOpenIsEndedByItsTransactionLimit(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, row := range []struct{ name, begin, want string }{
		{"no limits", `begin`, "5s 4s"},
		{"longer limits", `begin; set local transaction_timeout = '1min'; set local lock_timeout = '1min'`, "5s 4s"},
		{"stricter limits", `begin; set local transaction_timeout = '3s'; set local lock_timeout = '200ms'`, "3s 200ms"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			config := database.Pool.Config()
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			opened, err := pgxpool.NewWithConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(opened.Close)
			pool := NewPool(opened)
			held, err := pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: row.begin})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = held.Rollback(context.Background()) })
			conn := held.Conn()
			ended := conn.PgConn().PID()
			use := SessionUse{Session: row.name, Person: "carol"}
			if _, err := RecordSessionUse(ctx, held, use); err != nil {
				t.Fatal(err)
			}
			var limits string
			if err := held.QueryRow(ctx, `select current_setting('transaction_timeout') || ' ' || current_setting('lock_timeout')`).Scan(&limits); err != nil {
				t.Fatal(err)
			}
			if limits != row.want {
				t.Errorf("the transaction of the use runs under the limits %q, want %q", limits, row.want)
			}
			if _, err := held.Exec(ctx, `select pg_sleep(10)`); !ReadSQLState(err).Is("25P04") || ctx.Err() != nil || !conn.IsClosed() {
				t.Fatalf("the held transaction ended with %v (caller's context: %v, connection closed: %t), want its transaction_timeout (25P04) under a live context to close it", err, ctx.Err(), conn.IsClosed())
			}
			_ = held.Rollback(ctx)

			use.Person = "dave"
			if _, err := RecordSessionUse(ctx, pool, use); err != nil {
				t.Fatalf("the next use on the pool of the closed connection: %v", err)
			}
			var next uint32
			if err := pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&next); err != nil || next == ended {
				t.Errorf("the pool answers on the backend %d (%v), want another than the ended %d", next, err, ended)
			}
			if stored := readSessionRow(t, database, row.name); stored != "- - dave {}" {
				t.Errorf("after the first use was ended the row holds %q, want only the next use's", stored)
			}
		})
	}
}

func TestAWaitForAFirstUseEndsBeforeItsTransactionAndKeepsTheConnection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, row := range []struct{ name, begin string }{
		{"no limits", `begin`},
		{"a stricter transaction limit", `begin; set local transaction_timeout = '3s'`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			names, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = names.Rollback(context.Background()) })
			if _, err := names.Exec(ctx, `insert into session_owners (session_id, login) values ($1, 'carol')`, row.name); err != nil {
				t.Fatal(err)
			}
			waiter, err := database.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: row.begin})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
			conn := waiter.Conn()
			use := SessionUse{Session: row.name, Person: "carol"}
			if _, err := RecordSessionUse(ctx, waiter, use); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				t.Fatalf("a first use that waits for what names its session answered %v, want its lock_timeout (%s)", err, pgerrcode.LockNotAvailable)
			}
			if err := waiter.Rollback(ctx); err != nil || conn.IsClosed() {
				t.Fatalf("roll back the use that gave up: %v (connection closed: %t), want the connection kept", err, conn.IsClosed())
			}
			if err := names.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := RecordSessionUse(ctx, database.Pool, use); err != nil {
				t.Fatalf("the next use once nothing names the session: %v", err)
			}
		})
	}
}

func TestCanonicalSessionMutationAnnouncesOnlyAfterCommit(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := testwait.Context(t)
	conn, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	const channel = "dispatch_session_access_changed"
	if _, err := conn.Exec(ctx, "listen "+channel); err != nil {
		t.Fatal(err)
	}
	next := func() string {
		t.Helper()
		bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		note, err := conn.WaitForNotification(bounded)
		if err != nil {
			t.Fatal(err)
		}
		return note.Payload
	}
	marker := func(q Queryer) {
		t.Helper()
		var sent bool
		if err := q.QueryRow(ctx, `select true from pg_notify($1, 'marker')`, channel).Scan(&sent); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	use := SessionUse{Session: "announced", Person: "carol"}
	if _, err := RecordSessionUse(ctx, tx, use); err != nil {
		t.Fatal(err)
	}
	marker(database.Pool)
	if got := next(); got != "marker" {
		t.Fatalf("uncommitted session change announced %q before the marker", got)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := next(); got != "" {
		t.Fatalf("committed session change announced %q, want empty payload", got)
	}
	if _, err := RecordSessionUse(ctx, database.Pool, use); err != nil {
		t.Fatal(err)
	}
	marker(database.Pool)
	if got := next(); got != "marker" {
		t.Fatalf("unchanged session use announced %q, want no change before marker", got)
	}
	if _, err := database.Pool.Exec(ctx, `update agent_sessions set person = null where id = 'announced'`); err != nil {
		t.Fatal(err)
	}
	if got := next(); got != "" {
		t.Fatalf("old writer metadata change announced %q, want empty payload", got)
	}
}

// TestASessionOfAPersonOfAnUnknownKindIsHeldToItsOneProject, as a limited person's is. The control is a full member.
func TestASessionOfAPersonOfAnUnknownKindIsHeldToItsOneProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	changeRow(t, database, `alter table people drop constraint people_member_kind_check`)
	for kind, want := range map[string]string{"guest": "ALPHA", "restricted": "ALPHA", "full": ""} {
		changeRow(t, database, `insert into people (email, member_kind) values ($1, $2)`, kind+"@example.com", kind)
		if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: "of-" + kind, Person: kind + "@example.com", Projects: []string{"ALPHA"}}); err != nil {
			t.Fatal(err)
		}
		var project string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(project_key, '') from agent_sessions where id = $1`, "of-"+kind).Scan(&project); err != nil || project != want {
			t.Errorf("the session of a member of the kind %s is held to %q (%v), want %q", kind, project, err, want)
		}
	}
}
