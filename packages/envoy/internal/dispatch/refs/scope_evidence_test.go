package refs

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func writeNodeVisibility(t *testing.T, tx pgx.Tx, kind, id, visibility string) {
	t.Helper()
	supertag := kind
	if kind == graphstore.KindArtifact {
		supertag = graphstore.SupertagDocument
	}
	node := graphstore.Node{
		Kind: kind, ID: id, Supertag: supertag, Visibility: visibility, State: graphstore.StateLive,
		MadeAt: time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC), MadeBy: privateAuthor, SourceEvent: graphstore.NoEvent,
	}
	write := func() error { return graphstore.Write(context.Background(), tx, []graphstore.Node{node}, nil) }
	if visibility == graphstore.VisibilityAuthor {
		write = func() error { return graphseedtest.SeedAuthorOnly(context.Background(), tx, node) }
	}
	if err := write(); err != nil {
		t.Fatalf("write the %s %s at visibility %s: %v", kind, id, visibility, err)
	}
}

func documentAddress(t *testing.T, tx pgx.Tx, id string) string {
	t.Helper()
	var address string
	if err := tx.QueryRow(context.Background(), `select ref_key from artifacts where id = $1`, id).Scan(&address); err != nil {
		t.Fatalf("read the address of document %s: %v", id, err)
	}
	return address
}

