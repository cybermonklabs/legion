package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	messageInAlpha          = `{"project_key":"ALPHA", "owner":null, "parties":null}`
	messageOfFrankAlone     = `{"project_key":null, "owner":"person:frank", "parties":["person:frank"]}`
	messageOfFrankAndCarol  = `{"project_key":null, "owner":"person:frank", "parties":["person:carol","person:frank"]}`
	suggestionOfAlpha       = "BETA {ALPHA} false {}"
	suggestionOfErinSession = "BETA {} true {person:erin}"
)

type sessionWrite func(context.Context, pgx.Tx) error

type sessionWriter struct {
	name  string
	tx    pgx.Tx
	pid   uint32
	write sessionWrite
}

type sessionRecord struct {
	row         string
	ties        string
	suggestions string
}

func TestAFirstUseAndARowThatNamesItsSessionAgreeInEveryOrder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openFirstUseStore(t)
	for _, child := range []struct {
		name      string
		write     func(string) sessionWrite
		rowBefore sessionRecord
		rowAfter  sessionRecord
	}{
		{
			name:      "a tie",
			write:     func(session string) sessionWrite { return tieSessionTo(session, "carol") },
			rowBefore: sessionRecord{row: "ALPHA broker - {ALPHA}", ties: "carol ALPHA - -", suggestions: "none"},
			rowAfter:  sessionRecord{row: "ALPHA broker carol {ALPHA}", ties: "carol ALPHA - -", suggestions: "none"},
		},
		{
			name:      "a suggestion",
			write:     func(session string) sessionWrite { return suggestItem("session", session, nil) },
			rowBefore: sessionRecord{row: "ALPHA broker carol {ALPHA}", ties: "none", suggestions: suggestionOfAlpha},
			rowAfter:  sessionRecord{row: "ALPHA broker carol {ALPHA}", ties: "none", suggestions: suggestionOfAlpha},
		},
	} {
		for _, order := range []struct {
			name                string
			childFirst          bool
			secondCommitsAtOnce bool
		}{
			{name: "writes first and commits first", childFirst: true},
			{name: "writes first and the use tries to commit first", childFirst: true, secondCommitsAtOnce: true},
			{name: "writes after the use, which commits first"},
			{name: "writes after the use and tries to commit first", secondCommitsAtOnce: true},
		} {
			session := child.name + " " + order.name
			t.Run(session, func(t *testing.T) {
				row := beginSessionWriter(t, ctx, database, child.name, child.write(session))
				use := beginSessionWriter(t, ctx, database, "the first use", useSession(brokerUseOf(session)))
				first, second, want := use, row, child.rowAfter
				if order.childFirst {
					first, second, want = row, use, child.rowBefore
				}
				if order.secondCommitsAtOnce {
					second.write = committing(second.write)
				}
				first.writeNow(t, ctx)
				finish := second.writeBehind(t, ctx, database, first)
				first.commit(t, ctx)
				finish()
				if !order.secondCommitsAtOnce {
					second.commit(t, ctx)
				}
				requireSession(t, ctx, database, session, want)
			})
		}
	}
	requireOtherSessionsUnchanged(t, ctx, database)
}

