package refs

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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
		if got != shape.scope {
			t.Errorf("scope of %s = %q; want %q", shape.name, got, shape.scope)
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
	if got, err := ScopeOf(ctx, tx, model.Actor{}, "comment", "c1"); err != nil || got != "" {
		t.Fatalf("scope of a source that is not a uuid = %q, %v; want none", got, err)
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
		return scope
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

	for _, reader := range []struct {
		name string
		who  model.Actor
		// author is true of the reader the fixture's reserved nodes are reserved for.
		author bool
	}{
		{"the author", privateAuthor, true},
		{"another person", privateReader, false},
		{"every reader", model.Actor{}, false},
	} {
		t.Run(reader.name, func(t *testing.T) {
			credential := VisibilityArg(reader.who)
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
			for _, shape := range shapes {
				want := shape.scope
				if shape.reserved && !reader.author {
					want = ""
				}
				reference := scalar(t, reader.who, shape.Target)
				if reference != want {
					t.Errorf("ScopeOf answers %q for %s; want %q, or the fixture decides nothing", reference, shape.name, want)
				}
				if got := mixed[shape.Target]; got != reference {
					t.Errorf("ScopeColumnByKind answers %q for %s; ScopeOf answers %q", got, shape.name, reference)
				}
				if got := single[shape.Target]; got != reference {
					t.Errorf("ScopeColumn answers %q for %s; ScopeOf answers %q", got, shape.name, reference)
				}
			}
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
		for _, source := range spelled {
			reference := scalar(t, model.Actor{}, Target{"comment", source.id})
			if reference != source.scope {
				t.Errorf("ScopeOf answers %q for the comment written %q; want %q, or the fixture decides nothing", reference, source.id, source.scope)
			}
			if got, read := scopes[Target{"comment", source.id}]; !read || got != reference {
				t.Errorf("ScopeColumnByKind answers %q for the comment written %q; ScopeOf answers %q", got, source.id, reference)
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
		if stored != shape.scope {
			t.Errorf("scope of the stored %s = %q; want %q", shape.name, stored, shape.scope)
		}
		if pending != stored {
			t.Errorf("pending scope of %s = %q; the stored row's is %q", shape.name, pending, stored)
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
		got, err := QuestionMap(ctx, tx, model.Actor{}, doc)
		if err != nil {
			t.Fatalf("question map of %s: %v", doc, err)
		}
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

	got, err := QuestionMap(ctx, tx, model.Actor{}, spec)
	if err != nil {
		t.Fatalf("question map of the spec: %v", err)
	}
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
			got, err := questionMap(WithPending(ctx, row.queued), recorder, nil, row.queued.id)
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
			if len(got) != len(row.want) || len(row.want) > 0 && !reflect.DeepEqual(got, row.want) {
				t.Errorf("question map of %s = %#v; want %#v", row.queued.id, got, row.want)
			}
		})
	}
}
