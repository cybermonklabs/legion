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
<<<<<<< 05a4f6ee
	racedFile = "94000000-0000-4000-8000-000000000003"
	racedAsk  = "94000000-0000-4000-8000-000000000004"
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	racedFile      = "94000000-0000-4000-8000-000000000001"
	racedOtherFile = "94000000-0000-4000-8000-000000000002"
	racedAsk       = "94000000-0000-4000-8000-000000000003"
	racedComment   = "94000000-0000-4000-8000-000000000004"
	racedOther     = "94000000-0000-4000-8000-000000000005"

	racedVersion = `insert into artifact_versions (artifact_id, number, authors)
		values ('` + racedFile + `', 2, '[{"kind":"user","id":"carol","project":"BETA"}]')`
	racedCommentEdit = `update comments set body = 'edited', edited_at = now() where id = '` + racedComment + `'`
	racedOtherEdit   = `update comments set body = 'edited', edited_at = now() where id = '` + racedOther + `'`
=======
	racedFile      = "94000000-0000-4000-8000-000000000001"
	racedOtherFile = "94000000-0000-4000-8000-000000000002"
	racedAsk       = "94000000-0000-4000-8000-000000000003"
	racedComment   = "94000000-0000-4000-8000-000000000004"

	racedVersion = `insert into artifact_versions (artifact_id, number, authors)
		values ('` + racedFile + `', 2, '[{"kind":"user","id":"carol","project":"BETA"}]')`
	racedOtherVersion = `insert into artifact_versions (artifact_id, number, authors)
		values ('` + racedOtherFile + `', 1, '[{"kind":"user","id":"carol","project":"BETA"}]')`
>>>>>>> origin/legion/i19-e812
)

func seedRacedChildren(t *testing.T, database *Store) {
	t.Helper()
	for _, project := range []string{"ALPHA", "BETA", "GAMMA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA", "number": 1})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-2", "project_key": "ALPHA", "number": 2})
<<<<<<< 05a4f6ee
}

var askEditLock = regexp.MustCompile(`(perform 1 from public\.asks p where [^;]*) for key share;`)

// fillAnEditEventBesideAnEdit fills an old ask.edited event while another credential edits the ask between two reads of
// the event's stamp. It answers the event's project, its target projects and the target projects that it copied.
func fillAnEditEventBesideAnEdit(t *testing.T, locked bool) string {
	t.Helper()
	const gate = "perform pg_advisory_xact_lock(94);\n"
	const secondRead = "with source_rows as materialized (select p.previous_parties, p.previous_project_key from public.asks p"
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
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by) values
		($1, 'writer', 'file', 'File', 'file', '{"kind":"user","id":"carol","project":"ALPHA"}'),
		($2, 'writer', 'other-file', 'Other file', 'file', '{"kind":"user","id":"carol","project":"ALPHA"}')`, racedFile, racedOtherFile)
	changeRow(t, database, `insert into artifact_versions (artifact_id, number, authors)
		values ($1, 1, '[{"kind":"user","id":"carol","project":"ALPHA"}]')`, racedFile)
	changeRow(t, database, `insert into asks (id, artifact_id, author, question)
		values ($1, $2, '{"kind":"user","id":"carol","project":"ALPHA"}', 'first')`, racedAsk, racedFile)
	changeRow(t, database, `insert into comments (id, artifact_id, author, body) values
		($1, $2, '{"kind":"user","id":"carol","project":"ALPHA"}', 'first'),
		($3, $4, '{"kind":"user","id":"carol","project":"ALPHA"}', 'first')`, racedComment, racedFile, racedOther, racedOtherFile)
	changeRow(t, database, `insert into comment_fallback_copies (comment_id, destination, event_id, session_id)
		values ($1, 'raced', 1, 'recipient')`, racedComment)
}

type racedWrite struct{ name, table, statement, move string }

var racedWrites = []racedWrite{
	{"new content", "artifacts", `update artifacts set name = 'Renamed' where id = '` + racedFile + `'`, racedVersion},
	{"another parent", "comment_fallback_copies", `update comment_fallback_copies set comment_id = '` + racedOther + `'`, racedOtherEdit},
	{"no keys yet", "comment_fallback_copies", `update comment_fallback_copies set attempt_count = attempt_count + 1`, racedCommentEdit},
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

func TestAStampWithoutItsParentLockKeepsAFormerKey(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedRacedChildren(t, database)
	stamp, err := RowSecurityClasses.stampSQL("comment_fallback_copies")
	if err != nil {
		t.Fatal(err)
	}
	unlocked := strings.ReplaceAll(stamp, "for key share", "")
	if unlocked == stamp {
		t.Fatal("the stamp of comment_fallback_copies holds no parent lock to remove")
	}
	changeRow(t, database, unlocked)
	if raceChildWithMove(t, database, racedWrites[1], true) {
		t.Error("the move waited for a child that locked no parent")
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comment_fallback_copies t`), `{"comment_id":"`+racedOther+`", "project_key":"ALPHA"}`)
}

