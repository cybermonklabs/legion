package refs

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var (
	privateAuthor = model.Actor{Kind: "user", ID: "alice"}
	privateReader = model.Actor{Kind: "user", ID: "bob"}
)

func reserveForAuthor(t *testing.T, tx pgx.Tx, kind, id string) {
	t.Helper()
	if err := graphseedtest.SeedAuthorOnly(context.Background(), tx, graphstore.Node{
		Kind: kind, ID: id, Supertag: kind, State: graphstore.StateLive,
		MadeAt: time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC), MadeBy: privateAuthor, SourceEvent: graphstore.NoEvent,
	}); err != nil {
		t.Fatalf("write the private %s %s: %v", kind, id, err)
	}
}

func closureOf(t *testing.T, tx pgx.Tx, who model.Actor) []Member {
	t.Helper()
	references, err := Closure(context.Background(), tx, recordedReader(t, tx, who), "CORE-1", text.Origins{})
	if err != nil {
		t.Fatalf("read the closure as %s: %v", who.ID, err)
	}
	return references.Members
}

func TestTheClosureAnswersANodeReservedForItsAuthorToThatAuthorAlone(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	_, publicDocument := createReferenceArtifact(t, tx, "", "CORE", "public-md")
	_, privateDocument := createReferenceArtifact(t, tx, "", "CORE", "private-md")
	publicComment := createReferenceComment(t, tx, "CORE-1")
	privateComment := createReferenceComment(t, tx, "CORE-1")
	insertReference(t, tx, "comment", privateComment, "artifact", publicDocument)
	insertReference(t, tx, "comment", publicComment, "artifact", privateDocument)
	reserveForAuthor(t, tx, "comment", privateComment)
	reserveForAuthor(t, tx, "artifact", privateDocument)

	if got := closureOf(t, tx, privateReader); len(got) != 0 {
		t.Errorf("another person's closure = %#v; want no member, since one link is the private comment's and the other reaches the private document", got)
	}
	want := []Member{
		documentMember(t, tx, privateDocument, model.ReferenceVia{Kind: "comment", ID: publicComment}),
		documentMember(t, tx, publicDocument, model.ReferenceVia{Kind: "comment", ID: privateComment}),
	}
	sort.Slice(want, func(left, right int) bool { return want[left].RefKey < want[right].RefKey })
	if got := closureOf(t, tx, privateAuthor); !reflect.DeepEqual(got, want) {
		t.Errorf("the author's closure = %#v; want %#v", got, want)
	}
}

func referencesOf(t *testing.T, tx pgx.Tx, who model.Actor) References {
	t.Helper()
	references, err := Closure(context.Background(), tx, recordedReader(t, tx, who), "CORE-1", text.Origins{})
	if err != nil {
		t.Fatalf("read the references as %s: %v", who.ID, err)
	}
	return references
}

func TestTheClosureAnswersADocumentReservedForItsAuthorTwoHopsAwayToThatAuthorAlone(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	publicDocument, publicDocumentKey := createReferenceArtifact(t, tx, "", "CORE", "public-md")
	privateDocument, privateDocumentKey := createReferenceArtifact(t, tx, "", "CORE", "private-md")
	comment := createReferenceComment(t, tx, "CORE-1")
	insertReference(t, tx, "comment", comment, "artifact", publicDocumentKey)
	insertReference(t, tx, "artifact", publicDocument, "artifact", privateDocumentKey)
	insertReference(t, tx, "artifact", privateDocument, "comment", comment)
	reserveForAuthor(t, tx, "artifact", privateDocumentKey)

	firstHop := documentMember(t, tx, publicDocumentKey, model.ReferenceVia{Kind: "comment", ID: comment})
	linkedFrom := func(references References) []string {
		rows := []string{}
		for _, row := range references.LinkedFrom {
			rows = append(rows, row.Node.Kind+" "+row.Node.ID+" via "+row.Via.Kind+" "+row.Via.ID)
		}
		return rows
	}
	other := referencesOf(t, tx, privateReader)
	if got, want := other.Members, []Member{firstHop}; !reflect.DeepEqual(got, want) {
		t.Errorf("another person's closure = %#v; want %#v, without the private document %s", got, want, privateDocumentKey)
	}
	if got := linkedFrom(other); len(got) != 0 {
		t.Errorf("another person's linked_from = %v; want nothing of the private document %s", got, privateDocumentKey)
	}
	author := referencesOf(t, tx, privateAuthor)
	if got, want := author.Members, []Member{firstHop}; !reflect.DeepEqual(got, want) {
		t.Errorf("the author's closure = %#v; want %#v: the private document is two hops away", got, want)
	}
	if got, want := linkedFrom(author), []string{"artifact " + privateDocument + " via comment " + comment}; !slices.Equal(got, want) {
		t.Errorf("the author's linked_from = %v; want %v", got, want)
	}
}

