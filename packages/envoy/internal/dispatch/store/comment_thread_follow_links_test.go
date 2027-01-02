package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	threadFollowLinksVersion = 20270101041500

	followedIssueComment    = "7c000000-0000-4000-8000-000000000001"
	followedDocument        = "7c000000-0000-4000-8000-0000000000d1"
	followedDocumentComment = "7c000000-0000-4000-8000-000000000002"

	followingSessionNode = "live project, stated state:live visibility:project"
)

type followLink struct {
	Root, Session string
	Follows       bool
	At            time.Time
	Who           string
	Cause         int64
	Node          string
}

func followLinks(t *testing.T, db *Store, session string) []followLink {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `
		select link.from_id, link.to_id, link.asserted, link.at, link.who->>'id', link.source_event,
		       coalesce((select node.state || ' ' || node.visibility || ', stated ' ||
		                        coalesce((select string_agg(stated.kind || ':' || stated.to_id, ' ' order by stated.kind) from graph_tuples stated
		                                  where stated.from_kind = node.kind and stated.from_id = node.id and stated.to_kind = 'value'), 'nothing')
		                 from graph_nodes node where node.kind = link.to_kind and node.id = link.to_id), '')
		from graph_tuples link
		where link.from_kind = 'comment' and link.kind = 'followed_by' and link.to_kind = 'session' and link.to_id = $1
		order by link.seq`, session)
	if err != nil {
		t.Fatal(err)
	}
	links, err := pgx.CollectRows(rows, pgx.RowToStructByPos[followLink])
	if err != nil {
		t.Fatal(err)
	}
	return links
}

func requireFollowLinks(t *testing.T, db *Store, when, session string, want ...followLink) {
	t.Helper()
	got := followLinks(t, db, session)
	if !slices.EqualFunc(got, want, func(a, b followLink) bool {
		at := a.At.Equal(b.At)
		a.At, b.At = time.Time{}, time.Time{}
		return at && a == b
	}) {
		t.Errorf("%s the links to %s are\n%+v, want\n%+v", when, session, got, want)
	}
}

func seedFollowedComments(t *testing.T, db *Store) {
	t.Helper()
	facts.LoadHandWrittenRows(t, db.Pool)
	ctx := t.Context()
	execFixture(t, ctx, db, "the project", `insert into projects (key, name, default_assignee) values ('FLW', 'Follows', 'alice@example.com')`)
	execFixture(t, ctx, db, "the issue", `
		insert into issues (key, project_key, number, title, created_by, rank, status) values ('FLW-1', 'FLW', 1, 'Followed', '{"kind":"user","id":"alice"}', 'U', 'todo')`)
	execFixture(t, ctx, db, "the document", `
		insert into artifacts (id, project_key, name, slug, kind, created_by)
		values ($1, 'FLW', 'guide.md', 'guide', 'file', '{"kind":"user","id":"alice"}')`, followedDocument)
	execFixture(t, ctx, db, "the comments", `
		insert into comments (id, issue_key, artifact_id, author, body)
		values ($1, 'FLW-1', null, '{"kind":"user","id":"alice"}', 'On the issue.'), ($2, null, $3, '{"kind":"user","id":"alice"}', 'On the document.')`,
		followedIssueComment, followedDocumentComment, followedDocument)
}

func followAsBefore(t *testing.T, ctx context.Context, tx pgx.Tx, root, session string, follows bool, by string) (since time.Time, event int64) {
	t.Helper()
	if err := tx.QueryRow(ctx, `
		insert into comment_thread_follows (comment_id, session_id, follows, since) values ($1, $2, $3, clock_timestamp())
		on conflict (comment_id, session_id) do update set follows = excluded.follows, since = excluded.since
		returning since`, root, session, follows).Scan(&since); err != nil {
		t.Fatalf("store that %s follows %s: %t: %v", session, root, follows, err)
	}
	kind := "thread.follower_removed"
	if follows {
		kind = "thread.follower_added"
	}
	if err := tx.QueryRow(ctx, `
		insert into events (issue_key, artifact_id, seq, type, actor, payload, notify)
		select c.issue_key, c.artifact_id,
		       1 + coalesce((select max(e.seq) from events e where e.issue_key = c.issue_key or e.artifact_id = c.artifact_id), 0),
		       $3, jsonb_build_object('kind', 'user', 'id', $4::text),
		       jsonb_build_object('comment_id', c.id, 'session_id', $2::text), false
		from comments c where c.id = $1
		returning id`, root, session, kind, by).Scan(&event); err != nil {
		t.Fatalf("append %s of %s: %v", kind, session, err)
	}
	return since, event
}

