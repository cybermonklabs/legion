//go:build testhooks

package store

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// ErrorProjectsOfForTest is the text by which an attempt takes over the projects that its message's attempt names for an error.
var ErrorProjectsOfForTest = errorProjectsOf

const (
	directPublic, directPrivate = "DIRPUB", "DIRPRIV"

	agentOfPrivate, agentOfPublic, agentUnplaced, agentUnknown = "direct-private", "direct-public", "direct-unplaced", "direct-unknown"
)

var (
	everyDirectProject = []string{directPublic, directPrivate}
	publicProjectAlone = []string{directPublic}
)

func openDirectPostStore(t *testing.T) (database *Store, request *Pool) {
	t.Helper()
	database = openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility, owner) values
		('DIRPUB', 'direct public', 'alice', 'public', null), ('DIRPRIV', 'direct private', 'alice', 'private', 'alice')`)
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, person) values
		($1, 'DIRPRIV', true, 'bob'), ($2, 'DIRPUB', true, 'bob'), ($3, null, null, 'bob')`, agentOfPrivate, agentOfPublic, agentUnplaced)
	turnRowSecurityOnForTest(t, database)
	beginKeyFills(t, database)
	request, err := OpenRequestPoolForTest(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return database, request
}

// agentPost is one post of a conversation with an agent.
type agentPost struct {
	author, session, body string
	broadcast, answers    any
	quotes                bool
}

func (p agentPost) quote() any {
	if p.quotes {
		return "quoted words"
	}
	return nil
}

func (p agentPost) store(t *testing.T, q Queryer, viewer *Viewer) (id string) {
	t.Helper()
	ctx := t.Context()
	if viewer != nil {
		ctx = WithViewer(ctx, *viewer)
	}
	if err := q.QueryRow(ctx, `insert into comments (author, body, direct_session_id, broadcast_id, broadcast_position, answers, reply_to, replies_to_quote)
		values ($1::jsonb, $2, $3, $4::uuid, case when $4 is not null then 0 end, $5::uuid,
			(select coalesce(p.reply_to, p.id) from comments p where p.id = $5::uuid), $6) returning id::text`,
		p.author, p.body, p.session, p.broadcast, p.answers, p.quote()).Scan(&id); err != nil {
		t.Fatalf("store the post %+v: %v", p, err)
	}
	return id
}

func storeBroadcast(t *testing.T, q Queryer, viewer *Viewer, author, session string) (broadcast, copied string) {
	t.Helper()
	ctx := t.Context()
	if viewer != nil {
		ctx = WithViewer(ctx, *viewer)
	}
	if err := q.QueryRow(ctx, `insert into broadcasts (author, body, delivery) values ($1::jsonb, 'For all.', 'btw') returning id::text`, author).Scan(&broadcast); err != nil {
		t.Fatalf("store the broadcast of %s: %v", author, err)
	}
	return broadcast, agentPost{author: author, session: session, body: "For all.", broadcast: broadcast}.store(t, q, viewer)
}

const heldKeys = `jsonb_build_object('project', project_key, 'owner', owner, 'parties', parties, 'targets', target_project_keys,
	'target owner', target_owner_required, 'target parties', target_parties)::text`

func keysHeldIn(t *testing.T, database *Store, table, where string, args ...any) (keys string) {
	t.Helper()
	held := heldKeys
	if key := RowSecurityClasses[table].KeyColumn(); key != "project_key" {
		held = strings.Replace(held, "project_key", key, 1)
	}
	if err := database.Pool.QueryRow(t.Context(), "select "+held+" from public."+table+" where "+where, args...).Scan(&keys); err != nil {
		t.Fatalf("read the keys of %s where %s: %v", table, where, err)
	}
	return keys
}

