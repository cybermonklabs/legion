package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// questionMapRevisionWorld is a migrated database with PUB (public) and PRIV (private, owned by
// alice), each holding an issue, an ask, a comment, a message and the issue's spec at version 1
// (seedRequestPoolProject), a project document no issue owns, and a row of project_access, each
// written on the system pool, whose triggers keep every question-map revision: the document and
// version revision of each spec, the owner revision of each issue and of each project document,
// and the project revision of each project. request is the request pool beside it.
type questionMapRevisionWorld struct {
	system            *Store
	request           *Pool
	pubSpec, privSpec string
	pubDoc, privDoc   string
}

func newQuestionMapRevisionWorld(t *testing.T) questionMapRevisionWorld {
	t.Helper()
	ctx := context.Background()
	system := openMigratedTestStore(t, latestVersion)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := system.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed (%s): %v", strings.Join(strings.Fields(sql), " "), err)
		}
	}
	exec(`insert into people (email, member_kind) values ('alice@example.com', 'full'), ('bob@example.com', 'full'), ('carol@example.com', 'full'),
		('dave@example.com', 'full'), ('erin@example.com', 'full')`)
	made := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	world := questionMapRevisionWorld{system: system}
	world.pubSpec = seedRequestPoolProject(t, ctx, system, "PUB", model.ProjectPublic, "1", made)
	world.privSpec = seedRequestPoolProject(t, ctx, system, "PRIV", model.ProjectPrivate, "2", made)
	// A project document of each project, whose owner is the document itself: a comment on it
	// that is deleted moves its owner revision, keyed by its artifact_id.
	for _, project := range []struct {
		key string
		doc *string
	}{{"PUB", &world.pubDoc}, {"PRIV", &world.privDoc}} {
		if err := system.Pool.QueryRow(ctx, `
			insert into artifacts (project_key, slug, name, kind, created_by, created_at)
			values ($1, 'guide', 'guide.md', 'doc', '{"kind":"user","id":"alice@example.com"}', $2) returning id::text`,
			project.key, made).Scan(project.doc); err != nil {
			t.Fatalf("seed %s's project document: %v", project.key, err)
		}
		exec(`insert into comments (id, artifact_id, author, body, created_at)
			values (gen_random_uuid(), $1, '{"kind":"user","id":"alice@example.com"}', 'A remark on the guide', $2)`, *project.doc, made)
		exec(`delete from comments where artifact_id = $1`, *project.doc)
		exec(`insert into project_access (project_key, principal_kind, principal, added_by)
			values ($1, 'person', 'dave@example.com', '{"kind":"user","id":"alice@example.com"}')`, project.key)
	}
	request, err := OpenRequestPoolForTest(ctx, system.Pool)
	if err != nil {
		t.Fatalf("open the request pool beside the system pool: %v", err)
	}
	t.Cleanup(request.Close)
	world.request = request
	return world
}

// revisionKeys reads, through pool under ctx, the key of every row of each question-map revision
// table, one text a key, sorted and without repeats: "document <artifact_id>",
// "version <artifact_id> <number>", "owner issue <issue_key>", "owner document <artifact_id>" and
// "project <project_key>".
func revisionKeys(t *testing.T, ctx context.Context, pool *Pool) []string {
	t.Helper()
	keys := collectKeys(t)(pool.Query(ctx, `
		select 'document ' || artifact_id::text from question_document_revisions
		union select 'version ' || artifact_id::text || ' ' || number::text from question_version_revisions
		union select 'owner issue ' || issue_key from question_owner_revisions where issue_key is not null
		union select 'owner document ' || artifact_id::text from question_owner_revisions where artifact_id is not null
		union select 'project ' || project_key from question_project_revisions`))
	slices.Sort(keys)
	return keys
}