func linkedFromOf(t *testing.T, tx pgx.Tx, who model.Actor) []string {
	t.Helper()
	references := referencesOf(t, tx, who)
	rows := make([]string, 0, len(references.LinkedFrom))
	for _, row := range references.LinkedFrom {
		rows = append(rows, relatedSummary(row.Node.Kind, row.Node.ID, row.Name, row.Kinds, row.Via))
	}
	slices.Sort(rows)
	return rows
}

func TestTheReferencesReadAnswersALinkFromADocumentReservedForItsAuthorToThatAuthorAlone(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	publicDocument, _ := createReferenceArtifact(t, tx, "", "CORE", "public-md")
	privateDocument, privateDocumentKey := createReferenceArtifact(t, tx, "", "CORE", "private-md")
	insertReference(t, tx, "artifact", publicDocument, "issue", "CORE-1")
	insertReference(t, tx, "artifact", privateDocument, "issue", "CORE-1")
	reserveForAuthor(t, tx, "artifact", privateDocumentKey)

	via := model.ReferenceVia{Kind: "issue", ID: "CORE-1"}
	public := relatedSummary("artifact", publicDocument, "public-md", []string{"mentions"}, via)
	if got, want := linkedFromOf(t, tx, privateReader), []string{public}; !slices.Equal(got, want) {
		t.Errorf("another person's linked_from = %q; want %q, without the private document %s",
			got, want, privateDocumentKey)
	}
	want := []string{public, relatedSummary("artifact", privateDocument, "private-md", []string{"mentions"}, via)}
	slices.Sort(want)
	if got := linkedFromOf(t, tx, privateAuthor); !slices.Equal(got, want) {
		t.Errorf("the author's linked_from = %q; want %q", got, want)
	}
}

func TestTheReferencesReadAnswersALinkIntoAnIssueReservedForItsAuthorToThatAuthorAlone(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	publicDocument, _ := createReferenceArtifact(t, tx, "", "CORE", "public-md")
	insertReference(t, tx, "artifact", publicDocument, "issue", "CORE-1")
	reserveForAuthor(t, tx, "issue", "CORE-1")

	if got := linkedFromOf(t, tx, privateReader); len(got) != 0 {
		t.Errorf("another person's linked_from = %q; want nothing, since the issue CORE-1 they link into is reserved for its author", got)
	}
	want := []string{relatedSummary("artifact", publicDocument, "public-md", []string{"mentions"}, model.ReferenceVia{Kind: "issue", ID: "CORE-1"})}
	if got := linkedFromOf(t, tx, privateAuthor); !slices.Equal(got, want) {
		t.Errorf("the author's linked_from = %q; want %q", got, want)
	}
}

