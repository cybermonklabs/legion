package refs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// insertScopeRow runs an insert returning one id and answers it as text.
func insertScopeRow(t *testing.T, tx pgx.Tx, what, sql string, args ...any) string {
	t.Helper()
	var id string
	if err := tx.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		t.Fatalf("insert %s: %v", what, err)
	}
	return id
}

func insertScopeDocument(t *testing.T, tx pgx.Tx, issueKey, slug string, primary bool) string {
	t.Helper()
	return insertScopeRow(t, tx, "document "+slug, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'ACME', $2, $2, 'doc', $3, '{"kind":"user","id":"alice"}')
		returning id::text
	`, issueKey, slug, primary)
}

func insertScopeVersion(t *testing.T, tx pgx.Tx, artifactID string, number int, markdown string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, $3)
	`, artifactID, number, markdown); err != nil {
		t.Fatalf("insert version %d of %s: %v", number, artifactID, err)
	}
}

func insertScopeAsk(t *testing.T, tx pgx.Tx, issueKey any, column string, value any) string {
	t.Helper()
	sql := `insert into asks (issue_key, author, question) values ($1, '{"kind":"user","id":"alice"}', 'Which?') returning id::text`
	args := []any{issueKey}
	switch column {
	case "anchor":
		sql = `insert into asks (issue_key, author, question, anchor) values ($1, '{"kind":"user","id":"alice"}', 'Which?', jsonb_build_object('artifact_id', $2::text, 'mark_id', 'm1')) returning id::text`
		args = append(args, value)
	case "artifact_id":
		sql = `insert into asks (issue_key, author, question, artifact_id) values ($1, '{"kind":"user","id":"alice"}', 'Which?', $2) returning id::text`
		args = append(args, value)
	case "":
	default:
		t.Fatalf("unknown ask column %q", column)
	}
	return insertScopeRow(t, tx, "ask", sql, args...)
}

func insertScopeBlockAsk(t *testing.T, tx pgx.Tx, issueKey any, artifactID, blockID string) string {
	t.Helper()
	// An ask has one owner (asks_one_owner): its issue, or for a project document's ask that
	// document.
	return insertScopeRow(t, tx, "block ask "+blockID, `
		insert into asks (issue_key, artifact_id, author, question, block_id, block_artifact_id)
		values ($1, case when $1::text is null then $3::uuid end, '{"kind":"user","id":"alice"}', 'Which?', $2, $3)
		returning id::text
	`, issueKey, blockID, artifactID)
}

// One fixture of every shape ScopeOf names, each with the document it belongs to; ScopeSources of
// each document lists exactly the sources ScopeOf puts in it, and a direct message, like a reply
// whose thread loops back on itself before naming a document, belongs to none.
func TestScopeOfAndScopeSourcesAgree(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "ACME")
	createReferenceIssue(t, tx, "ACME-1", "ACME")
	spec := insertScopeDocument(t, tx, "ACME-1", "spec", true)
	notes := insertScopeDocument(t, tx, "ACME-1", "notes", false)
	project, _ := createReferenceArtifact(t, tx, "", "ACME", "handbook")

	blockAsk := insertScopeBlockAsk(t, tx, "ACME-1", notes, "q1")
	anchoredAsk := insertScopeAsk(t, tx, "ACME-1", "anchor", notes)
	issueAsk := insertScopeAsk(t, tx, "ACME-1", "", nil)
	projectAsk := insertScopeAsk(t, tx, nil, "artifact_id", project)
	anchoredComment := insertScopeRow(t, tx, "anchored comment", `
		insert into comments (issue_key, author, body, anchor)
		values ('ACME-1', '{"kind":"user","id":"alice"}', 'anchored', jsonb_build_object('artifact_id', $1::text, 'mark_id', 'm2'))
		returning id::text
	`, notes)
	ownerComment := insertScopeRow(t, tx, "owner-document comment", `
		insert into comments (artifact_id, author, body) values ($1, '{"kind":"user","id":"alice"}', 'on the handbook')
		returning id::text
	`, project)
	askReply := insertScopeRow(t, tx, "ask reply", `
		insert into comments (issue_key, author, body, ask_id) values ('ACME-1', '{"kind":"user","id":"alice"}', 'reply', $1)
		returning id::text
	`, blockAsk)
	issueAskReply := insertScopeRow(t, tx, "issue ask reply", `
		insert into comments (issue_key, author, body, ask_id) values ('ACME-1', '{"kind":"user","id":"alice"}', 'reply', $1)
		returning id::text
	`, issueAsk)
	threadReply := insertScopeRow(t, tx, "thread reply", `
		insert into comments (issue_key, author, body, reply_to) values ('ACME-1', '{"kind":"user","id":"alice"}', 'reply', $1)
		returning id::text
	`, anchoredComment)
	nestedReply := insertScopeRow(t, tx, "nested thread reply", `
		insert into comments (issue_key, author, body, reply_to) values ('ACME-1', '{"kind":"user","id":"alice"}', 'reply', $1)
		returning id::text
	`, threadReply)
	issueComment := createReferenceComment(t, tx, "ACME-1")
	issueThreadReply := insertScopeRow(t, tx, "issue thread reply", `
		insert into comments (issue_key, author, body, reply_to) values ('ACME-1', '{"kind":"user","id":"alice"}', 'reply', $1)
		returning id::text
	`, issueComment)
	loopingReply := insertScopeRow(t, tx, "looping reply", `
		insert into comments (id, issue_key, author, body, reply_to)
		values ('6f1c1f39-3d43-4b8e-9d0a-2f0d6c5b7a10', 'ACME-1', '{"kind":"user","id":"alice"}', 'loop', '6f1c1f39-3d43-4b8e-9d0a-2f0d6c5b7a10')
		returning id::text
	`)
	issueMessage := insertScopeRow(t, tx, "issue message", `
		insert into messages (issue_key, author, body) values ('ACME-1', '{"kind":"session","id":"s1"}', 'hello')
		returning id::text
	`)
	directMessage := insertScopeRow(t, tx, "direct message", `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'hello', 'session:s1')
		returning id::text
	`)

	shapes := []struct {
		name string
		Target
		scope string
	}{
		{"the spec's version", Target{"artifact", spec}, spec},
		{"another document's version", Target{"artifact", notes}, notes},
		{"a project document's version", Target{"artifact", project}, project},
		{"a block ask", Target{"ask", blockAsk}, notes},
		{"an anchored ask", Target{"ask", anchoredAsk}, notes},
		{"an issue ask", Target{"ask", issueAsk}, spec},
		{"a project document's ask", Target{"ask", projectAsk}, project},
		{"an anchored comment", Target{"comment", anchoredComment}, notes},
		{"an owner-document comment", Target{"comment", ownerComment}, project},
		{"a reply to a block ask", Target{"comment", askReply}, notes},
		{"a reply to an issue ask", Target{"comment", issueAskReply}, spec},
		{"a thread reply", Target{"comment", threadReply}, notes},
		{"a reply to a thread reply", Target{"comment", nestedReply}, notes},
		{"an issue comment", Target{"comment", issueComment}, spec},
		{"a reply to an issue comment", Target{"comment", issueThreadReply}, spec},
		{"a reply looping on itself", Target{"comment", loopingReply}, ""},
		{"an issue message", Target{"message", issueMessage}, spec},
		{"a direct message", Target{"message", directMessage}, ""},
	}
	want := map[string][]Target{spec: {}, notes: {}, project: {}}
	for _, shape := range shapes {
		got, err := ScopeOf(ctx, tx, model.Actor{}, shape.Kind, shape.ID)
		if err != nil {
			t.Fatalf("scope of %s: %v", shape.name, err)
		}
		if got.Document != shape.scope {
			t.Errorf("scope of %s = %q; want %q", shape.name, got.Document, shape.scope)
		}
		if shape.scope != "" {
			want[shape.scope] = append(want[shape.scope], shape.Target)
		}
	}
	for doc, sources := range want {
		slices.SortFunc(sources, func(a, b Target) int {
			return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
		})
		got, err := ScopeSources(ctx, tx, doc)
		if err != nil {
			t.Fatalf("scope sources of %s: %v", doc, err)
		}
		if !reflect.DeepEqual(got, sources) {
			t.Errorf("scope sources of %s = %v; want %v", doc, got, sources)
		}
	}
	if got, err := ScopeOf(ctx, tx, model.Actor{}, "comment", "c1"); err != nil || got.Document != "" {
		t.Fatalf("scope of a source that is not a uuid = %q, %v; want none", got.Document, err)
	}
}

// scopeComment is one comment a scope fixture writes, named by the columns a comment's scope is
// read from, each "" for a column the row leaves null: the issue it is on or the document that
// owns it, the document its anchor names, the ask it replies to and the comment it replies to.
type scopeComment struct {
	issueKey, artifactID, anchor, askID, replyTo string
}

func insertScopeComment(t *testing.T, tx pgx.Tx, comment scopeComment) string {
	t.Helper()
	return insertScopeRow(t, tx, "comment", `
		insert into comments (issue_key, artifact_id, author, body, anchor, ask_id, reply_to)
		values (nullif($1, ''), nullif($2, '')::uuid, '{"kind":"user","id":"alice"}', 'comment',
		        case when $3 <> '' then jsonb_build_object('artifact_id', $3::text, 'mark_id', 'm') end,
		        nullif($4, '')::uuid, nullif($5, '')::uuid)
		returning id::text
	`, comment.issueKey, comment.artifactID, comment.anchor, comment.askID, comment.replyTo)
}

