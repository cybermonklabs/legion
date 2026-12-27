package store_test

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEveryFunctionOfThisReleaseRunsWithAnEmptySearchPath fires each trigger of this release's
// migrations on a database holding a moved post of each shape: a write of both sides of every pair
// of storetest.MovedPairs, the write each owed-record and guard trigger is sorted by
// (mirrorSortedTriggers), a base message the copy reached and one it did not, a comment, a
// mention, a deleted reply, a changed block and block state, a pin and a comment's
// search item. Each fire runs in a transaction of its own, which it rolls back, and must commit
// no error.
//
// A data-only restore writes its rows with search_path empty (pg_dump's set_config), and the
// triggers a write fires run under the writer's search_path, so every function this release
// creates or replaces names each table, function, type and vector operator by its schema. Each such
// function, every function of schema public whose body differs from the one it had at the base
// (storetest.MovedPostsBaseMigration) or is new, is set to run with an empty search_path, and every
// other function with search_path public, so a function of the base that names its tables bare
// fails nothing here, and a function of this release reached through one of them runs with no
// search path all the same.
//
// Control: the same database, but migrated with comment_mentions_mirror calling mirror_enter()
// without its schema, and the fires fail naming it. Production change that fails it: a name left
// without its schema in a function of this release on a path a fire runs, such as a bare table, a
// call of a bare function, a %rowtype of a bare table, a dynamic statement's bare table or a vector
// compared by the bare = operator.
func TestEveryFunctionOfThisReleaseRunsWithAnEmptySearchPath(t *testing.T) {
	t.Parallel()
	t.Run("this release's functions", func(t *testing.T) {
		t.Parallel()
		database, names := noPathWorld(t, nil)
		for _, failure := range noPathRun(t, database, names) {
			t.Error(failure)
		}
	})
	t.Run("control: comment_mentions_mirror calls mirror_enter() without its schema", func(t *testing.T) {
		t.Parallel()
		const file, qualified = "20261227170025_comment_mentions_mirror.up.sql", "public.mirror_enter()"
		database, names := noPathWorld(t, func(name string, text []byte) []byte {
			if name != file {
				return text
			}
			if !strings.Contains(string(text), qualified) {
				t.Fatalf("%s holds no %s to take the schema off", file, qualified)
			}
			return []byte(strings.ReplaceAll(string(text), qualified, "mirror_enter()"))
		})
		failures := noPathRun(t, database, names)
		if !slices.ContainsFunc(failures, func(failure string) bool {
			return strings.Contains(failure, "function mirror_enter() does not exist")
		}) {
			t.Errorf("with mirror_enter() called without its schema the fires failed only so: %v, want a failure naming mirror_enter()", failures)
		}
	})
}

// noPathWorld is mirrorTriggerWorld's database, migrated with the embedded migrations each passed
// through edit where edit is not nil, with every function of this release set to run with an
// empty search_path and every other with search_path public.
func noPathWorld(t *testing.T, edit func(name string, text []byte) []byte) (*store.Store, *strings.Replacer) {
	t.Helper()
	ctx := context.Background()
	database := mirrorBeforeTheCopy(t)
	base := noPathBodies(t, ctx, database)
	shapes := storetest.SeedMessageShapes(t, database, storetest.MessageShapesOn{
		IssueKey: "MOVED-1", Login: "alice", Sessions: [3]string{"s-moved-one", "s-moved-two", "s-moved-gone"}, Role: "moved-role",
	})
	if err := database.MigrateSet(ctx, noPathMigrations(t, mirrorTriggersMigration, edit)); err != nil {
		t.Fatalf("apply the mirror triggers: %v", err)
	}
	for _, id := range shapes.IDs() {
		if _, err := database.Pool.Exec(ctx, `update messages set edited_at = coalesce(edited_at, now()) where id = $1`, id); err != nil {
			t.Fatalf("the base's update of %s: %v", id, err)
		}
	}
	if err := database.MigrateSet(ctx, noPathMigrations(t, math.MaxInt, edit)); err != nil {
		t.Fatalf("apply the rest of the migrations: %v", err)
	}
	storetest.CopyMovedPosts(t, database)
	noPathPin(t, ctx, database, base)
	return database, strings.NewReplacer(
		"{post}", shapes[storetest.ShapeIssueMessage][0],
		"{cited}", shapes[storetest.ShapeCitedBlock][0],
		"{citing}", shapes[storetest.ShapeCitesMessage][0],
		"{owed}", shapes[storetest.ShapeOwedMark][0],
		"{dismissed}", shapes[storetest.ShapeDismissedDirect][0],
	)
}