func inTransaction(t *testing.T, db *Store, write func(tx pgx.Tx)) error {
	t.Helper()
	return pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		write(tx)
		return nil
	})
}

func followedBefore(t *testing.T, db *Store, root, session string, follows bool, by string) followLink {
	t.Helper()
	link := followLink{Root: root, Session: session, Follows: follows, Who: by}
	if len(session) <= 1024 {
		link.Node = followingSessionNode
	}
	if err := inTransaction(t, db, func(tx pgx.Tx) {
		link.At, link.Cause = followAsBefore(t, t.Context(), tx, root, session, follows, by)
	}); err != nil {
		t.Fatalf("commit that %s follows %s: %t: %v", session, root, follows, err)
	}
	return link
}

func TestTheMigrationLinksEachStoredFollow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, migrationBefore(t, threadFollowLinksVersion))
	seedFollowedComments(t, db)
	followedBefore(t, db, followedIssueComment, "returned", true, "alice")
	followedBefore(t, db, followedIssueComment, "returned", false, "returned")
	returned := followedBefore(t, db, followedIssueComment, "returned", true, "bob")
	left := followedBefore(t, db, followedDocumentComment, "left", false, "carol")
	long := strings.Repeat("s", 1025)
	longLeft := followedBefore(t, db, followedIssueComment, long, false, "alice")
	execFixture(t, ctx, db, "a row with no event", `insert into comment_thread_follows (comment_id, session_id, follows) values ($1, 'unsaid', false)`, followedIssueComment)

	if err := db.MigrateThrough(ctx, threadFollowLinksVersion); err == nil || !strings.Contains(err.Error(), "the last event of session unsaid in the thread of comment "+followedIssueComment+" is missing, not thread.follower_removed") {
		t.Fatalf("with a row that no event explains the migration ends with %v, want its refusal", err)
	}
	execFixture(t, ctx, db, "take the row away", `delete from comment_thread_follows where session_id = 'unsaid'`)
	execFixture(t, ctx, db, "turn a row around", `update comment_thread_follows set follows = false where session_id = 'returned'`)
	if err := db.MigrateThrough(ctx, threadFollowLinksVersion); err == nil || !strings.Contains(err.Error(), "the last event of session returned in the thread of comment "+followedIssueComment+" is thread.follower_added, not thread.follower_removed") {
		t.Fatalf("with a row that says the opposite of its last event the migration ends with %v, want its refusal", err)
	}
	execFixture(t, ctx, db, "turn the row back", `update comment_thread_follows set follows = true where session_id = 'returned'`)
	if err := db.MigrateThrough(ctx, threadFollowLinksVersion); err != nil {
		t.Fatal(err)
	}
	requireFollowLinks(t, db, "after the migration", "returned", returned)
	requireFollowLinks(t, db, "after the migration", "left", left)
	requireFollowLinks(t, db, "after the migration", long, longLeft)
}