// insertScopeMessage writes a message of the issue issueKey, or, where issueKey is "", a direct
// message to a session, which is on no issue.
func insertScopeMessage(t *testing.T, tx pgx.Tx, issueKey string) string {
	t.Helper()
	return insertScopeRow(t, tx, "message", `
		insert into messages (issue_key, author, body, target)
		values (nullif($1, ''), '{"kind":"user","id":"alice"}', 'hello', case when $1 = '' then 'session:s1' end)
		returning id::text
	`, issueKey)
}

// The scope a read's own statement answers beside each of its rows (ScopeColumn,
// ScopeColumnByKind) is the scope ScopeOf answers the same reader for the same source. The
// fixture holds every shape TestScopeOfAndScopeSourcesAgree names, and beside them: each place a
// comment's walk stops; a source no row holds; the sources of an issue that holds no document;
// an anchor whose artifact_id is no uuid, on an ask and on a comment; chains of replies that
// loop, or end at a parent no row holds; a direct message; and the sources read through a
// comment, an ask, a message or a document reserved for its author, which that author is
// answered and nobody else is.
//
// Each statement answers every source of the fixture at once, as a list read answers its rows,
// and one of the two names its rows by the alias the expression's own read of that kind uses
// (asks k, comments c, messages m, artifacts s). An expression that lost its row to such an
// alias would answer one source's scope for another, or fail on more than one row, where a
// statement asked about one source at a time could not tell the difference.
//
// The scopes a comment list reads in one pass over its rows (CommentScopes) are ScopeOf's too:
// each stored comment's body, listed beside every other so a walk passes listed comments, and a
// block of every source quoted by a comment listed beside them and by one listed alone, so a
// walk reads each comment from comments. Each reader is read twice, with the fixture's nodes
// reserved and once every node is its project's again, since CommentScopes tests no reader's
// predicate where the store reserves no node a scope reads.
func TestScopesOfAgreesWithScopeOf(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	// Three rows no write of this schema can make are written below as an earlier schema could
	// have left them, in this transaction, which is rolled back: a comment, and an ask on no
	// block, whose anchor's artifact_id is no uuid, which the index of each table over that
	// anchor casts on every write and so refuses; and a reply whose parent no row holds, which
	// the foreign key refuses. Each is lifted before the first row is written, so none waits on
	// a pending trigger event.
	for _, lifted := range []string{
		`drop index comments_anchor_artifact`,
		`drop index asks_anchor_artifact`,
		`alter table comments drop constraint comments_reply_to_fkey`,
	} {
		if _, err := tx.Exec(ctx, lifted); err != nil {
			t.Fatalf("%s: %v", lifted, err)
		}
	}
	const (
		issue = "ACME-1"
		// bare is an issue that holds no document, and secretIssue one whose spec is reserved
		// for its author.
		bare        = "ACME-2"
		secretIssue = "ACME-3"
		// missing is an id no row holds, and malformed an anchor's artifact_id that is no uuid.
		missing   = "00000000-0000-4000-8000-0000000000ff"
		malformed = "not-a-uuid"
	)
	createReferenceProject(t, tx, "ACME")
	createReferenceIssue(t, tx, issue, "ACME")
	insertResolverIssue(t, tx, bare, 2)
	insertResolverIssue(t, tx, secretIssue, 3)
	spec := insertScopeDocument(t, tx, issue, "spec", true)
	notes := insertScopeDocument(t, tx, issue, "notes", false)
	project, _ := createReferenceArtifact(t, tx, "", "ACME", "handbook")
	secret := insertScopeDocument(t, tx, issue, "secret", false)
	secretSpec := insertScopeDocument(t, tx, secretIssue, "spec", true)
	for _, document := range []string{secret, secretSpec} {
		var address string
		if err := tx.QueryRow(ctx, `select ref_key from artifacts where id = $1`, document).Scan(&address); err != nil {
			t.Fatalf("read the address of document %s: %v", document, err)
		}
		reserveForAuthor(t, tx, "artifact", address)
	}

	// The shapes TestScopeOfAndScopeSourcesAgree names.
	blockAsk := insertScopeBlockAsk(t, tx, issue, notes, "q1")
	anchoredAsk := insertScopeAsk(t, tx, issue, "anchor", notes)
	issueAsk := insertScopeAsk(t, tx, issue, "", nil)
	projectAsk := insertScopeAsk(t, tx, nil, "artifact_id", project)
	anchoredComment := insertScopeComment(t, tx, scopeComment{issueKey: issue, anchor: notes})
	ownerComment := ownerCommentOf(t, tx, project)
	askReply := askReplyOf(t, tx, blockAsk)
	issueAskReply := askReplyOf(t, tx, issueAsk)
	threadReply := replyToOf(t, tx, anchoredComment)
	nestedReply := replyToOf(t, tx, threadReply)
	issueComment := createReferenceComment(t, tx, issue)
	issueThreadReply := replyToOf(t, tx, issueComment)
	selfLoop := insertScopeRow(t, tx, "looping reply", `
		insert into comments (id, issue_key, author, body, reply_to)
		values ('6f1c1f39-3d43-4b8e-9d0a-2f0d6c5b7a10', 'ACME-1', '{"kind":"user","id":"alice"}', 'loop', '6f1c1f39-3d43-4b8e-9d0a-2f0d6c5b7a10')
		returning id::text
	`)
	issueMessage := insertScopeMessage(t, tx, issue)
	directMessage := insertScopeMessage(t, tx, "")

	// Where a comment's walk stops: at the first comment that names a document itself, through
	// its anchor or the ask it replies to, however far up the chain that is, and before any
	// comment above it.
	askReplyReply := replyToOf(t, tx, askReply)
	anchoredInThread := insertScopeComment(t, tx, scopeComment{issueKey: issue, anchor: notes, replyTo: issueComment})
	deepReply := anchoredComment
	for range 50 {
		deepReply = replyToOf(t, tx, deepReply)
	}

	// An issue that holds no document: its sources belong to none, but for a reply to an ask
	// on no document in a thread whose root names one, which takes its parent's scope.
	bareAsk := insertScopeAsk(t, tx, bare, "", nil)
	bareComment := insertScopeComment(t, tx, scopeComment{issueKey: bare})
	bareReply := insertScopeComment(t, tx, scopeComment{issueKey: bare, replyTo: bareComment})
	bareAskReply := insertScopeComment(t, tx, scopeComment{issueKey: bare, askID: bareAsk})
	bareMessage := insertScopeMessage(t, tx, bare)
	anchoredOnBare := insertScopeComment(t, tx, scopeComment{issueKey: bare, anchor: notes})
	bareAskReplyInThread := insertScopeComment(t, tx, scopeComment{issueKey: bare, askID: bareAsk, replyTo: anchoredOnBare})

	// An anchor whose artifact_id is no uuid names no document, and the read goes on to the
	// next thing the source's scope is read from. The ask beside a block's document is the one
	// such row a write of this schema can still make (asks_anchor_artifact casts the anchor only
	// where block_artifact_id is null).
	malformedBlockAsk := insertAnchoredReferenceAsk(t, tx, "00000000-0000-4000-8000-0000000000a2", issue, malformed, &notes)
	malformedIssueAsk := insertAnchoredReferenceAsk(t, tx, "00000000-0000-4000-8000-0000000000a3", issue, malformed, nil)
	malformedAskReply := askReplyOf(t, tx, malformedIssueAsk)
	malformedComment := insertScopeComment(t, tx, scopeComment{issueKey: issue, anchor: malformed})
	malformedOwnerComment := insertScopeComment(t, tx, scopeComment{artifactID: project, anchor: malformed})
	malformedReply := insertScopeComment(t, tx, scopeComment{issueKey: issue, anchor: malformed, replyTo: anchoredComment})

	// Chains of replies that reach no document: two comments that reply to each other, a reply
	// into that loop, and a reply whose parent no row holds, with a reply to it.
	loopHead := createReferenceComment(t, tx, issue)
	loopFoot := replyToOf(t, tx, loopHead)
	if _, err := tx.Exec(ctx, `update comments set reply_to = $1 where id = $2`, loopFoot, loopHead); err != nil {
		t.Fatalf("close the loop of replies: %v", err)
	}
	loopTail := replyToOf(t, tx, loopFoot)
	orphan := replyToOf(t, tx, missing)
	orphanReply := replyToOf(t, tx, orphan)

	// The sources read through a node reserved for its author.
	privateComment := createReferenceComment(t, tx, issue)
	privateCommentReply := replyToOf(t, tx, privateComment)
	privateCommentNestedReply := replyToOf(t, tx, privateCommentReply)
	anchoredUnderPrivate := insertScopeComment(t, tx, scopeComment{issueKey: issue, anchor: notes, replyTo: privateComment})
	reserveForAuthor(t, tx, "comment", privateComment)
	privateReply := replyToOf(t, tx, issueComment)
	privateReplyReply := replyToOf(t, tx, privateReply)
	reserveForAuthor(t, tx, "comment", privateReply)
	privateAnchored := insertScopeComment(t, tx, scopeComment{issueKey: issue, anchor: notes})
	privateAnchoredReply := replyToOf(t, tx, privateAnchored)
	reserveForAuthor(t, tx, "comment", privateAnchored)
	secretComment := insertScopeComment(t, tx, scopeComment{issueKey: issue, anchor: secret, replyTo: anchoredComment})
	secretCommentReply := replyToOf(t, tx, secretComment)
	secretBlockAsk := insertScopeBlockAsk(t, tx, issue, secret, "q2")
	secretAskReply := askReplyOf(t, tx, secretBlockAsk)
	privateAsk := insertScopeAsk(t, tx, issue, "", nil)
	privateAskReply := askReplyOf(t, tx, privateAsk)
	reserveForAuthor(t, tx, "ask", privateAsk)
	privateMessage := insertScopeMessage(t, tx, issue)
	reserveForAuthor(t, tx, "message", privateMessage)
	secretIssueAsk := insertScopeAsk(t, tx, secretIssue, "", nil)
	secretIssueComment := insertScopeComment(t, tx, scopeComment{issueKey: secretIssue})
	secretIssueReply := insertScopeComment(t, tx, scopeComment{issueKey: secretIssue, replyTo: secretIssueComment})
	secretIssueMessage := insertScopeMessage(t, tx, secretIssue)
	anchoredOnSecretIssue := insertScopeComment(t, tx, scopeComment{issueKey: secretIssue, anchor: notes})

	shapes := []struct {
		name string
		Target
		// scope is the document the source belongs to for a reader who may see every node
		// of the fixture, "" for none.
		scope string
		// reserved is true where that scope is read through a node reserved for its author,
		// who is answered scope where every other reader is answered none.
		reserved bool
	}{
		{"the spec's version", Target{"artifact", spec}, spec, false},
		{"another document's version", Target{"artifact", notes}, notes, false},
		{"a project document's version", Target{"artifact", project}, project, false},
		{"a block ask", Target{"ask", blockAsk}, notes, false},
		{"an anchored ask", Target{"ask", anchoredAsk}, notes, false},
		{"an issue ask", Target{"ask", issueAsk}, spec, false},
		{"a project document's ask", Target{"ask", projectAsk}, project, false},
		{"an anchored comment", Target{"comment", anchoredComment}, notes, false},
		{"an owner-document comment", Target{"comment", ownerComment}, project, false},
		{"a reply to a block ask", Target{"comment", askReply}, notes, false},
		{"a reply to an issue ask", Target{"comment", issueAskReply}, spec, false},
		{"a thread reply", Target{"comment", threadReply}, notes, false},
		{"a reply to a thread reply", Target{"comment", nestedReply}, notes, false},
		{"an issue comment", Target{"comment", issueComment}, spec, false},
		{"a reply to an issue comment", Target{"comment", issueThreadReply}, spec, false},
		{"a reply looping on itself", Target{"comment", selfLoop}, "", false},
		{"an issue message", Target{"message", issueMessage}, spec, false},
		{"a direct message", Target{"message", directMessage}, "", false},

		{"a reply to a reply to a block ask", Target{"comment", askReplyReply}, notes, false},
		{"a reply anchored to a document, in a thread of the spec", Target{"comment", anchoredInThread}, notes, false},
		{"a reply fifty replies below an anchored comment", Target{"comment", deepReply}, notes, false},

		{"a document no row holds", Target{"artifact", missing}, missing, false},
		{"an ask no row holds", Target{"ask", missing}, "", false},
		{"a comment no row holds", Target{"comment", missing}, "", false},
		{"a message no row holds", Target{"message", missing}, "", false},
		{"a source of a kind that has no scope", Target{"issue", missing}, "", false},

		{"an ask of an issue that holds no document", Target{"ask", bareAsk}, "", false},
		{"a comment of an issue that holds no document", Target{"comment", bareComment}, "", false},
		{"a reply to a comment of an issue that holds no document", Target{"comment", bareReply}, "", false},
		{"a reply to an ask of an issue that holds no document", Target{"comment", bareAskReply}, "", false},
		{"a message of an issue that holds no document", Target{"message", bareMessage}, "", false},
		{"an anchored comment of an issue that holds no document", Target{"comment", anchoredOnBare}, notes, false},
		{"a reply to an ask on no document, in a thread anchored to a document", Target{"comment", bareAskReplyInThread}, notes, false},

		{"an ask on a block whose anchor names no uuid", Target{"ask", malformedBlockAsk}, notes, false},
		{"an issue ask whose anchor names no uuid", Target{"ask", malformedIssueAsk}, spec, false},
		{"a reply to an ask whose anchor names no uuid", Target{"comment", malformedAskReply}, spec, false},
		{"an issue comment whose anchor names no uuid", Target{"comment", malformedComment}, spec, false},
		{"an owner-document comment whose anchor names no uuid", Target{"comment", malformedOwnerComment}, project, false},
		{"a thread reply whose anchor names no uuid", Target{"comment", malformedReply}, notes, false},

		{"a comment in a loop of two", Target{"comment", loopHead}, "", false},
		{"the other comment of a loop of two", Target{"comment", loopFoot}, "", false},
		{"a reply into a loop of two", Target{"comment", loopTail}, "", false},
		{"a reply to a comment no row holds", Target{"comment", orphan}, "", false},
		{"a reply to a reply to a comment no row holds", Target{"comment", orphanReply}, "", false},

		{"a comment reserved for its author", Target{"comment", privateComment}, spec, true},
		{"a reply to a comment reserved for its author", Target{"comment", privateCommentReply}, spec, true},
		{"a reply two below a comment reserved for its author", Target{"comment", privateCommentNestedReply}, spec, true},
		{"a reply reserved for its author", Target{"comment", privateReply}, spec, true},
		{"a reply to a reply reserved for its author", Target{"comment", privateReplyReply}, spec, true},
		{"an anchored comment reserved for its author", Target{"comment", privateAnchored}, notes, true},
		{"a reply to an anchored comment reserved for its author", Target{"comment", privateAnchoredReply}, notes, true},
		{"an anchored reply to a comment reserved for its author", Target{"comment", anchoredUnderPrivate}, notes, false},
		{"the version of a document reserved for its author", Target{"artifact", secret}, secret, false},
		{"a reply anchored to a document reserved for its author, in a thread anchored to another", Target{"comment", secretComment}, secret, true},
		{"a reply to a reply anchored to a document reserved for its author", Target{"comment", secretCommentReply}, secret, true},
		{"an ask on a block of a document reserved for its author", Target{"ask", secretBlockAsk}, secret, true},
		{"a reply to an ask on a block of a document reserved for its author", Target{"comment", secretAskReply}, secret, true},
		{"an ask reserved for its author", Target{"ask", privateAsk}, spec, true},
		{"a reply to an ask reserved for its author", Target{"comment", privateAskReply}, spec, false},
		{"a message reserved for its author", Target{"message", privateMessage}, spec, true},
		{"an ask of an issue whose spec is reserved for its author", Target{"ask", secretIssueAsk}, secretSpec, true},
		{"a comment of an issue whose spec is reserved for its author", Target{"comment", secretIssueComment}, secretSpec, true},
		{"a reply of an issue whose spec is reserved for its author", Target{"comment", secretIssueReply}, secretSpec, true},
		{"a message of an issue whose spec is reserved for its author", Target{"message", secretIssueMessage}, secretSpec, true},
		{"an anchored comment of an issue whose spec is reserved for its author", Target{"comment", anchoredOnSecretIssue}, notes, false},
	}

	// scalar is the reference: ScopeOf, asked about one source.
	scalar := func(t *testing.T, who model.Actor, source Target) string {
		t.Helper()
		scope, err := ScopeOf(ctx, tx, who, source.Kind, source.ID)
		if err != nil {
			t.Fatalf("scope of the %s %s: %v", source.Kind, source.ID, err)
		}
		return scope.Document
	}
	// answered reads the rows of statement, each a source's kind, its id and its scope, into
	// scopes, "" for a scope that is null. what names the statement where it fails: its text is
	// the whole expression, some hundreds of lines, and the error names the part that failed.
	answered := func(t *testing.T, scopes map[Target]string, what, statement string, args ...any) {
		t.Helper()
		rows, err := tx.Query(ctx, statement, args...)
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		defer rows.Close()
		for rows.Next() {
			var source Target
			var scope *string
			if err := rows.Scan(&source.Kind, &source.ID, &scope); err != nil {
				t.Fatalf("read a row of %s: %v", what, err)
			}
			scopes[source] = ""
			if scope != nil {
				scopes[source] = *scope
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
	}

	kinds, ids := make([]string, len(shapes)), make([]string, len(shapes))
	idsOfKind := map[string][]string{}
	for index, shape := range shapes {
		kinds[index], ids[index] = shape.Kind, shape.ID
		idsOfKind[shape.Kind] = append(idsOfKind[shape.Kind], shape.ID)
	}
	// everyKind is a list of sources of every kind, and ofKind the list of one kind's, its rows
	// named by the alias the expression's own read of that kind uses.
	everyKind := `
		select source.kind, source.id::text, ` + ScopeColumnByKind(`source.kind`, `source.id`, `$3`) + `
		from unnest($1::text[], $2::uuid[]) as source(kind, id)`
	ofKind := func(kind string) string {
		alias := map[string]string{"artifact": "s", "ask": "k", "comment": "c", "message": "m"}[kind]
		if alias == "" {
			alias = "source"
		}
		return `
		select '` + kind + `', ` + alias + `.id::text, ` + ScopeColumn(kind, alias+`.id`, `$2`) + `
		from unnest($1::uuid[]) as ` + alias + `(id)`
	}

	// stored is every comment of the fixture a row holds, as a read of comments holds it, its
	// anchor decoded as api's scanComment decodes it (model.DecodeAnchor); quoting is, for each
	// source of the fixture, a comment no row holds that quotes a block of that source. A list
	// read binds such rows as CommentScopeArgs makes them, and CommentScopes answers each
	// comment's body and quoted block from them.
	var stored []model.Comment
	rows, err := tx.Query(ctx, `
		select id::text, issue_key, artifact_id::text, anchor, ask_id::text, reply_to::text, replies_to_block
		from comments where id = any($1::uuid[]) order by id`, idsOfKind["comment"])
	if err != nil {
		t.Fatalf("read the fixture's comments: %v", err)
	}
	for rows.Next() {
		var comment model.Comment
		var anchor []byte
		if err := rows.Scan(&comment.ID, &comment.IssueKey, &comment.ArtifactID, &anchor, &comment.AskID, &comment.ReplyTo, &comment.RepliesToBlock); err != nil {
			t.Fatalf("read a fixture comment: %v", err)
		}
		if len(anchor) > 0 {
			comment.Anchor = &model.Anchor{}
			if err := model.DecodeAnchor(anchor, comment.Anchor); err != nil {
				t.Fatalf("decode the anchor of comment %s: %v", comment.ID, err)
			}
		}
		stored = append(stored, comment)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the fixture's comments: %v", err)
	}
	quotingOf := func(sources []Target) ([]model.Comment, map[Target]string) {
		quoting := make([]model.Comment, len(sources))
		quoter := make(map[Target]string, len(sources))
		for index, source := range sources {
			block := source.Kind + "/" + source.ID + "#b1"
			quoting[index] = model.Comment{ID: fmt.Sprintf("00000000-0000-4000-9000-%012d", index), RepliesToBlock: &block}
			quoter[source] = quoting[index].ID
		}
		return quoting, quoter
	}
	sources := make([]Target, len(shapes))
	for index, shape := range shapes {
		sources[index] = shape.Target
	}
	quoting, quoter := quotingOf(sources)
	listedStatement := `select scoped.id::text, scoped.body_scope, scoped.block_scope from ` + CommentScopes(1, `$8`) + ` scoped`
	// listed answers CommentScopes over comments for the reader credential names: each comment's
	// body scope and quoted block's scope by its id, "" for null. It fails unless it answers each
	// distinct comment once.
	listed := func(t *testing.T, what string, credential any, comments []model.Comment) (body, block map[string]string) {
		t.Helper()
		rows, err := tx.Query(ctx, listedStatement, append(CommentScopeArgs(comments), credential)...)
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		defer rows.Close()
		body, block = map[string]string{}, map[string]string{}
		for rows.Next() {
			var id string
			var bodyScope, blockScope *string
			if err := rows.Scan(&id, &bodyScope, &blockScope); err != nil {
				t.Fatalf("read a row of %s: %v", what, err)
			}
			if _, twice := body[id]; twice {
				t.Errorf("%s answers comment %s twice", what, id)
			}
			body[id], block[id] = "", ""
			if bodyScope != nil {
				body[id] = *bodyScope
			}
			if blockScope != nil {
				block[id] = *blockScope
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		distinct := map[string]bool{}
		for _, comment := range comments {
			distinct[comment.ID] = true
		}
		if len(body) != len(distinct) {
			t.Errorf("%s answered %d rows for %d distinct comments", what, len(body), len(distinct))
		}
		return body, block
	}

	// agree holds every column to ScopeOf for who, and ScopeOf to want of each shape.
	agree := func(t *testing.T, who model.Actor, want func(scope string, reserved bool) string) {
		t.Helper()
		credential := VisibilityArg(who)
		mixed := map[Target]string{}
		answered(t, mixed, "the list of every kind", everyKind, kinds, ids, credential)
		single := map[Target]string{}
		for kind, ids := range idsOfKind {
			statement := ofKind(kind)
			args := []any{ids}
			// A document version's scope and a kind with none test nothing of the reader,
			// and Postgres refuses a parameter that no part of a statement reads.
			if strings.Contains(statement, `$2`) {
				args = append(args, credential)
			}
			answered(t, single, "the list of the kind "+kind, statement, args...)
		}
		for _, column := range []struct {
			name   string
			scopes map[Target]string
		}{
			{"ScopeColumnByKind", mixed},
			{"ScopeColumn", single},
		} {
			if len(column.scopes) != len(shapes) {
				t.Errorf("%s answered %d rows for the %d sources of the fixture", column.name, len(column.scopes), len(shapes))
			}
		}
		// The list holds every stored comment, the first of them twice, so each comment a
		// comment's scope is read through is a comment of the list, and every quoting comment,
		// whose block's holder is then a comment of the list too. Quoting alone, every comment is
		// one no listed comment is, read from comments.
		body, block := listed(t, "CommentScopes of the stored comments and the quoting ones", credential,
			slices.Concat(stored, stored[:1], quoting))
		_, alone := listed(t, "CommentScopes of the quoting comments alone", credential, quoting)
		for _, shape := range shapes {
			reference := scalar(t, who, shape.Target)
			if expected := want(shape.scope, shape.reserved); reference != expected {
				t.Errorf("ScopeOf answers %q for %s; want %q, or the fixture decides nothing", reference, shape.name, expected)
			}
			if got := mixed[shape.Target]; got != reference {
				t.Errorf("ScopeColumnByKind answers %q for %s; ScopeOf answers %q", got, shape.name, reference)
			}
			if got := single[shape.Target]; got != reference {
				t.Errorf("ScopeColumn answers %q for %s; ScopeOf answers %q", got, shape.name, reference)
			}
			if got, held := body[shape.ID]; shape.Kind == "comment" && shape.ID != missing && (!held || got != reference) {
				t.Errorf("CommentScopes answers %q for the body of %s (listed %t); ScopeOf answers %q", got, shape.name, held, reference)
			}
			if got := block[quoter[shape.Target]]; got != reference {
				t.Errorf("CommentScopes answers %q for a block of %s quoted beside it; ScopeOf answers %q", got, shape.name, reference)
			}
			if got := alone[quoter[shape.Target]]; got != reference {
				t.Errorf("CommentScopes answers %q for a block of %s quoted alone; ScopeOf answers %q", got, shape.name, reference)
			}
		}
	}
	// anyReserved reads whether the store holds a node a scope reads that is not project, which
	// decides whether CommentScopes tests a reader's predicates at all.
	anyReserved := func(t *testing.T) bool {
		t.Helper()
		var held bool
		if err := tx.QueryRow(ctx, `select `+anyScopeNodeReserved()).Scan(&held); err != nil {
			t.Fatalf("read whether a scoped node is reserved: %v", err)
		}
		return held
	}
	readers := []struct {
		name string
		who  model.Actor
		// author is true of the reader the fixture's reserved nodes are reserved for.
		author bool
	}{
		{"the author", privateAuthor, true},
		{"another person", privateReader, false},
		{"every reader", model.Actor{}, false},
	}
	if !anyReserved(t) {
		t.Fatal("the fixture reserves nodes and the store holds none reserved, so no reader's predicate is tested")
	}
	for _, reader := range readers {
		t.Run(reader.name, func(t *testing.T) {
			agree(t, reader.who, func(scope string, reserved bool) string {
				if reserved && !reader.author {
					return ""
				}
				return scope
			})
		})
	}
	// Once no node is reserved, every reader may see every node, and is answered the scope the
	// author was: the reads that skip the reader's predicates where nothing is reserved
	// (CommentScopes) answer what those predicates would.
	if _, err := tx.Exec(ctx, `update graph_nodes set visibility = $1 where visibility <> $1`, graphstore.VisibilityProject); err != nil {
		t.Fatalf("give every node back to its project: %v", err)
	}
	if anyReserved(t) {
		t.Fatal("the store still holds a reserved node of a kind a scope reads")
	}
	for _, reader := range readers {
		t.Run(reader.name+" once nothing is reserved", func(t *testing.T) {
			agree(t, reader.who, func(scope string, _ bool) string { return scope })
		})
	}

	// A read that holds its ids as text reads them through store.CastableUUID: a text that is
	// no uuid names no source, and a uuid in another spelling the one ScopeOf reads it as.
	t.Run("ids held as text", func(t *testing.T) {
		spelled := []struct{ id, scope string }{
			{"c1", ""},
			{strings.ToUpper(issueComment), spec},
			{"{" + anchoredComment + "}", notes},
		}
		kinds, ids := make([]string, len(spelled)), make([]string, len(spelled))
		for index, source := range spelled {
			kinds[index], ids[index] = "comment", source.id
		}
		scopes := map[Target]string{}
		answered(t, scopes, "the list of ids held as text", `
		select source.kind, source.id, `+ScopeColumnByKind(`source.kind`, store.CastableUUID(`source.id`), `$3`)+`
		from unnest($1::text[], $2::text[]) as source(kind, id)`, kinds, ids, VisibilityArg(model.Actor{}))
		// A block's node names its holder as text too (replyBlockHolder).
		written := make([]Target, len(spelled))
		for index, source := range spelled {
			written[index] = Target{"comment", source.id}
		}
		quoting, quoter := quotingOf(written)
		_, blocks := listed(t, "CommentScopes of blocks whose holders are written as text", VisibilityArg(model.Actor{}), quoting)
		for _, source := range spelled {
			reference := scalar(t, model.Actor{}, Target{"comment", source.id})
			if reference != source.scope {
				t.Errorf("ScopeOf answers %q for the comment written %q; want %q, or the fixture decides nothing", reference, source.id, source.scope)
			}
			if got, read := scopes[Target{"comment", source.id}]; !read || got != reference {
				t.Errorf("ScopeColumnByKind answers %q for the comment written %q; ScopeOf answers %q", got, source.id, reference)
			}
			if got := blocks[quoter[Target{"comment", source.id}]]; got != reference {
				t.Errorf("CommentScopes answers %q for a block of the comment written %q; ScopeOf answers %q", got, source.id, reference)
			}
		}
	})
}

// Every shape a route can write, as the row ScopeOf reads and as the fields that row will hold
// (PendingSource): the two must answer the same document, and that document must be the one
// named here. A route's own row is only queued while it indexes the text it writes (INFRA-636),
// so a `#id` in that text is resolved through PendingDocument; were the two to drift - a coalesce
// order changed on one side, a field the pending shape stops carrying - the edges a new ask,
// comment, reply or message stores would stop matching the ones its stored row says it should.
func TestPendingScopeAgreesWithScopeOf(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "ACME")
	createReferenceIssue(t, tx, "ACME-1", "ACME")
	issue := "ACME-1"
	spec := insertScopeDocument(t, tx, "ACME-1", "spec", true)
	notes := insertScopeDocument(t, tx, "ACME-1", "notes", false)
	project, _ := createReferenceArtifact(t, tx, "", "ACME", "handbook")

	blockAsk := insertScopeBlockAsk(t, tx, "ACME-1", notes, "q1")
	anchoredAsk := insertScopeAsk(t, tx, "ACME-1", "anchor", notes)
	issueAsk := insertScopeAsk(t, tx, "ACME-1", "", nil)
	projectAsk := insertScopeAsk(t, tx, nil, "artifact_id", project)
	anchoredComment := insertScopeRow(t, tx, "anchored comment", `
		insert into comments (issue_key, author, body, anchor)
		values ('ACME-1', '{"kind":"user","id":"alice"}', 'anchored', jsonb_build_object('artifact_id', $1::text, 'mark_id', 'm2'))
		returning id::text
	`, notes)
	threadReply := insertScopeRow(t, tx, "thread reply", `
		insert into comments (issue_key, author, body, reply_to) values ('ACME-1', '{"kind":"user","id":"alice"}', 'reply', $1)
		returning id::text
	`, anchoredComment)
	issueComment := createReferenceComment(t, tx, "ACME-1")
	loopingReply := insertScopeRow(t, tx, "looping reply", `
		insert into comments (id, issue_key, author, body, reply_to)
		values ('6f1c1f39-3d43-4b8e-9d0a-2f0d6c5b7a10', 'ACME-1', '{"kind":"user","id":"alice"}', 'loop', '6f1c1f39-3d43-4b8e-9d0a-2f0d6c5b7a10')
		returning id::text
	`)

	for _, shape := range []struct {
		name    string
		kind    string
		pending PendingSource
		// stored is the row whose fields pending names, written above, whose ScopeOf must be
		// what the pending source's document answers.
		stored string
		scope  string
	}{
		{"an ask whose block is on a document", "ask",
			PendingSource{IssueKey: &issue, BlockArtifactID: &notes}, blockAsk, notes},
		{"an ask anchored to a document", "ask",
			PendingSource{IssueKey: &issue, AnchorArtifactID: &notes}, anchoredAsk, notes},
		{"an ask on an issue alone", "ask",
			PendingSource{IssueKey: &issue}, issueAsk, spec},
		{"an ask a project document owns", "ask",
			PendingSource{ArtifactID: &project}, projectAsk, project},
		{"a comment anchored to a document", "comment",
			PendingSource{IssueKey: &issue, AnchorArtifactID: &notes}, anchoredComment, notes},
		{"a comment a project document owns", "comment",
			PendingSource{ArtifactID: &project}, ownerCommentOf(t, tx, project), project},
		{"a reply to an ask whose block is on a document", "comment",
			PendingSource{IssueKey: &issue, AskID: &blockAsk}, askReplyOf(t, tx, blockAsk), notes},
		{"a reply to an ask on an issue alone", "comment",
			PendingSource{IssueKey: &issue, AskID: &issueAsk}, askReplyOf(t, tx, issueAsk), spec},
		{"a reply to a comment anchored to a document", "comment",
			PendingSource{IssueKey: &issue, ReplyTo: &anchoredComment}, threadReply, notes},
		{"a reply to a reply", "comment",
			PendingSource{IssueKey: &issue, ReplyTo: &threadReply}, replyToOf(t, tx, threadReply), notes},
		{"a comment on an issue alone", "comment",
			PendingSource{IssueKey: &issue}, issueComment, spec},
		{"a reply to a comment whose thread loops", "comment",
			PendingSource{IssueKey: &issue, ReplyTo: &loopingReply}, replyToOf(t, tx, loopingReply), ""},
		{"a message on an issue", "message",
			PendingSource{IssueKey: &issue}, insertScopeRow(t, tx, "issue message", `
				insert into messages (issue_key, author, body) values ('ACME-1', '{"kind":"session","id":"s1"}', 'hello')
				returning id::text
			`), spec},
		{"a message on no issue", "message",
			PendingSource{}, insertScopeRow(t, tx, "direct message", `
				insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'hello', 'session:s1')
				returning id::text
			`), ""},
	} {
		pending, err := NewPendingDocument(shape.kind, shape.pending).Scope(ctx, tx)
		if err != nil {
			t.Fatalf("pending scope of %s: %v", shape.name, err)
		}
		stored, err := ScopeOf(ctx, tx, model.Actor{}, shape.kind, shape.stored)
		if err != nil {
			t.Fatalf("scope of the stored %s: %v", shape.name, err)
		}
		if stored.Document != shape.scope {
			t.Errorf("scope of the stored %s = %q; want %q", shape.name, stored.Document, shape.scope)
		}
		if pending != stored.Document {
			t.Errorf("pending scope of %s = %q; the stored row's is %q", shape.name, pending, stored.Document)
		}
	}
	// A document version is no pending source: every writer of one holds its id already, and
	// a pending document takes the three kinds whose rows a route queues.
	if got, err := NewPendingDocument("artifact", PendingSource{IssueKey: &issue}).Scope(ctx, tx); err != nil || got != "" {
		t.Fatalf("pending scope of a kind it does not take = %q, %v; want none", got, err)
	}
}

// ownerCommentOf is a comment the document artifactID owns, which is on no issue.
func ownerCommentOf(t *testing.T, tx pgx.Tx, artifactID string) string {
	t.Helper()
	return insertScopeRow(t, tx, "owner-document comment", `
		insert into comments (artifact_id, author, body) values ($1, '{"kind":"user","id":"alice"}', 'on the document')
		returning id::text
	`, artifactID)
}

// askReplyOf is a reply of ACME-1 to the ask askID.
func askReplyOf(t *testing.T, tx pgx.Tx, askID string) string {
	t.Helper()
	return insertScopeRow(t, tx, "ask reply", `
		insert into comments (issue_key, author, body, ask_id) values ('ACME-1', '{"kind":"user","id":"alice"}', 'reply', $1)
		returning id::text
	`, askID)
}

// replyToOf is a reply of ACME-1 to the comment parent.
func replyToOf(t *testing.T, tx pgx.Tx, parent string) string {
	t.Helper()
	return insertScopeRow(t, tx, "thread reply", `
		insert into comments (issue_key, author, body, reply_to) values ('ACME-1', '{"kind":"user","id":"alice"}', 'reply', $1)
		returning id::text
	`, parent)
}

// readQuestionMap is the whole question map of doc as who reads it: QuestionMap's statement, then
// QuestionMapCopies' where that map holds a pending copy, on the same q, as GET
// /api/v1/references/questions reads it.
func readQuestionMap(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor, doc string) map[string]text.Ref {
	t.Helper()
	meta, err := QuestionMap(ctx, q, who, doc, NewQuestionBlocksCache())
	if err == nil && meta.HasPendingCopies() {
		meta, err = QuestionMapCopies(ctx, q, who, meta)
	}
	if err != nil {
		t.Fatalf("question map of %s: %v", doc, err)
	}
	return meta.Questions
}

// A document's question map is the question blocks its latest version declares: a block settlement
// made a row for, a copied block under the ask it was copied from, a block in a quote, a block
// after a closed code fence, and a footnote's later block, four columns in; never a block not
// settled yet, one whose copied_from names no ask, an id an older version alone declares, a `#`
// inside an attribute's value, a directive inside fenced code - backticks or tildes, in a quote,
// opened on a footnote's label line, one whose label holds an escaped bracket among them, a fence a
// shorter run or the other character does not close, one nothing closes - a directive in indented
// code, or a line of the front matter the document opens with, even one whose copied_from names an
// ask that exists. An id is read as pmdoc reads a block's `#id` shortcut, to the first character
// such an id cannot hold, so a block whose id holds one no bare `#id` in prose can name (`q:1`) is
// mapped under the whole id its row carries. Each maps to the reference text.Extract reads from
// that ask's dispatch:// address, which for a question of a project document is that document's
// and not an issue's.
func TestQuestionMapReadsTheLatestVersionsQuestionBlocks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "ACME")
	createReferenceIssue(t, tx, "ACME-1", "ACME")
	spec := insertScopeDocument(t, tx, "ACME-1", "spec", true)
	record := insertScopeDocument(t, tx, "ACME-1", "record", false)
	handbook, _ := createReferenceArtifact(t, tx, "", "ACME", "handbook")

	q1 := insertScopeBlockAsk(t, tx, "ACME-1", spec, "q1")
	quoted := insertScopeBlockAsk(t, tx, "ACME-1", spec, "quoted")
	colon := insertScopeBlockAsk(t, tx, "ACME-1", spec, "q:1")
	insertScopeBlockAsk(t, tx, "ACME-1", spec, "gone")
	source := insertScopeBlockAsk(t, tx, "ACME-1", record, "q2")
	projectQuestion := insertScopeBlockAsk(t, tx, nil, handbook, "rule")

	insertScopeVersion(t, tx, spec, 1, ":::ask{#gone}\nGone?\n:::\n")
	copiedFrom := func(id, ask string) string {
		return `:::ask{#` + id + ` copied_from="` + ask + `"}` + "\n"
	}
	// q1's answer holds a ref-looking string in quotation marks, written with character
	// references: both readers of a typed block's attributes decode those, where the
	// backslash-escaped form this fixture used before holds no quotation mark for either of them
	// - the browser editor's parser ends the value at the escaped quote and reads the whole line
	// as a paragraph, so the document service refuses it by name rather than storing an ask no
	// browser draws (packages/envoy/internal/dispatch/pmdoc, "A typed block's attributes").
	insertScopeVersion(t, tx, spec, 2, "---\ntitle: Spec\n"+copiedFrom("fronted", source)+"--- \n\n# Spec\n\n"+
		`:::ask{#q1 urgency="med" answer="see #fake and &quot;#q9&quot;" state="answered"}`+"\nWhich?\n:::\n\n"+
		`:::ask{#q2 state="open" copied_from="`+source+`" copied_from_document="dispatch://ACME-1/artifact/record"}`+"\nWhich?\n:::\n\n"+
		"> :::ask{#quoted}\n> Which?\n> :::\n\n"+
		":::ask{#q:1}\nWhich?\n:::\n\n"+
		":::ask{#unsettled}\nWhich?\n:::\n\n"+
		`:::ask{#forged copied_from="00000000-0000-4000-8000-000000000000"}`+"\nWhich?\n:::\n\n"+
		"```\n"+copiedFrom("q9", source)+"```\nSee #q9.\n\n"+
		"~~~md\n```\n"+copiedFrom("tilde", source)+"~~~\n\n"+
		"> ```\n> "+copiedFrom("quotedfence", source)+"> ```\n\n"+
		"````\n```\n"+copiedFrom("longer", source)+"````\n\n"+
		"Footnoted.[^n]\n\n[^n]: ```\n    "+copiedFrom("footnoted", source)+"    ```\n\n"+
		copiedFrom("after", source)+"Which?\n:::\n\n"+
		"Escaped.[^a\\]b]\n\n[^a\\]b]: ```\n    "+copiedFrom("escaped", source)+"    ```\n\n"+
		"    "+copiedFrom("noteblock", source)+"    Which?\n    :::\n\n"+
		"Indented.\n\n    "+copiedFrom("indented", source)+"    Which?\n    :::\n\n"+
		"```\n"+copiedFrom("unclosed", source))
	insertScopeVersion(t, tx, handbook, 1, ":::ask{#rule}\nWhich?\n:::\n")

	issueAsk := func(id string) text.Ref { return text.Extract("dispatch://ACME-1/ask/"+id, text.Origins{})[0] }
	for doc, want := range map[string]map[string]text.Ref{
		spec: {
			"q1":        issueAsk(q1),
			"q2":        issueAsk(source),
			"quoted":    issueAsk(quoted),
			"q:1":       issueAsk(colon),
			"after":     issueAsk(source),
			"noteblock": issueAsk(source),
		},
		record:   nil,
		handbook: {"rule": text.Extract("dispatch://ACME/artifact/handbook/ask/"+projectQuestion, text.Origins{})[0]},
	} {
		got := readQuestionMap(t, ctx, tx, model.Actor{}, doc)
		if len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
			t.Errorf("question map of %s = %#v; want %#v", doc, got, want)
		}
	}
}