func TestTwoRowsThatNameASessionInOneTransactionTakeItsFirstUsesProject(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openFirstUseStore(t)

	t.Run("the first use waits between the two rows", func(t *testing.T) {
		const session = "a session named twice before its use"
		rows := beginSessionWriter(t, ctx, database, "the transaction of two rows", tieSessionTo(session, "carol"))
		use := beginSessionWriter(t, ctx, database, "the first use", useSession(brokerUseOf(session)))
		rows.writeNow(t, ctx)
		finish := use.writeBehind(t, ctx, database, rows)
		if err := suggestItem("session", session, nil)(ctx, rows.tx); err != nil {
			t.Fatalf("write the second row while the first use waits: %v", err)
		}
		rows.commit(t, ctx)
		finish()
		use.commit(t, ctx)
		requireSession(t, ctx, database, session, sessionRecord{row: "ALPHA broker - {ALPHA}", ties: "carol ALPHA - -", suggestions: suggestionOfAlpha})
	})

	t.Run("both rows wait for the first use", func(t *testing.T) {
		const session = "a session named twice after its use"
		use := beginSessionWriter(t, ctx, database, "the first use", useSession(brokerUseOf(session)))
		rows := beginSessionWriter(t, ctx, database, "the transaction of two rows", func(ctx context.Context, tx pgx.Tx) error {
			if err := suggestItem("session", session, nil)(ctx, tx); err != nil {
				return err
			}
			return tieSessionTo(session, "carol")(ctx, tx)
		})
		use.writeNow(t, ctx)
		finish := rows.writeBehind(t, ctx, database, use)
		use.commit(t, ctx)
		finish()
		rows.commit(t, ctx)
		requireSession(t, ctx, database, session, sessionRecord{row: "ALPHA broker carol {ALPHA}", ties: "carol ALPHA - -", suggestions: suggestionOfAlpha})
	})
	requireOtherSessionsUnchanged(t, ctx, database)
}

func TestASecondPersonTiedBesideAFirstUseHoldsTheSessionsKeys(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openFirstUseStore(t)
	for _, row := range []struct {
		name     string
		use      func(string) SessionUse
		tieFirst bool
		want     sessionRecord
		message  string
	}{
		{
			name:     "a broker token, the tie first",
			use:      brokerUseOf,
			tieFirst: true,
			want:     sessionRecord{row: "ALPHA broker - {ALPHA}", ties: "dave ALPHA - -", suggestions: "none"},
			message:  messageInAlpha,
		},
		{
			name:    "a broker token, the use first",
			use:     brokerUseOf,
			want:    sessionRecord{row: "ALPHA broker carol {ALPHA}", ties: "dave ALPHA - -", suggestions: "none"},
			message: messageInAlpha,
		},
		{
			name:     "a limited member's token, the tie first",
			use:      personalUseOf,
			tieFirst: true,
			want:     sessionRecord{row: "- - - {ALPHA}", ties: "dave - session:a limited member's token, the tie first {}", suggestions: "none"},
			message:  messageOfFrankAlone,
		},
		{
			name:    "a limited member's token, the use first",
			use:     personalUseOf,
			want:    sessionRecord{row: "ALPHA personal carol {ALPHA}", ties: "dave ALPHA - -", suggestions: "none"},
			message: messageInAlpha,
		},
		{
			name:     "a token of no project, the tie first",
			use:      unplacedUseOf,
			tieFirst: true,
			want:     sessionRecord{row: "- - - {}", ties: "dave - session:a token of no project, the tie first {}", suggestions: "none"},
			message:  messageOfFrankAlone,
		},
		{
			name:    "a token of no project, the use first",
			use:     unplacedUseOf,
			want:    sessionRecord{row: "- - carol {}", ties: "dave - session:a token of no project, the use first {person:carol}", suggestions: "none"},
			message: messageOfFrankAndCarol,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			tie := beginSessionWriter(t, ctx, database, "the second person's tie", tieSessionTo(row.name, "dave"))
			use := beginSessionWriter(t, ctx, database, "carol's first use", useSession(row.use(row.name)))
			first, second := use, tie
			if row.tieFirst {
				first, second = tie, use
			}
			first.writeNow(t, ctx)
			finish := second.writeBehind(t, ctx, database, first)
			first.commit(t, ctx)
			finish()
			second.commit(t, ctx)

			requireSession(t, ctx, database, row.name, row.want)
			requireMessageTo(t, ctx, database, row.name, row.message)
		})
	}
	requireOtherSessionsUnchanged(t, ctx, database)
}