// The evidence of a source's scope (ScopeEvidence) moves with each thing that source's scope is
// read from, for a reader who may see it and for one who may not, and with nothing else. Each step
// below moves one such thing, with no event and no write of a comment: the visibility of the
// source itself, of a reply in the middle of its chain, of the thread's root, of the document it
// is anchored to (one of its own issue's, and one of another issue's), of the document of the ask
// it replies to, of its issue's spec, of the ask a comment quotes a block of, and of a message; and
// which document is the spec of an issue whose comment names no document of its own, from none to
// one and back. Each step names the scope each reader reads of each source it moves, before and
// after, so the evidence is held to answers that moved: one that a reader who may see the node
// still reads, and one another person and every reader no longer read, or read again. Every
// source the step names no scope of keeps its scope and its evidence. A step that gives a node
// back to its project moves the evidence again, to evidence it never held: the node is as it was,
// and a key computed before it was reserved must not be the key of an answer read meanwhile.
//
// Each step marks every comment whose own evidence moves, or the evidence of the item it quotes a
// block of, whose own scope the quote reads (the store's triggers,
// 20261221224053_comment_list_scope_marks): reserving the quoted ask marks the quoting comment,
// whose own evidence stays. The issue's comment list's watermark moves exactly at the steps that
// move such evidence of one of its comments, and the steps below that move none move it not at
// all. Six steps more move rows rather than visibility: the anchor of a thread's root, which
// every reply under it reads, the block of an ask, which its reply reads, and a block placed on
// the spec for an ask its author keeps that held none, whose reply on the ask's own issue then
// reads the same spec for another reader past the ask instead of in its place: the evidence moves
// and the scope stays.
//
// A reply whose parent belongs to another project, or whose ask does or is reserved for its
// author, reads its own remaining inputs for a reader denied that intermediary. Reserving the ask
// and giving it back moves the reply's evidence, and so does reserving what the reply then reads:
// its issue's spec, the root past its ask, the document of its thread. The same spec write leaves
// a reply through its own project unchanged.
//
// The evidence is read for every source in one statement, by kind, and once more beside the rows
// of each kind's own table under the alias the evidence's own read of that kind uses, and each
// read must answer each row's own evidence. A kind ScopeOf answers no document for has none.
func TestScopeEvidenceTracksEveryDependency(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
		t.Fatalf("fire the marking triggers at each statement: %v", err)
	}
	const (
		issue     = "ACME-1"
		bare      = "ACME-2"
		other     = "ACME-4"
		unrelated = "ACME-5"
		fallback  = "ACME-6"
		asking    = "ACME-7"
		answering = "ACME-8"
		missing   = "00000000-0000-4000-8000-0000000000ff"
	)
	createReferenceProject(t, tx, "ACME")
	createReferenceIssue(t, tx, issue, "ACME")
	insertResolverIssue(t, tx, bare, 2)
	insertResolverIssue(t, tx, other, 4)
	insertResolverIssue(t, tx, unrelated, 5)
	insertResolverIssue(t, tx, fallback, 6)
	insertResolverIssue(t, tx, asking, 7)
	insertResolverIssue(t, tx, answering, 8)
	createPrivateReferenceProject(t, tx, "PRIV")
	createReferenceIssue(t, tx, "PRIV-1", "PRIV")
	execFixture(t, tx, "the full readers of the public project", `
		insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full')
		on conflict (email) do update set member_kind = excluded.member_kind`)
	spec := insertScopeDocument(t, tx, issue, "spec", true)
	notes := insertScopeDocument(t, tx, issue, "notes", false)
	elsewhere := insertScopeDocument(t, tx, other, "elsewhere", false)
	draft := insertScopeDocument(t, tx, bare, "draft", false)
	unrelatedDocument := insertScopeDocument(t, tx, unrelated, "unrelated", false)
	fallbackSpec := insertScopeDocument(t, tx, fallback, "fallback-spec", true)
	privateDocument, _ := createReferenceArtifact(t, tx, "", "PRIV", "private")
	privateParent := insertScopeComment(t, tx, scopeComment{issueKey: "PRIV-1", anchor: privateDocument})
	fallbackReply := insertScopeComment(t, tx, scopeComment{issueKey: fallback, replyTo: privateParent})
	sameProjectParent := insertScopeComment(t, tx, scopeComment{issueKey: other})
	sameProjectReply := insertScopeComment(t, tx, scopeComment{issueKey: fallback, replyTo: sameProjectParent})
	fallbackRoot := insertScopeComment(t, tx, scopeComment{issueKey: fallback})
	privateAsk := insertScopeAsk(t, tx, "PRIV-1", "anchor", privateDocument)
	fallbackAskReply := insertScopeComment(t, tx, scopeComment{issueKey: fallback, askID: privateAsk, replyTo: fallbackRoot})
	askingSpec := insertScopeDocument(t, tx, asking, "asking-spec", true)
	askedDocument := insertScopeDocument(t, tx, asking, "asked", false)
	anchoredAsk := insertScopeAsk(t, tx, asking, "anchor", askedDocument)
	anchoredAskReply := insertScopeComment(t, tx, scopeComment{issueKey: asking, askID: anchoredAsk})
	threadDocument := insertScopeDocument(t, tx, asking, "thread", false)
	thread := insertScopeComment(t, tx, scopeComment{issueKey: asking, anchor: threadDocument})
	placedAsk := insertScopeBlockAsk(t, tx, asking, askedDocument, "q7")
	placedAskReply := insertScopeComment(t, tx, scopeComment{issueKey: asking, askID: placedAsk, replyTo: thread})
	ownedAsk := insertScopeAsk(t, tx, nil, "artifact_id", askedDocument)
	ownedAskReply := insertScopeComment(t, tx, scopeComment{issueKey: asking, askID: ownedAsk})
	answeringSpec := insertScopeDocument(t, tx, answering, "answering-spec", true)
	otherIssueAsk := insertScopeAsk(t, tx, answering, "", nil)
	otherIssueAskReply := insertScopeComment(t, tx, scopeComment{issueKey: asking, askID: otherIssueAsk})

	root := createReferenceComment(t, tx, issue)
	reply := replyToOf(t, tx, root)
	nested := replyToOf(t, tx, reply)
	anchored := insertScopeComment(t, tx, scopeComment{issueKey: issue, anchor: notes})
	crossAnchored := insertScopeComment(t, tx, scopeComment{issueKey: issue, anchor: elsewhere})
	blockAsk := insertScopeBlockAsk(t, tx, issue, notes, "q1")
	blockAskReply := askReplyOf(t, tx, blockAsk)
	issueAsk := insertScopeAsk(t, tx, issue, "", nil)
	reservedAsk := insertScopeAsk(t, tx, issue, "", nil)
	reservedAskReply := askReplyOf(t, tx, reservedAsk)
	quoting := insertScopeRow(t, tx, "comment quoting a block of the issue ask", `
		insert into comments (issue_key, author, body, replies_to_block)
		values ('ACME-1', '{"kind":"user","id":"alice"}', 'quote', 'ask/' || $1::text || '#q9')
		returning id::text
	`, issueAsk)
	message := insertScopeMessage(t, tx, issue)
	insertScopeMessage(t, tx, "")
	bareComment := insertScopeComment(t, tx, scopeComment{issueKey: bare})
	unrelatedComment := insertScopeComment(t, tx, scopeComment{issueKey: unrelated})

	specAddress := documentAddress(t, tx, spec)
	notesAddress := documentAddress(t, tx, notes)
	elsewhereAddress := documentAddress(t, tx, elsewhere)
	unrelatedAddress := documentAddress(t, tx, unrelatedDocument)
	fallbackSpecAddress := documentAddress(t, tx, fallbackSpec)
	askingSpecAddress := documentAddress(t, tx, askingSpec)
	threadAddress := documentAddress(t, tx, threadDocument)
	for _, node := range []struct{ kind, id string }{
		{"comment", root}, {"comment", reply}, {"ask", issueAsk}, {"message", message},
		{"artifact", specAddress}, {"artifact", notesAddress}, {"artifact", elsewhereAddress},
		{"comment", unrelatedComment}, {"artifact", unrelatedAddress},
		{"artifact", fallbackSpecAddress}, {"comment", fallbackRoot},
		{"ask", anchoredAsk}, {"artifact", askingSpecAddress},
		{"ask", placedAsk}, {"artifact", threadAddress}, {"ask", ownedAsk}, {"ask", otherIssueAsk},
	} {
		writeNodeVisibility(t, tx, node.kind, node.id, graphstore.VisibilityProject)
	}
	writeNodeVisibility(t, tx, "ask", reservedAsk, graphstore.VisibilityAuthor)

	sources := []struct {
		name string
		Target
	}{
		{"the thread's root", Target{"comment", root}},
		{"a reply to the root", Target{"comment", reply}},
		{"a reply to that reply", Target{"comment", nested}},
		{"a comment anchored to a document", Target{"comment", anchored}},
		{"a comment anchored to another issue's document", Target{"comment", crossAnchored}},
		{"a block ask", Target{"ask", blockAsk}},
		{"a reply to the block ask", Target{"comment", blockAskReply}},
		{"an issue ask", Target{"ask", issueAsk}},
		{"a comment quoting a block of the issue ask", Target{"comment", quoting}},
		{"a reply to an issue ask reserved for its author", Target{"comment", reservedAskReply}},
		{"an issue message", Target{"message", message}},
		{"a comment of an issue that holds no spec yet", Target{"comment", bareComment}},
		{"a document's version", Target{"artifact", notes}},
		{"a comment no row holds", Target{"comment", missing}},
		{"an ask no row holds", Target{"ask", missing}},
		{"a message no row holds", Target{"message", missing}},
		{"a reply through another project's comment", Target{"comment", fallbackReply}},
		{"a reply through its own project's comment", Target{"comment", sameProjectReply}},
		{"the root past another project's ask", Target{"comment", fallbackRoot}},
		{"a reply through another project's ask", Target{"comment", fallbackAskReply}},
		{"a reply to an ask anchored to a document", Target{"comment", anchoredAskReply}},
		{"a reply in a thread to an ask on a block", Target{"comment", placedAskReply}},
		{"a reply to an ask of a document", Target{"comment", ownedAskReply}},
		{"a reply to an ask of another issue", Target{"comment", otherIssueAskReply}},
	}
	names := map[Target]string{}
	kinds, ids := make([]string, len(sources)), make([]string, len(sources))
	for index, source := range sources {
		names[source.Target] = source.name
		kinds[index], ids[index] = source.Kind, source.ID
	}
	readers := []struct {
		name string
		who  model.Actor
	}{
		{"the author", privateAuthor},
		{"another person", privateReader},
		{"every reader", model.Actor{}},
	}
	scopes := func(author, others string) [3]string { return [3]string{author, others, others} }

	type state struct {
		evidence  map[Target]string
		scopes    map[Target][3]string
		listed    map[string]string
		marks     map[string]int64
		watermark int64
	}
	everySource := `with ` + store.ScopeCacheReadCTE + `
		select source.kind, source.id::text, ` + ScopeEvidenceByKind(`source.kind`, `source.id`) + `
		from unnest($1::text[], $2::uuid[]) as source(kind, id)`
	everyComment := `with ` + store.ScopeCacheReadCTE + ` select c.id::text, row(` + ScopeEvidence("comment", `c.id`) + `, ` + ScopeEvidenceByKind(replyBlockHolder(`c.replies_to_block`)) + `)::text,
		coalesce((select m.seq from comment_list_marks m where m.comment_id = c.id), 0)
		from comments c`
	readEvidence := func(t *testing.T, into map[Target]string) {
		t.Helper()
		rows, err := tx.Query(ctx, everySource, kinds, ids)
		if err != nil {
			t.Fatalf("read the evidence of every source: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var source Target
			var evidence *string
			if err := rows.Scan(&source.Kind, &source.ID, &evidence); err != nil {
				t.Fatalf("read the evidence of a source: %v", err)
			}
			if evidence == nil {
				t.Fatalf("%s has no evidence; every source of a kind ScopeOf answers has one", names[source])
			}
			into[source] = *evidence
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the evidence of every source: %v", err)
		}
	}
	read := func(t *testing.T) state {
		t.Helper()
		now := state{evidence: map[Target]string{}, scopes: map[Target][3]string{}, listed: map[string]string{}, marks: map[string]int64{}}
		readEvidence(t, now.evidence)
		if len(now.evidence) != len(sources) {
			t.Fatalf("the evidence of every source answered %d rows for %d sources", len(now.evidence), len(sources))
		}
		for _, source := range sources {
			var answered [3]string
			for index, reader := range readers {
				scope, err := ScopeOf(ctx, tx, recordedReader(t, tx, reader.who), source.Kind, source.ID)
				if err != nil {
					t.Fatalf("scope of %s as %s: %v", source.name, reader.name, err)
				}
				answered[index] = scope.Document
			}
			now.scopes[source.Target] = answered
		}
		rows, err := tx.Query(ctx, everyComment)
		if err != nil {
			t.Fatalf("read the evidence and the mark of every comment: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var id, listed string
			var mark int64
			if err := rows.Scan(&id, &listed, &mark); err != nil {
				t.Fatalf("read the evidence and the mark of a comment: %v", err)
			}
			now.listed[id], now.marks[id] = listed, mark
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the evidence and the mark of every comment: %v", err)
		}
		if err := tx.QueryRow(ctx, `select coalesce((select seq from comment_watermarks where issue_key = 'ACME-1'), 0)`).Scan(&now.watermark); err != nil {
			t.Fatalf("read the watermark of the issue's comments: %v", err)
		}
		return now
	}

	type change struct {
		source        Target
		before, after [3]string
	}
	type evidenceStep struct {
		name    string
		apply   func(t *testing.T)
		changes []change
		list    bool
		undoes  int
	}
	visibility := func(kind, id, to string) func(t *testing.T) {
		return func(t *testing.T) { writeNodeVisibility(t, tx, kind, id, to) }
	}
	each := func(writes ...func(t *testing.T)) func(t *testing.T) {
		return func(t *testing.T) {
			for _, write := range writes {
				write(t)
			}
		}
	}
	primary := func(document string, is bool) func(t *testing.T) {
		return func(t *testing.T) {
			if _, err := tx.Exec(ctx, `update artifacts set is_primary = $2 where id = $1`, document, is); err != nil {
				t.Fatalf("make document %s primary %t: %v", document, is, err)
			}
		}
	}
	hidden := func(document string, targets ...Target) []change {
		changes := make([]change, len(targets))
		for index, target := range targets {
			changes[index] = change{target, scopes(document, document), scopes(document, "")}
		}
		return changes
	}
	shown := func(document string, targets ...Target) []change {
		changes := make([]change, len(targets))
		for index, target := range targets {
			changes[index] = change{target, scopes(document, ""), scopes(document, document)}
		}
		return changes
	}
	moved := func(targets []Target, before, after [3]string) []change {
		changes := make([]change, len(targets))
		for index, target := range targets {
			changes[index] = change{target, before, after}
		}
		return changes
	}
	anchor := func(id, document string) func(t *testing.T) {
		return func(t *testing.T) {
			if _, err := tx.Exec(ctx, `update comments set anchor = case when $2 = '' then null else jsonb_build_object('artifact_id', $2::text) end
				where id = $1`, id, document); err != nil {
				t.Fatalf("anchor comment %s to %q: %v", id, document, err)
			}
		}
	}
	blockOn := func(id, document string) func(t *testing.T) {
		return func(t *testing.T) {
			if _, err := tx.Exec(ctx, `update asks set block_artifact_id = $2 where id = $1`, id, document); err != nil {
				t.Fatalf("move the block of ask %s to %s: %v", id, document, err)
			}
		}
	}
	placeBlock := func(id, document string) func(t *testing.T) {
		return func(t *testing.T) {
			if _, err := tx.Exec(ctx, `update asks set block_artifact_id = nullif($2, '')::uuid, block_id = case when $2 <> '' then 'q8' end
				where id = $1`, id, document); err != nil {
				t.Fatalf("place the block of ask %s on %q: %v", id, document, err)
			}
		}
	}
	threadSpec := []Target{{"comment", root}, {"comment", reply}, {"comment", nested}}
	readsSpec := append(append([]Target{}, threadSpec...),
		Target{"ask", issueAsk}, Target{"message", message}, Target{"comment", quoting}, Target{"comment", reservedAskReply})
	readsNotes := []Target{{"comment", anchored}, {"ask", blockAsk}, {"comment", blockAskReply}}
	middle := []Target{{"comment", reply}, {"comment", nested}}
	steps := []evidenceStep{
		{"reserve a reply in the middle of a chain", visibility("comment", reply, graphstore.VisibilityAuthor),
			hidden(spec, middle...), true, -1},
		{"give that reply back to its project", visibility("comment", reply, graphstore.VisibilityProject),
			shown(spec, middle...), true, 0},
		{"reserve the thread's root", visibility("comment", root, graphstore.VisibilityAuthor),
			hidden(spec, threadSpec...), true, -1},
		{"give the root back to its project", visibility("comment", root, graphstore.VisibilityProject),
			shown(spec, threadSpec...), true, 2},
		{"reserve the document a comment, an ask and an ask's reply name", visibility("artifact", notesAddress, graphstore.VisibilityAuthor),
			hidden(notes, readsNotes...), true, -1},
		{"give that document back to its project", visibility("artifact", notesAddress, graphstore.VisibilityProject),
			shown(notes, readsNotes...), true, 4},
		{"reserve another issue's document a comment is anchored to", visibility("artifact", elsewhereAddress, graphstore.VisibilityAuthor),
			hidden(elsewhere, Target{"comment", crossAnchored}), true, -1},
		{"give that document back to its project", visibility("artifact", elsewhereAddress, graphstore.VisibilityProject),
			shown(elsewhere, Target{"comment", crossAnchored}), true, 6},
		{"reserve the issue's spec", visibility("artifact", specAddress, graphstore.VisibilityAuthor),
			hidden(spec, readsSpec...), true, -1},
		{"give the spec back to its project", visibility("artifact", specAddress, graphstore.VisibilityProject),
			shown(spec, readsSpec...), true, 8},
		{"reserve the ask a comment quotes a block of", visibility("ask", issueAsk, graphstore.VisibilityAuthor),
			hidden(spec, Target{"ask", issueAsk}), true, -1},
		{"give the ask back to its project", visibility("ask", issueAsk, graphstore.VisibilityProject),
			shown(spec, Target{"ask", issueAsk}), true, 10},
		{"reserve the message", visibility("message", message, graphstore.VisibilityAuthor),
			hidden(spec, Target{"message", message}), false, -1},
		{"give the message back to its project", visibility("message", message, graphstore.VisibilityProject),
			shown(spec, Target{"message", message}), false, 12},
		{"make a document the spec of the issue that held none", primary(draft, true),
			[]change{{Target{"comment", bareComment}, scopes("", ""), scopes(draft, draft)}}, false, -1},
		{"take that spec away again", primary(draft, false),
			[]change{{Target{"comment", bareComment}, scopes(draft, draft), scopes("", "")}}, false, -1},
		{"reserve a comment and a document no source reads", func(t *testing.T) {
			writeNodeVisibility(t, tx, "comment", unrelatedComment, graphstore.VisibilityAuthor)
			writeNodeVisibility(t, tx, "artifact", unrelatedAddress, graphstore.VisibilityAuthor)
		}, nil, false, -1},
		{"anchor the thread's root to a document", anchor(root, notes),
			moved(threadSpec, scopes(spec, spec), scopes(notes, notes)), true, -1},
		{"take that anchor away again", anchor(root, ""),
			moved(threadSpec, scopes(notes, notes), scopes(spec, spec)), true, -1},
		{"move the block ask's block to another issue's document", blockOn(blockAsk, elsewhere),
			moved([]Target{{"ask", blockAsk}, {"comment", blockAskReply}}, scopes(notes, notes), scopes(elsewhere, elsewhere)), true, -1},
		{"move it back", blockOn(blockAsk, notes),
			moved([]Target{{"ask", blockAsk}, {"comment", blockAskReply}}, scopes(elsewhere, elsewhere), scopes(notes, notes)), true, -1},
		{"place the reserved issue ask's block on its issue's spec", placeBlock(reservedAsk, spec),
			[]change{{Target{"comment", reservedAskReply}, scopes(spec, spec), scopes(spec, spec)}}, true, -1},
		{"take that block away again", placeBlock(reservedAsk, ""),
			[]change{{Target{"comment", reservedAskReply}, scopes(spec, spec), scopes(spec, spec)}}, true, -1},
		{"reserve the spec behind a project-denied intermediary", visibility("artifact", fallbackSpecAddress, graphstore.VisibilityAuthor),
			[]change{
				{Target{"comment", fallbackReply}, scopes(privateDocument, fallbackSpec), scopes(privateDocument, "")},
				{Target{"comment", fallbackRoot}, scopes(fallbackSpec, fallbackSpec), scopes(fallbackSpec, "")},
				{Target{"comment", fallbackAskReply}, scopes(privateDocument, fallbackSpec), scopes(privateDocument, "")},
			}, false, -1},
		{"give that spec back to its project", visibility("artifact", fallbackSpecAddress, graphstore.VisibilityProject),
			[]change{
				{Target{"comment", fallbackReply}, scopes(privateDocument, ""), scopes(privateDocument, fallbackSpec)},
				{Target{"comment", fallbackRoot}, scopes(fallbackSpec, ""), scopes(fallbackSpec, fallbackSpec)},
				{Target{"comment", fallbackAskReply}, scopes(privateDocument, ""), scopes(privateDocument, fallbackSpec)},
			}, false, 23},
		{"reserve the root past a project-denied ask", visibility("comment", fallbackRoot, graphstore.VisibilityAuthor),
			[]change{
				{Target{"comment", fallbackRoot}, scopes(fallbackSpec, fallbackSpec), scopes(fallbackSpec, "")},
				{Target{"comment", fallbackAskReply}, scopes(privateDocument, fallbackSpec), scopes(privateDocument, "")},
			}, false, -1},
		{"give that root back to its project", visibility("comment", fallbackRoot, graphstore.VisibilityProject),
			[]change{
				{Target{"comment", fallbackRoot}, scopes(fallbackSpec, ""), scopes(fallbackSpec, fallbackSpec)},
				{Target{"comment", fallbackAskReply}, scopes(privateDocument, ""), scopes(privateDocument, fallbackSpec)},
			}, false, 25},
		{"reserve the asks comments reply to", each(
			visibility("ask", anchoredAsk, graphstore.VisibilityAuthor), visibility("ask", placedAsk, graphstore.VisibilityAuthor),
			visibility("ask", ownedAsk, graphstore.VisibilityAuthor), visibility("ask", otherIssueAsk, graphstore.VisibilityAuthor)),
			[]change{
				{Target{"comment", anchoredAskReply}, scopes(askedDocument, askedDocument), scopes(askedDocument, askingSpec)},
				{Target{"comment", placedAskReply}, scopes(askedDocument, askedDocument), scopes(askedDocument, threadDocument)},
				{Target{"comment", ownedAskReply}, scopes(askedDocument, askedDocument), scopes(askedDocument, askingSpec)},
				{Target{"comment", otherIssueAskReply}, scopes(answeringSpec, answeringSpec), scopes(answeringSpec, askingSpec)},
			}, false, -1},
		{"reserve the spec and the thread's document past those reserved asks", each(
			visibility("artifact", askingSpecAddress, graphstore.VisibilityAuthor), visibility("artifact", threadAddress, graphstore.VisibilityAuthor)),
			[]change{
				{Target{"comment", anchoredAskReply}, scopes(askedDocument, askingSpec), scopes(askedDocument, "")},
				{Target{"comment", placedAskReply}, scopes(askedDocument, threadDocument), scopes(askedDocument, "")},
				{Target{"comment", ownedAskReply}, scopes(askedDocument, askingSpec), scopes(askedDocument, "")},
				{Target{"comment", otherIssueAskReply}, scopes(answeringSpec, askingSpec), scopes(answeringSpec, "")},
			}, false, -1},
		{"give that spec and that document back to their project", each(
			visibility("artifact", askingSpecAddress, graphstore.VisibilityProject), visibility("artifact", threadAddress, graphstore.VisibilityProject)),
			[]change{
				{Target{"comment", anchoredAskReply}, scopes(askedDocument, ""), scopes(askedDocument, askingSpec)},
				{Target{"comment", placedAskReply}, scopes(askedDocument, ""), scopes(askedDocument, threadDocument)},
				{Target{"comment", ownedAskReply}, scopes(askedDocument, ""), scopes(askedDocument, askingSpec)},
				{Target{"comment", otherIssueAskReply}, scopes(answeringSpec, ""), scopes(answeringSpec, askingSpec)},
			}, false, 28},
		{"give those asks back to their project", each(
			visibility("ask", anchoredAsk, graphstore.VisibilityProject), visibility("ask", placedAsk, graphstore.VisibilityProject),
			visibility("ask", ownedAsk, graphstore.VisibilityProject), visibility("ask", otherIssueAsk, graphstore.VisibilityProject)),
			[]change{
				{Target{"comment", anchoredAskReply}, scopes(askedDocument, askingSpec), scopes(askedDocument, askedDocument)},
				{Target{"comment", placedAskReply}, scopes(askedDocument, threadDocument), scopes(askedDocument, askedDocument)},
				{Target{"comment", ownedAskReply}, scopes(askedDocument, askingSpec), scopes(askedDocument, askedDocument)},
				{Target{"comment", otherIssueAskReply}, scopes(answeringSpec, askingSpec), scopes(answeringSpec, answeringSpec)},
			}, false, 27},
	}

	history := make([]state, 0, len(steps)+1)
	history = append(history, read(t))
	for index, step := range steps {
		before := history[index]
		step.apply(t)
		after := read(t)
		history = append(history, after)
		changed := map[Target]bool{}
		for _, c := range step.changes {
			changed[c.source] = true
			if got := before.scopes[c.source]; got != c.before {
				t.Errorf("%s: before it, %s reads %q; want %q, or the step decides nothing", step.name, names[c.source], got, c.before)
			}
			if got := after.scopes[c.source]; got != c.after {
				t.Errorf("%s: after it, %s reads %q; want %q", step.name, names[c.source], got, c.after)
			}
			if before.evidence[c.source] == after.evidence[c.source] {
				t.Errorf("%s: the evidence of %s did not move, and its scope moved from %q to %q", step.name, names[c.source], c.before, c.after)
			}
		}
		for _, source := range sources {
			if changed[source.Target] {
				continue
			}
			if before.scopes[source.Target] != after.scopes[source.Target] {
				t.Errorf("%s: %s moved from %q to %q, which the step does not name", step.name, source.name,
					before.scopes[source.Target], after.scopes[source.Target])
			}
			if before.evidence[source.Target] != after.evidence[source.Target] {
				t.Errorf("%s: the evidence of %s moved, and nothing its scope is read from did", step.name, source.name)
			}
		}
		for id, listed := range after.listed {
			if listed != before.listed[id] && after.marks[id] <= before.marks[id] {
				t.Errorf("%s: the evidence of comment %s moved, and its mark holds %d as before the step", step.name, id, after.marks[id])
			}
		}
		if moved := after.watermark != before.watermark; moved != step.list {
			t.Errorf("%s: the watermark of the issue's comment list moved %t; want %t", step.name, moved, step.list)
		}
		if step.undoes < 0 {
			continue
		}
		earlier := history[step.undoes]
		for _, c := range step.changes {
			if after.scopes[c.source] != earlier.scopes[c.source] {
				t.Errorf("%s: %s reads %q; want %q, what it read before %q", step.name, names[c.source],
					after.scopes[c.source], earlier.scopes[c.source], steps[step.undoes].name)
			}
			if after.evidence[c.source] == earlier.evidence[c.source] {
				t.Errorf("%s: the evidence of %s is back to what it was before %q, so a key computed then names an answer read since",
					step.name, names[c.source], steps[step.undoes].name)
			}
		}
	}
	final := history[len(history)-1]

	for _, none := range []struct {
		name, statement string
		args            []any
	}{
		{"ScopeEvidence of an issue", store.ScopeCacheWith(`select ` + ScopeEvidence("issue", `$1::uuid`)), []any{root}},
		{"ScopeEvidenceByKind of an issue", store.ScopeCacheWith(`select ` + ScopeEvidenceByKind(`$1::text`, `$2::uuid`)), []any{"issue", root}},
	} {
		var evidence *string
		if err := tx.QueryRow(ctx, none.statement, none.args...).Scan(&evidence); err != nil {
			t.Fatalf("read %s: %v", none.name, err)
		}
		if evidence != nil {
			t.Errorf("%s = %q; want null", none.name, *evidence)
		}
	}

	for _, table := range []struct{ kind, from, alias string }{
		{"comment", "comments", "c"},
		{"ask", "asks", "k"},
		{"message", "messages", "m"},
		{"artifact", "artifacts", "s"},
	} {
		listed := map[string]string{}
		func() {
			rows, err := tx.Query(ctx, store.ScopeCacheWith(`select `+table.alias+`.id::text, `+ScopeEvidence(table.kind, table.alias+`.id`)+`
				from `+table.from+` `+table.alias))
			if err != nil {
				t.Fatalf("read the evidence of every %s: %v", table.kind, err)
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				var evidence *string
				if err := rows.Scan(&id, &evidence); err != nil {
					t.Fatalf("read the evidence of a %s: %v", table.kind, err)
				}
				if evidence == nil {
					t.Fatalf("the %s %s has no evidence", table.kind, id)
				}
				listed[id] = *evidence
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("read the evidence of every %s: %v", table.kind, err)
			}
		}()
		if len(listed) < 2 {
			t.Fatalf("the fixture holds %d %s rows; the read must answer two rows at least to show each is its own", len(listed), table.kind)
		}
		for id, evidence := range listed {
			var alone string
			if err := tx.QueryRow(ctx, store.ScopeCacheWith(`select `+ScopeEvidence(table.kind, `$1::uuid`)), id).Scan(&alone); err != nil {
				t.Fatalf("read the evidence of the %s %s alone: %v", table.kind, id, err)
			}
			if evidence != alone {
				t.Errorf("the %s %s read beside the rows of %s %s has evidence %q; read alone, %q", table.kind, id, table.from, table.alias, evidence, alone)
			}
			if every, found := final.evidence[Target{table.kind, id}]; found && every != evidence {
				t.Errorf("the %s %s read by kind has evidence %q; read beside the rows of %s, %q", table.kind, id, every, table.from, evidence)
			}
		}
	}
}