func TestTwoParentsOfOneLinkCanMoveAtOnce(t *testing.T) {
	t.Parallel()
	type move struct{ project, statement string }
	version, edit := move{"BETA", racedVersion}, move{"GAMMA", racedOtherEdit}
	for _, order := range []struct {
		name          string
		first, second move
	}{
		{"the home first", version, edit},
		{"the target first", edit, version},
	} {
		t.Run(order.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openTestStore(t)
			seedRacedChildren(t, database)
			changeRow(t, database, `insert into write_suggestions
				(source_kind, source_artifact_id, source_ask_id, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
				values ('ask', $1, $2, 'user', 'carol', 'related', 1, 'comment', $3)`, racedFile, racedAsk, racedOther)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from write_suggestions t`), `{"project_key":"ALPHA", "target_project_keys":["ALPHA"]}`)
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
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from write_suggestions t`), `{"project_key":"BETA", "target_project_keys":["GAMMA"]}`)
			requireRowSecurityExpectedKeys(t, database, []string{"write_suggestions"})
		})
	}
}

var askLock = regexp.MustCompile(`(?s)(from public\.asks p\s+where [^;]*?)\s+for key share\b`)

func fillAnEditEventBesideAnEdit(t *testing.T, reread string, locked bool) string {
	t.Helper()
	const end = "return new;"
	ctx := testwait.Context(t)
	database := openTestStore(t)
	seedRacedChildren(t, database)
	changeRow(t, database, `insert into ask_followers (ask_id, session_id) values ($1, 'recipient')`, racedAsk)
	contentCredentialWrite(t, database, "carol", "BETA", `update asks set question = 'second', edited_at = now() where id = $1`, racedAsk)
	changeRow(t, database, `insert into events (artifact_id, type, actor, payload, notify, seq)
		values ($1, 'ask.edited', '{"kind":"user","id":"carol","project":"BETA"}', jsonb_build_object('id', $2::text), false, 1)`, racedFile, racedAsk)
	stripRowSecurityProtection(t, database, []string{"events"})
=======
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

// reference_excerpt_freshness has no foreign key to its document, so its stamp alone takes the lock on it.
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

func TestAStampWithoutItsParentLockKeepsAFormerKey(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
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
			installPropagation(t, database, classes, graphRowSecurityTables...)
			seedRacedChildren(t, database)
			changeRow(t, database, `insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'artifact', $2)`, racedFile, racedOtherFile)
			want := func(keys string) {
				t.Helper()
				requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from refs t`), keys)
				requireStampComparison(t, database, classes, "refs", "true", 1, 0)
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
	seedRacedChildren(t, database)
	contentCredentialWrite(t, database, "carol", "BETA", racedVersion)
	changeRow(t, database, `insert into doc_snapshots (artifact_id, name, version, state) values ($1, 'raced', 2, '\x00')`, racedFile)
	stripRowSecurityProtection(t, database, []string{"doc_snapshots"})
>>>>>>> origin/legion/i19-e812

	stamp, err := RowSecurityClasses.stampSQL("doc_snapshots")
	if err != nil {
		t.Fatal(err)
	}
	gated := strings.Replace(stamp, secondRead, gate+secondRead, 1)
	if gated == stamp {
		t.Fatalf("the stamp of events does not hold %q", secondRead)
	}
	if !locked {
<<<<<<< 05a4f6ee
		unlocked := askEditLock.ReplaceAllString(gated, "$1;")
		if unlocked == gated {
			t.Fatal("the stamp of events holds no lock on asks to remove")
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		unlocked := askLock.ReplaceAllString(stamp, "$1")
		if unlocked == stamp {
			t.Fatal("the stamp of events holds no lock on asks to remove")
=======
		unlocked := fileLock.ReplaceAllString(stamp, "$1")
		if unlocked == stamp {
			t.Fatal("the stamp of doc_snapshots holds no lock on artifacts to remove")
>>>>>>> origin/legion/i19-e812
		}
<<<<<<< 05a4f6ee
		gated = unlocked
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		stamp = unlocked
	}
	gated := strings.ReplaceAll(stamp, end, "perform pg_advisory_xact_lock(94);\n"+reread+end)
	if gated == stamp {
		t.Fatalf("the stamp of events does not hold %q", end)
=======
		stamp = unlocked
	}
	gated := strings.ReplaceAll(stamp, end, "perform pg_advisory_xact_lock(94);\n"+reread+end)
	if gated == stamp {
		t.Fatalf("the stamp of doc_snapshots does not hold %q", end)
>>>>>>> origin/legion/i19-e812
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
		t.Fatalf("the fill did not stop between the stamp's reads: %v", err)
	}
<<<<<<< 05a4f6ee
	editor, editorPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	edited := startRowSecurityStatement(t, ctx, editor, `update asks set author = '{"kind":"user","id":"carol","project":"GAMMA"}', question = 'third'`)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	editor, editorPID := beginCredentialTransaction(t, ctx, database, "carol", "GAMMA")
	edited := startRowSecurityStatement(t, ctx, editor, `update asks set question = 'third', edited_at = now()`)
=======
	editor, editorPID := beginCredentialTransaction(t, ctx, database, "carol", "GAMMA")
	edited := startRowSecurityStatement(t, ctx, editor, `insert into artifact_versions (artifact_id, number, authors)
		values ($1, 3, '[{"kind":"user","id":"carol"}]')`, racedFile)
>>>>>>> origin/legion/i19-e812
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
	if err := testwait.Receive(t, "the fill after its stamp's reads continue", filled); err != nil {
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
<<<<<<< 05a4f6ee
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from asks t where id = $1`, racedAsk), `{"project_key":"GAMMA", "question":"third"}`)
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from ask_followers t where ask_id = $1`, racedAsk), `{"project_key":"GAMMA"}`)
=======
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from artifacts t where id = $1`, racedFile), `{"subject_project":"GAMMA"}`)
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from reference_excerpt_freshness t`), `{"project_key":"GAMMA"}`)
>>>>>>> origin/legion/i19-e812
	var held string
	if err := database.Pool.QueryRow(ctx, `select coalesce(project_key, '-') from doc_snapshots`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func TestAStampCopiesAFileFromOneSideOfItsNewVersion(t *testing.T) {
	t.Parallel()
<<<<<<< 05a4f6ee
	if held := fillAnEditEventBesideAnEdit(t, true); held != "BETA {ALPHA} {ALPHA}" {
		t.Errorf("the event holds %q, want the ask from before the edit that waited: BETA {ALPHA} {ALPHA}", held)
	}
	mixed := fillAnEditEventBesideAnEdit(t, false)
	if slices.Contains([]string{"BETA {ALPHA} {ALPHA}", "GAMMA {BETA} {BETA}"}, mixed) {
		t.Errorf("without its lock on the ask, the event still holds one side of the edit: %q", mixed)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	const reread = "select p.project_key into new.subject_project from public.asks p where p.id::text = new.payload ->> 'id';\n"
	for _, stamp := range []struct {
		name, reread string
		locked       bool
		want         string
	}{
		{"as installed", "", true, "BETA {ALPHA} {ALPHA}"},
		{"with a later read under its lock", reread, true, "BETA {ALPHA} {ALPHA}"},
		{"with a later read and no lock", reread, false, "GAMMA {ALPHA} {ALPHA}"},
	} {
		t.Run(stamp.name, func(t *testing.T) {
			if held := fillAnEditEventBesideAnEdit(t, stamp.reread, stamp.locked); held != stamp.want {
				t.Errorf("the event holds %q, want %q", held, stamp.want)
			}
		})
=======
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
>>>>>>> origin/legion/i19-e812
	}
}

func TestAStampRefusesAParentThatDoesNotStampItAgain(t *testing.T) {
	t.Parallel()
	silent := maps.Clone(RowSecurityClasses)
	messages := silent["messages"]
	messages.Changes = nil
	silent["messages"] = messages
	if _, err := RowSecurityClasses.stampSQL("messages"); err != nil {
		t.Fatal(err)
	}
	if _, err := silent.stampSQL("messages"); err == nil || !strings.Contains(err.Error(), "a stamp of messages reads messages without a lock") {
		t.Errorf("a reply whose first message no longer stamps it again answers %v", err)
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
			_, session, err := namedSession(edge)
			if err != nil {
				t.Fatal(err)
			}
			look := strings.Index(stamp, "from public.agent_sessions named where named.id = "+session+" for key share;")
			lock := strings.Index(stamp, "pg_advisory_xact_lock_shared(1397052243, hashtext("+session+"));")
			parents := strings.Index(stamp, " p where ")
			if look < 0 || lock < look || parents < lock {
				t.Errorf("%s on %q: the look for the session is at %d, its lock at %d and the first parent read at %d, want that order", name, edge.On, look, lock, parents)
			}
			ordered[name] = true
		}
	}
	for _, name := range []string{"session_owners", "write_suggestions", "events", "graph_nodes", "graph_tuples"} {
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

const (
	racedCredentialFile      = "94000000-0000-4000-8000-000000000011"
	racedCredentialOtherFile = "94000000-0000-4000-8000-000000000012"
	racedCredentialAsk       = "94000000-0000-4000-8000-000000000013"
	racedCredentialComment   = "94000000-0000-4000-8000-000000000014"
	racedCredentialOther     = "94000000-0000-4000-8000-000000000015"

	racedCredentialVersion = `insert into artifact_versions (artifact_id, number, authors)
		values ('` + racedCredentialFile + `', 2, '[{"kind":"user","id":"carol","project":"BETA"}]')`
	racedCredentialCommentEdit = `update comments set body = 'edited', edited_at = now() where id = '` + racedCredentialComment + `'`
	racedCredentialOtherEdit   = `update comments set body = 'edited', edited_at = now() where id = '` + racedCredentialOther + `'`
)

func seedRacedCredentialChildren(t *testing.T, database *Store) {
	t.Helper()
	seedRacedChildren(t, database)
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by) values
		($1, 'writer', 'file', 'File', 'file', '{"kind":"user","id":"carol","project":"ALPHA"}'),
		($2, 'writer', 'other-file', 'Other file', 'file', '{"kind":"user","id":"carol","project":"ALPHA"}')`, racedCredentialFile, racedCredentialOtherFile)
	changeRow(t, database, `insert into artifact_versions (artifact_id, number, authors)
		values ($1, 1, '[{"kind":"user","id":"carol","project":"ALPHA"}]')`, racedCredentialFile)
	changeRow(t, database, `insert into asks (id, artifact_id, author, question)
		values ($1, $2, '{"kind":"user","id":"carol","project":"ALPHA"}', 'first')`, racedCredentialAsk, racedCredentialFile)
	changeRow(t, database, `insert into comments (id, artifact_id, author, body) values
		($1, $2, '{"kind":"user","id":"carol","project":"ALPHA"}', 'first'),
		($3, $4, '{"kind":"user","id":"carol","project":"ALPHA"}', 'first')`, racedCredentialComment, racedCredentialFile, racedCredentialOther, racedCredentialOtherFile)
	changeRow(t, database, `insert into comment_fallback_copies (comment_id, destination, event_id, session_id)
		values ($1, 'raced', 1, 'recipient')`, racedCredentialComment)
}