// A block whose id holds a character no bare `#id` can name is written `id="…"`
// (pmdoc.TypedBlockIDAttribute), and the question map reads that line as the document's own
// parse does: the same parser reads both spellings (pmdoc.ParseTypedDirectiveOpen), so a
// question written either way is in the map its `#id`s resolve against.
func TestQuestionMapReadsABlockIDWrittenQuoted(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "ACME")
	createReferenceIssue(t, tx, "ACME-1", "ACME")
	spec := insertScopeDocument(t, tx, "ACME-1", "spec", true)
	quoted := insertScopeBlockAsk(t, tx, "ACME-1", spec, "q 2")
	shortcut := insertScopeBlockAsk(t, tx, "ACME-1", spec, "q1")
	insertScopeVersion(t, tx, spec, 1, ":::ask{#q1}\nWhich?\n:::\n\n"+
		`:::ask{id="q 2" state="open"}`+"\nWhich?\n:::\n")

	got := readQuestionMap(t, ctx, tx, model.Actor{}, spec)
	want := map[string]text.Ref{
		"q1":  text.Extract("dispatch://ACME-1/ask/"+shortcut, text.Origins{})[0],
		"q 2": text.Extract("dispatch://ACME-1/ask/"+quoted, text.Origins{})[0],
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("question map of the spec = %#v; want %#v", got, want)
	}
}