func TestAFirstUseAndATieFinishAfterTheOtherRollsBack(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openFirstUseStore(t)

	t.Run("the tie rolls back", func(t *testing.T) {
		const session = "a session whose tie is undone"
		tie := beginSessionWriter(t, ctx, database, "the tie", tieSessionTo(session, "dave"))
		use := beginSessionWriter(t, ctx, database, "the first use", useSession(brokerUseOf(session)))
		tie.writeNow(t, ctx)
		finish := use.writeBehind(t, ctx, database, tie)
		tie.rollBack(t, ctx)
		finish()
		use.commit(t, ctx)
		requireSession(t, ctx, database, session, sessionRecord{row: "ALPHA broker carol {ALPHA}", ties: "none", suggestions: "none"})
	})

	t.Run("the first use rolls back", func(t *testing.T) {
		const session = "a session whose first use is undone"
		use := beginSessionWriter(t, ctx, database, "the first use", useSession(brokerUseOf(session)))
		tie := beginSessionWriter(t, ctx, database, "the tie", tieSessionTo(session, "dave"))
		use.writeNow(t, ctx)
		finish := tie.writeBehind(t, ctx, database, use)
		use.rollBack(t, ctx)
		finish()
		tie.commit(t, ctx)
		requireSession(t, ctx, database, session, sessionRecord{row: "no row", ties: "dave - session:a session whose first use is undone {}", suggestions: "none"})

		writeSession(t, ctx, database, useSession(brokerUseOf(session)))
		requireSession(t, ctx, database, session, sessionRecord{row: "ALPHA broker - {ALPHA}", ties: "dave ALPHA - -", suggestions: "none"})
	})
	requireOtherSessionsUnchanged(t, ctx, database)
}

// TestARowThatWaitedForAFirstUseHoldsBackTheSessionsPlacement: a placement looks for rows that name the session before
// its wait and after it, and only the second look can find this one.
func TestARowThatWaitedForAFirstUseHoldsBackTheSessionsPlacement(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openFirstUseStore(t)
	for _, row := range []struct {
		name      string
		write     func(string) sessionWrite
		rowBefore sessionRecord
		rowAfter  sessionRecord
	}{
		{
			name:      "tie",
			write:     func(session string) sessionWrite { return tieSessionTo(session, "carol") },
			rowBefore: sessionRecord{ties: "carol - session:tie placed later {person:erin}", suggestions: "none"},
			rowAfter:  sessionRecord{row: "ALPHA broker - {ALPHA}", ties: "carol ALPHA - -", suggestions: "none"},
		},
		{
			name:      "suggestion",
			write:     func(session string) sessionWrite { return suggestItem("session", session, nil) },
			rowBefore: sessionRecord{ties: "none", suggestions: suggestionOfErinSession},
			rowAfter:  sessionRecord{row: "ALPHA broker - {ALPHA}", ties: "none", suggestions: suggestionOfAlpha},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := row.name + " placed later"
			use := beginSessionWriter(t, ctx, database, "the first use, of no project", useSession(SessionUse{Session: session, Person: "erin"}))
			child := beginSessionWriter(t, ctx, database, "the "+row.name, row.write(session))
			placement := beginSessionWriter(t, ctx, database, "the use that places the session", useSession(brokerUseOf(session)))
			use.writeNow(t, ctx)
			finish := child.writeBehind(t, ctx, database, use)
			use.commit(t, ctx)
			finish()
			ties, suggestions := rowsNamingSession(t, ctx, child.tx, session)
			if held := (sessionRecord{ties: ties, suggestions: suggestions}); held != row.rowBefore {
				t.Errorf("the %s that waited holds %+v, want %+v", row.name, held, row.rowBefore)
			}

			placed := placement.writeBehind(t, ctx, database, child)
			child.commit(t, ctx)
			placed()
			placement.commit(t, ctx)
			requireSession(t, ctx, database, session, row.rowAfter)
		})
	}
	requireOtherSessionsUnchanged(t, ctx, database)
}