type racedCredentialWrite struct{ name, table, statement, move string }

var racedCredentialWrites = []racedCredentialWrite{
	{"new content", "artifacts", `update artifacts set name = 'Renamed' where id = '` + racedCredentialFile + `'`, racedCredentialVersion},
	{"another parent", "comment_fallback_copies", `update comment_fallback_copies set comment_id = '` + racedCredentialOther + `'`, racedCredentialOtherEdit},
	{"no keys yet", "comment_fallback_copies", `update comment_fallback_copies set attempt_count = attempt_count + 1`, racedCredentialCommentEdit},
}

func raceCredentialChildWithMove(t *testing.T, database *Store, write racedCredentialWrite, childFirst bool) (waited bool) {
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
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !early {
		err = testwait.Receive(t, "the second write after the first commits", answered)
	}
	if err != nil {
		t.Fatalf("%s: %v", following, err)
	}
	if err := second.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return !early
}

func TestAChildAndItsParentsCredentialKeyMoveAgreeInBothOrders(t *testing.T) {
	t.Parallel()
	for _, write := range racedCredentialWrites {
		for _, childFirst := range []bool{true, false} {
			t.Run(write.name+"/child first "+map[bool]string{true: "true", false: "false"}[childFirst], func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				seedRacedCredentialChildren(t, database)
				if !raceCredentialChildWithMove(t, database, write, childFirst) {
					t.Error("the second write did not wait for the first")
				}
				where, key := "", RowSecurityClasses[write.table].KeyColumn()
				if write.table == "artifacts" {
					where = ` where id = '` + racedCredentialFile + `'`
				}
				requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from `+write.table+` t`+where), `{"`+key+`":"BETA"}`)
				requireRowSecurityExpectedKeys(t, database, []string{write.table})
			})
		}
	}
}

func TestAStampWithoutItsParentLockKeepsAFormerKeyUnderCredentialMove(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedRacedCredentialChildren(t, database)
	stamp, err := RowSecurityClasses.stampSQL("comment_fallback_copies")
	if err != nil {
		t.Fatal(err)
	}
	unlocked := strings.ReplaceAll(stamp, "for key share", "")
	if unlocked == stamp {
		t.Fatal("the stamp of comment_fallback_copies holds no parent lock to remove")
	}
	changeRow(t, database, unlocked)
	if raceCredentialChildWithMove(t, database, racedCredentialWrites[1], true) {
		t.Error("the move waited for a child that locked no parent")
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comment_fallback_copies t`), `{"comment_id":"`+racedCredentialOther+`", "project_key":"ALPHA"}`)
}

func TestTwoParentsOfOneLinkCanMoveAtOnceUnderCredentials(t *testing.T) {
	t.Parallel()
	type move struct{ project, statement string }
	version, edit := move{"BETA", racedCredentialVersion}, move{"GAMMA", racedCredentialOtherEdit}
	for _, order := range []struct {
		name          string
		first, second move
	}{
		{"the home first", version, edit},
		{"the target first", edit, version},
	} {
		t.Run(order.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openTestStore(t)
			seedRacedCredentialChildren(t, database)
			changeRow(t, database, `insert into write_suggestions
				(source_kind, source_artifact_id, source_ask_id, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
				values ('ask', $1, $2, 'user', 'carol', 'related', 1, 'comment', $3)`, racedCredentialFile, racedCredentialAsk, racedCredentialOther)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from write_suggestions t`), `{"project_key":"ALPHA", "target_project_keys":["ALPHA"]}`)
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
				t.Fatalf("the two moves cannot both commit: %v", err)
			}
			if err := second.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from write_suggestions t`), `{"project_key":"BETA", "target_project_keys":["GAMMA"]}`)
			requireRowSecurityExpectedKeys(t, database, []string{"write_suggestions"})
		})
	}
}

