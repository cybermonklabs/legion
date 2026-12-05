package refs

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	// An issue room: the plan is edited in it, and its block q2 is a fragment block of the plan,
	// whose ask the room's settlement keys by the room's tree artifact (AskBlockDocumentSQL).
	plan := insertScopeDocument(t, tx, "ACME-1", "plan", false)
	room := insertScopeRow(t, tx, "the issue's tree", `
		with tree as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('ACME-1', 'ACME', 'tree', 'tree', 'file', false, '{"kind":"user","id":"alice"}')
			returning id
		), held as (
			insert into issue_trees (issue_key, artifact_id) select 'ACME-1', id from tree
		)
		select id::text from tree
	`)
	if _, err := tx.Exec(ctx, `insert into document_rooms (artifact_id, room) values ($1, $2)`, plan, room); err != nil {
		t.Fatalf("put the plan in the issue's room: %v", err)
	}
	if _, err := tx.Exec(ctx, `insert into issue_room_blocks (tree_artifact_id, block_id, document_id) values ($1, 'q2', $2)`,
		room, plan); err != nil {
		t.Fatalf("place the plan's block in the room: %v", err)
	}

	blockAsk := insertScopeBlockAsk(t, tx, "ACME-1", notes, "q1")
	roomBlockAsk := insertScopeBlockAsk(t, tx, "ACME-1", room, "q2")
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
		{"a version of a document edited in an issue room", Target{"artifact", plan}, plan},
		{"the issue room's tree's version", Target{"artifact", room}, room},
		{"a block ask", Target{"ask", blockAsk}, notes},
		{"a block ask of an issue room's fragment", Target{"ask", roomBlockAsk}, plan},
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
	want := map[string][]Target{spec: {}, notes: {}, project: {}, plan: {}, room: {}}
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

func (q queuedDocument) PendingDocument(string) (DocumentAddress, bool) {
	return DocumentAddress{}, false
}

func (q queuedDocument) PendingRoom(string) (string, bool) { return "", false }

func (q queuedDocument) PendingAuthors(string, int) ([]model.Actor, bool) { return nil, false }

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
	defer tx.Rollback(ctx)
	first := insertScopeAsk(t, tx, document.issue, "", nil)
	second := insertScopeAsk(t, tx, document.issue, "", nil)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the sources: %v", err)
	}
	markdown := `:::ask{#c copied_from="` + second + `"}` + "\nWhich?\n:::\n\n:::ask{#d}\nWhich too?\n:::\n"
	version := renderTypedVersion(t, markdown)
	record := document.writeVersion(t, 1, version.markdown, alice)
	commitIndex(t, database.Pool, func(tx pgx.Tx) (graphstore.Uncaused, error) {
		_, _, write, _, err := IndexBlocks(ctx, tx, document.artifact, OneVersion(document.artifact, 1, record.at), version.markdown, version.blocks, version.located, version.pointers, text.Origins{}, TypedFacts{})
		for _, block := range []string{"c", "d"} {
			write.State(graphstore.UncausedTuple{Tuple: graphstore.Tuple{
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
		got, err := questionMap(read.ctx, database.Pool, nil, document.artifact)
		if err != nil {
			t.Fatalf("the question map of %s: %v", read.name, err)
		}
		if !reflect.DeepEqual(got, read.want) {
			t.Errorf("the question map of %s = %#v; want %#v", read.name, got, read.want)
		}
	}
}