func TestAProvenUseBesideAnEdgesReportDecidesTheSessionInEveryOrder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openFirstUseStore(t)
	for _, order := range []struct {
		name                           string
		edgeFirst, secondCommitsAtOnce bool
	}{
		{name: "the report writes and commits first", edgeFirst: true},
		{name: "the report writes first and the use tries to commit first", edgeFirst: true, secondCommitsAtOnce: true},
		{name: "the use writes and commits first"},
		{name: "the use writes first and the report tries to commit first", secondCommitsAtOnce: true},
	} {
		t.Run(order.name, func(t *testing.T) {
			writeSession(t, ctx, database, suggestItem("session", order.name, nil))
			report := beginSessionWriter(t, ctx, database, "the edge's report", useSession(edgeReportOf(order.name)))
			use := beginSessionWriter(t, ctx, database, "the first use", useSession(brokerUseOf(order.name)))
			first, second := use, report
			if order.edgeFirst {
				first, second = report, use
			}
			if order.secondCommitsAtOnce {
				second.write = committing(second.write)
			}
			first.writeNow(t, ctx)
			finish := second.writeBehind(t, ctx, database, first)
			first.commit(t, ctx)
			finish()
			if !order.secondCommitsAtOnce {
				second.commit(t, ctx)
			}
			requireSession(t, ctx, database, order.name, sessionRecord{row: "ALPHA broker carol {ALPHA,BETA}", ties: "none", suggestions: suggestionOfAlpha})
		})
	}
	requireOtherSessionsUnchanged(t, ctx, database)
}

func TestAProvenUseAfterAnEdgesReportWaitsForTheRowsThatNameItsSession(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openFirstUseStore(t)
	for _, row := range []struct {
		name  string
		write func(string) sessionWrite
		want  sessionRecord
	}{
		{"a tie after the report", func(session string) sessionWrite { return tieSessionTo(session, "dave") },
			sessionRecord{row: "ALPHA broker - {ALPHA,BETA}", ties: "dave ALPHA - -", suggestions: "none"}},
		{"a suggestion after the report", func(session string) sessionWrite { return suggestItem("session", session, nil) },
			sessionRecord{row: "ALPHA broker carol {ALPHA,BETA}", ties: "none", suggestions: suggestionOfAlpha}},
	} {
		t.Run(row.name, func(t *testing.T) {
			writeSession(t, ctx, database, useSession(edgeReportOf(row.name)))
			named := beginSessionWriter(t, ctx, database, row.name, row.write(row.name))
			use := beginSessionWriter(t, ctx, database, "the first use", useSession(brokerUseOf(row.name)))
			named.writeNow(t, ctx)
			finish := use.writeBehind(t, ctx, database, named)
			named.commit(t, ctx)
			finish()
			use.commit(t, ctx)
			requireSession(t, ctx, database, row.name, row.want)
		})
	}
	requireOtherSessionsUnchanged(t, ctx, database)
}

func TestAMessageToASessionThatOnlyAnEdgeReportedStaysItsWriters(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openFirstUseStore(t)
	const session = "a session that an edge reported"
	writeSession(t, ctx, database, useSession(edgeReportOf(session)))
	requireMessageTo(t, ctx, database, session, messageOfFrankAlone)
	writeSession(t, ctx, database, useSession(brokerUseOf(session)))
	requireMessageTo(t, ctx, database, session, messageInAlpha)
	requireOtherSessionsUnchanged(t, ctx, database)
}

