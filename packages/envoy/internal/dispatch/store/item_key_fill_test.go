package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestItemsWrittenOnAProjectDocumentTakeItsKey(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "seed the project document", citingWorld...)

	for _, item := range []struct{ table, insert string }{
		{"asks", `insert into asks (artifact_id, author, question)
			select id, '{"kind":"user","id":"alice"}', 'Which?' from artifacts where ref_key = 'PUB/linking'
			returning id::text`},
		{"comments", `insert into comments (artifact_id, author, body)
			select id, '{"kind":"user","id":"alice"}', 'Looks right.' from artifacts where ref_key = 'PUB/linking'
			returning id::text`},
	} {
		t.Run(item.table, func(t *testing.T) {
			id := insertReturningID(t, database, item.insert)
			var project string
			var owner *string
			// Read the whole row so the old schema reports a missing key at the assertion.
			if err := database.Pool.QueryRow(ctx, `
				select coalesce(to_jsonb(item)->>'project_key', '<null>'), to_jsonb(item)->>'owner'
				from `+item.table+` item where id = $1::uuid`, id).Scan(&project, &owner); err != nil {
				t.Fatalf("read the inserted row on PUB/linking: %v", err)
			}
			if project != "PUB" {
				t.Errorf("row on PUB/linking stored project_key %q, want \"PUB\"", project)
			}
			if owner != nil {
				t.Errorf("row on PUB/linking stored owner %q, want null", *owner)
			}
		})
	}
}

var itemKeyColumns = []string{"project_key", "owner", "parties"}
var itemSeeds = itemKeySeeds()

func itemKeySeeds() []keySeed {
	var seeds []keySeed
	for i, parent := range append([]keyDocument{{want: []string{"PUB", keyNull, keyNull}}}, keyDocuments...) {
		issue, artifact, list := "'PUB-1'", "null", "issue_key = 'PUB-1'"
		if parent.ref != "" {
			artifact = "(select id from artifacts where ref_key = '" + parent.ref + "')"
			issue, list = "null", "artifact_id = "+artifact
		}
		postParent := parent
		postParent.want = slices.Clone(parent.want)
		if parent.want[2] == keyNull {
			postParent.want[2] = "{person:alice}"
		} else {
			postParent.want[2] = "{session:ses_doc_unplaced,person:alice}"
		}
		for _, kind := range []string{"ask", "comment"} {
			id := fmt.Sprintf("'61680000-0000-4000-8000-%012d'", 100+i)
			if kind == "comment" {
				id = fmt.Sprintf("'61680000-0000-4000-8000-%012d'", 200+i)
			}
			post := keySeed{
				table: kind + "s", keys: itemKeyColumns, want: postParent.want, unmoved: parent.unmoved,
				insert: insertKeyItem(kind, id, issue, artifact), where: "id = " + id,
				update: fmt.Sprintf("update %ss set %s = 'Edited words.', edited_at = now() where id = %s", kind, itemTextColumn(kind), id),
			}
			children := itemChildSeeds(kind, id, i, postParent)
			for _, row := range children {
				if row.table == "comment_blocks" || row.table == "answer_agreements" {
					post.children = append(post.children, keyChild{
						statements: []string{"delete from " + row.table + " where " + row.where, row.insert},
						table:      row.table, where: row.where, keys: row.keys, want: row.want,
					})
				}
			}
			seeds = append(seeds, post)
			seeds = append(seeds, children...)
			if kind == "comment" {
				mark := fmt.Sprintf("select public.comment_list_mark(%s, %s, %s)", issue, artifact, id)
				for _, marked := range []struct{ table, where string }{
					{"comment_watermarks", list},
					{"comment_list_marks", list + " and comment_id = " + id},
				} {
					seeds = append(seeds, keySeed{
						table: marked.table, keys: itemKeyColumns, want: parent.want, unmoved: parent.unmoved,
						insert: mark, where: marked.where, update: mark,
					})
				}
			}
		}
		bump := fmt.Sprintf("select public.question_owner_bump(%s, %s)", issue, artifact)
		seeds = append(seeds, keySeed{
			table: "question_owner_revisions", keys: itemKeyColumns, want: parent.want, unmoved: parent.unmoved,
			insert: bump, where: list, update: bump,
		})
		if parent.ref != "" {
			seeds = append(seeds, keySeed{
				table: "definitions", keys: []string{"project", "owner", "parties"}, want: parent.want, unmoved: parent.unmoved,
				insert: "insert into definitions (id, person, artifact_id, words) values (gen_random_uuid(), 'alice', " + artifact + ", array['one'])",
				where:  list, update: "update definitions set failure = 'failed' where " + list,
			})
		}
	}
	return seeds
}