// queuedDocument is what one write has queued of one document and not written yet (Pending): the
// markdown of the version it writes and the asks settlement makes for that version's new
// question blocks. It answers for no other row.
type queuedDocument struct {
	id       string
	markdown string
	asks     []PendingBlockAsk
}

func (q queuedDocument) PendingIssue(string) bool { return false }

func (q queuedDocument) PendingArtifact(string) (string, string, bool) { return "", "", false }

func (q queuedDocument) PendingMarkdown(artifactID string) (string, bool) {
	if artifactID != q.id {
		return "", false
	}
	return q.markdown, true
}

func (q queuedDocument) PendingBlockAsks(artifactID string) []PendingBlockAsk {
	if artifactID != q.id {
		return nil
	}
	return q.asks
}

func (q queuedDocument) PendingAsk(id string) (PendingBlockAsk, bool) {
	for _, ask := range q.asks {
		if ask.ID == id {
			return ask, true
		}
	}
	return PendingBlockAsk{}, false
}

// A write that indexes a text reads the question map of its document for no person
// (Reader.Questions) while the version it writes, and the asks settlement makes for that
// version's blocks, are only queued (Pending). That read sends no statement for a queued text that
// declares no question block, one for the blocks of a stored document, and two for a document
// whose row the same write creates and whose text copies a block, whose ask is read from the
// document it was copied from. A queued ask wins over the stored ask of its block, and an ask
// counts only for a block the queued text declares and only on a document whose row is stored. A
// read that answered nothing for a document with no stored row would lose the copy's ask, the
// `#id` a new document's own text writes.
func TestAQueuedVersionsQuestionMapSendsOnlyWhatItNeeds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "ACME")
	createReferenceIssue(t, tx, "ACME-1", "ACME")
	spec := insertScopeDocument(t, tx, "ACME-1", "spec", true)
	record := insertScopeDocument(t, tx, "ACME-1", "record", false)
	stored := insertScopeBlockAsk(t, tx, "ACME-1", spec, "q1")
	insertScopeBlockAsk(t, tx, "ACME-1", spec, "q2")
	insertScopeBlockAsk(t, tx, "ACME-1", spec, "gone")
	source := insertScopeBlockAsk(t, tx, "ACME-1", record, "decision")
	insertScopeVersion(t, tx, spec, 1, ":::ask{#q1}\nWhich?\n:::\n\n:::ask{#q2}\nWhich?\n:::\n\n:::ask{#gone}\nWhich?\n:::\n")

	const (
		queuedQ2    = "00000000-0000-4000-8000-0000000000a2"
		queuedQ3    = "00000000-0000-4000-8000-0000000000a3"
		undeclared  = "00000000-0000-4000-8000-0000000000a4"
		fresh       = "00000000-0000-4000-8000-0000000000a5"
		newDocument = "00000000-0000-4000-8000-0000000000d1"
	)
	issueKey := "ACME-1"
	issueAsk := func(id string) text.Ref { return text.Extract("dispatch://ACME-1/ask/"+id, text.Origins{})[0] }
	for _, row := range []struct {
		name       string
		queued     queuedDocument
		statements int
		want       map[string]text.Ref
	}{
		{
			name:   "a queued text with no question block",
			queued: queuedDocument{id: spec, markdown: "# Spec\n\nNo question block here, though it names #q1.\n"},
		},
		{
			name: "a queued text with question blocks of a stored document",
			queued: queuedDocument{id: spec,
				markdown: ":::ask{#q1}\nWhich?\n:::\n\n:::ask{#q2}\nWhich?\n:::\n\n:::ask{#q3}\nWhich?\n:::\n",
				asks: []PendingBlockAsk{
					{BlockID: "q2", ID: queuedQ2, IssueKey: &issueKey},
					{BlockID: "q3", ID: queuedQ3, IssueKey: &issueKey},
					{BlockID: "undeclared", ID: undeclared, IssueKey: &issueKey},
				}},
			statements: 1,
			want:       map[string]text.Ref{"q1": issueAsk(stored), "q2": issueAsk(queuedQ2), "q3": issueAsk(queuedQ3)},
		},
		{
			name: "a new document whose row is only queued and whose text holds a copied block",
			queued: queuedDocument{id: newDocument,
				markdown: `:::ask{#decision copied_from="` + source + `"}` + "\nWhich?\n:::\n\n:::ask{#fresh}\nWhich?\n:::\n",
				asks:     []PendingBlockAsk{{BlockID: "fresh", ID: fresh, IssueKey: &issueKey}}},
			statements: 2,
			want:       map[string]text.Ref{"decision": issueAsk(source)},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorder := &statementRecorder{Queryer: tx}
			got, err := questionMap(WithPending(ctx, row.queued), recorder, nil, row.queued.id, NewQuestionBlocksCache())
			if err != nil {
				t.Fatalf("question map of %s: %v", row.queued.id, err)
			}
			if len(recorder.statements) != row.statements {
				sent := make([]string, len(recorder.statements))
				for index, statement := range recorder.statements {
					sent[index] = statement.sql
				}
				t.Errorf("the read sent %d statements, want %d:\n%s", len(recorder.statements), row.statements, sent)
			}
			if len(got.Questions) != len(row.want) || len(row.want) > 0 && !reflect.DeepEqual(got.Questions, row.want) {
				t.Errorf("question map of %s = %#v; want %#v", row.queued.id, got.Questions, row.want)
			}
		})
	}
}