func TestOutgoingAnswersANodeReservedForItsAuthorToThatAuthorAlone(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	source, _ := createReferenceArtifact(t, tx, "", "CORE", "source-md")
	privateSource, privateSourceKey := createReferenceArtifact(t, tx, "", "CORE", "secret-md")
	_, publicTarget := createReferenceArtifact(t, tx, "", "CORE", "public-md")
	_, privateTarget := createReferenceArtifact(t, tx, "", "CORE", "private-md")
	insertReference(t, tx, "artifact", source, "artifact", publicTarget)
	insertReference(t, tx, "artifact", source, "artifact", privateTarget)
	insertReference(t, tx, "artifact", privateSource, "artifact", publicTarget)
	reserveForAuthor(t, tx, "artifact", privateTarget)
	reserveForAuthor(t, tx, "artifact", privateSourceKey)

	targets := func(read func(context.Context, store.Queryer, model.Actor, string) ([]model.OutgoingReference, error), who model.Actor, document string) []string {
		t.Helper()
		outgoing, err := read(ctx, tx, who, document)
		if err != nil {
			t.Fatalf("read the mentions of %s as %s: %v", document, who.ID, err)
		}
		names := []string{}
		for _, reference := range outgoing {
			names = append(names, reference.ToID)
		}
		return names
	}
	both := []string{privateTarget, publicTarget}
	slices.Sort(both)
	for _, reader := range []struct {
		name string
		fn   func(context.Context, store.Queryer, model.Actor, string) ([]model.OutgoingReference, error)
	}{
		{"Outgoing", Outgoing},
		{"OutgoingRows", OutgoingRows},
	} {
		for _, read := range []struct {
			who      model.Actor
			document string
			want     []string
		}{
			{privateReader, source, []string{publicTarget}},
			{privateReader, privateSource, []string{}},
			{privateAuthor, source, both},
			{privateAuthor, privateSource, []string{publicTarget}},
		} {
			if got := targets(reader.fn, read.who, read.document); !reflect.DeepEqual(got, read.want) {
				t.Errorf("%s of %s read as %s = %v; want %v", reader.name, read.document, read.who.ID, got, read.want)
			}
		}
	}
}

func TestResolvePrefixAnswersANodeReservedForItsAuthorToThatAuthorAlone(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	const (
		shared         = "5a5a5a5a"
		publicID       = shared + "-1111-4000-8000-000000000001"
		privateID      = shared + "-2222-4000-8000-000000000002"
		privateOnly    = shared + "-2222"
		privateBody    = "The private body."
		privateBlock   = "bbbb2222aa"
		privateExcerpt = "A private excerpt."
	)
	insertPrefixComment(t, tx, publicID, "CORE-1", "The public body.")
	insertPrefixComment(t, tx, privateID, "CORE-1", privateBody)
	document, documentKey := createReferenceArtifact(t, tx, "", "CORE", "blocks-md")
	insertPrefixBlock(t, tx, document, documentKey, privateBlock, privateExcerpt, 1)
	reserveForAuthor(t, tx, "comment", privateID)
	reserveForAuthor(t, tx, "block", documentKey+"#"+privateBlock)

	resolve := func(who model.Actor, kind string, scope Scope, prefix string) (Candidate, error) {
		return ResolvePrefix(ctx, tx, who, kind, scope, prefix, Viewer{Human: true, Projects: everyProject})
	}
	if got, err := resolve(privateReader, "comment", Scope{}, shared); err != nil || got.ID != publicID {
		t.Errorf("another person's comment prefix %q = %#v, %v; want the public comment alone", shared, got, err)
	}
	if got, err := resolve(privateReader, "comment", Scope{}, privateOnly); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("another person's comment prefix %q = %#v, %v; want no match", privateOnly, got, err)
	}
	if got, err := resolve(privateReader, "block", Scope{Document: documentKey}, privateBlock[:8]); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("another person's block prefix %q = %#v, %v; want no match", privateBlock[:8], got, err)
	}

	var ambiguous *ErrPrefixAmbiguous
	if _, err := resolve(privateAuthor, "comment", Scope{}, shared); !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 {
		t.Errorf("the author's comment prefix %q = %v; want both comments listed", shared, err)
	}
	if got, err := resolve(privateAuthor, "comment", Scope{}, privateOnly); err != nil || got.ID != privateID || got.FirstLine != privateBody {
		t.Errorf("the author's comment prefix %q = %#v, %v; want the private comment with its first line", privateOnly, got, err)
	}
	if got, err := resolve(privateAuthor, "block", Scope{Document: documentKey}, privateBlock[:8]); err != nil || got.ID != privateBlock || got.FirstLine != privateExcerpt {
		t.Errorf("the author's block prefix %q = %#v, %v; want the private block with its excerpt", privateBlock[:8], got, err)
	}
}

