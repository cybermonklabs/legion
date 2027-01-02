//go:build testhooks

package conversations_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestACallerFindsTheFollowersOfAThreadThroughItsIndexes(t *testing.T) {
	t.Parallel()
	const root = "00000000-0000-4000-8000-000000000001"
	database := storetest.Open(t)
	for _, seed := range []string{
		`insert into projects (key, name, default_assignee) values ('THREAD', 'Threads', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 select 'THREAD-' || n, 'THREAD', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 4, '0') from generate_series(1, 40) n`,
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		 select md5(slug || n)::uuid, 'THREAD-' || n, 'THREAD', slug, slug || '.md', 'doc', slug = 'spec', ('{"kind":"session","id":"creator-of-the-' || slug || '"}')::jsonb
		 from generate_series(1, 40) n, unnest(array['spec', 'notes']) slug`,
		`insert into artifact_versions (artifact_id, number, markdown, authors)
		 select a.id, v, 'text', jsonb_build_array(jsonb_build_object('kind', 'session', 'id', 'writer-' || v || '-of-the-' || a.slug))
		 from artifacts a, generate_series(1, 20) v`,
		`insert into comments (id, issue_key, author, body, anchor) values
		 (` + "'" + root + "'" + `, 'THREAD-7', '{"kind":"user","id":"alice"}', 'Is it done?', jsonb_build_object('artifact_id', md5('notes7')::uuid))`,
		`analyze issues, artifacts, artifact_versions, comments`,
	} {
		if _, err := database.Pool.Exec(t.Context(), seed); err != nil {
			t.Fatalf("seed the thread (%.60s): %v", seed, err)
		}
	}
	server := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Store: database}})
	follow := func(ctx context.Context, q core.Queryer) []conversations.CommentThreadFollower {
		t.Helper()
		followers, err := api.ServerReadCommentThreadFollowersForTest(server, ctx, q, root)
		if err != nil {
			t.Fatalf("read the followers of the thread: %v", err)
		}
		return followers
	}
	how := map[string]int{}
	for _, follower := range follow(t.Context(), database.Pool) {
		how[follower.How]++
	}
	if how["document"] != 21 || how["spec"] != 21 || len(how) != 2 {
		t.Errorf("the thread reaches %v, want the 21 sessions of its document and the 21 of the issue's spec", how)
	}

	viewer := store.Viewer{Person: "alice", Sees: []string{"THREAD"}}
	t.Run("from the pool", func(t *testing.T) {
		storetest.RequireSameReadByIndex(t, database, viewer, func(ctx context.Context, pool *store.Pool) []conversations.CommentThreadFollower {
			return follow(ctx, pool)
		})
	})
	t.Run("in a transaction", func(t *testing.T) {
		storetest.RequireSameReadByIndex(t, database, viewer, func(ctx context.Context, pool *store.Pool) []conversations.CommentThreadFollower {
			var followers []conversations.CommentThreadFollower
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				followers = follow(ctx, tx)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			return followers
		})
	})
}