// A copy's source is the ask its block node's copied_from tuple names before the one its opening
// line names, since a stored version's line may be one the release before wrote. A version the
// reading transaction has queued is read before that transaction claims its copies, so there a
// line that names a source is the newer of the two. Over one text, in which the copy c names
// the second source on its line and the copy d names none, and whose nodes' tuples both name the
// first: the stored version maps both to the first source, and the queued one maps c to the
// second and d to the first.
func TestAQueuedVersionsCopyResolvesToTheSourceItsLineNames(t *testing.T) {
	t.Parallel()
	database := parentDatabase(t)
	ctx := context.Background()
	document := newParentDocument(t, database, "COPY", "notes")
	alice := model.Actor{Kind: "user", ID: "alice"}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the sources: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	first := insertScopeAsk(t, tx, document.issue, "", nil)
	second := insertScopeAsk(t, tx, document.issue, "", nil)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the sources: %v", err)
	}
	markdown := `:::ask{#c copied_from="` + second + `"}` + "\nWhich?\n:::\n\n:::ask{#d}\nWhich too?\n:::\n"
	version := renderTypedVersion(t, markdown)
	record := document.writeVersion(t, 1, version.markdown, alice)
	commitIndex(t, database.Pool, func(tx pgx.Tx) (graphstore.Uncaused, error) {
		_, _, write, err := IndexBlocks(ctx, tx, versions.HeadForm, document.artifact, 1, record.at, version.markdown, version.blocks, version.located, version.pointers, text.Origins{}, TypedFacts{})
		for _, block := range []string{"c", "d"} {
			write.Tuples = append(write.Tuples, graphstore.UncausedTuple{Tuple: graphstore.Tuple{
				FromKind: BlockNodeKind, FromID: document.address(block), Kind: graphstore.TupleCopiedFrom,
				ToKind: graphstore.KindAsk, ToID: first, At: record.at, Who: alice, Asserted: true,
			}})
		}
		return write, err
	}, record.event)

	ref := func(ask string) text.Ref {
		return text.Extract("dispatch://"+document.issue+"/ask/"+ask, text.Origins{})[0]
	}
	for _, read := range []struct {
		name string
		ctx  context.Context
		want map[string]text.Ref
	}{
		{"the stored version", ctx, map[string]text.Ref{"c": ref(first), "d": ref(first)}},
		{"the queued version", WithPending(ctx, queuedDocument{id: document.artifact, markdown: markdown}), map[string]text.Ref{"c": ref(second), "d": ref(first)}},
	} {
		got, err := questionMap(read.ctx, database.Pool, nil, document.artifact, NewQuestionBlocksCache())
		if err != nil {
			t.Fatalf("the question map of %s: %v", read.name, err)
		}
		if !reflect.DeepEqual(got.Questions, read.want) {
			t.Errorf("the question map of %s = %#v; want %#v", read.name, got.Questions, read.want)
		}
	}
}