func itemTextColumn(kind string) string {
	if kind == "comment" {
		return "body"
	}
	return "question"
}

func insertKeyItem(kind, id, issue, artifact string) string {
	return fmt.Sprintf(`insert into %ss (id, issue_key, artifact_id, author, %s)
		values (%s, %s, %s, '{"kind":"user","id":"alice"}', 'Original words.')`, kind, itemTextColumn(kind), id, issue, artifact)
}

func insertItemBlockRef(kind, id, block, targetKind, targetID string) string {
	return fmt.Sprintf(`insert into %s_block_refs (%s_id, block_id, from_node, to_kind, to_id)
		values (%s, '%s', '%s/' || (%s)::uuid::text || '#%s', '%s', %s)`,
		kind, kind, id, block, kind, id, block, targetKind, targetID)
}

func itemChildSeeds(kind, id string, index int, parent keyDocument) []keySeed {
	column := kind + "_id"
	where := column + " = " + id
	row := func(table, insert, set string) keySeed {
		return keySeed{
			table: table, keys: itemKeyColumns, want: parent.want, unmoved: parent.unmoved,
			insert: insert, where: where, update: "update " + table + " set " + set + " where " + where,
		}
	}
	blockType := "question"
	if kind == "comment" {
		blockType = "paragraph"
	}
	blocks := row(kind+"_blocks", fmt.Sprintf(`insert into %s_blocks
		(%s, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
		values (%s, 'b1', '%s/' || (%s)::uuid::text || '#b1', 0, '%s', 'hash', 'Original words.', now(), 1, now())`,
		kind, column, id, kind, id, blockType), "excerpt = 'Indexed words.'")
	texts := row(kind+"_block_texts", fmt.Sprintf(`insert into %s_block_texts (%s, block_id, revision, text)
		values (%s, 'b1', 1, 'Original words.')`, kind, column, id), "text = 'Indexed words.'")
	state := row(kind+"_block_state", fmt.Sprintf(`insert into %s_block_state (%s, owed_at)
		values (%s, now()) on conflict (%s) do nothing`, kind, column, id, column), "owed_at = null")
	ref := row(kind+"_block_refs", insertItemBlockRef(kind, id, "b1", "document", "'PRIV/notes'"), "source_seq = 7")
	ref.keys = append(slices.Clone(ref.keys), "target_project_key")
	ref.want = append(slices.Clone(ref.want), "PRIV")
	rows := []keySeed{blocks, texts, state, ref}
	if kind == "comment" {
		return append(rows,
			row("comment_deliveries", `insert into comment_deliveries (comment_id, target, attempt, delivery, state)
				values (`+id+`, 'session:ses_placed', 1, 'btw', 'pending')`, "state = 'sent'"),
			row("comment_fallback_copies", `insert into comment_fallback_copies (comment_id, destination, event_id, session_id)
				values (`+id+`, 'session:ses_placed', 1, 'ses_placed')`, "attempt_count = attempt_count + 1"),
			row("comment_mentions", `insert into comment_mentions (comment_id, target, delivery)
				values (`+id+`, 'session:ses_placed', 'btw')`, "resolved_session_id = 'ses_placed'"),
			row("comment_thread_follows", `insert into comment_thread_follows (comment_id, session_id, follows)
				values (`+id+`, 'ses_placed', true)`, "follows = false"),
		)
	}
	definition := row("definitions", `insert into definitions (id, person, ask_id, words)
		values (gen_random_uuid(), 'alice', `+id+`, array['one'])`, "failure = 'failed'")
	definition.keys = []string{"project", "owner", "parties"}
	return append(rows,
		row("answer_agreements", fmt.Sprintf(`insert into answer_agreements (login, ask_id, answer_event_id, answer_at)
			values ('alice', %s, %d, now())`, id, index+1), "session = 'ses_placed'"),
		row("ask_followers", `insert into ask_followers (ask_id, session_id)
			values (`+id+`, 'ses_placed')`, "since = now()"),
		row("ask_rewrites", `insert into ask_rewrites (ask_id, run, state, asked_by, original)
			values (`+id+`, gen_random_uuid(), 'rewriting', '{"kind":"user","id":"alice"}', '{}')`,
			"state = 'rewritten', finished_at = now()"),
		row("user_ask_snooze", `insert into user_ask_snooze (ask_id, login, snoozed_until)
			values (`+id+`, 'alice', now() + interval '1 hour')`, "snoozed_until = now() + interval '2 hours'"),
		definition,
	)
}