// TestAnOutsiderReadsNoBroadcastWhoseCommentWentToAPrivateProject sends as a person without a project: a writer with one
// gives the broadcast that project, and its readers may read it. Without the trigger that stamps the broadcast again, the
// outsider reads it.
func TestAnOutsiderReadsNoBroadcastWhoseCommentWentToAPrivateProject(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	writer := &Viewer{Person: "carol", Open: true, Sees: everyDirectProject}
	outsider := Viewer{Person: "erin", Open: true, Sees: publicProjectAlone}
	broadcast, copied := storeBroadcast(t, request, writer, carolWrites, agentOfPrivate)
	for _, reader := range []struct {
		name   string
		viewer Viewer
		reads  bool
	}{
		{"a full member outside the private project", outsider, false},
		{"a limited member outside it", Viewer{Person: "erin", Sees: publicProjectAlone}, false},
		{"a full member of the private project", Viewer{Person: "dave", Open: true, Sees: everyDirectProject}, true},
	} {
		t.Run(reader.name, func(t *testing.T) {
			requireRecipientReads(t, request, reader.viewer, "broadcasts", broadcast, reader.reads)
			requireRecipientReads(t, request, reader.viewer, "comments", copied, reader.reads)
		})
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comments", "broadcasts"})

	changeRow(t, database, WithoutInsertStepForTest("comments"))
	open, _ := storeBroadcast(t, request, writer, carolWrites, agentOfPrivate)
	requireRecipientReads(t, request, outsider, "broadcasts", open, true)
}

// TestNoCopyIsStoredBeforeItsBroadcast: a broadcast takes the projects of its copies when they are stored, so a copy that
// came first would leave it open.
func TestNoCopyIsStoredBeforeItsBroadcast(t *testing.T) {
	t.Parallel()
	_, request := openDirectPostStore(t)
	writer := Viewer{Person: "carol", Open: true, Sees: everyDirectProject}
	_, err := request.Exec(WithViewer(t.Context(), writer), `insert into comments (author, body, direct_session_id, broadcast_id, broadcast_position)
		values ($1::jsonb, 'For all.', $2, 'd1000000-0000-4000-8000-000000000001', 0)`, carolWrites, agentOfPrivate)
	if !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
		t.Errorf("a copy whose broadcast is not stored gets %v, want the refusal of comments_broadcast_id_fkey", err)
	}
}

type directWriter struct {
	name, actor string
	viewer      *Viewer
}

var directWriters = []directWriter{
	{"a person without a project", carolWrites, &Viewer{Person: "carol", Open: true, Sees: everyDirectProject}},
	{"a person who does not see the private project", carolWrites, &Viewer{Person: "carol", Open: true, Sees: publicProjectAlone}},
	{"a limited person", carolWrites, &Viewer{Person: "carol", Sees: publicProjectAlone}},
	{"an agent on a token of one project", `{"kind":"session","id":"direct-unplaced"}`, &Viewer{Session: agentUnplaced, HeldTo: directPublic, Sees: publicProjectAlone}},
	{"an agent placed by its row", `{"kind":"session","id":"direct-public"}`, &Viewer{Session: agentOfPublic, Sees: publicProjectAlone}},
	{"an agent without a row", `{"kind":"session","id":"direct-nobody"}`, &Viewer{Session: "direct-nobody", Open: true, Sees: everyDirectProject}},
	{"the server for a person of a project", `{"kind":"user","id":"carol","project":"DIRPUB"}`, nil},
	{"the server for a person without one", carolWrites, nil},
}

