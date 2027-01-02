package graphcensus

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

type directPost struct {
	id            string
	author        model.Actor
	createdAt     time.Time
	directSession string
	replyTo       *string
}

func writePartylessPost(t *testing.T, database *store.Store, post directPost, cause int64) {
	t.Helper()
	ctx := context.Background()
	author, err := json.Marshal(post.author)
	if err != nil {
		t.Fatal(err)
	}
	node, tuples := graphstore.CommentFacts(nil, post.id, post.author, post.createdAt, cause, "", "", "", nil)
	nodes := []graphstore.Node{node}
	if authors, facts, named := graphstore.AuthorFacts(graphstore.KindComment, post.id, post.author, post.createdAt, cause); named {
		nodes, tuples = append(nodes, authors...), append(tuples, facts...)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select set_config('dispatch.mirroring', 'on', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into comments (id, author, body, created_at, direct_session_id, reply_to, answers, node_kind, node_address)
			values ($1::uuid, $2, 'A direct post.', $3, $4, $5, $5, $6, $1::text)
		`, post.id, author, post.createdAt, post.directSession, post.replyTo, graphstore.KindComment)
		return err
	}); err != nil {
		t.Fatalf("write the direct post %s and its node with no parties: %v", post.id, err)
	}
}

func requireCommentScope(t *testing.T, database *store.Store, id, what, project string, parties ...string) {
	t.Helper()
	node, found, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), database.Pool, graphstore.KindComment, id)
	if err != nil || !found {
		t.Fatalf("read the node of %s (%s): found %t, %v", what, id, found, err)
	}
	slices.Sort(parties)
	held := slices.Clone(node.Parties)
	slices.Sort(held)
	if node.Project != project || !slices.Equal(held, parties) {
		t.Errorf("the node of %s stands in project %q between %v, want project %q between %v", what, node.Project, held, project, parties)
	}
}

// A build before this one stated the node of a direct post with no parties, so that no read finds the
// post's readers. The object pass (WriteOwedObjectNodes) gives each such node the parties of its
// conversation: the author of the thread's first post and the session.
func TestTheObjectPassGivesADirectPostItsParties(t *testing.T) {
	ctx := context.Background()
	writes := newAddressingWrites(t)
	database := writes.database
	facts.LetRowsDiffer(t, database.Pool)
	alice := model.Actor{Kind: "user", ID: "alice"}
	session := model.Actor{Kind: "session", ID: "ses_partyless"}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	root := directPost{id: uuid.NewString(), author: alice, createdAt: at, directSession: session.ID}
	reply := directPost{id: uuid.NewString(), author: session, createdAt: at.Add(time.Minute), directSession: session.ID, replyTo: &root.id}
	for _, post := range []directPost{root, reply} {
		writePartylessPost(t, database, post, graphstore.NoEvent)
		requireCommentScope(t, database, post.id, "the direct post before the pass", "")
	}

	pass, err := WriteOwedObjectNodes(ctx, database, 1)
	if err != nil || pass.Rows != 2 || pass.More {
		t.Fatalf("the object pass answered %+v and %v, want the two posts and none left", pass, err)
	}
	target := "session:" + session.ID
	requireCommentScope(t, database, root.id, "the direct post", "", "person:alice", target)
	requireCommentScope(t, database, reply.id, "the session's reply", "", "person:alice", target)
	for _, kind := range storeCensusOf(t, database).Projects {
		if kind.Kind == graphstore.KindComment && (kind.Rows != 2 || kind.Findings() != 0) {
			t.Errorf("after the pass the project census of the comments reads %+v, want both posts between their parties", kind)
		}
	}
	if again, err := WriteOwedObjectNodes(ctx, database, 1); err != nil || again.Rows != 0 {
		t.Errorf("the next pass answered %+v and %v, want nothing left to write", again, err)
	}
}
