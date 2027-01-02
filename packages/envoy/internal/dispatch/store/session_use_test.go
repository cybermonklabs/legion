//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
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
			from agent_sessions where id = $1), 'no row')`, session).Scan(&row); err != nil {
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
	plant(t, database, "events", map[string]any{"type": "issue.updated", "actor": map[string]any{"kind": "session", "id": "wrote-before"}})
	plant(t, database, "events", map[string]any{"type": "issue.updated", "actor": map[string]any{"kind": "user", "id": "carol", "act": map[string]any{"session": "acted-before"}}})
	plant(t, database, "session_owners", map[string]any{"session_id": "tied-before", "login": "carol"})
	plant(t, database, "session_owners", map[string]any{"session_id": "signed in to by somebody else", "login": "dave"})
	plant(t, database, "people", map[string]any{"email": "frank", "member_kind": "restricted"})
	plant(t, database, "people", map[string]any{"email": "erin", "member_kind": "full"})
	plant(t, database, "events", map[string]any{"type": "issue.updated", "actor": map[string]any{"kind": "session", "id": "listed, and it wrote"}})
	for _, listed := range []string{"listed-alone", "listed, and it wrote"} {
		changeRow(t, database, `insert into agent_sessions (id, seen_before) values ($1, true)`, listed)
	}
	signedInBefore := map[string]string{
		"signed in to after a false use": "carol", "signed in to between two uses of no person": "carol",
		"signed in to by a colleague between two uses of no person": "dave",
	}

	carol := SessionUse{Person: "carol", Projects: []string{"ALPHA"}}
	dave := SessionUse{Person: "dave", Projects: []string{"BETA"}}
	erin := SessionUse{Person: "erin", Projects: []string{"ALPHA"}}
	broker := func(use SessionUse) SessionUse { use.Broker = true; return use }
	worker := func(project string) SessionUse {
		return SessionUse{Broker: true, Project: project, Projects: []string{project}}
	}
	for _, row := range []struct {
		session string
		uses    []SessionUse
		settled []bool
		want    string
		refused []int
	}{
		{"a worker's session", []SessionUse{worker("ALPHA")}, []bool{true}, "ALPHA broker - {ALPHA}", nil},
		{"a worker's session, then another project's", []SessionUse{worker("ALPHA"), worker("BETA")}, []bool{true, true}, "ALPHA broker - {ALPHA,BETA}", nil},
		{"a limited member's personal token", []SessionUse{carol}, []bool{true}, "ALPHA personal carol {ALPHA}", nil},
		{"a limited member's broker token", []SessionUse{broker(carol)}, []bool{true}, "ALPHA broker carol {ALPHA}", nil},
		{"a limited member's token of two projects", []SessionUse{{Person: "carol", Projects: []string{"BETA", "ALPHA"}}}, []bool{true}, "- - carol {ALPHA,BETA}", nil},
		{"a limited member's second token", []SessionUse{{Person: "carol"}, carol}, []bool{true, true}, "ALPHA personal carol {ALPHA}", nil},
		{"a full member's token", []SessionUse{dave}, []bool{false}, "- - dave {BETA}", nil},
		{"a full member's broker token", []SessionUse{broker(dave)}, []bool{false}, "- - dave {BETA}", nil},
		{"a limited member after a colleague", []SessionUse{dave, carol}, []bool{false, false}, "- - dave {BETA}", []int{1}},
		{"a colleague after a limited member", []SessionUse{carol, dave, carol}, []bool{true, false, true}, "ALPHA personal carol {ALPHA}", []int{1}},
		{"a colleague after a colleague", []SessionUse{dave, erin, dave}, []bool{false, true, true}, "- - - {ALPHA,BETA}", nil},
		{"a limited member after a credential of no person", []SessionUse{{}, carol}, []bool{true, false}, "- - - {}", []int{1}},
		{"a credential of no person after a limited member", []SessionUse{carol, {}, carol}, []bool{true, false, true}, "ALPHA personal carol {ALPHA}", []int{1}},
		{"a credential of no person after a colleague", []SessionUse{dave, {}}, []bool{false, true}, "- - - {BETA}", nil},
		{"a limited member after another limited member", []SessionUse{carol, {Person: "frank", Projects: []string{"BETA"}}}, []bool{true, false}, "ALPHA personal carol {ALPHA}", []int{1}},
		{"a colleague whose token lost its whole list, after a limited member", []SessionUse{carol, {Person: "dave", Lost: []string{"BETA"}, Broker: true}}, []bool{true, true}, "ALPHA personal - {ALPHA,BETA}", nil},
		{"a limited member's token that lost its only project", []SessionUse{{Person: "carol", Lost: []string{"ALPHA"}, Broker: true}}, []bool{true}, "- - carol {ALPHA}", nil},
		{"a limited member's token that lost one of two projects", []SessionUse{{Person: "carol", Projects: []string{"BETA"}, Lost: []string{"ALPHA"}, Broker: true}}, []bool{true}, "BETA broker carol {ALPHA,BETA}", nil},
		{"a full member's token whose lost project the row lacks", []SessionUse{dave, {Person: "dave", Projects: []string{"BETA"}, Lost: []string{"ALPHA"}}}, []bool{false, false}, "- - dave {ALPHA,BETA}", nil},
		{"a limited member after a worker", []SessionUse{worker("BETA"), carol}, []bool{true, false}, "BETA broker - {BETA}", []int{1}},
		{"wrote-before", []SessionUse{carol}, []bool{false}, "no row", []int{0}},
		{"acted-before", []SessionUse{carol}, []bool{false}, "no row", []int{0}},
		{"tied-before", []SessionUse{carol}, []bool{true}, "- - - {ALPHA}", nil},
		{"listed-alone", []SessionUse{carol}, []bool{false}, "- - carol {ALPHA}", nil},
		{"listed, and it wrote", []SessionUse{carol}, []bool{false}, "- - - {}", []int{0}},
		{"signed in to after a false use", []SessionUse{{Person: "frank"}, broker(carol), carol}, []bool{true, true, true}, "ALPHA broker - {ALPHA}", nil},
		{"signed in to between two uses of no person", []SessionUse{{}, broker(carol), {}}, []bool{true, true, false}, "ALPHA broker - {ALPHA}", []int{2}},
		{"signed in to by a colleague between two uses of no person", []SessionUse{{}, broker(dave), {}}, []bool{true, false, true}, "- - - {BETA}", nil},
		{"signed in to by somebody else", []SessionUse{carol}, []bool{false}, "no row", []int{0}},
	} {
		for i, use := range row.uses {
			use.Session = row.session
			if person := signedInBefore[row.session]; i == 1 && person != "" {
				changeRow(t, database, `insert into session_owners (session_id, login) values ($1, $2)`, row.session, person)
			}
			refused := slices.Contains(row.refused, i)
			if settled, err := RecordSessionUse(ctx, database.Pool, use); errors.Is(err, ErrSessionClosed) != refused || !refused && err != nil || settled != row.settled[i] {
				t.Fatalf("%s: use %d: settled=%t, %v, want settled=%t and refused=%t", row.session, i, settled, err, row.settled[i], refused)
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
			name, kind string
			settled    bool
			want       string
		}{
			{"a full member", "full", false, "- - dave {BETA}"},
			{"a limited member", "restricted", true, "BETA personal dave {BETA}"},
		} {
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
		listed        bool
		refused       bool
	}{
		{"two colleagues", erin, SessionUse{Person: "gus", Projects: []string{"BETA"}}, "- - - {ALPHA,BETA}", false, false},
		{"two colleagues, of a listed session", erin, SessionUse{Person: "gus", Projects: []string{"BETA"}}, "- - - {ALPHA,BETA}", true, false},
		{"a colleague after a limited member", carol, erin, "ALPHA personal carol {ALPHA}", false, true},
		{"a colleague after a limited member, of a listed session", carol, erin, "- - carol {ALPHA}", true, true},
		{"a limited member after a colleague, of a listed session", erin, carol, "- - erin {ALPHA}", true, true},
		{"no person first", SessionUse{}, carol, "- - - {}", false, true},
		{"no person second", carol, SessionUse{}, "ALPHA personal carol {ALPHA}", false, true},
		{"no person first, of a listed session", SessionUse{}, carol, "- - - {}", true, true},
	} {
		t.Run("concurrent first uses by "+row.name, func(t *testing.T) {
			if row.listed {
				changeRow(t, database, `insert into agent_sessions (id, seen_before) values ($1, true)`, row.name)
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			t.Cleanup(cancel)
			first, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = first.Rollback(context.Background()) })
			row.first.Session, row.second.Session = row.name, row.name
			if _, err := RecordSessionUse(ctx, first, row.first); err != nil {
				t.Fatalf("record the first credential's use: %v", err)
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
				if err := database.Pool.QueryRow(ctx, `select $1::int = any(select pid from pg_locks where not granted)`, BackendPID(second)).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting
			})
			if err := first.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the second credential's use", recorded); errors.Is(err, ErrSessionClosed) != row.refused || !row.refused && err != nil {
				t.Fatalf("the second credential's use: %v, want it refused %t", err, row.refused)
			}
			end := second.Commit
			if row.refused {
				end = second.Rollback
			}
			if err := end(ctx); err != nil {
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

	long := carol
	long.Session = strings.Repeat("s", MaxSessionIDBytes+1)
	if settled, err := RecordSessionUse(ctx, database.Pool, long); err != nil || !settled {
		t.Errorf("a use of a session whose id no row can hold: settled=%t, %v", settled, err)
	}
	if held := readSessionRow(t, database, long.Session); held != "no row" {
		t.Errorf("a session id of %d bytes has the row %q, want none", len(long.Session), held)
	}
}

// TestALimitedMembersTokenPlacesNoSessionThatWasUsedBeforeItsRow gives a session that names one person to each kind of
// credential. Only a limited member's personal token rests on that person, so an earlier use decides its answer alone.
func TestALimitedMembersTokenPlacesNoSessionThatWasUsedBeforeItsRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "people", map[string]any{"email": "carol", "member_kind": "restricted"})
	plant(t, database, "people", map[string]any{"email": "dave", "member_kind": "full"})
	for _, history := range []struct {
		name       string
		seenBefore bool
	}{
		{name: "a use came before the row", seenBefore: true},
		{name: "no use came before the row"},
	} {
		t.Run(history.name, func(t *testing.T) {
			limited := "- - carol {ALPHA}"
			if !history.seenBefore {
				limited = "ALPHA personal carol {ALPHA}"
			}
			for _, credential := range []struct {
				name, person string
				use          SessionUse
				settled      bool
				want         string
			}{
				{"a limited member's personal token", "carol", SessionUse{Person: "carol"}, !history.seenBefore, limited},
				{"a limited member's broker token", "carol", SessionUse{Person: "carol", Broker: true}, true, "ALPHA broker carol {ALPHA}"},
				{"a full member's personal token", "dave", SessionUse{Person: "dave"}, false, "- - dave {ALPHA}"},
				{"a full member's broker token", "dave", SessionUse{Person: "dave", Broker: true}, false, "- - dave {ALPHA}"},
				{"a full member's broker token of one project", "dave", SessionUse{Person: "dave", Project: "ALPHA", Broker: true}, true, "ALPHA broker dave {ALPHA}"},
				{"a worker's broker token", "carol", SessionUse{Project: "ALPHA", Broker: true}, true, "ALPHA broker - {ALPHA}"},
			} {
				use := credential.use
				use.Session, use.Projects = history.name+", "+credential.name, []string{"ALPHA"}
				changeRow(t, database, `insert into agent_sessions (id, person, seen_before) values ($1, $2, $3)`, use.Session, credential.person, history.seenBefore)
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
	for _, row := range []struct{ name, limits, want string }{
		{"no limits", ``, "5s 4s"},
		{"longer limits", `set local transaction_timeout = '1min'; set local lock_timeout = '1min'`, "5s 4s"},
		{"stricter limits", `set local transaction_timeout = '3s'; set local lock_timeout = '200ms'`, "3s 200ms"},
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
			held := beginUnderLimits(t, ctx, pool, row.limits)
			conn := pgxConnOf(held)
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
			if _, err := held.Exec(ctx, `select pg_sleep(10)`); !ReadSQLState(err).Is(TransactionTimeout) || ctx.Err() != nil || !conn.IsClosed() {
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

func beginUnderLimits(t *testing.T, ctx context.Context, pool *Pool, limits string) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if limits != "" {
		if _, err := tx.Exec(ctx, limits); err != nil {
			t.Fatalf("%s: %v", limits, err)
		}
	}
	return tx
}

func TestAWaitForAFirstUseEndsBeforeItsTransactionAndKeepsTheConnection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, row := range []struct{ name, limits string }{
		{"no limits", ``},
		{"a stricter transaction limit", `set local transaction_timeout = '3s'`},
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
			waiter := beginUnderLimits(t, ctx, database.Pool, row.limits)
			conn := pgxConnOf(waiter)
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

// TestTheRowKeepsWhoUsedTheSessionWithoutAList: each person stays, and a use by no person is kept as an empty text. A use
// with a list adds nobody, and leaves a row for which no use is recorded as it is. So does a use whose list lost every
// project.
func TestTheRowKeepsWhoUsedTheSessionWithoutAList(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into agent_sessions (id) values ('from-before')`)
	listed := []string{"SEEDA", "SEEDB"}
	for _, step := range []struct {
		session, person string
		projects, lost  []string
		broker          bool
		want            string
	}{
		{"new", "dave", listed, nil, true, "{}"},
		{"new", "dave", nil, nil, true, "{dave}"},
		{"new", "erin", listed, nil, false, "{dave}"},
		{"new", "erin", nil, listed, true, "{dave}"},
		{"new", "erin", nil, nil, false, "{dave,erin}"},
		{"new", "", nil, nil, false, `{"",dave,erin}`},
		{"new", "dave", nil, nil, false, `{"",dave,erin}`},
		{"new-by-nobody", "", nil, nil, false, `{""}`},
		{"new-by-a-lost-list", "dave", nil, listed, true, "{}"},
		{"new-by-a-lost-list", "erin", nil, listed, true, "{}"},
		{"from-before", "dave", listed, nil, false, "nothing recorded"},
		{"from-before", "dave", nil, listed, true, "nothing recorded"},
		{"from-before", "dave", nil, nil, false, "{dave}"},
	} {
		if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: step.session, Person: step.person, Projects: step.projects, Lost: step.lost, Broker: step.broker}); err != nil {
			t.Fatal(err)
		}
		contentWant(t, database, `select coalesce(used_without_list_by::text, 'nothing recorded') from agent_sessions where id = '`+step.session+`'`, step.want)
	}
}