func checkSessionItemRekeys(t *testing.T, ctx context.Context, database *Store) {
	t.Helper()
	for _, step := range []struct {
		name, statement string
		project         string
	}{
		{"after the tie", `insert into session_owners (session_id, login) values ('ses_doc_unplaced', 'bob')`,
			keyNull},
		{"after the placement", `insert into agent_sessions (id, project_key) values ('ses_doc_unplaced', 'PRIV')`,
			"PRIV"},
	} {
		keyExec(t, ctx, database.Pool, step.name, step.statement)
		for _, row := range itemSeeds {
			if row.want[1] != "session:ses_doc_unplaced" {
				continue
			}
			want := slices.Clone(row.want)
			if step.project != keyNull {
				want[0], want[1] = step.project, keyNull
				// The unplaced session was a fallback, not a stored party.
				// Keep the post's explicit author, but give no party to owner marks.
				switch want[2] {
				case "{session:ses_doc_unplaced,person:alice}":
					want[2] = "{person:alice}"
				case "{session:ses_doc_unplaced}":
					want[2] = keyNull
				default:
					t.Fatalf("no placement expectation for %s parties %s", row.table, want[2])
				}
			}
			if got := readKeys(t, ctx, database.Pool, row.table, row.where, row.keys); !slices.Equal(got, want) {
				t.Errorf("%s: %s row on the session's file stores %v, want %v", step.name, row.table, got, want)
			}
		}
	}
	checkCensus(t, ctx, database, "after the item session was tied and placed")
}

func TestAnUnstampedCommentAndItsCopiesDoNotFollowALaterPersonTie(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	seedItemRaceFile(t, ctx, database)
	const old = "'61680000-0000-4000-8000-000000000841'"
	const legacy = "'61680000-0000-4000-8000-000000000842'"
	const noWriter = "'61680000-0000-4000-8000-000000000844'"
	const session = "session:ses_item_key"
	keyExec(t, ctx, database.Pool, "record the file's separate explicit party",
		`update artifacts set parties = array_append(parties, 'person:file-party') where id = `+itemRaceFile)
	comment := func(id, author string) string {
		return `insert into comments (id, artifact_id, author, body) values (` +
			id + `, ` + itemRaceFile + `, ` + author + `, 'Comment left by an older writer.')`
	}
	body := func(id string) string {
		return `insert into comment_block_texts (comment_id, block_id, revision, text)
			values (` + id + `, 'b1', 1, 'Comment left by an older writer.')`
	}
	const explicit = `'{"kind":"user","id":"alice"}'`
	keyExec(t, ctx, database.Pool, "seed the old comment and its owned body", comment(old, explicit), body(old))
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	keyExec(t, ctx, tx, "seed what the pre-key writer left", `set local session_replication_role = replica`,
		comment(legacy, explicit), body(legacy), comment(noWriter, `'{"kind":"deployment","id":""}'`), body(noWriter))
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	check := func(phase, id, project, owner, parties string) {
		t.Helper()
		for _, row := range []struct{ table, predicate string }{
			{"comments", "id = " + id}, {"comment_block_texts", "comment_id = " + id + ` and block_id = 'b1' and revision = 1`},
		} {
			want := []string{project, owner, parties}
			if got := readKeys(t, ctx, database.Pool, row.table, row.predicate, itemKeyColumns); !slices.Equal(got, want) {
				t.Errorf("%s: %s %s keys = %v, want %v", phase, row.table, id, got, want)
			}
		}
	}
	const explicitParties = "{session:ses_item_key,person:file-party,person:alice}"
	const fileParties = "{session:ses_item_key,person:file-party}"
	check("before the tie (explicit writer)", old, keyNull, session, explicitParties)
	if t.Failed() {
		t.FailNow()
	}
	check("before fill (old writer's row)", legacy, keyNull, keyNull, keyNull)
	keyExec(t, ctx, database.Pool, "tie a different person after the historical write",
		`insert into session_owners (session_id, login) values ('ses_item_key', 'bob')`)
	check("after the tie (old row)", old, keyNull, session, explicitParties)
	keyExec(t, ctx, database.Pool, "write a current child of the historical comment after the tie",
		`insert into comment_block_texts (comment_id, block_id, revision, text)
		 values (`+old+`, 'b2', 2, 'A new block of the old comment.')`)
	checkCurrentChild := func(phase, project, owner, parties string) {
		t.Helper()
		want := []string{project, owner, parties, "A new block of the old comment."}
		got := readKeys(t, ctx, database.Pool, "comment_block_texts", "comment_id = "+old+` and block_id = 'b2' and revision = 2`,
			[]string{"project_key", "owner", "parties", "text"})
		if !slices.Equal(got, want) {
			t.Errorf("%s: current comment child keys and text = %v, want %v", phase, got, want)
		}
	}
	checkCurrentChild("after the tie", keyNull, session, explicitParties)
	if err := FillKeys(ctx, database, keyTestLog); err != nil {
		t.Fatalf("fill what the older writer left: %v", err)
	}
	check("after fill (old writer's row)", legacy, keyNull, session, explicitParties)
	check("after fill (no writer evidence)", noWriter, keyNull, session, fileParties)
	keyExec(t, ctx, database.Pool, "place the real session", itemRacePlace)
	const placedExplicitParties = "{person:file-party,person:alice}"
	for _, id := range []string{old, legacy} {
		check("after placement", id, "PRIV", keyNull, placedExplicitParties)
	}
	checkCurrentChild("after placement", "PRIV", keyNull, placedExplicitParties)
	check("after placement (no writer evidence)", noWriter, "PRIV", keyNull, "{person:file-party}")
	checkCensusOf(t, ctx, database, "after filling and placing the historical comments", "comments", "comment_block_texts")
}

