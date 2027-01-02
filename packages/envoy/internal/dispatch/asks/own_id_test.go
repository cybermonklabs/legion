//go:build testhooks

package asks

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func seedPost(t *testing.T, database *store.Store, kind string) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into `+kind+`s (issue_key, author, body) values ('FLOCK-1', '{"kind":"user","id":"alice"}', 'Keep the order.')
		returning id::text`).Scan(&id); err != nil {
		t.Fatalf("seed the %s: %v", kind, err)
	}
	node := graphstore.MessageNode(id, "FLOCK", nil, alice, followLockAt)
	if kind == graphstore.KindComment {
		node, _ = graphstore.CommentFacts(nil, id, alice, followLockAt, graphstore.NoEvent, "", "", "FLOCK", nil)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, nil); err != nil {
		t.Fatalf("write the node of the %s: %v", kind, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return id
}

func respelledPosts(t *testing.T, database *store.Store) []string {
	t.Helper()
	var named []string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(place || ' ' || id order by place, id), '{}') from (
			select 'node ' || kind, kind, id from graph_nodes
			union all select 'from ' || kind, from_kind, from_id from graph_tuples
			union all select 'to ' || kind, to_kind, to_id from graph_tuples
		) named (place, kind, id)
		where kind in ('ask', 'comment', 'message') and id is distinct from case when kind in ('ask', 'comment', 'message') then id::uuid::text end
	`).Scan(&named); err != nil {
		t.Fatalf("read how the graph spells the posts: %v", err)
	}
	return named
}

func TestAFactNamesAPostByTheIDOfItsRow(t *testing.T) {
	ctx := context.Background()
	reader := model.Actor{Kind: "session", ID: "reader"}
	follows := func(left []string, change func(context.Context, transaction, string) (Following, error)) func(*testing.T, *store.Store, func(string) string, string) {
		return func(t *testing.T, database *store.Store, respell func(string) string, ask string) {
			changeFollow(t, database, "a change of who follows", func(ctx context.Context, x transaction) (Following, error) {
				return change(ctx, x, respell(ask))
			})
			var sessions []string
			for _, follow := range followsIn(t, database.Pool, "ask_follows") {
				session, _, _ := strings.Cut(follow, " follows "+ask+" since ")
				sessions = append(sessions, session)
			}
			if !slices.Equal(sessions, left) {
				t.Errorf("after a change that names the question in another spelling it is followed by %q, want %q", sessions, left)
			}
		}
	}
	operates := func(op func(address func(kind, id string) string, ask, comment, message string) conversationnodes.NodeOperation) func(*testing.T, *store.Store, func(string) string, string) {
		return func(t *testing.T, database *store.Store, respell func(string) string, ask string) {
			comment, message := seedPost(t, database, graphstore.KindComment), seedPost(t, database, graphstore.KindMessage)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			address := func(kind, id string) string { return conversationnodes.PostAddress("FLOCK-1", kind, respell(id)) }
			if _, err := conversationnodes.Apply(ctx, tx, model.BrowserActor("alice"), "FLOCK-1", []conversationnodes.NodeOperation{op(address, ask, comment, message)}, nil); err != nil {
				t.Fatalf("a node operation that names a post in another spelling: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, write := range []struct {
		name string
		make func(t *testing.T, database *store.Store, respell func(string) string, ask string)
	}{
		{"a follow", follows([]string{reader.ID, worker.ID}, func(ctx context.Context, x transaction, ask string) (Following, error) {
			return Follow(ctx, x.unsent, x.lock, ask, reader.ID, alice, followLockAt)
		})},
		{"an unfollow", follows(nil, func(ctx context.Context, x transaction, ask string) (Following, error) {
			return Unfollow(ctx, x.unsent, x.lock, ask, worker.ID, alice, followLockAt)
		})},
		{"a follow by a reply", follows([]string{reader.ID, worker.ID}, func(ctx context.Context, x transaction, ask string) (Following, error) {
			return FollowAuthor(ctx, x.unsent, x.lock, ask, reader, followLockAt)
		})},
		{"a requirement under a comment", operates(func(address func(kind, id string) string, _, comment, _ string) conversationnodes.NodeOperation {
			return conversationnodes.NodeOperation{
				Op: conversationnodes.OpCreate, Kind: graphstore.KindRequirement, Text: "Keep it.", Under: address(graphstore.KindComment, comment),
			}
		})},
		{"a requirement under a message", operates(func(address func(kind, id string) string, _, _, message string) conversationnodes.NodeOperation {
			return conversationnodes.NodeOperation{
				Op: conversationnodes.OpCreate, Kind: graphstore.KindRequirement, Text: "Keep it.", Under: address(graphstore.KindMessage, message),
			}
		})},
		{"a comment moved under the question", operates(func(address func(kind, id string) string, ask, comment, _ string) conversationnodes.NodeOperation {
			return conversationnodes.NodeOperation{
				Op: conversationnodes.OpMove, Node: conversationnodes.PostAddress("FLOCK-1", graphstore.KindComment, comment), Under: address(graphstore.KindAsk, ask),
			}
		})},
		{"the question moved under a comment", operates(func(address func(kind, id string) string, ask, comment, _ string) conversationnodes.NodeOperation {
			return conversationnodes.NodeOperation{
				Op: conversationnodes.OpMove, Node: address(graphstore.KindAsk, ask), Under: conversationnodes.PostAddress("FLOCK-1", graphstore.KindComment, comment),
			}
		})},
	} {
		for spelling, respell := range map[string]func(string) string{
			"in capitals":     strings.ToUpper,
			"without hyphens": func(id string) string { return strings.ReplaceAll(id, "-", "") },
		} {
			t.Run(write.name+" "+spelling, func(t *testing.T) {
				database := storetest.Open(t)
				seedIssues(t, database)
				facts.LetRowsDiffer(t, database.Pool)
				write.make(t, database, respell, seedAsk(t, database, question("Who follows?")))
				if named := respelledPosts(t, database); len(named) > 0 {
					t.Errorf("the graph names posts in another spelling than their rows:\n%s", strings.Join(named, "\n"))
				}
			})
		}
	}
}
