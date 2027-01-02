//go:build testhooks

package store

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	racedFile      = "94000000-0000-4000-8000-000000000001"
	racedOtherFile = "94000000-0000-4000-8000-000000000002"
	racedAsk       = "94000000-0000-4000-8000-000000000003"
	racedComment   = "94000000-0000-4000-8000-000000000004"

	racedVersion = `insert into artifact_versions (artifact_id, number, authors)
		values ('` + racedFile + `', 2, '[{"kind":"user","id":"carol","project":"BETA"}]')`
	racedOtherVersion = `insert into artifact_versions (artifact_id, number, authors)
		values ('` + racedOtherFile + `', 1, '[{"kind":"user","id":"carol","project":"BETA"}]')`
)

func seedRacedChildren(t *testing.T, database *Store) {
	t.Helper()
	for _, project := range []string{"ALPHA", "BETA", "GAMMA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA", "number": 1})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-2", "project_key": "ALPHA", "number": 2})
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by) values
		($1, 'writer', 'file', 'File', 'file', '{"kind":"user","id":"carol","project":"ALPHA"}'),
		($2, 'writer', 'other-file', 'Other file', 'file', '{"kind":"user","id":"carol","project":"ALPHA"}')`, racedFile, racedOtherFile)
	changeRow(t, database, `insert into artifact_versions (artifact_id, number, authors)
		values ($1, 1, '[{"kind":"user","id":"carol","project":"ALPHA"}]')`, racedFile)
	changeRow(t, database, `insert into reference_excerpt_freshness (artifact_id, version) values ($1, 1)`, racedFile)
	changeRow(t, database, `insert into asks (id, issue_key, author, question)
		values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'first')`, racedAsk)
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'first')`, racedComment)
}

type racedWrite struct{ name, table, statement, move string }

var racedWrites = []racedWrite{
	{"new content", "artifacts", `update artifacts set name = 'Renamed' where id = '` + racedFile + `'`, racedVersion},
	{"another parent", "reference_excerpt_freshness", `update reference_excerpt_freshness set artifact_id = '` + racedOtherFile + `'`, racedOtherVersion},
	{"no keys yet", "reference_excerpt_freshness", `update reference_excerpt_freshness set version = version + 1`, racedVersion},
}