func TestAnAgreementUsesItsMarkedAnswerAndNotItsAsksLaterAnswer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "write a supported project-document ask and its marked answer",
		citingWorld[0], citingWorld[1],
		`insert into asks (id, artifact_id, author, asked_of, question, state, answer)
			select '61680000-0000-4000-8000-000000000845', id,
				'{"kind":"session","id":"ses_answer_writer"}', 'carol', 'Which?', 'answered',
				jsonb_build_object('user', 'old-answerer', 'at', now(), 'selected', '[]'::jsonb)
			from artifacts where ref_key = 'PUB/linking'`)
	const ask = "'61680000-0000-4000-8000-000000000845'"
	var eventID int64
	if err := database.Pool.QueryRow(ctx, `insert into events (artifact_id, seq, type, actor, payload, notify)
		select artifact_id, 1, 'ask.answered', '{"kind":"user","id":"old-answerer"}',
			jsonb_build_object('id', id, 'answer', answer), false
		from asks where id = `+ask+`
		returning id`).Scan(&eventID); err != nil {
		t.Fatalf("write the marked answer's event: %v", err)
	}
	keyExec(t, ctx, database.Pool, "mark the recorded answer and a legacy answer whose source event is gone",
		fmt.Sprintf(`insert into answer_agreements (login, ask_id, answer_event_id, answer_at)
			select 'reader', id, e.event, (answer->>'at')::timestamptz
			from asks cross join (values (%d::bigint), (-1)) e(event) where id = %s`, eventID, ask),
		`insert into ask_block_texts (ask_id, block_id, revision, text) values (`+ask+`, 'b1', 1, 'Which?')`)
	check := func(phase, project, addressee, answerer string) {
		t.Helper()
		for _, row := range []struct {
			table, predicate, parties string
		}{
			{"asks", "id = " + ask, "{person:" + addressee + ",person:" + answerer + ",session:ses_answer_writer}"},
			{"ask_block_texts", "ask_id = " + ask + ` and block_id = 'b1'`, "{person:" + addressee + ",person:" + answerer + ",session:ses_answer_writer}"},
			{"answer_agreements", fmt.Sprintf("answer_event_id = %d", eventID), "{person:" + addressee + ",person:old-answerer,person:reader,session:ses_answer_writer}"},
			{"answer_agreements", "answer_event_id = -1", "{person:" + addressee + ",person:reader,session:ses_answer_writer}"},
		} {
			want := []string{project, keyNull, row.parties}
			if got := readKeys(t, ctx, database.Pool, row.table, row.predicate, itemKeyColumns); !slices.Equal(got, want) {
				t.Errorf("%s: %s %s keys = %v, want %v", phase, row.table, row.predicate, got, want)
			}
		}
	}
	check("before the tie", "PUB", "carol", "old-answerer")
	keyExec(t, ctx, database.Pool, "change the current answer and addressee after a later tie",
		`insert into session_owners (session_id, login) values ('ses_answer_writer', 'tied-later')`,
		`update asks set asked_of = 'dana', answer = jsonb_build_object('user', 'new-answerer', 'at', now(), 'selected', '[]'::jsonb) where id = `+ask)
	check("after the current answer changed", "PUB", "dana", "new-answerer")
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	keyExec(t, ctx, tx, "leave the supported ask and both agreements unfilled",
		`set local session_replication_role = replica`,
		`update asks set project_key = null, owner = null, parties = null where id = `+ask,
		`update ask_block_texts set project_key = null, owner = null, parties = null where ask_id = `+ask,
		`update answer_agreements set project_key = null, owner = null, parties = null where ask_id = `+ask)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := FillKeys(ctx, database, keyTestLog); err != nil {
		t.Fatal(err)
	}
	check("after fill", "PUB", "dana", "new-answerer")
	keyExec(t, ctx, database.Pool, "move the supported standalone document",
		`update artifacts set project_key = 'PRIV' where ref_key = 'PUB/linking'`)
	check("after the document moves", "PRIV", "dana", "new-answerer")
}

