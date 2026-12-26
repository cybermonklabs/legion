package store

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	racedMessage = "94000000-0000-4000-8000-000000000001"
	racedHandoff = "94000000-0000-4000-8000-000000000002"
	racedFile    = "94000000-0000-4000-8000-000000000003"
	racedAsk     = "94000000-0000-4000-8000-000000000004"
)

func seedRacedChildren(t *testing.T, database *Store) {
	t.Helper()
	for _, project := range []string{"ALPHA", "BETA", "GAMMA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA", "number": 1})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-2", "project_key": "ALPHA", "number": 2})
	// A foreign key locks the parent that it names, which would hide a stamp that does not.
	changeRow(t, database, `do $$
declare held record;
begin
  for held in select conname from pg_constraint where conrelid = 'public.handoffs'::regclass and contype = 'f' loop
    execute format('alter table public.handoffs drop constraint %I', held.conname);
  end loop;
end $$`)
	changeRow(t, database, `insert into messages (id, issue_key, author, body) values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'first')`, racedMessage)
	changeRow(t, database, `insert into handoffs (id, issue_key, phase, version, body, author)
		values ($1, 'ALPHA-1', 'plan', 1, 'first', '{"kind":"user","id":"carol"}')`, racedHandoff)
	changeRow(t, database, `insert into issue_links (issue_key, kind, target_key) values ('ALPHA-1', 'blocked_by', 'ALPHA-2')`)
}

type racedWrite struct{ name, table, statement, moved string }

var racedWrites = []racedWrite{
	{"new content", "messages", `update messages set body = 'second' where id = '` + racedMessage + `'`, "ALPHA-1"},
	{"another parent", "handoffs", `update handoffs set issue_key = 'ALPHA-2' where id = '` + racedHandoff + `'`, "ALPHA-2"},
	{"no keys yet", "handoffs", `update handoffs set body = 'second' where id = '` + racedHandoff + `'`, "ALPHA-1"},
}

// raceChildWithMove commits write and a move of its parent to BETA, each open while the other starts, and answers
// whether the second waited for the first.
func raceChildWithMove(t *testing.T, database *Store, write racedWrite, childFirst bool) (waited bool) {
	t.Helper()
	ctx := testwait.Context(t)
	if write.name == "no keys yet" {
		stripRowSecurityProtection(t, database, []string{write.table})
	}
	move := `update issues set project_key = 'BETA' where key = '` + write.moved + `'`
	first, firstPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	second, secondPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	opened, following := write.statement, move
	if !childFirst {
		opened, following = move, write.statement
	}
	if _, err := first.Exec(ctx, opened); err != nil {
		t.Fatalf("%s: %v", opened, err)
	}
	answered := startRowSecurityStatement(t, ctx, second, following)
	err, early := awaitBlockedBy(t, database, firstPID, secondPID, answered)
	if early && err == nil {
		err = second.Commit(ctx)
	}
	if committed := first.Commit(ctx); committed != nil {
		t.Fatalf("commit %s: %v", opened, committed)
	}
	if !early {
		if err = testwait.Receive(t, "the second write after the first commits", answered); err == nil {
			err = second.Commit(ctx)
		}
	}
	if err != nil {
		t.Fatalf("%s: %v", following, err)
	}
	return !early
}