func TestAnotherWritersNewSessionWaitsForTheRowThatNamesIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openFirstUseStore(t)
	const session = "a session another writer makes"
	tie := beginSessionWriter(t, ctx, database, "the tie", tieSessionTo(session, "carol"))
	made := beginSessionWriter(t, ctx, database, "the new session", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, 'ALPHA', true)`, session)
		return err
	})
	tie.writeNow(t, ctx)
	finish := made.writeBehind(t, ctx, database, tie)
	tie.commit(t, ctx)
	finish()
	made.commit(t, ctx)
	requireSession(t, ctx, database, session, sessionRecord{row: "ALPHA broker - {}", ties: "carol ALPHA - -", suggestions: "none"})
	requireOtherSessionsUnchanged(t, ctx, database)
}

func TestOnlyARowThatNamesASessionWithNoRowTakesTheFirstUsesLock(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openFirstUseStore(t)
	for _, session := range []string{"reported twice", "reported first"} {
		writeSession(t, ctx, database, useSession(edgeReportOf(session)))
	}
	for _, row := range []struct {
		name  string
		id    string
		write sessionWrite
		locks string
	}{
		{name: "a tie of a session with a row", id: "elsewhere", write: tieSessionTo("elsewhere", "carol")},
		{name: "a suggestion of a session with a row", id: "elsewhere", write: suggestItem("session", "elsewhere", nil)},
		{name: "a second person's use of a session with a row", id: "elsewhere", write: useSession(brokerUseOf("elsewhere"))},
		{name: "a change of a tie that names no other session", id: "never used", write: func(ctx context.Context, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `update session_owners set login = 'dave' where session_id = 'never used'`)
			if err == nil && tag.RowsAffected() != 1 {
				err = fmt.Errorf("changed %d ties, want 1", tag.RowsAffected())
			}
			return err
		}},
		{name: "a suggestion of an issue", id: "BETA-1", write: suggestItem("issue", "BETA-1", "BETA-1")},
		{name: "a tie of a session with no row", id: "tied first", write: tieSessionTo("tied first", "carol"), locks: "ShareLock"},
		{name: "a suggestion of a session with no row", id: "suggested first", write: suggestItem("session", "suggested first", nil), locks: "ShareLock"},
		{name: "a first use", id: "used first", write: useSession(brokerUseOf("used first")), locks: "ExclusiveLock"},
		{name: "an edge's report of a session with a row", id: "elsewhere", write: useSession(edgeReportOf("elsewhere"))},
		{name: "an edge's second report", id: "reported twice", write: useSession(edgeReportOf("reported twice"))},
		{name: "a personal token's use after an edge's report", id: "reported twice", write: useSession(personalUseOf("reported twice"))},
		{name: "a first proven use after an edge's report", id: "reported first", write: useSession(brokerUseOf("reported first")), locks: "ExclusiveLock"},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder := beginSessionWriter(t, ctx, database, "the holder of the lock on "+row.id, func(ctx context.Context, tx pgx.Tx) error {
				return lockFirstUse(ctx, tx, row.id)
			})
			writer := beginSessionWriter(t, ctx, database, row.name, row.write)
			holder.writeNow(t, ctx)
			if row.locks == "" {
				finish, waited := writer.writeAlongside(t, ctx, database, holder)
				if waited {
					t.Fatalf("%s waits for %s, want it to take no first-use lock", writer.name, holder.name)
				}
				finish()
			} else {
				finish := writer.writeBehind(t, ctx, database, holder)
				holder.rollBack(t, ctx)
				finish()
			}

			var locks string
			if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(distinct mode, ' '), '') from pg_locks
				where locktype = 'advisory' and objsubid = 2 and classid::bigint = $1 and pid = $2 and granted`,
				int64(SessionLockNamespace), int32(writer.pid)).Scan(&locks); err != nil {
				t.Fatalf("read the first-use locks of %s: %v", row.name, err)
			}
			if locks != row.locks {
				t.Errorf("%s holds the first-use locks %q, want %q", row.name, locks, row.locks)
			}
		})
	}
	requireOtherSessionsUnchanged(t, ctx, database)
}