func TestResolvePrefixesAnswersANodeReservedForItsAuthorToThatAuthorAlone(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	const (
		shared       = "6b6b6b6b"
		publicID     = shared + "-1111-4000-8000-000000000001"
		privateID    = shared + "-2222-4000-8000-000000000002"
		privateOnly  = shared + "-2222"
		privateBody  = "The private body."
		privateBlock = "cccc2222aa"
		privateText  = "A private passage."
	)
	insertPrefixComment(t, tx, publicID, "CORE-1", "The public body.")
	insertPrefixComment(t, tx, privateID, "CORE-1", privateBody)
	document, documentKey := createReferenceArtifact(t, tx, "", "CORE", "batch-md")
	insertPrefixBlock(t, tx, document, documentKey, privateBlock, privateText, 1)
	recorded := privateText
	insertPrefixBlockText(t, tx, document, privateBlock, 1, &recorded)
	reserveForAuthor(t, tx, "comment", privateID)
	reserveForAuthor(t, tx, "block", documentKey+"#"+privateBlock)

	ids := []ShortID{
		{Kind: "comment", Prefix: shared},
		{Kind: "comment", Prefix: privateOnly},
		{Kind: "block", Scope: Scope{Document: documentKey}, Prefix: privateBlock[:8]},
		{Kind: "block", Scope: Scope{Document: documentKey, Version: 1}, Prefix: privateBlock[:8]},
	}
	for _, read := range []struct {
		who       model.Actor
		named     map[int]string
		ambiguous []int
	}{
		{privateReader, map[int]string{0: publicID}, nil},
		{privateAuthor, map[int]string{1: privateID, 2: privateBlock, 3: privateBlock}, []int{0}},
	} {
		who := read.who
		whole, ambiguous, err := ResolvePrefixes(ctx, tx, &who, Viewer{Projects: everyProject}, ids)
		if err != nil {
			t.Fatalf("ResolvePrefixes as %s: %v", who.ID, err)
		}
		for index, id := range ids {
			got, found := whole[id]
			if want, named := read.named[index]; named != found || got.ID != want {
				t.Errorf("ResolvePrefixes as %s names %#v for the %s prefix %q in %+v; want %q", who.ID, got, id.Kind, id.Prefix, id.Scope, want)
			}
			if want := slices.Contains(read.ambiguous, index); ambiguous[id] != want {
				t.Errorf("ResolvePrefixes as %s marks the %s prefix %q in %+v ambiguous %t; want %t", who.ID, id.Kind, id.Prefix, id.Scope, ambiguous[id], want)
			}
			single, err := ResolvePrefix(ctx, tx, who, id.Kind, id.Scope, id.Prefix, Viewer{Human: true, Projects: everyProject})
			var many *ErrPrefixAmbiguous
			switch {
			case err == nil:
				if !found || !reflect.DeepEqual(got, single) {
					t.Errorf("as %s, ResolvePrefix names %#v for the %s prefix %q in %+v and ResolvePrefixes %#v", who.ID, single, id.Kind, id.Prefix, id.Scope, got)
				}
			case errors.As(err, &many):
				if !ambiguous[id] {
					t.Errorf("as %s, ResolvePrefix refuses the %s prefix %q in %+v as ambiguous and ResolvePrefixes does not mark it", who.ID, id.Kind, id.Prefix, id.Scope)
				}
			case errors.Is(err, pgx.ErrNoRows):
				if found || ambiguous[id] {
					t.Errorf("as %s, ResolvePrefix names nothing for the %s prefix %q in %+v and ResolvePrefixes %#v, ambiguous %t", who.ID, id.Kind, id.Prefix, id.Scope, got, ambiguous[id])
				}
			default:
				t.Fatalf("ResolvePrefix as %s of the %s prefix %q in %+v: %v", who.ID, id.Kind, id.Prefix, id.Scope, err)
			}
		}
	}
}