// walkedCommentScope is an iterative walk of a comment's chain of parents, kept here as
// the oracle the single recursive scope statement must agree with on every shape.
func walkedCommentScope(ctx context.Context, q store.Queryer, who *model.Actor, id string) (string, error) {
	seen := map[string]struct{}{}
	for {
		if _, loops := seen[id]; loops {
			return "", nil
		}
		seen[id] = struct{}{}
		own, parent, spec, err := walkedCommentScopeRow(ctx, q, who, id)
		if err != nil {
			return "", err
		}
		scope, next, resolved := scopeStep(own, parent, spec)
		if resolved {
			return scope, nil
		}
		id = next
	}
}

func walkedCommentScopeRow(ctx context.Context, q store.Queryer, who *model.Actor, id string) (own, parent, spec *string, err error) {
	var ownVisible, specVisible bool
	var args queryArgs
	key := args.param(id)
	query := commentScopeSelect + `, ` + args.visible(who, "artifact", `own.ref_key`) + `, ` + args.visible(who, "artifact", `cs.ref_key`) + `
		from comments c ` + commentOwnScopeJoin + ` ` + commentSpecJoin + `
		left join artifacts own on own.id = ` + commentOwnScope + `
		where c.id = ` + key + args.andVisible(who, "comment", `c.id::text`)
	err = q.QueryRow(ctx, query, args.values...).Scan(&own, &parent, &spec, &ownVisible, &specVisible)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("walk the scope of comment %s: %w", id, err)
	}
	none := ""
	if own != nil && !ownVisible {
		own = &none
	}
	if spec != nil && !specVisible {
		spec = &none
	}
	return own, parent, spec, nil
}