var askLock = regexp.MustCompile(`(?s)(from public\.asks p\s+where [^;]*?)\s+for key share\b`)

func fillAnEditEventBesideCredentialEdit(t *testing.T, reread string, locked bool) string {
	t.Helper()
	const end = "return new;"
	ctx := testwait.Context(t)
	database := openTestStore(t)
	seedRacedCredentialChildren(t, database)
	changeRow(t, database, `insert into ask_followers (ask_id, session_id) values ($1, 'recipient')`, racedCredentialAsk)
	contentCredentialWrite(t, database, "carol", "BETA", `update asks set question = 'second', edited_at = now() where id = $1`, racedCredentialAsk)
	changeRow(t, database, `insert into events (artifact_id, type, actor, payload, notify, seq)
		values ($1, 'ask.edited', '{"kind":"user","id":"carol","project":"BETA"}', jsonb_build_object('id', $2::text), false, 1)`, racedCredentialFile, racedCredentialAsk)
	stripRowSecurityProtection(t, database, []string{"events"})
	stamp, err := RowSecurityClasses.stampSQL("events")
	if err != nil {
		t.Fatal(err)
	}
	if !locked {
		unlocked := askLock.ReplaceAllString(stamp, "$1")
		if unlocked == stamp {
			t.Fatal("the stamp of events holds no lock on asks to remove")
		}
		stamp = unlocked
	}
	gated := strings.ReplaceAll(stamp, end, "perform pg_advisory_xact_lock(94);\n"+reread+end)
	if gated == stamp {
		t.Fatalf("the stamp of events does not hold %q", end)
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
		t.Fatalf("the fill did not stop inside its stamp: %v", err)
	}
	editor, editorPID := beginCredentialTransaction(t, ctx, database, "carol", "GAMMA")
	edited := startRowSecurityStatement(t, ctx, editor, `update asks set question = 'third', edited_at = now()`)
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
	if err := testwait.Receive(t, "the fill after its stamp continues", filled); err != nil {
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
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from asks t where id = $1`, racedCredentialAsk), `{"project_key":"GAMMA", "question":"third"}`)
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from ask_followers t where ask_id = $1`, racedCredentialAsk), `{"project_key":"GAMMA"}`)
	var held string
	if err := database.Pool.QueryRow(ctx, `select concat_ws(' ', coalesce(subject_project, '-'), target_project_keys::text, copied_project_keys::text)
		from events where type = 'ask.edited'`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func TestAStampCopiesAnAskFromOneSideOfItsCredentialEdit(t *testing.T) {
	t.Parallel()
	const reread = "select p.project_key into new.subject_project from public.asks p where p.id::text = new.payload ->> 'id';\n"
	for _, stamp := range []struct {
		name, reread string
		locked       bool
		want         string
	}{
		{"as installed", "", true, "BETA {ALPHA} {ALPHA}"},
		{"with a later read under its lock", reread, true, "BETA {ALPHA} {ALPHA}"},
		{"with a later read and no lock", reread, false, "GAMMA {ALPHA} {ALPHA}"},
	} {
		t.Run(stamp.name, func(t *testing.T) {
			if held := fillAnEditEventBesideCredentialEdit(t, stamp.reread, stamp.locked); held != stamp.want {
				t.Errorf("the event holds %q, want %q", held, stamp.want)
			}
		})
	}
}