func TestAChildAndItsParentsKeyMoveAgreeInBothOrders(t *testing.T) {
	t.Parallel()
	for _, write := range racedWrites {
		for _, childFirst := range []bool{true, false} {
			t.Run(write.name+map[bool]string{true: ", the child first", false: ", the move first"}[childFirst], func(t *testing.T) {
				database := openTestStore(t)
				seedRacedChildren(t, database)
				if !raceChildWithMove(t, database, write, childFirst) {
					t.Error("the second write did not wait for the first")
				}
				requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from `+write.table+` t`), `{"project_key":"BETA"}`)
				requireRowSecurityExpectedKeys(t, database, []string{write.table})
			})
		}
	}
}

func TestAStampWithoutItsParentLockKeepsAFormerKey(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedRacedChildren(t, database)
	stamp, err := RowSecurityClasses.stampSQL("handoffs")
	if err != nil {
		t.Fatal(err)
	}
	unlocked := strings.ReplaceAll(stamp, " for key share;", ";")
	if unlocked == stamp {
		t.Fatal("the stamp of handoffs holds no parent lock to remove")
	}
	changeRow(t, database, unlocked)
	if raceChildWithMove(t, database, racedWrites[1], true) {
		t.Error("the move waited for a child that locked no parent")
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from handoffs t`), `{"issue_key":"ALPHA-2", "project_key":"ALPHA"}`)
}

func TestTwoParentsOfOneLinkCanMoveAtOnce(t *testing.T) {
	t.Parallel()
	for _, moves := range [][2]string{
		{`update issues set project_key = 'BETA' where key = 'ALPHA-1'`, `update issues set project_key = 'GAMMA' where key = 'ALPHA-2'`},
		{`update issues set project_key = 'GAMMA' where key = 'ALPHA-2'`, `update issues set project_key = 'BETA' where key = 'ALPHA-1'`},
	} {
		t.Run(moves[0], func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openTestStore(t)
			seedRacedChildren(t, database)
			first, firstPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			second, secondPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := first.Exec(ctx, moves[0]); err != nil {
				t.Fatal(err)
			}
			answered := startRowSecurityStatement(t, ctx, second, moves[1])
			if err, early := awaitBlockedBy(t, database, firstPID, secondPID, answered); early {
				t.Fatalf("the second move did not wait for the link that the first one holds: %v", err)
			}
			if err := first.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the second move after the first commits", answered); err != nil {
				t.Fatal(err)
			}
			if err := second.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from issue_links t`), `{"project_key":"BETA", "target_project_key":"GAMMA"}`)
		})
	}
}

var askEditLock = regexp.MustCompile(`(perform 1 from public\.asks p where [^;]*) for key share;`)

// fillAnEditEventBesideAnEdit fills an old ask.edited event while another credential edits the ask between two reads of
// the event's stamp. It answers the event's project, its target projects and the target projects that it copied.
func fillAnEditEventBesideAnEdit(t *testing.T, locked bool) string {
	t.Helper()
	const gate = "perform pg_advisory_xact_lock(94);\n"
	const secondRead = "if tg_op = 'INSERT' or new.copied_owner_required is null"
	ctx := testwait.Context(t)
	database := openTestStore(t)
	seedRacedChildren(t, database)
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'writer', 'file', 'File', 'file', '{"kind":"user","id":"carol","project":"ALPHA"}')`, racedFile)
	changeRow(t, database, `insert into asks (id, artifact_id, author, question)
		values ($1, $2, '{"kind":"user","id":"carol","project":"ALPHA"}', 'first')`, racedAsk, racedFile)
	changeRow(t, database, `update asks set author = '{"kind":"user","id":"carol","project":"BETA"}', question = 'second'`)
	changeRow(t, database, `insert into events (artifact_id, type, actor, payload, notify, seq)
		values ($1, 'ask.edited', '{"kind":"user","id":"carol","project":"BETA"}', jsonb_build_object('id', $2::text), false, 1)`, racedFile, racedAsk)
	stripRowSecurityProtection(t, database, []string{"events"})

	stamp, err := RowSecurityClasses.stampSQL("events")
	if err != nil {
		t.Fatal(err)
	}
	gated := strings.Replace(stamp, secondRead, gate+secondRead, 1)
	if gated == stamp {
		t.Fatalf("the stamp of events does not hold %q", secondRead)
	}
	if !locked {
		unlocked := askEditLock.ReplaceAllString(gated, "$1;")
		if unlocked == gated {
			t.Fatal("the stamp of events holds no lock on asks to remove")
		}
		gated = unlocked
	}
	changeRow(t, database, gated)
	fill, err := RowSecurityClasses.fillStatement("events")
	if err != nil {
		t.Fatal(err)
	}

	holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(94)`); err != nil {
		t.Fatal(err)
	}
	filler, fillerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	filled := startRowSecurityStatement(t, ctx, filler, fill, "(0,0)", "(4294967295,0)")
	if err, early := awaitBlockedBy(t, database, holderPID, fillerPID, filled); early {
		t.Fatalf("the fill did not stop between the stamp's reads: %v", err)
	}
	editor, editorPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	edited := startRowSecurityStatement(t, ctx, editor, `update asks set author = '{"kind":"user","id":"carol","project":"GAMMA"}', question = 'third'`)
	editErr, early := awaitBlockedBy(t, database, fillerPID, editorPID, edited)
	if early == locked {
		t.Errorf("the edit answered beside the open stamp: %t (%v), want %t", early, editErr, !locked)
	}
	if early {
		if editErr != nil {
			t.Fatal(editErr)
		}
		if err := editor.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the fill after its stamp's reads continue", filled); err != nil {
		t.Fatal(err)
	}
	if err := filler.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !early {
		if err := testwait.Receive(t, "the edit after the fill commits", edited); err != nil {
			t.Fatal(err)
		}
		if err := editor.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var held string
	if err := database.Pool.QueryRow(ctx, `select concat_ws(' ', coalesce(subject_project, '-'), target_project_keys::text, copied_project_keys::text)
		from events where type = 'ask.edited'`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func TestAStampCopiesAnAskFromOneSideOfItsEdit(t *testing.T) {
	t.Parallel()
	if held := fillAnEditEventBesideAnEdit(t, true); held != "BETA {ALPHA} {ALPHA}" {
		t.Errorf("the event holds %q, want the ask from before the edit that waited: BETA {ALPHA} {ALPHA}", held)
	}
	mixed := fillAnEditEventBesideAnEdit(t, false)
	if slices.Contains([]string{"BETA {ALPHA} {ALPHA}", "GAMMA {BETA} {BETA}"}, mixed) {
		t.Errorf("without its lock on the ask, the event still holds one side of the edit: %q", mixed)
	}
}

func TestAStampRefusesAParentThatDoesNotStampItAgain(t *testing.T) {
	t.Parallel()
	silent := maps.Clone(RowSecurityClasses)
	asks := silent["asks"]
	asks.Changes = nil
	silent["asks"] = asks
	if _, err := RowSecurityClasses.stampSQL("comments"); err != nil {
		t.Fatal(err)
	}
	if _, err := silent.stampSQL("comments"); err == nil || !strings.Contains(err.Error(), "a stamp of comments reads asks without a lock") {
		t.Errorf("a comment whose ask no longer stamps it again answers %v", err)
	}
	unpropagated := RowSecurityList{
		"kept":  {Class: RowSecurityProject, CustomKeyColumns: []RowSecurityColumn{{"project_key", "text"}}},
		"child": {Class: RowSecurityProject, Parents: from{rowOf("kept", "p.id = t.kept_id")}},
	}
	if _, err := unpropagated.stampSQL("child"); err == nil || !strings.Contains(err.Error(), "a stamp of child reads kept without a lock") {
		t.Errorf("a child whose parent propagates nothing answers %v", err)
	}
}

func withGraphTables() RowSecurityList {
	classes := maps.Clone(RowSecurityClasses)
	for _, name := range []string{"graph_nodes", "graph_tuples"} {
		table := classes[name]
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
	return classes
}

func TestEveryLiveSessionEdgeIsOrderedWithTheFirstUse(t *testing.T) {
	t.Parallel()
	classes := withGraphTables()
	ordered := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		if !table.installed() || len(table.CustomKeyColumns) != 0 || table.RetainedComment || name == "search_term_queue" {
			continue
		}
		for _, edge := range table.edges() {
			if edge.Copy || edge.Table != "agent_sessions" && edge.Table != "graph_nodes" {
				continue
			}
			stamp, err := classes.stampSQL(name)
			if err != nil {
				t.Fatal(err)
			}
			_, session, _ := strings.Cut(edge.On, "p.id = ")
			session, _, _ = strings.Cut(session, " ")
			look := strings.Index(stamp, "from public.agent_sessions named where named.id = "+session+" for key share;")
			lock := strings.Index(stamp, "pg_advisory_xact_lock_shared(1397052243, hashtext("+session+"));")
			parents := strings.Index(stamp, " p where ")
			if look < 0 || lock < look || parents < lock {
				t.Errorf("%s on %q: the look for the session is at %d, its lock at %d and the first parent read at %d, want that order", name, edge.On, look, lock, parents)
			}
			ordered[name] = true
		}
	}
	for _, name := range []string{"session_owners", "write_suggestions", "graph_nodes", "graph_tuples"} {
		if !ordered[name] {
			t.Errorf("no live session edge of %s was read", name)
		}
	}
	for _, edge := range []RowSecurityParent{rowOf("agent_sessions", "p.id = lower(t.session_id)"), rowOf("graph_nodes", "p.kind || p.id = t.node")} {
		unread := RowSecurityList{"agent_sessions": classes["agent_sessions"], "graph_nodes": {Class: RowSecurityProject},
			"child": {Class: RowSecurityOwned, Owner: deploymentOwned, Parents: from{edge}}}
		if _, err := unread.stampSQL("child"); err == nil || !strings.Contains(err.Error(), "the edge to "+edge.Table+" on ") {
			t.Errorf("an edge on %q answers %v, want a refusal to render it", edge.On, err)
		}
	}
}

func TestOnlyAnAbsentSessionNodeTakesTheFirstUseLock(t *testing.T) {
	t.Parallel()
	database, classes := openTestStore(t), withGraphTables()
	statements, err := rowSecuritySQL(classes, []string{"graph_nodes", "graph_tuples"})
	if err != nil {
		t.Fatal(err)
	}
	seedRacedChildren(t, database)
	changeRow(t, database, `insert into agent_sessions (id) values ('known')`)
	plant(t, database, "graph_nodes", map[string]any{"kind": "issue", "id": "ALPHA-8", "made_by": map[string]any{"kind": "user", "id": "carol"}})
	plant(t, database, "graph_tuples", map[string]any{"seq": 900000001, "from_kind": "issue", "from_id": "ALPHA-8", "kind": "touches", "to_kind": "issue", "to_id": "ALPHA-2", "who": map[string]any{"kind": "user", "id": "carol"}})
	for _, name := range []string{"graph_nodes", "graph_tuples"} {
		changeRow(t, database, statements.Columns[name])
	}
	changeRow(t, database, statements.Stamps)
	for _, write := range []struct {
		statement string
		locks     int
	}{
		{`update graph_nodes set id = 'ALPHA-9' where id = 'ALPHA-8'`, 0},
		{`update graph_nodes set kind = 'session', id = 'known' where id = 'ALPHA-8'`, 0},
		{`update graph_nodes set kind = 'session', id = 'absent' where id = 'ALPHA-8'`, 1},
		{`update graph_tuples set to_id = 'ALPHA-1' where seq = 900000001`, 0},
		{`update graph_tuples set to_kind = 'session', to_id = 'known' where seq = 900000001`, 0},
		{`update graph_tuples set to_kind = 'session', to_id = 'absent' where seq = 900000001`, 1},
		{`update graph_tuples set from_kind = 'session', from_id = 'known' where seq = 900000001`, 0},
		{`update graph_tuples set from_kind = 'session', from_id = 'absent' where seq = 900000001`, 1},
	} {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if tag, err := tx.Exec(t.Context(), write.statement); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %d rows (%v)", write.statement, tag.RowsAffected(), err)
		}
		var locks int
		if err := tx.QueryRow(t.Context(), `select count(*) from pg_locks where locktype = 'advisory' and pid = pg_backend_pid() and classid::bigint = $1`, int64(SessionLockNamespace)).Scan(&locks); err != nil {
			t.Fatal(err)
		}
		if locks != write.locks {
			t.Errorf("%s takes %d first-use locks, want %d", write.statement, locks, write.locks)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestATieAndAPlacingUseOfOneSessionBothCommit(t *testing.T) {
	t.Parallel()
	const tie = `insert into session_owners (session_id, login) values ('shared', 'dave')`
	for _, row := range []struct{ name, first, second string }{
		{"the tie first", tie, recordSessionUse},
		{"the use first", recordSessionUse, tie},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openTestStore(t)
			seedRacedChildren(t, database)
			if _, err := RecordSessionUse(ctx, database.Pool, SessionUse{Session: "shared", Person: "carol"}); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, `insert into session_owners (session_id, login) values ('shared', 'carol')`)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from agent_sessions t`), `{"person":"carol", "project_key":null}`)

			args := func(statement string) []any {
				if statement == recordSessionUse {
					return []any{"shared", "carol", "ALPHA", []string{"ALPHA"}, true}
				}
				return nil
			}
			first, firstPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			second, secondPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := first.Exec(ctx, row.first, args(row.first)...); err != nil {
				t.Fatal(err)
			}
			answered := startRowSecurityStatement(t, ctx, second, row.second, args(row.second)...)
			if err, early := awaitBlockedBy(t, database, firstPID, secondPID, answered); early {
				t.Fatalf("the second write did not wait for the session's row: %v", err)
			}
			if err := first.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the second write after the first commits", answered); err != nil {
				t.Fatal(err)
			}
			if err := second.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from agent_sessions t`), `{"person":"carol", "project_key":"ALPHA"}`)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from session_owners t where login = 'dave'`), `{"project_key":"ALPHA"}`)
		})
	}
}