const itemRaceFile = `(select id from artifacts where ref_key = 'agent/ses_item_key/file')`
const itemRacePlace = `update agent_sessions set project_key = 'PRIV' where id = 'ses_item_key'`
const itemRaceAsk = "61680000-0000-4000-8000-000000000301"
const itemRaceComment = "61680000-0000-4000-8000-000000000302"

func seedItemRaceFile(t *testing.T, ctx context.Context, database *Store) {
	t.Helper()
	keyExec(t, ctx, database.Pool, "seed the project and unplaced session's file",
		`insert into projects (key, name, default_assignee) values ('PRIV', 'Private', 'alice')`,
		`insert into agent_sessions (id) values ('ses_item_key')`,
		`insert into artifacts (session_id, slug, name, kind, created_by)
			values ('ses_item_key', 'file', 'file', 'doc', '{"kind":"user","id":"alice"}')`)
}

type itemCitation struct {
	table, where, kind string
}

func seedItemCitations(t *testing.T, ctx context.Context, database *Store, tables ...string) []itemCitation {
	t.Helper()
	seedItemRaceFile(t, ctx, database)
	const sourceAsk = "'61680000-0000-4000-8000-000000000303'"
	const sourceComment = "'61680000-0000-4000-8000-000000000304'"
	const linking = `(select id from artifacts where ref_key = 'PUB/linking')`
	ask, comment := "'"+itemRaceAsk+"'", "'"+itemRaceComment+"'"
	keyExec(t, ctx, database.Pool, "seed citing posts and posts on the unplaced session's file",
		`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"alice"}', 'U0001')`,
		citingWorld[1],
		insertKeyItem("ask", sourceAsk, "null", linking),
		insertKeyItem("comment", sourceComment, "null", linking),
		insertKeyItem("ask", ask, "null", itemRaceFile),
		insertKeyItem("comment", comment, "null", itemRaceFile),
		`insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			values (`+ask+`, 'b1', 'ask/`+itemRaceAsk+`#b1', 0, 'question', 'hash', 'Question.', 1, now())`,
		`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			values (`+comment+`, 'b1', 'comment/`+itemRaceComment+`#b1', 0, 'paragraph', 'hash', 'Paragraph.', 1, now())`)

	var citations []itemCitation
	for _, table := range tables {
		for _, target := range []struct{ kind, id string }{
			{"ask", itemRaceAsk},
			{"comment", itemRaceComment},
			{"ask_block", itemRaceAsk + "#b1"},
			{"ask_part", itemRaceAsk + "#b1"},
			{"comment_block", itemRaceComment + "#b1"},
		} {
			where := fmt.Sprintf("to_kind = '%s' and to_id = '%s'", target.kind, target.id)
			var insert string
			switch table {
			case "block_refs":
				insert = citationOf("PUB/linking", "cite", target.kind, target.id)
			case "ask_block_refs":
				insert = insertItemBlockRef("ask", sourceAsk, "b1", target.kind, "'"+target.id+"'")
			case "comment_block_refs":
				insert = insertItemBlockRef("comment", sourceComment, "b1", target.kind, "'"+target.id+"'")
			case "write_suggestions":
				where = fmt.Sprintf("suggested_kind = '%s' and suggested_id = '%s'", target.kind, target.id)
				insert = fmt.Sprintf(`insert into write_suggestions
					(source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
					values ('issue', 'PUB-1', 'user', 'alice', 'related', 0, '%s', '%s')`, target.kind, target.id)
			default:
				t.Fatalf("no citation fixture for %s", table)
			}
			keyExec(t, ctx, database.Pool, "write the "+table+" citation of "+target.kind, insert)
			citations = append(citations, itemCitation{table, where, target.kind})
		}
	}
	return citations
}