var directPostKeys = map[string]string{
	"a person without a project to direct-private":                     "DIRPRIV - - {} | - person:carol {person:carol} {DIRPRIV}",
	"a person without a project to direct-public":                      "DIRPUB - - {} | - person:carol {person:carol} {DIRPUB}",
	"a person without a project to direct-unplaced":                    "- person:carol {person:bob,person:carol} {} | - person:carol {person:carol} {}",
	"a person without a project to direct-unknown":                     "- person:carol {person:carol} {} | - person:carol {person:carol} {}",
	"a person who does not see the private project to direct-private":  "- person:carol {conversation:project:DIRPRIV,conversation:session:direct-private,person:carol} {} | - person:carol {person:carol} {}",
	"a person who does not see the private project to direct-public":   "DIRPUB - - {} | - person:carol {person:carol} {DIRPUB}",
	"a person who does not see the private project to direct-unplaced": "- person:carol {person:bob,person:carol} {} | - person:carol {person:carol} {}",
	"a person who does not see the private project to direct-unknown":  "- person:carol {person:carol} {} | - person:carol {person:carol} {}",
	"a limited person to direct-private":                               "- person:carol {conversation:project:DIRPRIV,conversation:session:direct-private,person:carol} {} | - person:carol {person:carol} {}",
	"a limited person to direct-public":                                "DIRPUB - - {} | - person:carol {person:carol} {DIRPUB}",
	"a limited person to direct-unplaced":                              "- person:carol {conversation:session:direct-unplaced,person:bob,person:carol} {} | - person:carol {person:carol} {}",
	"a limited person to direct-unknown":                               "- person:carol {person:carol} {} | - person:carol {person:carol} {}",
	"an agent on a token of one project to direct-private":             "DIRPUB - - {} | DIRPUB - - {DIRPUB}",
	"an agent on a token of one project to direct-public":              "DIRPUB - - {} | DIRPUB - - {DIRPUB}",
	"an agent on a token of one project to direct-unplaced":            "DIRPUB - - {} | DIRPUB - - {DIRPUB}",
	"an agent on a token of one project to direct-unknown":             "DIRPUB - - {} | DIRPUB - - {DIRPUB}",
	"an agent placed by its row to direct-private":                     "DIRPUB - - {} | DIRPUB - - {DIRPUB}",
	"an agent placed by its row to direct-public":                      "DIRPUB - - {} | DIRPUB - - {DIRPUB}",
	"an agent placed by its row to direct-unplaced":                    "DIRPUB - - {} | DIRPUB - - {DIRPUB}",
	"an agent placed by its row to direct-unknown":                     "DIRPUB - - {} | DIRPUB - - {DIRPUB}",
	"an agent without a row to direct-private":                         "DIRPRIV - - {} | - session:direct-nobody {} {DIRPRIV}",
	"an agent without a row to direct-public":                          "DIRPUB - - {} | - session:direct-nobody {} {DIRPUB}",
	"an agent without a row to direct-unplaced":                        "- session:direct-nobody {person:bob} {} | - session:direct-nobody {} {}",
	"an agent without a row to direct-unknown":                         "- session:direct-nobody {} {} | - session:direct-nobody {} {}",
	"the server for a person of a project to direct-private":           "DIRPUB - - {} | DIRPUB - - {DIRPUB}",
	"the server for a person of a project to direct-public":            "DIRPUB - - {} | DIRPUB - - {DIRPUB}",
	"the server for a person of a project to direct-unplaced":          "DIRPUB - - {} | DIRPUB - - {DIRPUB}",
	"the server for a person of a project to direct-unknown":           "DIRPUB - - {} | DIRPUB - - {DIRPUB}",
	"the server for a person without one to direct-private":            "DIRPRIV - - {} | - person:carol {person:carol} {DIRPRIV}",
	"the server for a person without one to direct-public":             "DIRPUB - - {} | - person:carol {person:carol} {DIRPUB}",
	"the server for a person without one to direct-unplaced":           "- person:carol {person:bob,person:carol} {} | - person:carol {person:carol} {}",
	"the server for a person without one to direct-unknown":            "- person:carol {person:carol} {} | - person:carol {person:carol} {}",
}