func TestTheMigrationLinksAFollowAsItStandsWhenTheTableIsLocked(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, migrationBefore(t, threadFollowLinksVersion))
	seedFollowedComments(t, db)
	still := followedBefore(t, db, followedIssueComment, "still", true, "alice")
	followedBefore(t, db, followedIssueComment, "busy", true, "alice")

	busy := followLink{Root: followedIssueComment, Session: "busy", Who: "carol", Node: followingSessionNode}
	migration := make(chan error, 1)
	if err := inTransaction(t, db, func(tx pgx.Tx) {
		followAsBefore(t, ctx, tx, followedIssueComment, "busy", false, "bob")
		go func() { migration <- db.MigrateThrough(ctx, threadFollowLinksVersion) }()
		waitForQueuedLock(t, db, migrationLockKey, "public.comment_thread_follows", "ShareRowExclusiveLock")
		followAsBefore(t, ctx, tx, followedIssueComment, "busy", true, "alice")
		busy.At, busy.Cause = followAsBefore(t, ctx, tx, followedIssueComment, "busy", false, "carol")
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-migration; err != nil {
		t.Fatal(err)
	}
	requireFollowLinks(t, db, "after the migration", "still", still)
	requireFollowLinks(t, db, "after the migration", "busy", busy)
}

func TestTheMigrationRunsAgainAfterItsDownFileAndKeepsTheLinksThatStand(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, migrationBefore(t, threadFollowLinksVersion))
	if err := db.MigrateThrough(ctx, threadFollowLinksVersion); err != nil {
		t.Fatal(err)
	}
	seedFollowedComments(t, db)
	still := followedBefore(t, db, followedIssueComment, "still", true, "alice")
	followed := followedBefore(t, db, followedIssueComment, "busy", true, "alice")
	left := followedBefore(t, db, followedIssueComment, "busy", false, "bob")

	if err := runDownScript(t, db, "20270101041500_comment_thread_follow_links", psqlStops); err != nil {
		t.Fatal(err)
	}
	var applied bool
	if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where version = $1)`, threadFollowLinksVersion).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if applied {
		t.Fatal("the down file keeps the version, so the next start makes no trigger")
	}
	between := followedBefore(t, db, followedIssueComment, "between", false, "alice")
	followedBefore(t, db, followedIssueComment, "busy", true, "alice")
	requireFollowLinks(t, db, "after the down file", "between")

	busy := followLink{Root: followedIssueComment, Session: "busy", Follows: true, Who: "carol", Node: followingSessionNode}
	migration := make(chan error, 1)
	if err := inTransaction(t, db, func(tx pgx.Tx) {
		followAsBefore(t, ctx, tx, followedIssueComment, "busy", false, "bob")
		go func() { migration <- db.MigrateThrough(ctx, threadFollowLinksVersion) }()
		waitForQueuedLock(t, db, migrationLockKey, "public.comment_thread_follows", "ShareRowExclusiveLock")
		busy.At, busy.Cause = followAsBefore(t, ctx, tx, followedIssueComment, "busy", true, "carol")
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-migration; err != nil {
		t.Fatal(err)
	}
	requireFollowLinks(t, db, "after the second run", "still", still)
	requireFollowLinks(t, db, "after the second run", "between", between)
	requireFollowLinks(t, db, "after the second run", "busy", followed, left, busy)
	again := followedBefore(t, db, followedIssueComment, "between", true, "alice")
	requireFollowLinks(t, db, "after a follow behind the second run", "between", between, again)
}

func TestAStoredFollowHasItsLinkFromTheCommitOn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTestStore(t)
	seedFollowedComments(t, db)

	first := followedBefore(t, db, followedIssueComment, "leaver", false, "leaver")
	second := followedBefore(t, db, followedIssueComment, "leaver", false, "alice")
	requireFollowLinks(t, db, "after two leaves", "leaver", first, second)
	onDocument := followedBefore(t, db, followedDocumentComment, "reader", true, "reader")
	requireFollowLinks(t, db, "after a follow on a document", "reader", onDocument)

	t.Run("a statement of the transaction takes the link before the commit, and the commit adds none", func(t *testing.T) {
		link := followLink{Root: followedIssueComment, Session: "early", Follows: true, Who: "alice", Node: followingSessionNode}
		if err := inTransaction(t, db, func(tx pgx.Tx) {
			link.At, link.Cause = followAsBefore(t, ctx, tx, followedIssueComment, "early", true, "alice")
			count := func() (links int) {
				if err := tx.QueryRow(ctx, `select count(*) from graph_tuples where kind = 'followed_by' and to_id = 'early'`).Scan(&links); err != nil {
					t.Fatal(err)
				}
				return links
			}
			if links := count(); links != 0 {
				t.Errorf("the transaction reads %d links before the trigger ran, want none", links)
			}
			if _, err := tx.Exec(ctx, `set constraints comment_thread_follows_link immediate`); err != nil {
				t.Fatal(err)
			}
			if links := count(); links != 1 {
				t.Errorf("the transaction reads %d links once the trigger ran, want 1", links)
			}
		}); err != nil {
			t.Fatal(err)
		}
		requireFollowLinks(t, db, "after the commit", "early", link)
	})

	t.Run("a change of the keys alone adds no link", func(t *testing.T) {
		execFixture(t, ctx, db, "stamp the rows again", `update comment_thread_follows set project_key = project_key`)
		requireFollowLinks(t, db, "after the keys changed", "leaver", first, second)
	})

	t.Run("a leave under an id too long for a node has its link alone", func(t *testing.T) {
		long := strings.Repeat("s", 1025)
		requireFollowLinks(t, db, "after the leave", long, followedBefore(t, db, followedIssueComment, long, false, "alice"))
	})

	t.Run("a write that no event explains fails", func(t *testing.T) {
		_, err := db.Pool.Exec(ctx, `insert into comment_thread_follows (comment_id, session_id, follows) values ($1, 'unsaid', true)`, followedIssueComment)
		if err == nil || !strings.Contains(err.Error(), "the last event of session unsaid in the thread of comment "+followedIssueComment+" is missing, not thread.follower_added") {
			t.Errorf("the write ends with %v, want the trigger's refusal", err)
		}
	})
}