func checkItemCitationTargets(t *testing.T, ctx context.Context, database *Store, stage string, citations []itemCitation, want string) {
	t.Helper()
	for _, citation := range citations {
		if got := readKeys(t, ctx, database.Pool, citation.table, citation.where, []string{"target_project_key"})[0]; got != want {
			t.Errorf("%s: %s citation of %s stores target_project_key %q, want %q", stage, citation.table, citation.kind, got, want)
		}
	}
}

func TestACitationOfAnItemOnAConversationFileFollowsItsSessionsPlacement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	tables := []string{"block_refs", "write_suggestions", "comment_block_refs", "ask_block_refs"}
	citations := seedItemCitations(t, ctx, database, tables...)
	checkItemCitationTargets(t, ctx, database, "before placement", citations, keyNull)
	keyExec(t, ctx, database.Pool, "place the session in PRIV", itemRacePlace)
	checkItemCitationTargets(t, ctx, database, "after placement", citations, "PRIV")
	checkCensusOf(t, ctx, database, "after placement", tables...)
}

func TestTheItemFillReReadsTargetsWrittenBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	tables := []string{"block_refs", "write_suggestions"}
	citations := seedItemCitations(t, ctx, database, tables...)
	const source = `source_kind = 'ask'`
	keyExec(t, ctx, database.Pool, "write a suggestion from the session's ask, after the 4k pass",
		`insert into write_suggestions (source_kind, source_artifact_id, source_ask_id,
			actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_issue_key)
		select 'ask', artifact_id, id, 'user', 'alice', 'related', 0, 'issue', 'PUB-1', 'PUB-1'
		from asks where id = '`+itemRaceAsk+`'`,
		`insert into key_fills (table_name, done_at) values ('write_suggestions_reread', now())`)
	writeWithNoTrigger(t, ctx, database, "place the session before the citation re-read shipped", itemRacePlace)
	checkItemCitationTargets(t, ctx, database, "before the item fill", citations, keyNull)
	if got := readKeys(t, ctx, database.Pool, "write_suggestions", source, []string{"project_key"})[0]; got != keyNull {
		t.Fatalf("before the item fill: the suggestion from the session's ask stores project_key %q, want %q", got, keyNull)
	}
	if err := FillKeys(ctx, database, keyTestLog); err != nil {
		t.Fatalf("FillKeys: %v", err)
	}
	checkItemCitationTargets(t, ctx, database, "after the item fill", citations, "PRIV")
	if got := readKeys(t, ctx, database.Pool, "write_suggestions", source, []string{"project_key"})[0]; got != "PRIV" {
		t.Errorf("after the item fill: the suggestion from the session's ask stores project_key %q, want PRIV", got)
	}
	checkCensusOf(t, ctx, database, "after the item fill", tables...)
}