// TestADirectPostHoldsTheKeysOfItsWriterAndItsAgent names the keys of a post and of its broadcast for each writer and each
// agent. A post that was a message before has the same ones.
func TestADirectPostHoldsTheKeysOfItsWriterAndItsAgent(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	for _, writer := range directWriters {
		for _, session := range []string{agentOfPrivate, agentOfPublic, agentUnplaced, agentUnknown} {
			post := writer.name + " to " + session
			t.Run(post, func(t *testing.T) {
				q := Queryer(database.Pool)
				if writer.viewer != nil {
					q = request
				}
				broadcast, copied := storeBroadcast(t, q, writer.viewer, writer.actor, session)
				held := storedKeys(t, database, "comments", "id = '"+copied+"'") + " | " + storedKeys(t, database, "broadcasts", "id = '"+broadcast+"'")
				if want := directPostKeys[post]; held != want {
					t.Errorf("the post and its broadcast hold %q, want %q", held, want)
				}
			})
		}
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comments", "broadcasts"})
}

// TestADirectPostReachesTheAgentThatItsWriterMayNotSee: such a post has no project, so its writer alone would read it.
func TestADirectPostReachesTheAgentThatItsWriterMayNotSee(t *testing.T) {
	t.Parallel()
	_, request := openDirectPostStore(t)
	writer := Viewer{Person: "carol", Sees: publicProjectAlone}
	post := agentPost{author: carolWrites, session: agentOfPrivate, body: "Can you see this?"}.store(t, request, &writer)
	for _, reader := range []struct {
		name   string
		viewer Viewer
		reads  bool
	}{
		{"its writer", writer, true},
		{"the agent", Viewer{Session: agentOfPrivate, HeldTo: directPrivate, Sees: []string{directPrivate}}, true},
		{"a reader of the agent's project", Viewer{Person: "dave", Sees: everyDirectProject}, true},
		{"a person off the project", Viewer{Person: "erin", Sees: publicProjectAlone}, false},
		{"an agent off the project", Viewer{Session: agentOfPublic, HeldTo: directPublic, Sees: publicProjectAlone}, false},
	} {
		t.Run(reader.name, func(t *testing.T) { requireRecipientReads(t, request, reader.viewer, "comments", post, reader.reads) })
	}
}

// TestTheTwoSidesOfADirectConversationReadItsAnswers: nobody but the persons in the conversation reads a post without a
// project, once they are limited. An answer has the persons of the post that it answers, so whoever asked reads it.
func TestTheTwoSidesOfADirectConversationReadItsAnswers(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	carol, dave := &Viewer{Person: "carol", Open: true}, &Viewer{Person: "dave", Open: true}
	agent := &Viewer{Session: agentUnplaced, Open: true}
	const agentActs, daveWrites = `{"kind":"session","id":"direct-unplaced"}`, `{"kind":"user","id":"dave"}`
	question := agentPost{author: carolWrites, session: agentUnplaced, body: "Is it done?"}.store(t, request, carol)
	answer := agentPost{author: agentActs, session: agentUnplaced, body: "Not yet.", answers: question}.store(t, request, agent)
	second := agentPost{author: daveWrites, session: agentUnplaced, body: "And now?", answers: question}.store(t, request, dave)
	toDave := agentPost{author: agentActs, session: agentUnplaced, body: "Now it is.", answers: second}.store(t, request, agent)
	for _, post := range []struct {
		name, id string
		readers  []string
	}{
		{"the question", question, []string{"bob", "carol"}},
		{"its answer", answer, []string{"bob", "carol"}},
		{"another person's question", second, []string{"bob", "carol", "dave"}},
		{"the answer to that person", toDave, []string{"bob", "carol", "dave"}},
	} {
		for _, person := range []string{"bob", "carol", "dave", "erin"} {
			requireRecipientReads(t, request, Viewer{Person: person, Sees: publicProjectAlone}, "comments", post.id, slices.Contains(post.readers, person))
		}
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comments"})
}

type belowPost struct {
	table, insert, where string
}

func belowDirectPost(id string) []belowPost {
	block := "comment/" + id + "#b1"
	rows := []belowPost{
		{"comment_block_state", `insert into comment_block_state (comment_id) values ($1::uuid) on conflict (comment_id) do update set body_sha256 = 'x'`, "comment_id = $1::uuid"},
		{"comment_block_texts", `insert into comment_block_texts (comment_id, block_id, revision, text) values ($1::uuid, 'b1', 1, 'words')`, "comment_id = $1::uuid"},
		{"comment_blocks", `insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			values ($1::uuid, 'b1', 'comment/' || $1 || '#b1', 0, 'paragraph', 'x', 'words', 1, now())`, "comment_id = $1::uuid"},
		{"comment_mentions", `insert into comment_mentions (comment_id, target, delivery) values ($1::uuid, 'person:erin', 'btw')`, "comment_id = $1::uuid"},
		{"comment_thread_follows", `with link as (insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('comment', $1, 'followed_by', 'session', 'direct-unplaced', now(), '{"kind":"user","id":"carol"}', 0))
			insert into comment_thread_follows (comment_id, session_id, follows, since) values ($1::uuid, 'direct-unplaced', true, now())`, "comment_id = $1::uuid"},
		{"comment_deliveries", `insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1::uuid, 'session:direct-unplaced', 1, 'btw', 'sent')`, "comment_id = $1::uuid"},
		{"comment_acceptances", `insert into comment_acceptances (comment_id) values ($1::uuid)`, "comment_id = $1::uuid"},
		{"comment_send_request_keys", `insert into comment_send_request_keys (comment_id, send_request_key) values ($1::uuid, 'sent under')`, "comment_id = $1::uuid"},
		{"user_agent_comment_thread_dismissed", `insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values ($1::uuid, 'carol', now())`, "comment_id = $1::uuid"},
		{"item_person_mentions", `insert into item_person_mentions (comment_id, login, writer) values ($1::uuid, 'erin', '{"kind":"user","id":"carol"}')`, "comment_id = $1::uuid"},
		{"text_editions", `insert into text_editions (comment_id, place, words_in, words, text_sha256) values ($1::uuid, 99, 'here', 'old words', 'x')`,
			"comment_id = $1::uuid and place = 99"},
		{"kept_delivery_expiries", `insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('kept-' || $1, 'reviewer', 'comment', $1::uuid)`, "post_id = $1::uuid"},
		{"post_body_history", `insert into post_body_history (comment_id, body, edited_by) values ($1::uuid, 'old words', '{"kind":"user","id":"carol"}')`, "comment_id = $1::uuid"},
		{"delivery_intents", `insert into delivery_intents (post_kind, post_id, target, attempt, addressee, dedupe_id, reason, delivery)
			values ('comment', $1::uuid, 'session:direct-unplaced', 1, 'direct-unplaced', 'direct-' || $1, 'direct', 'btw')`, "post_id = $1::uuid"},
		{"embeddings", `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment_block', 'comment/' || $1 || '#b1', 'words', 'x')`, "id = '" + block + "' and $1::text is not null"},
		{"embedding_window_states", `insert into embedding_window_states (kind, owner_key, block_state) values ('comment_block', 'comment/' || $1, 'x')`, "owner_key = 'comment/' || $1::text"},
		{"search_text_versions", `insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
			values ('comment', $1, '', 1, 1, now(), 'words', 'row', ''::tsvector)`, "kind = 'comment' and id = $1::text"},
	}
	for kind, id := range map[string]string{"comment.created": "id", "comment.answered": "id", "comment.edited": "id", "comment.deleted": "id", "comment.delivery": "comment_id", "comment.accepted": "comment_id", "comment.withdrawn": "comment_id", "comment.written": "comment_id"} {
		rows = append(rows, belowPost{"events", `insert into events (type, actor, payload, notify, seq)
			values ('` + kind + `', '{"kind":"user","id":"carol"}', jsonb_build_object('` + id + `', $1::text, 'attempt', 9, 'target', 'session:none'), false, 1)`,
			"type = '" + kind + "' and payload ->> '" + id + "' = $1::text"})
	}
	return rows
}

// TestTheRowsBelowADirectPostHaveItsReaders: a post's words, its deliveries and its events are for the readers of the post.
func TestTheRowsBelowADirectPostHaveItsReaders(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	everything := &Viewer{Person: "carol", Open: true, Sees: everyDirectProject}
	hidden := agentPost{author: carolWrites, session: agentOfPrivate, body: "Hidden words."}.store(t, request, everything)
	posts := map[string]string{
		"a post to an agent of a private project": hidden,
		"a post without a project":                agentPost{author: carolWrites, session: agentUnplaced, body: "Words."}.store(t, request, everything),
		"a post that quotes a private project":    agentPost{author: carolWrites, session: agentOfPublic, body: "Words.", answers: hidden, quotes: true}.store(t, request, everything),
	}
	readers := map[string]Viewer{
		"an outsider":         {Person: "erin", Open: true, Sees: publicProjectAlone},
		"a limited outsider":  {Person: "erin", Sees: publicProjectAlone},
		"the writer, limited": {Person: "carol", Sees: publicProjectAlone},
		"an insider":          {Person: "dave", Open: true, Sees: everyDirectProject},
	}
	for name, id := range posts {
		want := keysHeldIn(t, database, "comments", "id = $1::uuid", id)
		for _, row := range belowDirectPost(id) {
			changeRow(t, database, row.insert, id)
			t.Run(name+"/"+row.table, func(t *testing.T) {
				if got := keysHeldIn(t, database, row.table, row.where, id); got != want {
					t.Errorf("%s holds %s, want the post's %s", row.table, got, want)
				}
				if tablePolicies := RowSecurityClasses[row.table]; tablePolicies.ClosedLater != "" {
					return
				}
				for reader, viewer := range readers {
					var post, below bool
					if err := request.QueryRow(WithViewer(t.Context(), viewer), "select exists (select from comments where id = $1::uuid), exists (select from "+
						row.table+" where "+row.where+")", id).Scan(&post, &below); err != nil || post != below {
						t.Errorf("%s reads the post %t and its row of %s %t (%v), want the same", reader, post, row.table, below, err)
					}
				}
			})
		}
	}
	tables := map[string]bool{"comments": true}
	for _, row := range belowDirectPost(hidden) {
		tables[row.table] = true
	}
	requireRowSecurityExpectedKeys(t, database, slices.Sorted(maps.Keys(tables)))
}

// TestAnEditAndADeletionAreForTheReadersOfTheComment: comment.edited and comment.deleted tell of a direct post and of a
// comment on an issue alike. The first is for the two sides of its conversation, the second for the readers of its issue.
// Without the two types among those of a direct post, its events are for readers of every project alone.
func TestAnEditAndADeletionAreForTheReadersOfTheComment(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
		('DIRPRIV-1', 'DIRPRIV', 1, 'hidden', '0000000000000001', $1), ('DIRPUB-1', 'DIRPUB', 1, 'open', '0000000000000002', $1)`, carolWrites)
	writer := &Viewer{Person: "carol", Open: true, Sees: everyDirectProject}
	onIssue := func(issue string) (id string) {
		t.Helper()
		if err := request.QueryRow(WithViewer(t.Context(), *writer), `insert into comments (issue_key, author, body) values ($1, $2::jsonb, 'Words.') returning id::text`, issue, carolWrites).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	const outsider, limitedOutsider, insider, side, otherSide = "an outsider", "a limited outsider", "an insider", "the writer, limited", "the agent's person, limited"
	readers := map[string]Viewer{
		outsider:        {Person: "erin", Open: true, Sees: publicProjectAlone},
		limitedOutsider: {Person: "erin", Sees: publicProjectAlone},
		insider:         {Person: "dave", Open: true, Sees: everyDirectProject},
		side:            {Person: "carol", Sees: publicProjectAlone},
		otherSide:       {Person: "bob", Sees: publicProjectAlone},
	}
	posts := []struct {
		name, id string
		issue    any
		keys     string
		readBy   []string
	}{
		{"a direct post to an agent of the private project", agentPost{author: carolWrites, session: agentOfPrivate, body: "Words."}.store(t, request, writer), nil,
			`{"subject_project":"DIRPRIV","owner":null,"target_project_keys":[]}`, []string{insider}},
		{"a direct post without a project", agentPost{author: carolWrites, session: agentUnplaced, body: "Words."}.store(t, request, writer), nil,
			`{"subject_project":null,"owner":"person:carol","target_project_keys":[]}`, []string{outsider, insider, side, otherSide}},
		{"a comment on an issue of the private project", onIssue("DIRPRIV-1"), "DIRPRIV-1",
			`{"subject_project":"DIRPRIV","owner":null,"target_project_keys":[]}`, []string{insider}},
		{"a comment on an issue of the public project", onIssue("DIRPUB-1"), "DIRPUB-1",
			`{"subject_project":"DIRPUB","owner":null,"target_project_keys":[]}`, []string{outsider, limitedOutsider, insider, side, otherSide}},
	}
	seq := 0
	tell := func(kind string, issue any, id string) (event string) {
		t.Helper()
		seq++
		if err := request.QueryRow(WithViewer(t.Context(), *writer), `insert into events (type, issue_key, actor, payload, notify, seq)
			values ($1, $2, $3::jsonb, jsonb_build_object('id', $4::text), false, $5) returning id::text`, kind, issue, carolWrites, id, seq).Scan(&event); err != nil {
			t.Fatalf("store %s: %v", kind, err)
		}
		return event
	}
	for _, kind := range []string{"comment.edited", "comment.deleted"} {
		for _, post := range posts {
			t.Run(kind+"/"+post.name, func(t *testing.T) {
				event := tell(kind, post.issue, post.id)
				requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from events t where id::text = $1`, event), post.keys)
				for name, viewer := range readers {
					requireRecipientReads(t, request, viewer, "events", event, slices.Contains(post.readBy, name))
				}
			})
		}
	}
	requireRowSecurityExpectedKeys(t, database, []string{"events"})

	editStoredFunction(t, database, "control: the two types are not a direct post's", functionEdit{"public.events_row_security_stamp()",
		"'user_agent_state.updated', 'comment.answered', 'comment.created', 'comment.deleted', 'comment.delivery', 'comment.edited'",
		"'user_agent_state.updated', 'comment.answered', 'comment.created', 'comment.delivery'"})
	for _, kind := range []string{"comment.edited", "comment.deleted"} {
		direct, issues := tell(kind, posts[1].issue, posts[1].id), tell(kind, posts[3].issue, posts[3].id)
		requireRecipientReads(t, request, readers[side], "events", direct, false)
		requireRecipientReads(t, request, readers[otherSide], "events", direct, false)
		requireRecipientReads(t, request, readers[side], "events", issues, true)
	}
}