// noPathMigrations is the embedded migrations numbered through version, as MigrateSet reads a set,
// each file's text passed through edit where edit is not nil.
func noPathMigrations(t *testing.T, through int, edit func(name string, text []byte) []byte) fstest.MapFS {
	t.Helper()
	entries, err := fs.ReadDir(store.Migrations(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	set := fstest.MapFS{}
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		version, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if version > through {
			continue
		}
		text, err := fs.ReadFile(store.Migrations(), "migrations/"+entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if edit != nil {
			text = edit(entry.Name(), text)
		}
		set["migrations/"+entry.Name()] = &fstest.MapFile{Data: text}
	}
	return set
}

// noPathFunctions reads each function of schema public by its name and arguments, with a digest
// of its body, as the statement it is set to a search_path by.
const noPathFunctions = `
	select p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')',
	       md5(p.prosrc || coalesce(pg_get_function_sqlbody(p.oid), '')),
	       p.oid::regprocedure::text
	from pg_proc p join pg_language l on l.oid = p.prolang
	where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p') and l.lanname in ('plpgsql', 'sql')
	  and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')`

// noPathBodies is the digest of each function's body by its name and arguments.
func noPathBodies(t *testing.T, ctx context.Context, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, noPathFunctions)
	if err != nil {
		t.Fatalf("read the functions: %v", err)
	}
	defer rows.Close()
	bodies := map[string]string{}
	for rows.Next() {
		var name, body, routine string
		if err := rows.Scan(&name, &body, &routine); err != nil {
			t.Fatalf("read the functions: %v", err)
		}
		bodies[name] = body
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the functions: %v", err)
	}
	return bodies
}

// noPathPin sets each function whose body base does not hold to run with an empty search_path,
// and every other to run with search_path public.
func noPathPin(t *testing.T, ctx context.Context, database *store.Store, base map[string]string) {
	t.Helper()
	rows, err := database.Pool.Query(ctx, noPathFunctions)
	if err != nil {
		t.Fatalf("read the functions: %v", err)
	}
	defer rows.Close()
	pins := map[string]string{}
	ours := 0
	for rows.Next() {
		var name, body, routine string
		if err := rows.Scan(&name, &body, &routine); err != nil {
			t.Fatalf("read the functions: %v", err)
		}
		pins[routine] = "public"
		if base[name] != body {
			pins[routine] = "''"
			ours++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the functions: %v", err)
	}
	if ours == 0 {
		t.Fatal("no function differs from the base's, so no function of this release runs with an empty search_path")
	}
	for _, routine := range slices.Sorted(maps.Keys(pins)) {
		if _, err := database.Pool.Exec(ctx, `alter routine `+routine+` set search_path = `+pins[routine]); err != nil {
			t.Fatalf("set the search_path of %s: %v", routine, err)
		}
	}
	t.Logf("%d functions of this release run with an empty search_path, %d others with search_path public", ours, len(pins)-ours)
}

// noPathFire is a write that fires triggers of this release: statements of one transaction.
type noPathFire struct {
	name       string
	posts      []string
	statements []string
}

// noPathFires is every fire of the test, with the world's names written as their values.
func noPathFires(names *strings.Replacer) []noPathFire {
	var fires []noPathFire
	for _, pair := range storetest.MovedPairs {
		for _, side := range [][3]string{
			{pair.MessageTable, pair.Rows.Message, mirrorUpdatedColumn(pair.MessageKey)},
			{pair.CommentTable, pair.Rows.Comment, mirrorUpdatedColumn(pair.CommentKey)},
		} {
			fires = append(fires, noPathFire{name: "a write of " + side[0] + " in " + pair.Name(),
				statements: []string{fmt.Sprintf(`update %[1]s set %[2]s = %[2]s where %[3]s`, side[0], side[2], side[1])}})
		}
	}
	sorted := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(mirrorSortedTriggers)) {
		if fire := mirrorSortedTriggers[name].fire; fire != "" && !sorted[fire] {
			sorted[fire] = true
			fires = append(fires, noPathFire{name: "the write " + name + " is sorted by", statements: []string{fire}})
		}
	}
	const fresh, unreached, reply = "00000000-0000-4000-8000-0000000000f1", "00000000-0000-4000-8000-0000000000f2",
		"00000000-0000-4000-8000-0000000000f3"
	fires = append(fires,
		noPathFire{name: "a base message, its attempt, its edit and its soft delete", posts: []string{fresh}, statements: []string{
			`insert into messages (id, issue_key, author, body, target) values ('` + fresh + `', 'MOVED-1', '{"kind":"user","id":"alice"}', 'A new post.', 'session:s-moved-one')`,
			`insert into message_deliveries (message_id, attempt, comment_target, comment_attempt, delivery, session_id, envelope_id, state)
				select '` + fresh + `', post_attempt, 'session:s-moved-one', comment_attempt, 'steer', 's-moved-one', 'env-f1', 'sent'
				from public.reserve_post_attempt('` + fresh + `', 'session:s-moved-one')`,
			`update messages set body = 'An edited post #b-1.' where id = '` + fresh + `'`,
			`update messages set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = '` + fresh + `'`,
		}},
		noPathFire{name: "a base update of a message the copy has not reached", statements: []string{
			`select set_config('dispatch.mirroring', 'on', true)`,
			`insert into messages (id, issue_key, author, body, target, created_at) values ('` + unreached + `', 'MOVED-1', '{"kind":"user","id":"alice"}', 'Past the mirror.', 'session:s-moved-one', now() - interval '1 minute')`,
			`select set_config('dispatch.mirroring', '', true)`,
			`update messages set edited_at = now() where id = '` + unreached + `'`,
		}},
		noPathFire{name: "a reply in a moved thread, its mention, its attempt and its soft delete", posts: []string{reply}, statements: []string{
			`insert into comments (id, issue_key, author, body, reply_to, answers) values ('` + reply + `', 'MOVED-1', '{"kind":"user","id":"alice"}', 'A reply.', '{post}', '{post}')`,
			`insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ('` + reply + `', 'session:s-moved-two', 'steer', 's-moved-two')`,
			`insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, session_id, state)
				select '` + reply + `', 'session:s-moved-two', comment_attempt, post_attempt, 'steer', 's-moved-two', 'pending'
				from public.reserve_post_attempt('` + reply + `', 'session:s-moved-two')`,
			`delete from comment_mentions where comment_id = '` + reply + `'`,
			`update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = '` + reply + `'`,
		}},
		noPathFire{name: "a message block and its state whose text changes", statements: []string{
			`update message_blocks set text_sha256 = 'changed-' || text_sha256 where message_id = '{cited}'`,
			`update message_block_state set body_sha256 = 'changed' where message_id = '{cited}'`,
		}},
		noPathFire{name: "a comment block whose text changes", statements: []string{
			`update comment_blocks set text_sha256 = 'changed-' || text_sha256 where comment_id = '{cited}'`,
		}},
		noPathFire{name: "a pin of a moved post", statements: []string{
			`insert into user_issue_state (login, issue_key, dismissed) values ('alice', 'MOVED-1', '["pinned_items:message:{cited}"]')
				on conflict (login, issue_key) do update set dismissed = excluded.dismissed`,
			`update user_issue_state set dismissed = '["pinned_items:comment:{post}"]' where login = 'alice' and issue_key = 'MOVED-1'`,
		}},
		noPathFire{name: "a search item of a moved post's comment", statements: []string{
			`insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
				values ('comment', '{post}', now(), 'comment', 'comment/{post}', 'Searched.', to_tsvector('simple', 'Searched.'))
				on conflict do nothing`,
		}},
	)
	for index := range fires {
		for statement := range fires[index].statements {
			fires[index].statements[statement] = names.Replace(fires[index].statements[statement])
		}
	}
	return fires
}

// noPathRun runs each fire in a transaction it rolls back and answers each failure: a fire's
// error, and a write of a pair that wrote no row, which fires nothing.
func noPathRun(t *testing.T, database *store.Store, names *strings.Replacer) []string {
	t.Helper()
	ctx := context.Background()
	var failures []string
	for _, fire := range noPathFires(names) {
		if failure := noPathRunOne(ctx, database, fire); failure != "" {
			failures = append(failures, failure)
		}
	}
	return failures
}

func noPathRunOne(ctx context.Context, database *store.Store, fire noPathFire) string {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Sprintf("%s: begin: %v", fire.name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if active, err := store.EnterPostAttemptWrite(ctx, tx, fire.posts); err != nil || !active {
		return fmt.Sprintf("%s: enter the attempts: active %t, %v", fire.name, active, err)
	}
	var written int64
	for _, statement := range fire.statements {
		tag, err := tx.Exec(ctx, statement)
		if err != nil {
			return fmt.Sprintf("%s: %q: %v", fire.name, statement, err)
		}
		written += tag.RowsAffected()
	}
	if written == 0 {
		return fmt.Sprintf("%s: %q wrote no row, so it fires nothing", fire.name, fire.statements)
	}
	return ""
}