// TestARestrictedViewerReadsNoQuestionMapRevisionItDoesNotSee (20261206023400 to 20261206023403):
// each of the four question-map revision tables passes the request role a row only where its
// viewer sees what the row names: question_document_revisions and question_version_revisions the
// document (class D), question_owner_revisions the issue, else the document no issue owns (class
// O), and question_project_revisions the project (class P). carol (seesPublic) sees PUB and not
// PRIV, so as the request role she reads the revisions of PUB's spec, of PUB-1, of PUB's project
// document and of PUB, and none of PRIV's. bob (seesBoth) reads every row, and so does carol once
// every project is public and her viewer is open (the R5 fast path), as the system pool reads them.
//
// Negative control: with no policy on the four tables, carol reads PRIV's spec, PRIV-1, PRIV's
// project document and PRIV too.
func TestARestrictedViewerReadsNoQuestionMapRevisionItDoesNotSee(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	world := newQuestionMapRevisionWorld(t)
	every := []string{
		"document " + world.privSpec, "document " + world.pubSpec,
		"owner document " + world.privDoc, "owner document " + world.pubDoc,
		"owner issue PRIV-1", "owner issue PUB-1",
		"project PRIV", "project PUB",
		"version " + world.privSpec + " 1", "version " + world.pubSpec + " 1",
	}
	slices.Sort(every)
	if stored := revisionKeys(t, ctx, world.system.Pool); !slices.Equal(stored, every) {
		t.Fatalf("after the system pool's writes the question-map revisions hold the keys %v, want %v, so the reads below prove nothing", stored, every)
	}

	var hidden, seen int
	if err := world.request.QueryRow(WithViewer(ctx, seesPublic), `select
		(select count(*) from artifacts where id in ($1::uuid, $2::uuid)) + (select count(*) from issues where key = 'PRIV-1'),
		(select count(*) from artifacts where id in ($3::uuid, $4::uuid)) + (select count(*) from issues where key = 'PUB-1')`,
		world.privSpec, world.privDoc, world.pubSpec, world.pubDoc).Scan(&hidden, &seen); err != nil {
		t.Fatalf("read PRIV's and PUB's documents and issues under carol's viewer: %v", err)
	}
	if hidden != 0 || seen != 3 {
		t.Fatalf("carol, who sees PUB alone, reads %d of PRIV's documents and issue and %d of PUB's, want 0 and 3, so her reads prove nothing", hidden, seen)
	}

	public := []string{
		"document " + world.pubSpec, "owner document " + world.pubDoc, "owner issue PUB-1", "project PUB", "version " + world.pubSpec + " 1",
	}
	slices.Sort(public)
	if read := revisionKeys(t, WithViewer(ctx, seesPublic), world.request); !slices.Equal(read, public) {
		t.Errorf("carol reads the question-map revisions of %v as the request role, want %v: a viewer who does not see PRIV reads no revision of its spec, its issue, its project document or itself",
			read, public)
	}
	if read := revisionKeys(t, WithViewer(ctx, seesBoth), world.request); !slices.Equal(read, every) {
		t.Errorf("bob, who sees PRIV and PUB, reads the question-map revisions of %v as the request role, want every key %v", read, every)
	}

	if _, err := world.system.Pool.Exec(ctx, `update projects set visibility = 'public' where key = 'PRIV'`); err != nil {
		t.Fatalf("make PRIV public: %v", err)
	}
	allPublic := model.Viewer{Person: "carol@example.com", Open: true}
	if read := revisionKeys(t, WithViewer(ctx, allPublic), world.request); !slices.Equal(read, every) {
		t.Errorf("with every project public, carol's open viewer reads the question-map revisions of %v as the request role, want every key %v, as the system pool reads them", read, every)
	}
}