// TestAnOrdinaryCommentNeverReachesTheStampOfADirectPost: a comment of an issue or a document has its home from there. The
// function that works out a writer and a recipient is not even loaded for it, nor for a change of it.
func TestAnOrdinaryCommentNeverReachesTheStampOfADirectPost(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into agent_sessions (id, person) values ('conversation', 'bob')`)
	beginKeyFills(t, database)
	const document, file = "d2000000-0000-4000-8000-000000000001", "d2000000-0000-4000-8000-000000000002"
	changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1, 'SEEDA', 'words', 'Words', 'doc', $2)`, document, carolWrites)
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by) values ($1, 'conversation', 'notes', 'Notes', 'file', $2)`, file, carolWrites)
	changeRow(t, database, `create or replace function public.comments_direct_row_security_stamp() returns trigger language plpgsql as $$
		begin raise exception 'the stamp of a direct post was called'; end $$`)
	for _, comment := range []struct{ name, column, item, want string }{
		{"on an issue", "issue_key", "KEYCASE-1", `{"project_key":"SEEDA","owner":null,"parties":null}`},
		{"on a document", "artifact_id", document, `{"project_key":"SEEDA","owner":null,"parties":null}`},
		{"on a file of a conversation", "artifact_id", file, `{"project_key":null,"owner":"person:carol","parties":["person:carol"]}`},
	} {
		t.Run(comment.name, func(t *testing.T) {
			var id string
			if err := database.Pool.QueryRow(t.Context(), `insert into comments (`+comment.column+`, author, body, replies_to_quote) values ($1, $2, 'Words.', 'quoted') returning id::text`,
				comment.item, carolWrites).Scan(&id); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, `update comments set body = 'Other words.', edited_at = now() where id = $1::uuid`, id)
			changeRow(t, database, `update comments set project_key = project_key where id = $1::uuid`, id)
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1::uuid`, id), comment.want)
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1::uuid`, id),
				`{"target_project_keys":[],"target_owner_required":false,"target_parties":[]}`)
		})
	}
	_, err := database.Pool.Exec(t.Context(), `insert into comments (direct_session_id, author, body) values ('conversation', $1, 'Words.')`, carolWrites)
	if err == nil || !strings.Contains(err.Error(), "the stamp of a direct post was called") {
		t.Errorf("a direct post is stamped with %v, want its own function called", err)
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comments"})
}

// TestTheKeyColumnsOfCommentsRewriteNoRow: an ordinary comment that is stored already is complete with the defaults, so
// neither the release nor the key fill writes it again.
func TestTheKeyColumnsOfCommentsRewriteNoRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, table := range []string{"comments", "comment_block_state", "comment_block_texts", "comment_blocks", "comment_fallback_copies", "comment_mentions", "comment_thread_follows"} {
		rows, err := database.Pool.Query(t.Context(), `select a.attname || ' ' || coalesce(pg_get_expr(d.adbin, d.adrelid), 'none')
			from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
			where a.attrelid = ('public.' || $1)::regclass and a.attname in ('project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
				'copied_project_keys', 'copied_owner_required', 'copied_parties') order by a.attname collate "C"`, table)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"copied_owner_required false", "copied_parties '{}'::text[]", "copied_project_keys '{}'::text[]", "owner none", "parties none", "project_key none",
			"target_owner_required false", "target_parties '{}'::text[]", "target_project_keys '{}'::text[]",
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s has the key columns %q, want %q", table, got, want)
		}
	}
}

// versionBeforeDirectPosts is the last migration before the first one of the direct posts.
func versionBeforeDirectPosts(t *testing.T) int {
	t.Helper()
	names, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	before := 0
	for _, name := range names {
		number, step, _ := strings.Cut(name.Name(), "_")
		if step == "direct_post_columns_other.up.sql" {
			return before
		}
		version, err := strconv.Atoi(number)
		if err != nil {
			t.Fatal(err)
		}
		before = version
	}
	t.Fatal("no migration adds the columns of the direct posts")
	return 0
}

func directPostMigration(t *testing.T, step string) string {
	t.Helper()
	names, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if strings.HasSuffix(name.Name(), "_"+step+".up.sql") {
			return heldMigration(t, "migrations/"+name.Name())
		}
	}
	t.Fatalf("no migration is called %s", step)
	return ""
}

// TestADirectPostColumnFileGivesWayToAWriter: a write that holds the table keeps the file waiting for its short limit
// alone, and the rows of the table stay where they are.
func TestADirectPostColumnFileGivesWayToAWriter(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, versionBeforeDirectPosts(t))
	ctx := t.Context()
	seedContentProjects(t, database)
	changeRow(t, database, `insert into comments (issue_key, author, body) values ('KEYCASE-1', $1, 'Words.')`, carolWrites)
	file := directPostMigration(t, "direct_post_columns_comments")
	place := func() (place string) {
		if err := database.Pool.QueryRow(context.WithoutCancel(ctx), `select pg_relation_filenode('comments')::text || ' ' || ctid::text || ' ' || xmin::text from comments`).Scan(&place); err != nil {
			t.Fatal(err)
		}
		return place
	}
	before := place()
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, `update comments set body = 'Held words.'`); err != nil {
		t.Fatal(err)
	}
	if err := runScript(ctx, database, file); !ReadSQLState(err).Is("55P03") {
		t.Fatalf("the file beside an open write of comments answered %v, want a refused lock", err)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := runScript(ctx, database, file); err != nil {
		t.Fatalf("the file after that write: %v", err)
	}
	if after := place(); after != before {
		t.Errorf("the comment stood at %s before the file and at %s after it", before, after)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from comments t`),
		`{"project_key":"SEEDA","target_project_keys":[],"target_owner_required":false,"target_parties":[]}`)
	if unfilled := countRowSecurityRows(t, database, "comments", fmt.Sprintf("(%s)", RowSecurityClasses.unfilledRow("comments", "t"))); unfilled != 0 {
		t.Errorf("the key fill has %d ordinary comments to fill after the file, want none", unfilled)
	}
}