func TestScopeOfAnswersANodeReservedForItsAuthorToThatAuthorAlone(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	spec, specKey := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	publicComment := createReferenceComment(t, tx, "CORE-1")
	privateComment := createReferenceComment(t, tx, "CORE-1")
	reserveForAuthor(t, tx, "comment", privateComment)

	scope := func(who model.Actor, comment string) string {
		t.Helper()
		scope, err := ScopeOf(ctx, tx, who, "comment", comment)
		if err != nil {
			t.Fatalf("read the scope of %s as %s: %v", comment, who.ID, err)
		}
		return scope.Document
	}
	if got := scope(privateReader, publicComment); got != spec {
		t.Fatalf("another person's scope of the public comment = %q; want the spec %s, or the fixture decides nothing", got, spec)
	}
	if got := scope(privateReader, privateComment); got != "" {
		t.Errorf("another person's scope of the private comment = %q; want none", got)
	}
	if got := scope(privateAuthor, privateComment); got != spec {
		t.Errorf("the author's scope of the private comment = %q; want the spec %s", got, spec)
	}
	reserveForAuthor(t, tx, "artifact", specKey)
	if got := scope(privateReader, publicComment); got != "" {
		t.Errorf("another person's scope of a comment on the private spec = %q; want none", got)
	}
	if got := scope(privateAuthor, publicComment); got != spec {
		t.Errorf("the author's scope of a comment on the private spec = %q; want the spec %s", got, spec)
	}
}

func TestQuestionMapAnswersANodeReservedForItsAuthorToThatAuthorAlone(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	spec, specKey := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	insertScopeBlockAsk(t, tx, "CORE-1", spec, "q1")
	privateAsk := insertScopeBlockAsk(t, tx, "CORE-1", spec, "q2")
	insertScopeVersion(t, tx, spec, 1, ":::ask{#q1}\nWhich?\n:::\n\n:::ask{#q2}\nWhich?\n:::\n")
	reserveForAuthor(t, tx, "ask", privateAsk)

	questions := func(who model.Actor) []string {
		t.Helper()
		return slices.Sorted(maps.Keys(readQuestionMap(t, ctx, tx, who, spec)))
	}
	if got := questions(privateReader); !reflect.DeepEqual(got, []string{"q1"}) {
		t.Errorf("another person's question map = %v; want q1 alone", got)
	}
	if got := questions(privateAuthor); !reflect.DeepEqual(got, []string{"q1", "q2"}) {
		t.Errorf("the author's question map = %v; want q1 and q2", got)
	}
	reserveForAuthor(t, tx, "artifact", specKey)
	if got := questions(privateReader); len(got) != 0 {
		t.Errorf("another person's question map of the private spec = %v; want none", got)
	}
	if got := questions(privateAuthor); !reflect.DeepEqual(got, []string{"q1", "q2"}) {
		t.Errorf("the author's question map of the private spec = %v; want q1 and q2", got)
	}
}

func TestStoredExcerptsAnswerANodeReservedForItsAuthorToThatAuthorAlone(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	privateDocument, privateDocumentKey := createReferenceArtifact(t, tx, "", "CORE", "private-md")
	publicDocument, publicDocumentKey := createReferenceArtifact(t, tx, "", "CORE", "public-md")
	for _, citing := range []string{privateDocument, publicDocument} {
		if _, err := tx.Exec(ctx, `
			insert into refs (from_kind, from_id, to_kind, to_id, excerpt_block_id, excerpt_text, excerpt_version)
			values ('artifact', $1, 'issue', 'CORE-1', 'b1', 'An excerpt naming CORE-1.', 1)
		`, citing); err != nil {
			t.Fatalf("record the excerpt of %s: %v", citing, err)
		}
	}
	reserveForAuthor(t, tx, "artifact", privateDocumentKey)
	reserveForAuthor(t, tx, "block", publicDocumentKey+"#b1")

	excerpts := func(who model.Actor) []string {
		t.Helper()
		stored, err := StoredExcerpts(ctx, tx, who, "issue", "CORE-1")
		if err != nil {
			t.Fatalf("read the stored excerpts as %s: %v", who.ID, err)
		}
		if _, err := tx.Exec(ctx, "set local statement_timeout = '4217ms'"); err != nil {
			t.Fatal(err)
		}
		batch := &pgx.Batch{}
		got := make(map[string]model.GraphExcerpt)
		restore := queueMentionExcerpts(batch, 5321*time.Millisecond, who, Query{Kind: "issue", ID: "CORE-1"}, got)
		check := func(want string) {
			batch.Queue("select current_setting('statement_timeout')").QueryRow(func(row pgx.Row) error {
				var timeout string
				if err := row.Scan(&timeout); err != nil {
					return err
				}
				if timeout != want {
					t.Errorf("%s saw statement_timeout %s, want %s", who.ID, timeout, want)
				}
				return nil
			})
		}
		check("5321ms")
		restore()
		check("4217ms")
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(got, stored) {
			t.Errorf("the queued excerpts of %s = %v, want %v", who.ID, got, stored)
		}
		return slices.Sorted(maps.Keys(stored))
	}
	if got := excerpts(privateReader); len(got) != 0 {
		t.Errorf("another person reads the excerpts of %v; want none", got)
	}
	both := []string{privateDocument, publicDocument}
	slices.Sort(both)
	if got := excerpts(privateAuthor); !reflect.DeepEqual(got, both) {
		t.Errorf("the author reads the excerpts of %v; want %v", got, both)
	}
}