func TestTheItemPassesKeepAKeyWrittenBesideThem(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ table, pass, targetColumn string }{
		{"block_refs", "item_block_refs_reread", "to_id"},
		{"write_suggestions", "item_write_suggestions_reread", "suggested_id"},
	} {
		t.Run(tt.table, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, latestVersion)
			keyExec(t, ctx, database.Pool, "seed the projects and the ask of PUB-1", citingWorld...)
			keyExec(t, ctx, database.Pool, "seed the ask and its citations",
				`insert into projects (key, name, default_assignee) values ('OTHER', 'Other', 'alice')`,
				`insert into issues (key, project_key, number, title, created_by, rank)
					values ('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"alice"}', 'U0001')`,
				insertKeyItem("ask", "'"+itemRaceAsk+"'", "'PUB-1'", "null"),
				citationOf("PUB/linking", "cite", "ask", itemRaceAsk),
				`insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank,
						suggested_kind, suggested_id, suggested_issue_key)
					values ('issue', 'PUB-1', 'user', 'alice', 'related', 0, 'ask', '`+itemRaceAsk+`', 'PUB-1')`)
			writeWithNoTrigger(t, ctx, database, "leave the old citation keys after a move",
				`update issues set project_key = 'PRIV' where key = 'PUB-1'`)
			keys := []string{"target_project_key"}
			where := tt.targetColumn + " = '" + itemRaceAsk + "'"
			if got := readKeys(t, ctx, database.Pool, tt.table, where, keys)[0]; got != "PUB" {
				t.Fatalf("before the pass and the move: %s holds target_project_key %q, want PUB", tt.table, got)
			}
			index := slices.IndexFunc(keyPasses, func(pass keyFill) bool { return pass.Table == tt.pass })
			if index < 0 {
				t.Fatalf("keyPasses holds no %s pass", tt.pass)
			}
			pass := keyPasses[index]
			// The old block_refs target is PUB, so the PRIV-to-OTHER move's
			// ordinary re-read of PRIV targets will not repair that row.
			commitBeside(t, ctx, database,
				statements(`update issues set project_key = 'OTHER' where key = 'PUB-1'`,
					`update block_refs set target_project_key = 'OTHER' where to_id = '`+itemRaceAsk+`'`),
				func(ctx context.Context) error { return runPass(ctx, database.Pool, pass) },
				func(ctx context.Context, tx pgx.Tx) error {
					// A pass that returned before reaching the locked row would
					// also leave OTHER in place.
					var waiting bool
					if err := tx.QueryRow(ctx, `select exists (
						select 1 from pg_locks where locktype = 'transactionid' and not granted
							and pg_backend_pid() = any(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
						return err
					}
					if !waiting {
						t.Error("the pass did not wait on the move's uncommitted row")
					}
					return nil
				})
			if got := readKeys(t, ctx, database.Pool, tt.table, where, keys)[0]; got != "OTHER" {
				t.Errorf("after the pass and the move beside it: %s holds target_project_key %q, want OTHER", tt.table, got)
			}
			checkCensusOf(t, ctx, database, "after the pass and the move beside it", tt.table)
		})
	}
}

func TestAnAskWrittenBesideItsFilesPlacementTakesTheNewKey(t *testing.T) {
	t.Parallel()
	askID := "'" + itemRaceAsk + "'"
	write := insertKeyItem("ask", askID, "null", itemRaceFile)
	for _, order := range []string{"insert first", "placement first"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, latestVersion)
			seedItemRaceFile(t, ctx, database)
			if order == "insert first" {
				commitBeside(t, ctx, database, statements(write), inTransaction(database, itemRacePlace),
					func(ctx context.Context, tx pgx.Tx) error {
						var shared bool
						if err := tx.QueryRow(ctx, `select exists (select 1 from pg_locks
							where pid = pg_backend_pid() and locktype = 'advisory' and mode = 'ShareLock' and granted
								and classid = hashtext('dispatch-session-key')::oid
								and objid = hashtext('ses_item_key')::oid and objsubid = 2)`).Scan(&shared); err != nil {
							return err
						}
						if !shared {
							t.Error("ask insert did not hold the shared session key lock before placement")
						}
						return nil
					})
			} else {
				// Hold the placement lock before writing its rows, so a row lock
				// cannot stand in for the shared session lock under test.
				commitBeside(t, ctx, database,
					statements(`select pg_advisory_xact_lock(hashtext('dispatch-session-key'), hashtext('ses_item_key'))`),
					inTransaction(database, write), func(ctx context.Context, tx pgx.Tx) error {
						var inserted bool
						if err := tx.QueryRow(ctx, "select exists (select 1 from asks where id = "+askID+")").Scan(&inserted); err != nil {
							return err
						}
						if inserted {
							t.Error("ask insert committed while placement held the exclusive session key lock")
						}
						return statements(itemRacePlace)(ctx, tx)
					})
			}
			want := []string{"PRIV", keyNull, "{person:alice}"}
			if got := readKeys(t, ctx, database.Pool, "asks", "id = "+askID, itemKeyColumns); !slices.Equal(got, want) {
				t.Errorf("ask written beside placement stores %v, want %v", got, want)
			}
			checkCensusOf(t, ctx, database, order, "asks")
		})
	}
}

func TestACommentEditedBesideItsFilesPlacementRekeysItsSearchTerms(t *testing.T) {
	t.Parallel()
	id := "'" + itemRaceComment + "'"
	const edited = "Edited words."
	edit := `update comments set body = '` + edited + `', edited_at = now() where id = ` + id
	for _, order := range []string{"edit first", "placement first"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, latestVersion)
			seedItemRaceFile(t, ctx, database)
			keyExec(t, ctx, database.Pool, "seed the comment before either writer starts", insertKeyItem("comment", id, "null", itemRaceFile))
			queued := "kind = 'comment' and item_id = " + id
			before := []string{keyNull, "session:ses_item_key", "{session:ses_item_key}"}
			if got := readKeys(t, ctx, database.Pool, "search_term_queue", queued+" and old_search is null", itemKeyColumns); !slices.Equal(got, before) {
				t.Fatalf("before either writer: the comment's queued insert stores %v, want %v", got, before)
			}
			if order == "edit first" {
				// The old writer already holds the post when its nested queue insert
				// runs. Let placement take its session lock and reach that post first.
				commitBeside(t, ctx, database,
					statements(`select id from comments where id = `+id+` for no key update`),
					inTransaction(database, itemRacePlace), statements(edit))
			} else {
				commitBeside(t, ctx, database, statements(itemRacePlace), inTransaction(database, edit), nil)
			}
			want := []string{"PRIV", keyNull, "{person:alice}"}
			if got := readKeys(t, ctx, database.Pool, "comments", "id = "+id, itemKeyColumns); !slices.Equal(got, want) {
				t.Errorf("comment edited beside placement stores %v, want %v", got, want)
			}
			if got := readKeys(t, ctx, database.Pool, "comments", "id = "+id, []string{"body"})[0]; got != edited {
				t.Errorf("comment body after both commits is %q, want %q", got, edited)
			}
			for _, change := range []struct{ name, where string }{
				{"insert", queued + " and old_search is null"},
				{"edit", queued + " and old_search is not null"},
			} {
				if got, want := readKeys(t, ctx, database.Pool, "search_term_queue", change.where, itemKeyColumns), []string{"PRIV", keyNull, keyNull}; !slices.Equal(got, want) {
					t.Errorf("comment's queued %s after both commits stores %v, want %v", change.name, got, want)
				}
			}
			checkCensusOf(t, ctx, database, order, "comments", "search_term_queue")
		})
	}
}

func TestItemBlockReferencesReReadTheirTargets(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	const linking = `(select id from artifacts where ref_key = 'PUB/linking')`
	ask, comment := "'"+itemRaceAsk+"'", "'"+itemRaceComment+"'"
	keyExec(t, ctx, database.Pool, "seed the citing document", citingWorld...)
	keyExec(t, ctx, database.Pool, "write its posts",
		insertKeyItem("ask", ask, "null", linking), insertKeyItem("comment", comment, "null", linking))

	tables := []string{"ask_block_refs", "comment_block_refs"}
	for _, target := range []struct {
		kind, id, project, create, remove string
	}{
		{"document", "PRIV/later", "PRIV",
			`insert into artifacts (project_key, slug, name, kind, created_by)
				values ('PRIV', 'later', 'later', 'doc', '{"kind":"user","id":"alice"}')`,
			`update artifacts set slug = 'renamed' where ref_key = 'PRIV/later'`},
		{"block", "PRIV/gone#b1", "PRIV",
			`insert into artifacts (project_key, slug, name, kind, created_by)
				values ('PRIV', 'gone', 'gone', 'doc', '{"kind":"user","id":"alice"}')`,
			`delete from artifacts where ref_key = 'PRIV/gone'`},
		{"issue", "PRIV-9", "PRIV",
			`insert into issues (key, project_key, number, title, created_by, rank)
				values ('PRIV-9', 'PRIV', 9, 'Later', '{"kind":"user","id":"alice"}', 'U0009')`, ""},
		{"component", "LATE/component/api", "LATE",
			`insert into projects (key, name, default_assignee) values ('LATE', 'Later', 'alice')`, ""},
	} {
		id := "'" + target.id + "'"
		keyExec(t, ctx, database.Pool, "write the item block citations before the target exists",
			insertItemBlockRef("ask", ask, "b1", target.kind, id),
			insertItemBlockRef("comment", comment, "b1", target.kind, id))
		where := fmt.Sprintf("to_kind = '%s' and to_id = %s", target.kind, id)
		citations := []itemCitation{{tables[0], where, target.kind}, {tables[1], where, target.kind}}
		checkItemCitationTargets(t, ctx, database, "before creating "+target.id, citations, keyNull)
		keyExec(t, ctx, database.Pool, "create "+target.id, target.create)
		checkItemCitationTargets(t, ctx, database, "after creating "+target.id, citations, target.project)
		if target.remove != "" {
			keyExec(t, ctx, database.Pool, "retire the target name "+target.id, target.remove)
			checkItemCitationTargets(t, ctx, database, "after retiring "+target.id, citations, keyNull)
		}
	}
	checkCensusOf(t, ctx, database, "after the target writes", tables...)
}
