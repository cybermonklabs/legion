package refs

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheReferenceReadsApplyThePartyRuleToADirectPost: the reference reads resolve a comment of no
// issue and no document by its owner row, not by the parties its node stores, which a base
// process writes with none: the person scope reads it, whether the person's browser or a token of
// theirs holds it, also a token that proves a session; and a session reads it only where it owns the
// post, wrote in its conversation, or is the owner's successor the listener confirmed, which the
// read's context carries (WithConfirmedSuccessorOf), so an open viewer is refused it. The rule
// holds for the route's own node (Node) and for each listed reference's far end (resolveNodes), and
// an issue's comment beside them stays open to every reader. Every reader's viewer sees every row, so
// the access rule of the reads (itemAccess) withholds nothing and this rule alone refuses. A loader that kept such a node by its
// stored visibility alone answers it to T and to the open viewer; one that knew the person scope on a
// browser alone refuses the person's tokens; one that read no confirmed successor refuses the
// successor, and one that took any confirmation answers the successor of another session.
//
// A direct post counts as no reference of what it names: the edges into the issue that the posts and
// the issue's comment each name (Edges, direction in) hold the comment's mention alone, for every
// reader. Inside the conversation its edges stand: its readers are listed the replies to a post and
// the answer to one, and the issue that the post itself names (direction out).
func TestTheReferenceReadsApplyThePartyRuleToADirectPost(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the comments' rows: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "PARTY")
	createReferenceIssue(t, tx, "PARTY-1", "PARTY")
	post, reply, answer, issueComment := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, row := range []struct {
		id, author                       string
		issue, session, replyTo, answers *string
	}{
		{id: issueComment, author: `{"kind":"user","id":"alice"}`, issue: new("PARTY-1")},
		{id: post, author: `{"kind":"user","id":"alice"}`, session: new("s-owner")},
		{id: reply, author: `{"kind":"session","id":"s-replier"}`, session: new("s-owner"), replyTo: &post},
		{id: answer, author: `{"kind":"session","id":"s-owner"}`, session: new("s-owner"), replyTo: &post, answers: &reply},
	} {
		if _, err := tx.Exec(ctx, `
			insert into comments (id, issue_key, direct_session_id, reply_to, answers, author, body)
			values ($1, $2, $3, $4, $5, $6::jsonb, 'A post the reference reads resolve.')`,
			row.id, row.issue, row.session, row.replyTo, row.answers, row.author); err != nil {
			t.Fatalf("write comment %s: %v", row.id, err)
		}
		if _, err := tx.Exec(ctx, `
			insert into refs (from_kind, from_id, to_kind, to_id)
			select source.kind, $1::text, 'issue', 'PARTY-1' from (values ('comment'), ('message')) source (kind)`, row.id); err != nil {
			t.Fatalf("name the issue from comment %s, and from the message with its id: %v", row.id, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the comments' rows: %v", err)
	}
	everyRow := &model.Viewer{Open: true}
	readers := map[string]struct {
		who model.Actor
		ctx context.Context
	}{
		"a person": {model.Actor{Kind: "user", ID: "alice", Viewer: everyRow}, ctx},
		"a person's token": {model.Actor{
			Kind: "session", Owner: new("alice"), Credential: &model.Credential{Scopes: []string{model.ScopePerson}}, Viewer: everyRow,
		}, ctx},
		"a person's token that proves a session outside": {model.Actor{
			Kind: "session", ID: "s-outside", Proven: true, Owner: new("alice"),
			Credential: &model.Credential{Scopes: []string{model.ScopePerson}, Session: "s-outside"}, Viewer: everyRow,
		}, ctx},
		"a token without the person scope":   {model.Actor{Kind: "session", Owner: new("alice"), Credential: &model.Credential{}, Viewer: everyRow}, ctx},
		"the owning session":                 {model.Actor{Kind: "session", ID: "s-owner", Proven: true, Viewer: everyRow}, ctx},
		"a session that replied":             {model.Actor{Kind: "session", ID: "s-replier", Proven: true, Viewer: everyRow}, ctx},
		"a session outside the conversation": {model.Actor{Kind: "session", ID: "s-outside", Proven: true, Viewer: everyRow}, ctx},
		"the owning session's confirmed successor": {
			model.Actor{Kind: "session", ID: "s-successor", Proven: true, Viewer: everyRow}, WithConfirmedSuccessorOf(ctx, "s-owner"),
		},
		"another session's confirmed successor": {
			model.Actor{Kind: "session", ID: "s-elsewhere", Proven: true, Viewer: everyRow}, WithConfirmedSuccessorOf(ctx, "s-other"),
		},
		"an open viewer": {model.Actor{Viewer: everyRow}, ctx},
	}
	conversation := []string{"a person", "a person's token", "a person's token that proves a session outside",
		"the owning session", "a session that replied", "the owning session's confirmed successor"}
	everyReader := slices.Collect(maps.Keys(readers))
	for _, row := range []struct {
		what   string
		id     string
		admits []string
	}{
		{"the direct post", post, conversation},
		{"the session's reply in it", reply, conversation},
		{"the issue's comment", issueComment, everyReader},
	} {
		for name, reader := range readers {
			admitted := slices.Contains(row.admits, name)
			_, found, err := Node(reader.ctx, database.Pool, reader.who, "comment", row.id, false)
			if err != nil {
				t.Fatalf("read the node of %s as %s: %v", row.what, name, err)
			}
			if found != admitted {
				t.Errorf("the route's own node: %s resolves for %s: %t, want %t", row.what, name, found, admitted)
			}
			ends, err := resolveNodes(reader.ctx, database.Pool, reader.who, false, noScopes, []edgeRow{{kind: "mentions", otherKind: "comment", otherID: row.id}})
			if err != nil {
				t.Fatalf("resolve %s as a far end for %s: %v", row.what, name, err)
			}
			if _, far := ends[[2]string{"comment", row.id}]; far != admitted {
				t.Errorf("a reference's far end: %s resolves for %s: %t, want %t", row.what, name, far, admitted)
			}
		}
	}
	for name, reader := range readers {
		requireEdges := func(what string, query Query, want ...string) {
			t.Helper()
			edges, err := Edges(reader.ctx, database.Pool, reader.who, query)
			if err != nil {
				t.Fatalf("read the edges %s as %s: %v", what, name, err)
			}
			listed := make([]string, len(edges))
			for index, edge := range edges {
				listed[index] = edge.Kind + " " + edge.Node.Kind + " " + edge.Node.ID
			}
			slices.Sort(listed)
			slices.Sort(want)
			if !slices.Equal(listed, want) {
				t.Errorf("the edges %s as %s are %v, want %v", what, name, listed, want)
			}
		}
		requireEdges("into the issue that each comment names", Query{Direction: "in", Kind: "issue", ID: "PARTY-1", Kinds: []string{"mentions"}},
			"mentions comment "+issueComment)
		intoPost, intoReply := Query{Direction: "in", Kind: "comment", ID: post}, Query{Direction: "in", Kind: "comment", ID: reply}
		if !slices.Contains(conversation, name) {
			requireEdges("into the direct post", intoPost)
			requireEdges("into the reply", intoReply)
			continue
		}
		requireEdges("into the direct post", intoPost, "replies_to comment "+reply, "replies_to comment "+answer)
		requireEdges("into the reply", intoReply, "answers comment "+answer)
		requireEdges("out of the direct post", Query{Direction: "out", Kind: "comment", ID: post, Kinds: []string{"mentions"}}, "mentions issue PARTY-1")
	}
}