//nolint:paralleltest // every statement runs under the 200 ms role default it gives its database (lockWaitRoleDefault, testdb.WithRoleStatementTimeout), a wall-clock bound parallel tests' load could push a statement around the wait past.
func TestAFirstSessionUseWaitsPastTheRolesDefault(t *testing.T) {
	ctx := testwait.Context(t)
	database := openFirstUseStore(t)
	var name string
	if err := database.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the test's database: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(name, lockWaitRoleDefault)); err != nil {
		t.Fatalf("give the role a default statement_timeout of %s: %v", lockWaitRoleDefault, err)
	}
	opened, err := pgxpool.NewWithConfig(ctx, database.Pool.Config())
	if err != nil {
		t.Fatalf("open a pool at the role's default: %v", err)
	}
	t.Cleanup(opened.Close)
	slow := NewPool(opened)

	const session = "a session its tie holds"
	write := useSession(brokerUseOf(session))
	holder, waiter := beginLockWaitPair(t, slow, tieSessionTo(session, "dave"), lockWaitConnection(t, slow), write)
	if before := lockWaitTimeoutIn(t, waiter); before != lockWaitRoleDefault {
		t.Fatalf("the first use starts at statement_timeout %s, want the role's default %s, or this test reads nothing", before, lockWaitRoleDefault)
	}
	tie := sessionWriter{name: "the tie", tx: holder, pid: holder.Conn().PgConn().PID()}
	use := sessionWriter{name: "the first use", tx: waiter, pid: waiter.Conn().PgConn().PID(), write: write}
	finish := use.writeBehind(t, ctx, database, tie)
	testwait.Span(t, lockWaitPastTheDefault, lockWaitSpanWhy)
	tie.commit(t, ctx)
	finish()
	if after := lockWaitTimeoutIn(t, waiter); after != lockWaitRoleDefault {
		t.Errorf("statement_timeout = %s after the first use's wait, want the role's default %s back", after, lockWaitRoleDefault)
	}
	use.commit(t, ctx)
	requireSession(t, ctx, database, session, sessionRecord{row: "ALPHA broker - {ALPHA}", ties: "dave ALPHA - -", suggestions: "none"})
}

func openFirstUseStore(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	setSessionHistory(t, database, "-infinity")
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "people", map[string]any{"email": "carol", "member_kind": "restricted"})
	plant(t, database, "issues", map[string]any{"key": "BETA-1", "project_key": "BETA"})
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, person) values ('elsewhere', 'BETA', true, 'erin')`)
	changeRow(t, database, `insert into session_owners (session_id, login) values ('elsewhere', 'erin'), ('never used', 'erin')`)
	return database
}

func requireOtherSessionsUnchanged(t *testing.T, ctx context.Context, database *Store) {
	t.Helper()
	requireSession(t, ctx, database, "elsewhere", sessionRecord{row: "BETA broker erin {}", ties: "erin BETA - -", suggestions: "none"})
	requireSession(t, ctx, database, "never used", sessionRecord{row: "no row", ties: "erin - session:never used {}", suggestions: "none"})
}

func requireSession(t *testing.T, ctx context.Context, database *Store, session string, want sessionRecord) {
	t.Helper()
	held := sessionRecord{row: readSessionRow(t, database, session)}
	held.ties, held.suggestions = rowsNamingSession(t, ctx, database.Pool, session)
	if held != want {
		t.Errorf("the session %q holds %+v, want %+v", session, held, want)
	}
}

func rowsNamingSession(t *testing.T, ctx context.Context, q Queryer, session string) (ties, suggestions string) {
	t.Helper()
	if err := q.QueryRow(ctx, `select
			coalesce((select string_agg(concat_ws(' ', login, coalesce(project_key, '-'), coalesce(owner, '-'), coalesce(parties::text, '-')), ', ' order by login)
				from session_owners where session_id = $1), 'none'),
			coalesce((select string_agg(concat_ws(' ', coalesce(project_key, '-'), coalesce(target_project_keys::text, '-'),
					coalesce(target_owner_required::text, '-'), coalesce(target_parties::text, '-')), ', ')
				from write_suggestions where suggested_kind = 'session' and suggested_id = $1), 'none')`, session).Scan(&ties, &suggestions); err != nil {
		t.Fatalf("read the rows that name the session %q: %v", session, err)
	}
	return ties, suggestions
}

func requireMessageTo(t *testing.T, ctx context.Context, database *Store, session, want string) {
	t.Helper()
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `insert into messages
		(id, issue_key, author, body, target, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence, created_at)
		values (gen_random_uuid(), null, '{"kind":"user","id":"frank"}', 'Is this still running?', 'session:' || $1::text, null, null, null, null, now())
		returning to_jsonb(messages)`, session), want)
}

func brokerUseOf(session string) SessionUse {
	return SessionUse{Session: session, Person: "carol", Project: "ALPHA", Projects: []string{"ALPHA"}, Broker: true}
}

// edgeReportOf is an edge's report of session with the project BETA, where brokerUseOf is its use in ALPHA.
func edgeReportOf(session string) SessionUse {
	return SessionUse{Session: session, Person: "carol", Project: "BETA", Projects: []string{"BETA"}, Broker: true, AtEdge: true}
}

func personalUseOf(session string) SessionUse {
	return SessionUse{Session: session, Person: "carol", Projects: []string{"ALPHA"}}
}

func unplacedUseOf(session string) SessionUse {
	return SessionUse{Session: session, Person: "carol"}
}

func useSession(use SessionUse) sessionWrite {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := RecordSessionUse(ctx, tx, use)
		return err
	}
}

func tieSessionTo(session, login string) sessionWrite {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into session_owners (session_id, login)
			select $1, $2
			where not exists (
				select 1 from session_owners recorded where recorded.session_id = $1 and recorded.login = $2)`, session, login)
		return err
	}
}