// The recursive scope statement and the iterative walk answer the same document (or none)
// for both alice and bob across every reply-chain shape: depths 1, 5 and 50 with no earlier own
// scope; a document named at depth 3; a reply to an ask at the root; a reply to an ask naming no
// document on an issue with no spec, below a comment that names a document; a middle comment and
// an own document reserved for alice (where a hidden own document must stop the walk as none
// rather than falling through to a visible ancestor); a cycle; a missing parent; an issue with no
// spec; and cross-owner chains (a middle comment on another issue, and a reply to
// an ask of another issue), where the statement also reports that the walk left the source's
// owner. Each call sends exactly one statement.
func TestTheCommentScopeStatementAgreesWithTheWalk(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Drop the reply_to FK inside this rolled-back transaction before inserting comments so the
	// missing-parent shape below can point at a nonexistent comment without pending trigger events.
	if _, err := tx.Exec(ctx, `alter table comments drop constraint comments_reply_to_fkey`); err != nil {
		t.Fatalf("drop reply_to fk: %v", err)
	}

	createReferenceProject(t, tx, "ACME")
	createReferenceIssue(t, tx, "ACME-1", "ACME")
	createReferenceProject(t, tx, "BETA")
	createReferenceIssue(t, tx, "BETA-1", "BETA")
	createReferenceProject(t, tx, "NOSPEC")
	createReferenceIssue(t, tx, "NOSPEC-1", "NOSPEC")

	spec := insertScopeDocument(t, tx, "ACME-1", "spec", true)
	notes := insertScopeDocument(t, tx, "ACME-1", "notes", false)
	secretDoc := insertScopeDocument(t, tx, "ACME-1", "secret", false)
	var secretRefKey string
	if err := tx.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`, secretDoc).Scan(&secretRefKey); err != nil {
		t.Fatalf("read secret ref_key: %v", err)
	}
	reserveForAuthor(t, tx, "artifact", secretRefKey)

	spec2 := insertScopeDocument(t, tx, "BETA-1", "spec", true)
	notes2 := insertScopeDocument(t, tx, "BETA-1", "notes", false)
	nospecDoc := insertScopeDocument(t, tx, "NOSPEC-1", "notes", false)

	insertComment := func(issueKey string, anchor, askID, replyTo *string) string {
		return insertScopeRow(t, tx, "comment", `
			insert into comments (issue_key, author, body, anchor, ask_id, reply_to)
			values ($1, '{"kind":"user","id":"alice"}', 'c',
			        case when $2::text is not null then jsonb_build_object('artifact_id', $2::text, 'mark_id', 'm') end,
			        $3::uuid, $4::uuid)
			returning id::text
		`, issueKey, anchor, askID, replyTo)
	}

	// 1. Plain reply chain of depth 50 with no earlier own scope (falls back to ACME-1's spec).
	plainChain := make([]string, 51)
	plainChain[0] = insertComment("ACME-1", nil, nil, nil)
	for depth := 1; depth <= 50; depth++ {
		plainChain[depth] = insertComment("ACME-1", nil, nil, &plainChain[depth-1])
	}

	// 2. Document named at depth 3 (above depth 3 resolves to spec; at/below resolves to notes).
	midDocChain := make([]string, 6)
	midDocChain[0] = insertComment("ACME-1", nil, nil, nil)
	for depth := 1; depth <= 5; depth++ {
		var anchor *string
		if depth == 3 {
			anchor = &notes
		}
		midDocChain[depth] = insertComment("ACME-1", anchor, nil, &midDocChain[depth-1])
	}

	// 3. Reply to an ask at the root.
	rootAsk := insertScopeBlockAsk(t, tx, "ACME-1", notes, "q-root")
	askRoot := insertComment("ACME-1", nil, &rootAsk, nil)
	askRootReply := insertComment("ACME-1", nil, nil, &askRoot)

	// 4. Reply to an ask naming no document, on an issue with no spec, below a comment that names
	// a document: the walk must go on past the ask to the parent comment's document.
	nospecAsk := insertScopeAsk(t, tx, "NOSPEC-1", "", nil)
	nospecRoot := insertComment("NOSPEC-1", &nospecDoc, nil, nil)
	nospecPastAsk := insertComment("NOSPEC-1", nil, &nospecAsk, &nospecRoot)
	nospecPastAskChild := insertComment("NOSPEC-1", nil, nil, &nospecPastAsk)

	// 5. Middle comment reserved for alice (bob stops at it as none; alice reaches notes).
	hiddenMidChain := make([]string, 5)
	hiddenMidChain[0] = insertComment("ACME-1", &notes, nil, nil)
	for depth := 1; depth <= 4; depth++ {
		hiddenMidChain[depth] = insertComment("ACME-1", nil, nil, &hiddenMidChain[depth-1])
	}
	reserveForAuthor(t, tx, "comment", hiddenMidChain[2])

	// 6. Own document reserved for alice, below a visible ancestor naming notes: for bob the
	// hidden own document must end the walk as none, never falling through to notes.
	hiddenOwnRoot := insertComment("ACME-1", &notes, nil, nil)
	hiddenOwnMid := insertComment("ACME-1", &secretDoc, nil, &hiddenOwnRoot)
	hiddenOwnLeaf := insertComment("ACME-1", nil, nil, &hiddenOwnMid)

	// 7. Cycles: self-loop and 2-node loop with a child pointing into it.
	selfLoop := insertScopeRow(t, tx, "self-loop", `
		insert into comments (id, issue_key, author, body, reply_to)
		values ('6f1c1f39-3d43-4b8e-9d0a-2f0d6c5b7a11', 'ACME-1', '{"kind":"user","id":"alice"}', 'loop', '6f1c1f39-3d43-4b8e-9d0a-2f0d6c5b7a11')
		returning id::text
	`)
	cycleA := insertComment("ACME-1", nil, nil, nil)
	cycleB := insertComment("ACME-1", nil, nil, &cycleA)
	if _, err := tx.Exec(ctx, `update comments set reply_to = $1::uuid where id = $2::uuid`, cycleB, cycleA); err != nil {
		t.Fatalf("close cycle: %v", err)
	}
	cycleTail := insertComment("ACME-1", nil, nil, &cycleB)

	// 8. Missing parent (the FK was dropped above inside this rolled-back transaction).
	ghostParent := "00000000-0000-4000-8000-0000000000ff"
	missingParent := insertComment("ACME-1", nil, nil, &ghostParent)
	missingParentChild := insertComment("ACME-1", nil, nil, &missingParent)

	// 9. Issue with no spec and no own document anywhere in the chain.
	nospecPlainRoot := insertComment("NOSPEC-1", nil, nil, nil)
	nospecPlainReply := insertComment("NOSPEC-1", nil, nil, &nospecPlainRoot)

	// 10. Cross-owner chains:
	// (a) middle comment given another issue (BETA-1), root on ACME-1 anchored to notes.
	crossMidRoot := insertComment("ACME-1", &notes, nil, nil)
	crossMid := insertComment("BETA-1", nil, nil, &crossMidRoot)
	crossMidLeaf := insertComment("ACME-1", nil, nil, &crossMid)
	// (b) root on BETA-1 with no own scope (falls back to BETA-1's spec2), leaf on ACME-1.
	crossRoot := insertComment("BETA-1", nil, nil, nil)
	crossRootLeaf := insertComment("ACME-1", nil, nil, &crossRoot)
	// (c) reply on ACME-1 to a block ask of BETA-1 (on notes2), and to a documentless ask of BETA-1 (spec2).
	otherBlockAsk := insertScopeBlockAsk(t, tx, "BETA-1", notes2, "q-other")
	otherIssueAsk := insertScopeAsk(t, tx, "BETA-1", "", nil)
	crossBlockAskReply := insertComment("ACME-1", nil, &otherBlockAsk, nil)
	crossIssueAskReply := insertComment("ACME-1", nil, &otherIssueAsk, nil)

	type shape struct {
		name         string
		id           string
		ownerIssue   string
		crossedOwner bool
		wantAlice    string
		wantBob      string
	}
	shapes := []shape{
		{"depth 1 plain chain", plainChain[1], "ACME-1", false, spec, spec},
		{"depth 5 plain chain", plainChain[5], "ACME-1", false, spec, spec},
		{"depth 50 plain chain", plainChain[50], "ACME-1", false, spec, spec},
		{"document named at depth 3 (leaf at 5)", midDocChain[5], "ACME-1", false, notes, notes},
		{"document named at depth 3 (at 3)", midDocChain[3], "ACME-1", false, notes, notes},
		{"document named at depth 3 (above at 2)", midDocChain[2], "ACME-1", false, spec, spec},
		{"reply to an ask at the root (root)", askRoot, "ACME-1", false, notes, notes},
		{"reply to an ask at the root (child)", askRootReply, "ACME-1", false, notes, notes},
		{"reply to documentless ask on no-spec issue below anchored parent", nospecPastAsk, "NOSPEC-1", false, nospecDoc, nospecDoc},
		{"child of reply past documentless ask", nospecPastAskChild, "NOSPEC-1", false, nospecDoc, nospecDoc},
		{"middle comment reserved for alice", hiddenMidChain[4], "ACME-1", false, notes, ""},
		{"own document reserved for alice (direct)", hiddenOwnMid, "ACME-1", false, secretDoc, ""},
		{"own document reserved for alice (child must not fall through)", hiddenOwnLeaf, "ACME-1", false, secretDoc, ""},
		{"self-loop", selfLoop, "ACME-1", false, "", ""},
		{"2-node cycle", cycleA, "ACME-1", false, "", ""},
		{"tail into 2-node cycle", cycleTail, "ACME-1", false, "", ""},
		{"missing parent", missingParent, "ACME-1", false, "", ""},
		{"child of missing parent", missingParentChild, "ACME-1", false, "", ""},
		{"issue with no spec", nospecPlainReply, "NOSPEC-1", false, "", ""},
		{"cross-owner middle comment", crossMidLeaf, "ACME-1", true, notes, notes},
		{"cross-owner root comment", crossRootLeaf, "ACME-1", true, spec2, spec2},
		{"reply to block ask of another issue", crossBlockAskReply, "ACME-1", true, notes2, notes2},
		{"reply to issue ask of another issue", crossIssueAskReply, "ACME-1", true, spec2, spec2},
	}

	readers := []struct {
		name  string
		actor model.Actor
		want  func(shape) string
	}{
		{"alice", privateAuthor, func(s shape) string { return s.wantAlice }},
		{"bob", privateReader, func(s shape) string { return s.wantBob }},
	}

	for _, s := range shapes {
		for _, reader := range readers {
			t.Run(s.name+"/"+reader.name, func(t *testing.T) {
				oracle, err := walkedCommentScope(ctx, tx, &reader.actor, s.id)
				if err != nil {
					t.Fatalf("walk oracle: %v", err)
				}
				wantDoc := reader.want(s)
				if oracle != wantDoc {
					t.Fatalf("control: oracle answered %q, want %q", oracle, wantDoc)
				}
				recorder := &statementRecorder{Queryer: tx}
				meta, err := ScopeOf(ctx, recorder, reader.actor, "comment", s.id)
				if err != nil {
					t.Fatalf("ScopeOf: %v", err)
				}
				if len(recorder.statements) != 1 {
					t.Errorf("ScopeOf sent %d statements, want 1", len(recorder.statements))
				}
				if meta.Document != oracle {
					t.Errorf("ScopeOf document = %q, walk oracle = %q", meta.Document, oracle)
				}
				if meta.OwnerIssueKey != s.ownerIssue {
					t.Errorf("ScopeOf OwnerIssueKey = %q, want %q", meta.OwnerIssueKey, s.ownerIssue)
				}
				if meta.CrossedOwner != s.crossedOwner {
					t.Errorf("ScopeOf CrossedOwner = %v, want %v", meta.CrossedOwner, s.crossedOwner)
				}
			})
		}
	}
}