// TestTheStampOfARowOfOneCommentReadsTheCommentByItsID: one statement can store hundreds of blocks of a comment, and the stamp
// of each block reads the comment. So the lock stands in a statement of its own, and the next one reads the row by its
// primary key and works nothing else out. The migration of the faster reads holds both controls: the form that it gave these
// tables reads that way too, and the form that it took away does not.
func TestTheStampOfARowOfOneCommentReadsTheCommentByItsID(t *testing.T) {
	t.Parallel()
	const byID = "from public.comments p where p.id = new.comment_id"
	read := regexp.MustCompile(`^select [^;]+ ` + regexp.QuoteMeta(byID) + `;`)
	byItsID := func(stamp string) bool {
		stamp = strings.NewReplacer("(p.id = t.comment_id) order by p.id", "p.id = new.comment_id", "(p.id = t.comment_id)", "p.id = new.comment_id").Replace(strings.Join(strings.Fields(stamp), " "))
		_, afterLock, locks := strings.Cut(stamp, "perform 1 "+byID+" for key share; end if; ")
		return locks && read.MatchString(afterLock) && strings.Count(stamp, "select ") == 1 && strings.Count(stamp, " from public.") == 2
	}
	faster := primaryKeyStampDefinitions(t, heldMigration(t, "migrations/20261231231143_primary_key_stamp_read.up.sql"))
	slower := primaryKeyStampDefinitions(t, heldMigration(t, "migrations/20261231231143_primary_key_stamp_read.down.sql"))
	for _, name := range tablesOfOneComment {
		stamp, err := RowSecurityClasses.stampSQL(name)
		if err != nil {
			t.Fatal(err)
		}
		if !byItsID(stamp) {
			t.Errorf("the stamp of %s does not lock its comment and then read it by its id alone:\n%s", name, stamp)
		}
		if !byItsID(faster[name]) {
			t.Errorf("control: the faster form of %s is not seen to read the comment by its id", name)
		}
		if byItsID(slower[name]) {
			t.Errorf("control: the slower form of %s passes for a read by the comment's id", name)
		}
	}
}