func suggestItem(kind, id string, issue any) sessionWrite {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into write_suggestions
			(source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_issue_key)
			values ('issue', 'BETA-1', 'user', 'carol', 'related', 1, $1, $2, $3)`, kind, id, issue)
		return err
	}
}

func committing(write sessionWrite) sessionWrite {
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := write(ctx, tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
}

func writeSession(t *testing.T, ctx context.Context, database *Store, write sessionWrite) {
	t.Helper()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error { return write(ctx, tx) }); err != nil {
		t.Fatalf("write in a transaction of its own: %v", err)
	}
}

func beginSessionWriter(t *testing.T, ctx context.Context, database *Store, name string, write sessionWrite) sessionWriter {
	t.Helper()
	tx, pid := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	return sessionWriter{name: name, tx: tx, pid: pid, write: write}
}

func (w sessionWriter) writeNow(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := w.write(ctx, w.tx); err != nil {
		t.Fatalf("%s: %v", w.name, err)
	}
}

func (w sessionWriter) commit(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := w.tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", w.name, err)
	}
}

func (w sessionWriter) rollBack(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := w.tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back %s: %v", w.name, err)
	}
}

func (w sessionWriter) writeBehind(t *testing.T, ctx context.Context, database *Store, holder sessionWriter) (finish func()) {
	t.Helper()
	finish, waited := w.writeAlongside(t, ctx, database, holder)
	if !waited {
		t.Errorf("%s answered before the transaction of %s ended, want it to wait", w.name, holder.name)
	}
	return finish
}

func (w sessionWriter) writeAlongside(t *testing.T, ctx context.Context, database *Store, other sessionWriter) (finish func(), waited bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	answered := make(chan error, 1)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		answered <- w.write(ctx, w.tx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, w.name+" to stop before its transaction is rolled back", joined)
	})
	err, early := awaitBlockedBy(t, database, other.pid, w.pid, answered)
	return func() {
		t.Helper()
		if !early {
			err = testwait.Receive(t, w.name+" to answer once the transaction of "+other.name+" ended", answered)
		}
		if err != nil {
			t.Fatalf("%s: %v", w.name, err)
		}
	}, !early
}