func raceChildWithMove(t *testing.T, database *Store, write racedWrite, childFirst bool) (waited bool) {
	t.Helper()
	ctx := testwait.Context(t)
	if write.name == "no keys yet" {
		stripRowSecurityProtection(t, database, []string{write.table})
	}
	first, firstPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	second, secondPID := beginCredentialTransaction(t, ctx, database, "carol", "BETA")
	opened, following := write.statement, write.move
	if !childFirst {
		first, firstPID, second, secondPID = second, secondPID, first, firstPID
		opened, following = following, opened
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

// TestAChildAndItsParentsKeyMoveAgreeInBothOrders: reference_excerpt_freshness has no foreign key to its document, so
// there the stamp alone takes the lock on it.
func TestAChildAndItsParentsKeyMoveAgreeInBothOrders(t *testing.T) {
	t.Parallel()
	for _, write := range racedWrites {
		for _, childFirst := range []bool{true, false} {
			t.Run(write.name+map[bool]string{true: ", the child first", false: ", the move first"}[childFirst], func(t *testing.T) {
				database := openTestStore(t)
				facts.LoadHandWrittenRows(t, database.Pool)
				seedRacedChildren(t, database)
				if !raceChildWithMove(t, database, write, childFirst) {
					t.Error("the second write did not wait for the first")
				}
				where, key := "", RowSecurityClasses[write.table].KeyColumn()
				if write.table == "artifacts" {
					where = ` where id = '` + racedFile + `'`
				}
				requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from `+write.table+` t`+where), `{"`+key+`":"BETA"}`)
				requireRowSecurityExpectedKeys(t, database, []string{write.table})
			})
		}
	}
}

const (
	lockRacedComment = `select 1 from comments where id = $1 for update`
	moveRacedComment = `update comments set issue_key = 'BETA-1' where id = $1`
	insertRacedBlock = `insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
		values ($1::uuid, 'b1', 'comment/' || $1::uuid::text || '#b1', 1, 'paragraph', repeat('0', 64), 'x', now(), 1, now())`
	insertRacedText = `insert into comment_block_texts (comment_id, block_id, revision, text) values ($1, 'b1', 1, 'x')`
)

func raceCommentChildWithMove(t *testing.T, database *Store, insert string, steps ...string) {
	t.Helper()
	ctx := testwait.Context(t)
	seedRacedChildren(t, database)
	plant(t, database, "issues", map[string]any{"key": "BETA-1", "project_key": "BETA", "number": 1})
	holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	for _, step := range steps {
		if _, err := holder.Exec(ctx, step, racedComment); err != nil {
			t.Fatal(err)
		}
	}
	writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	inserted := startRowSecurityStatement(t, ctx, writer, insert, racedComment)
	if err, early := awaitBlockedBy(t, database, holderPID, writerPID, inserted); early {
		t.Fatalf("the insert did not wait for its comment: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := finishPropagationRequest(t, writer, inserted, "the insert after the project move commits"); err != nil {
		t.Fatal(err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from comments t where id = $1`, racedComment), `{"project_key":"BETA"}`)
}

func TestACommentBlockTakesTheProjectThatCommitsWhileItsStampWaits(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name  string
		steps []string
	}{
		{"lock then move", []string{lockRacedComment, moveRacedComment}},
		{"move then lock", []string{moveRacedComment, lockRacedComment}},
		{"move only", []string{moveRacedComment}},
	} {
		t.Run(order.name, func(t *testing.T) {
			for _, child := range []struct{ table, insert string }{
				{"comment_blocks", insertRacedBlock},
				{"comment_block_texts", insertRacedText},
			} {
				t.Run(child.table, func(t *testing.T) {
					database := openTestStore(t)
					raceCommentChildWithMove(t, database, child.insert, order.steps...)
					requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from `+child.table+` t where comment_id = $1 and block_id = 'b1'`, racedComment), `{"project_key":"BETA"}`)
				})
			}
		})
	}
}

func TestACommentBlockWithoutItsStampLockKeepsTheFormerProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	stamp, err := RowSecurityClasses.stampSQL("comment_blocks")
	if err != nil {
		t.Fatal(err)
	}
	const lock = "perform 1 from public.comments p where p.id = new.comment_id for key share;"
	if strings.Count(stamp, lock) != 1 {
		t.Fatal("expected one parent lock in the comment_blocks stamp")
	}
	unlocked := strings.Replace(stamp, lock, strings.TrimSuffix(lock, " for key share;")+";", 1)
	changeRow(t, database, unlocked)
	raceCommentChildWithMove(t, database, insertRacedBlock, lockRacedComment, moveRacedComment)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comment_blocks t where comment_id = $1 and block_id = 'b1'`, racedComment), `{"project_key":"ALPHA"}`)
}

func TestAStampWithoutItsParentLockKeepsAFormerKey(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedRacedChildren(t, database)
	stamp, err := RowSecurityClasses.stampSQL("reference_excerpt_freshness")
	if err != nil {
		t.Fatal(err)
	}
	unlocked := strings.ReplaceAll(stamp, "for key share", "")
	if unlocked == stamp {
		t.Fatal("the stamp of reference_excerpt_freshness holds no parent lock to remove")
	}
	changeRow(t, database, unlocked)
	if raceChildWithMove(t, database, racedWrites[1], true) {
		t.Error("the move waited for a child that locked no parent")
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from reference_excerpt_freshness t`), `{"artifact_id":"`+racedOtherFile+`", "project_key":"ALPHA"}`)
}

func TestTwoParentsOfOneLinkCanMoveAtOnce(t *testing.T) {
	t.Parallel()
	type move struct{ project, statement string }
	home, target := move{"BETA", racedVersion}, move{"GAMMA", racedOtherVersion}
	for _, order := range []struct {
		name          string
		first, second move
	}{
		{"the home first", home, target},
		{"the target first", target, home},
	} {
		t.Run(order.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database, classes := openTestStore(t), graphPropagationClasses()
			facts.LoadHandWrittenRows(t, database.Pool)
			installPropagation(t, database, classes, graphRowSecurityTables...)
			seedRacedChildren(t, database)
			changeRow(t, database, `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
				values ('artifact', $1, '', 'mentions', 'artifact', $2, now())`, racedFile, racedOtherFile)
			want := func(keys string) {
				t.Helper()
				requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from text_links t`), keys)
				requireStampComparison(t, database, classes, "text_links", "true", 1, 0)
			}
			want(`{"project_key":"ALPHA", "target_project_keys":["ALPHA"]}`)
			first, firstPID := beginCredentialTransaction(t, ctx, database, "carol", order.first.project)
			second, secondPID := beginCredentialTransaction(t, ctx, database, "carol", order.second.project)
			if _, err := first.Exec(ctx, order.first.statement); err != nil {
				t.Fatal(err)
			}
			answered := startRowSecurityStatement(t, ctx, second, order.second.statement)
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
			want(`{"project_key":"BETA", "target_project_keys":["GAMMA"]}`)
		})
	}
}

var fileLock = regexp.MustCompile(`(?s)(from public\.artifacts p\s+where [^;]*?)\s+for key share\b`)

func fillASnapshotBesideANewVersion(t *testing.T, reread string, locked bool) string {
	t.Helper()
	const end = "return new;"
	ctx := testwait.Context(t)
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedRacedChildren(t, database)
	contentCredentialWrite(t, database, "carol", "BETA", racedVersion)
	changeRow(t, database, `insert into doc_snapshots (artifact_id, name, version, state) values ($1, 'raced', 2, '\x00')`, racedFile)
	stripRowSecurityProtection(t, database, []string{"doc_snapshots"})

	stamp, err := RowSecurityClasses.stampSQL("doc_snapshots")
	if err != nil {
		t.Fatal(err)
	}
	if !locked {
		unlocked := fileLock.ReplaceAllString(stamp, "$1")
		if unlocked == stamp {
			t.Fatal("the stamp of doc_snapshots holds no lock on artifacts to remove")
		}
		stamp = unlocked
	}
	gated := strings.ReplaceAll(stamp, end, "perform pg_advisory_xact_lock(94);\n"+reread+end)
	if gated == stamp {
		t.Fatalf("the stamp of doc_snapshots does not hold %q", end)
	}
	changeRow(t, database, gated)
	fill, err := RowSecurityClasses.fillStatement("doc_snapshots")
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
		t.Fatalf("the fill did not stop inside its stamp: %v", err)
	}
	editor, editorPID := beginCredentialTransaction(t, ctx, database, "carol", "GAMMA")
	edited := startRowSecurityStatement(t, ctx, editor, `insert into artifact_versions (artifact_id, number, authors)
		values ($1, 3, '[{"kind":"user","id":"carol"}]')`, racedFile)
	editErr, early := awaitBlockedBy(t, database, fillerPID, editorPID, edited)
	if early == locked {
		t.Errorf("the new version answered beside the open stamp: %t (%v), want %t", early, editErr, !locked)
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
	if err := testwait.Receive(t, "the fill after its stamp continues", filled); err != nil {
		t.Fatal(err)
	}
	if err := filler.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !early {
		if err := testwait.Receive(t, "the new version after the fill commits", edited); err != nil {
			t.Fatal(err)
		}
		if err := editor.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from artifacts t where id = $1`, racedFile), `{"subject_project":"GAMMA"}`)
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from reference_excerpt_freshness t`), `{"project_key":"GAMMA"}`)
	var held string
	if err := database.Pool.QueryRow(ctx, `select coalesce(project_key, '-') from doc_snapshots`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func TestAStampCopiesAFileFromOneSideOfItsNewVersion(t *testing.T) {
	t.Parallel()
	const reread = "select p.subject_project into new.project_key from public.artifacts p where p.id = new.artifact_id;\n"
	for _, stamp := range []struct {
		name, reread string
		locked       bool
		want         string
	}{
		{"as installed", "", true, "BETA"},
		{"with a later read under its lock", reread, true, "BETA"},
		{"with a later read and no lock", reread, false, "GAMMA"},
	} {
		t.Run(stamp.name, func(t *testing.T) {
			if held := fillASnapshotBesideANewVersion(t, stamp.reread, stamp.locked); held != stamp.want {
				t.Errorf("the snapshot holds %q, want %q", held, stamp.want)
			}
		})
	}
}

func TestAStampRefusesAParentThatDoesNotStampItAgain(t *testing.T) {
	t.Parallel()
	silent := maps.Clone(RowSecurityClasses)
	comments := silent["comments"]
	comments.Changes = nil
	silent["comments"] = comments
	if _, err := RowSecurityClasses.stampSQL("comments"); err != nil {
		t.Fatal(err)
	}
	if _, err := silent.stampSQL("comments"); err == nil || !strings.Contains(err.Error(), "a stamp of comments reads comments without a lock") {
		t.Errorf("a reply whose first post no longer stamps it again answers %v", err)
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
	ordered, shortened := map[string]bool{}, map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		if !table.installed() || len(table.CustomKeyColumns) != 0 {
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
			named, session, err := namedSession(edge)
			if err != nil {
				t.Fatal(err)
			}
			short, full, found := strings.Cut(stamp, "end plain;\n")
			if !found {
				short, full = "", stamp
			}
			look := strings.Index(full, "from public.agent_sessions named where named.id = "+session+" for key share;")
			lock := strings.Index(full, "pg_advisory_xact_lock_shared(1397052243, hashtext("+session+"));")
			parents := strings.Index(full, " p where ")
			if look < 0 || lock < look || parents < lock {
				t.Errorf("%s on %q: the look for the session is at %d, its lock at %d and the first parent read at %d, want that order", name, edge.On, look, lock, parents)
			}
			if found {
				when, _, err := splitStampSource(named)
				if err != nil {
					t.Fatal(err)
				}
				unread, _, _ := strings.Cut(short, " p where ")
				_, leaves, _ := strings.Cut(unread, "  t := new;\n  exit plain when ")
				if !strings.Contains(leaves, "("+when+")") {
					t.Errorf("%s on %q: the short way reads a parent of a row that names a session before it leaves the row to the full way: %q", name, edge.On, leaves)
				}
				shortened[name] = true
			}
			ordered[name] = true
		}
	}
	for _, name := range []string{"session_owners", "write_suggestions", "events", "graph_nodes", "graph_tuples"} {
		if !ordered[name] {
			t.Errorf("no live session edge of %s was read", name)
		}
	}
	if !shortened["graph_tuples"] {
		t.Error("control: the stamp of graph_tuples has no short way, so none was read here")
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
	facts.LoadHandWrittenRows(t, database.Pool)
	statements, err := rowSecuritySQL(classes, []string{"graph_nodes", "graph_tuples"})
	if err != nil {
		t.Fatal(err)
	}
	seedRacedChildren(t, database)
	changeRow(t, database, `insert into agent_sessions (id) values ('known')`)
	plant(t, database, "graph_nodes", map[string]any{"kind": "issue", "id": "ALPHA-8", "made_by": map[string]any{"kind": "user", "id": "carol"}})
	plant(t, database, "graph_tuples", map[string]any{"seq": 900000001, "from_kind": "issue", "from_id": "ALPHA-8", "kind": "invented_touches", "to_kind": "issue", "to_id": "ALPHA-2", "who": map[string]any{"kind": "user", "id": "carol"}})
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
			facts.LoadHandWrittenRows(t, database.Pool)
			seedRacedChildren(t, database)
			if _, err := RecordSessionUse(ctx, database.Pool, SessionUse{Session: "shared", Person: "carol"}); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, `insert into session_owners (session_id, login) values ('shared', 'carol')`)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from agent_sessions t`), `{"person":"carol", "project_key":null}`)

			args := func(statement string) []any {
				if statement == recordSessionUse {
					return []any{"shared", "carol", "ALPHA", []string{"ALPHA"}, true, []string{}}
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