func TestReplyBlocksAnswerANodeReservedForItsAuthorToThatAuthorAlone(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	const privateText = "A private block of the parent."
	parent := createReferenceComment(t, tx, "CORE-1")
	node := "comment/" + parent + "#b1"
	if _, err := tx.Exec(ctx, `
		insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt,
		                            made_at, changed_revision, changed_at)
		values ($1::uuid, 'b1', $2, 0, 'paragraph', 'sha', $3, now(), 1, now())
	`, parent, node, privateText); err != nil {
		t.Fatalf("index the parent's block: %v", err)
	}
	var reply string
	if err := tx.QueryRow(ctx, `
		insert into comments (issue_key, author, body, reply_to, replies_to_block)
		values ('CORE-1', '{"kind":"user","id":"bob"}', 'A reply.', $1::uuid, $2)
		returning id::text
	`, parent, node).Scan(&reply); err != nil {
		t.Fatalf("write the reply: %v", err)
	}
	reserveForAuthor(t, tx, graphstore.KindComment, parent)

	for _, read := range []struct {
		who  model.Actor
		held bool
	}{{privateReader, false}, {privateAuthor, true}} {
		blocks, err := ReplyBlocks(ctx, tx, read.who, ItemComment, []string{reply}, nil)
		if err != nil {
			t.Fatalf("read the reply's block as %s: %v", read.who.ID, err)
		}
		if block, answered := blocks[reply]; answered != read.held || answered && block.Text != privateText {
			t.Errorf("the reply's block read as %s = %#v; want answered %t", read.who.ID, block, read.held)
		}
		named, excerpt, found, err := CurrentItemBlock(ctx, tx, read.who, ItemComment, parent, "b1")
		if err != nil {
			t.Fatalf("read the parent's block as %s: %v", read.who.ID, err)
		}
		if found != read.held || found && (named != node || excerpt != privateText) {
			t.Errorf("the parent's block read as %s = %q, %q, %t; want found %t", read.who.ID, named, excerpt, found, read.held)
		}
	}
}

func TestIssueDescendantsAnswerANodeReservedForItsAuthorToThatAuthorAlone(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	for _, issue := range []struct {
		key, parent string
		number      int
	}{
		{"CORE-2", "CORE-1", 2}, {"CORE-3", "CORE-2", 3},
		{"CORE-4", "CORE-1", 4}, {"CORE-5", "CORE-4", 5}, {"CORE-6", "CORE-5", 6},
	} {
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank, parent_key)
			values ($1, 'CORE', $2, 'A child', '{"kind":"user","id":"alice"}', 'U', $3)
		`, issue.key, issue.number, issue.parent); err != nil {
			t.Fatalf("create issue %s: %v", issue.key, err)
		}
	}
	reserveForAuthor(t, tx, "issue", "CORE-2")
	reserveForAuthor(t, tx, "issue", "CORE-5")

	for _, read := range []struct {
		who  model.Actor
		want []string
	}{
		{privateReader, []string{"CORE-4"}},
		{privateAuthor, []string{"CORE-2", "CORE-3", "CORE-4", "CORE-5", "CORE-6"}},
	} {
		got, err := IssueDescendants(ctx, tx, read.who, "CORE-1")
		if err != nil {
			t.Fatalf("read the descendants of CORE-1 as %s: %v", read.who.ID, err)
		}
		if !reflect.DeepEqual(got, read.want) {
			t.Errorf("the descendants of CORE-1 read as %s = %v; want %v", read.who.ID, got, read.want)
		}
	}
}