// TestARequestWriteBumpsTheQuestionMapRevisionsOfRowsItDoesNotSee (20261206023403): a write of the
// request role moves the question-map revisions its rows name, as a write on the system pool
// does, since the nine trigger functions and the bumps they call run as their owner, and messages'
// search-queue function, which runs as its invoker, calls question_owner_bump, which dispatch_app
// may call and which runs as its owner; and the
// role migration takes PUBLIC's EXECUTE from the bumps, so a trigger function that ran as its
// invoker would fail the write. carol (seesPublic), who sees PUB and not PRIV, writes as the
// request role one row of each trigger's table, each in a transaction of its own that she
// commits, and each moves the revision its trigger moves by one:
//
//   - artifact_versions: a second version of PUB's spec moves the spec's document revision and
//     the stamp of version 2;
//   - artifacts: a new slug of PUB's spec moves its document revision;
//   - asks: the delete of PUB-1's ask moves PUB-1's owner revision;
//   - comments: the delete of PUB-1's comment moves PUB-1's owner revision;
//   - document_blocks: a block row of PUB's spec that holds a stored address moves its document
//     revision;
//   - graph_nodes: PUB's spec's node, reserved for its author, moves its document revision;
//   - graph_tuples: a copy tuple from that block's node moves the document revision of PUB's
//     spec, and of PRIV's spec, whose block row a raw rename left holding the same address, a row
//     carol does not see;
//   - messages: the delete of PUB-1's message moves PUB-1's owner revision;
//   - project_access: a new row of PUB's list moves PUB's project revision;
//   - projects: a new owner of PUB moves PUB's project revision.
//
// Negative control: with the functions run as their invoker in 20261206023403, each write fails
// with 42501, since dispatch_app may not call the bumps; with PUBLIC's EXECUTE kept as well, the
// copy tuple's trigger reads document_blocks under carol's row security and moves no revision of
// PRIV's spec.
func TestARequestWriteBumpsTheQuestionMapRevisionsOfRowsItDoesNotSee(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	world := newQuestionMapRevisionWorld(t)
	system := world.system.Pool
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := system.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed (%s): %v", strings.Join(strings.Fields(sql), " "), err)
		}
	}
	text := func(sql string, args ...any) string {
		t.Helper()
		var value string
		if err := system.QueryRow(ctx, sql, args...).Scan(&value); err != nil {
			t.Fatalf("read (%s): %v", strings.Join(strings.Fields(sql), " "), err)
		}
		return value
	}
	pubAsk := text(`select id::text from asks where issue_key = 'PUB-1'`)
	// The block and ask nodes of the copy tuple, both of PUB, and PRIV's spec's block row holding
	// the same address, as a raw rename can leave it.
	exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key) values
		('block', 'copied-block', 'block', 'project', 'live', now(), '{"kind":"user","id":"alice@example.com"}', 0, 'PUB'),
		('ask', $1, 'ask', 'project', 'live', now(), '{"kind":"user","id":"alice@example.com"}', 0, 'PUB')`, pubAsk)
	exec(`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
		values ($1::uuid, 'renamed', $1 || '/renamed', 'paragraph', 'sha', 'excerpt', 1, now(), 'block', 'copied-block')`, world.privSpec)

	// revision is the kept revision of one key of table, read on the system pool.
	revision := func(table, column string, key ...any) int64 {
		t.Helper()
		where := column + " = $1"
		if len(key) == 2 {
			where += " and number = $2"
		}
		var sum int64
		if err := system.QueryRow(ctx, `select coalesce(sum(weight), 0)::bigint from `+table+` where `+where, key...).Scan(&sum); err != nil {
			t.Fatalf("read the revision of %v in %s: %v", key, table, err)
		}
		return sum
	}
	type moved struct {
		what          string
		table, column string
		key           []any
	}
	document := func(what, id string) moved {
		return moved{what, "question_document_revisions", "artifact_id", []any{id}}
	}
	ownerIssue := func(key string) moved {
		return moved{"PUB-1's owner revision", "question_owner_revisions", "issue_key", []any{key}}
	}
	project := moved{"PUB's project revision", "question_project_revisions", "project_key", []any{"PUB"}}
	viewed := WithViewer(ctx, seesPublic)
	for _, write := range []struct {
		trigger, statement string
		args               []any
		moves              []moved
	}{
		{"artifact_versions", `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 2, 'The spec of PUB, again.')`, []any{world.pubSpec},
			[]moved{document("PUB's spec's document revision", world.pubSpec), {"the stamp of PUB's spec's version 2", "question_version_revisions", "artifact_id", []any{world.pubSpec, 2}}}},
		{"artifacts", `update artifacts set slug = 'spec-again' where id = $1::uuid`, []any{world.pubSpec},
			[]moved{document("PUB's spec's document revision", world.pubSpec)}},
		{"asks", `delete from asks where id = $1::uuid`, []any{pubAsk}, []moved{ownerIssue("PUB-1")}},
		{"comments", `delete from comments where issue_key = 'PUB-1'`, nil, []moved{ownerIssue("PUB-1")}},
		{"document_blocks", `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
			values ($1::uuid, 'copy', $1 || '/copy', 'ask', 'sha', 'excerpt', 1, now(), 'block', 'copied-block')`, []any{world.pubSpec},
			[]moved{document("PUB's spec's document revision", world.pubSpec)}},
		{"graph_nodes", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
			select 'artifact', a.ref_key, 'artifact', 'author', 'live', now(), '{"kind":"user","id":"carol@example.com"}', 0, 'PUB' from artifacts a where a.id = $1::uuid`, []any{world.pubSpec},
			[]moved{document("PUB's spec's document revision", world.pubSpec)}},
		{"graph_tuples", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('block', 'copied-block', 'copied_from', 'ask', $1, now(), '{"kind":"user","id":"carol@example.com"}', 0, true)`, []any{pubAsk},
			[]moved{document("PUB's spec's document revision", world.pubSpec), document("PRIV's spec's document revision, a row carol does not see", world.privSpec)}},
		{"messages", `delete from messages where issue_key = 'PUB-1'`, nil, []moved{ownerIssue("PUB-1")}},
		{"project_access", `insert into project_access (project_key, principal_kind, principal, added_by)
			values ('PUB', 'person', 'erin@example.com', '{"kind":"user","id":"carol@example.com"}')`, nil, []moved{project}},
		{"projects", `update projects set owner = 'carol@example.com' where key = 'PUB'`, nil, []moved{project}},
	} {
		before := make([]int64, len(write.moves))
		for index, move := range write.moves {
			before[index] = revision(move.table, move.column, move.key...)
		}
		tx, err := world.request.Begin(viewed)
		if err != nil {
			t.Fatalf("begin carol's write of %s: %v", write.trigger, err)
		}
		tag, err := tx.Exec(viewed, write.statement, write.args...)
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("wrote %d rows", tag.RowsAffected())
		}
		if err == nil {
			err = tx.Commit(viewed)
		} else {
			_ = tx.Rollback(viewed)
		}
		if err != nil {
			t.Errorf("carol's write of %s as the request role (%s): %v, want one row written and committed", write.trigger, strings.Join(strings.Fields(write.statement), " "), err)
			continue
		}
		for index, move := range write.moves {
			if after := revision(move.table, move.column, move.key...); after != before[index]+1 {
				t.Errorf("carol's write of %s as the request role moved %s from %d to %d, want %d, as a write on the system pool moves it",
					write.trigger, move.what, before[index], after, before[index]+1)
			}
		}
	}
}
