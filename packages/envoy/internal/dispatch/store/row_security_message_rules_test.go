//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	outboxWrites = `{"kind":"system","id":"dispatch-outbox"}`
	noticeWords  = "Dispatch did not deliver 1 event."

	bridgedNotice, postedNotice     = "6d3f4b2e-9a0c-5e1f-8b7a-2c4d6e8f0a11", "6d3f4b2e-9a0c-5e1f-8b7a-2c4d6e8f0a12"
	unknownNotice, ordinaryOfOutbox = "019b7e4f-4b2e-7e1f-8b7a-2c4d6e8f0a13", "6d3f4b2e-9a0c-4e1f-8b7a-2c4d6e8f0a14"
)

// noticeReaders are the readers of a row on an issue of the public project, and whether each reads one that is for readers of
// every project.
var noticeReaders = []struct {
	name   string
	viewer Viewer
	every  bool
}{
	{"a member who sees every project", Viewer{Person: "dave", Open: true, Sees: everyDirectProject}, true},
	{"a member who does not see the private project", Viewer{Person: "erin", Open: true, Sees: publicProjectAlone}, false},
	{"a limited person on the issue's project", Viewer{Person: "frank", Sees: publicProjectAlone}, false},
	{"an agent on the issue's project", Viewer{Session: agentOfPublic, Sees: publicProjectAlone}, false},
}

func openNoticeStore(t *testing.T) (database *Store, request *Pool) {
	t.Helper()
	database, request = openDirectPostStore(t)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('DIRPUB-1', 'DIRPUB', 1, 'open', '00000000000000000001', '{"kind":"user","id":"carol"}')`)
	return database, request
}

func storeOutboxComment(t *testing.T, database *Store, id string) {
	t.Helper()
	changeRow(t, database, `insert into comments (id, issue_key, author, body) values ($1, 'DIRPUB-1', $2, $3)`, id, outboxWrites, noticeWords)
}

// commentSaidAgain is the event that a server appends with a comment.
const commentSaidAgain = `insert into events (issue_key, type, actor, payload, notify, seq)
	select issue_key, 'comment.created', author, jsonb_build_object('id', id, 'body', body), false, (select count(*) + 1 from events) from comments where id = $1::uuid`

// TestACommentOfANoticeIsForReadersOfEveryProject: the comment of the outbox's notice has the rule of the message that it
// replaces, whether the bridge makes it from that message or the server writes it. The outbox's ordinary comment leaves
// another project's role out, so whoever reads the issue reads it. An id of another kind is no reason to show a comment.
func TestACommentOfANoticeIsForReadersOfEveryProject(t *testing.T) {
	t.Parallel()
	database, request := openNoticeStore(t)
	changeRow(t, database, messageBridgeForTest)
	changeRow(t, database, `insert into messages (id, issue_key, author, body) values ($1, 'DIRPUB-1', $2, $3)`, bridgedNotice, outboxWrites, noticeWords)
	for _, id := range []string{postedNotice, unknownNotice, ordinaryOfOutbox} {
		storeOutboxComment(t, database, id)
	}
	if kept, copied := keysHeldIn(t, database, "messages", "id = $1", bridgedNotice), keysHeldIn(t, database, "comments", "id = $1", bridgedNotice); kept != copied {
		t.Errorf("the comment that the bridge makes of a notice holds %s, and its message %s", copied, kept)
	}
	for _, row := range []struct {
		name, id, keys string
		every          bool
	}{
		{"the bridge's comment of a notice", bridgedNotice, "DIRPUB - - {*}", true},
		{"the server's comment of a notice", postedNotice, "DIRPUB - - {*}", true},
		{"a comment of the outbox with an id of another kind", unknownNotice, "DIRPUB - - {*}", true},
		{"an ordinary comment of the outbox", ordinaryOfOutbox, "DIRPUB - - {}", false},
	} {
		changeRow(t, database, commentSaidAgain, row.id)
		for table, where := range map[string]string{"comments": "id = $1::uuid", "events": "payload ->> 'id' = $1::text"} {
			if held := storedKeys(t, database, table, strings.ReplaceAll(strings.ReplaceAll(where, "$1", "'"+row.id+"'"), "payload", "t.payload")); held != row.keys {
				t.Errorf("%s: its row of %s holds %q, want %q", row.name, table, held, row.keys)
			}
			for _, reader := range noticeReaders {
				if reads := readsRow(t, request, reader.viewer, table, where, row.id); reads != (reader.every || !row.every) {
					t.Errorf("%s: %s reads its row of %s: %t", row.name, reader.name, table, reads)
				}
			}
		}
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comments", "events", "messages"})
}

const ofComment, ofPost, ofKind = "comment_id = $1::uuid", "post_id = $1::uuid", "id = $1::text"

// belowAComment is a row in each table whose rows a reader finds by the comment that they take keys from. post is the column
// that names the comment.
var belowAComment = map[string]struct {
	values map[string]any
	post   string
	where  string
}{
	"comment_acceptances":                 {nil, "comment_id", ofComment},
	"comment_block_state":                 {nil, "comment_id", ofComment},
	"comment_block_texts":                 {nil, "comment_id", ofComment},
	"comment_blocks":                      {map[string]any{"position": 1}, "comment_id", ofComment},
	"comment_deliveries":                  {map[string]any{"target": "role:tester", "attempt": 1, "delivery": "btw", "state": "sent"}, "comment_id", ofComment},
	"comment_fallback_copies":             {map[string]any{"target": "role:tester"}, "comment_id", ofComment},
	"comment_mentions":                    {map[string]any{"delivery": "btw"}, "comment_id", ofComment},
	"comment_send_request_keys":           {nil, "comment_id", ofComment},
	"comment_thread_follows":              {nil, "comment_id", ofComment},
	"user_agent_comment_thread_dismissed": {nil, "comment_id", ofComment},
	"item_person_mentions":                {map[string]any{"login": "dave"}, "comment_id", ofComment},
	"post_body_history":                   {nil, "comment_id", ofComment},
	"delivery_intents":                    {map[string]any{"post_kind": "comment", "reason": "mention", "state": "sent", "delivery": "btw"}, "post_id", ofPost},
	"kept_delivery_expiries":              {map[string]any{"post_kind": "comment"}, "post_id", ofPost},
	"search_text_versions":                {map[string]any{"kind": "comment", "project_key": "DIRPUB", "body_from": "event"}, "id", ofKind},
	"user_threads":                        {map[string]any{"kind": "comment", "project_key": "DIRPUB", "login": "dave"}, "thread_id", "thread_id = $1::uuid"},
}

// copiedFromAComment is a row in each other table that copies the keys of a comment: of a run of the command bar that read
// the comment, which has the comment's id here, or of the answer that the server keeps for its writer.
var copiedFromAComment = map[string]struct {
	values func(post string) map[string]any
	where  string
}{
	"going_events": {func(post string) map[string]any {
		return map[string]any{"request_id": post, "sequence": 1, "name": "item", "data": map[string]any{"kind": "comment", "id": post}}
	}, "data ->> 'id' = $1::text"},
	"going_request_posts": {func(post string) map[string]any {
		return map[string]any{"request_id": post, "comment_id": post}
	}, ofComment},
	"going_request_sources": {func(post string) map[string]any {
		return map[string]any{"request_id": post, "kind": "comment", "item_id": post}
	}, "item_id = $1::text"},
	"request_keys": {func(post string) map[string]any {
		return map[string]any{"login": "dave", "idempotency_key": post, "recovery": map[string]any{"comment_id": post}}
	}, "idempotency_key = $1::text"},
}

// plantOfComment stores a row of the table for the comment, stamped as the schema of that moment stamps it.
func plantOfComment(t *testing.T, database *Store, name, post string) {
	t.Helper()
	values, where := map[string]any{}, ""
	if row, here := belowAComment[name]; here {
		maps.Copy(values, row.values)
		values[row.post], where = post, row.where
	} else {
		row := copiedFromAComment[name]
		values, where = row.values(post), row.where
	}
	changeRow(t, database, "delete from public."+name+" where "+where, post)
	plant(t, database, name, values)
	key := RowSecurityClasses[name].KeyColumn()
	changeRow(t, database, "update public."+name+" set "+key+" = "+key+" where "+where, post)
}

// TestTheRowsBelowANoticeHaveItsReaders stores a row below a notice in each table whose rows take keys from a comment. The
// registry names those tables, so a new one is missing here until it has its row.
func TestTheRowsBelowANoticeHaveItsReaders(t *testing.T) {
	t.Parallel()
	database, request := openNoticeStore(t)
	storeOutboxComment(t, database, postedNotice)
	storeOutboxComment(t, database, ordinaryOfOutbox)
	elsewhere := map[string]string{
		"comments": "its own test", "events": "its own test", "broadcasts": "a notice is no copy of a broadcast",
		"embeddings": "the vectors of a text that search_items has", "embedding_window_states": "the vectors of a text that search_items has",
		"going_events": "a run of the command bar that read it, by its sources", "going_request_posts": "a run of the command bar that read it, by its sources",
		"going_request_sources": "a run of the command bar that read it, by its sources",
		"write_suggestions":     "the outbox asks for none",
	}
	for name, table := range RowSecurityClasses {
		takes := slices.ContainsFunc(table.Targets, func(edge RowSecurityParent) bool { return edge.Table == "comments" && edge.Second })
		if _, here := belowAComment[name]; takes && table.installed() && table.Class != RowSecurityServer && !here && elsewhere[name] == "" {
			t.Errorf("%s takes keys from a comment, and no row of it is read here", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(belowAComment)) {
		row := belowAComment[name]
		for _, post := range []struct {
			id    string
			every bool
		}{{postedNotice, true}, {ordinaryOfOutbox, false}} {
			plantOfComment(t, database, name, post.id)
			for _, reader := range noticeReaders {
				if reads := readsRow(t, request, reader.viewer, name, row.where, post.id); reads != (reader.every || !post.every) {
					t.Errorf("%s reads the row of %s below the comment %s: %t, its keys are %s", reader.name, name, post.id, reads, keysHeldIn(t, database, name, row.where, post.id))
				}
			}
		}
	}
}

// TestAReplyThatQuotesANoticeIsForItsReaders: the quote holds words of the notice, and so does a quote of that reply. Each
// reply is saved as a request, so a rule that its writer does not meet would refuse it. A reply that quotes nothing, or an
// ordinary comment, stays for whoever reads the issue.
func TestAReplyThatQuotesANoticeIsForItsReaders(t *testing.T) {
	t.Parallel()
	database, request := openNoticeStore(t)
	storeOutboxComment(t, database, postedNotice)
	storeOutboxComment(t, database, ordinaryOfOutbox)
	reply := func(to string, quote any) (id string) {
		t.Helper()
		if err := request.QueryRow(WithViewer(t.Context(), noticeReaders[0].viewer), `insert into comments (issue_key, author, body, reply_to, answers, replies_to_quote)
			select 'DIRPUB-1', '{"kind":"user","id":"dave"}', 'Seen.', coalesce(p.reply_to, p.id), p.id, $2 from comments p where p.id = $1::uuid returning id::text`, to, quote).Scan(&id); err != nil {
			t.Fatalf("answer %s: %v", to, err)
		}
		return id
	}
	quoting := reply(postedNotice, noticeWords)
	for _, row := range []struct {
		name, id, keys string
	}{
		{"a reply that quotes the notice", quoting, "DIRPUB - - {*}"},
		{"a reply that quotes that reply", reply(quoting, "Seen."), "DIRPUB - - {*}"},
		{"a reply that quotes nothing", reply(postedNotice, nil), "DIRPUB - - {}"},
		{"a reply that quotes an ordinary comment", reply(ordinaryOfOutbox, noticeWords), "DIRPUB - - {}"},
	} {
		if held := storedKeys(t, database, "comments", "t.id = '"+row.id+"'"); held != row.keys {
			t.Errorf("%s holds the keys %q, want %q", row.name, held, row.keys)
		}
		for _, reader := range noticeReaders {
			if reads := readsRow(t, request, reader.viewer, "comments", "id = $1::uuid", row.id); reads != (reader.every || !strings.HasSuffix(row.keys, "{*}")) {
				t.Errorf("%s: %s reads it: %t", row.name, reader.name, reads)
			}
		}
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comments"})
}

// ruleOfMessages are the fields by which a comment's entry in the registry differs from a message's, with the reason. Any
// other difference is a rule that a message has and its comment lacks.
var ruleOfMessages = map[string]string{
	"Parents": "a comment can be on a document", "WriterWhen": "a comment of an issue or a document has a parent", "WriterFactsFrom": "the bridge copies the message's",
	"Recipient": "a comment names the agent of a conversation in a column of its own", "Unfound": "the two name different items",
	"Changes": "an answer waits for the post that it answers in a conversation alone", "CopyChanges": "a comment names what it answers in two columns",
	"EveryProjectReader": "the viewer's own projects hold the mark", "GenericPlanStamp": "a plan", "GenericPlanPropagation": "a plan", "KeyOrderReason": "words", "LockOrder": "an order",
}

func differencesFromMessages(classes RowSecurityList) (found []string) {
	asComment := strings.NewReplacer("messages", "comments", "t.in_reply_to", answeredPost)
	messages, comments := reflect.ValueOf(classes["messages"]), reflect.ValueOf(classes["comments"])
	for index := range messages.NumField() {
		name := messages.Type().Field(index).Name
		want := asComment.Replace(fmt.Sprintf("%+v", messages.Field(index)))
		held := strings.ReplaceAll(fmt.Sprintf("%+v", comments.Field(index)), directPost+" and ", "")
		if name == "EveryProjectWhen" && want != "" && strings.HasPrefix(held, "("+want+" and ") {
			continue
		}
		if held != want && ruleOfMessages[name] == "" {
			found = append(found, name)
		}
	}
	return found
}

// TestACommentHasEveryRuleOfAMessage compares both entries of the registry field by field. The control takes the mark for
// readers of every project, and the keys of a quoted post, off the comment's.
func TestACommentHasEveryRuleOfAMessage(t *testing.T) {
	t.Parallel()
	if lacks := differencesFromMessages(RowSecurityClasses); len(lacks) != 0 {
		t.Errorf("the rule of a comment differs from the rule of a message in %v, and ruleOfMessages gives no reason", lacks)
	}
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	comments := classes["comments"]
	comments.EveryProjectWhen, comments.Targets = "", comments.Targets[1:]
	classes["comments"] = comments
	if lacks := differencesFromMessages(classes); !slices.Equal(lacks, []string{"Targets", "EveryProjectWhen"}) {
		t.Errorf("control: without both the comparison names %v", lacks)
	}
}

// appendAnswer appends the event that a server writes with an answer in a conversation: the agent's own is a comment.answered,
// and a person's a comment.created.
func appendAnswer(t *testing.T, database *Store, kind, answer string) (id string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `insert into events (type, actor, payload, notify, seq)
		select $1::text, c.author, jsonb_build_object('id', c.id, 'body', c.body, 'direct_session_id', c.direct_session_id, 'answers', c.answers, 'reply_to', c.reply_to,
			'thread_root_id', c.reply_to, 'thread_logins', jsonb_build_array(root.author ->> 'id')), false, (select count(*) + 1 from events)
		from comments c join comments root on root.id = c.reply_to where c.id = $2::uuid returning id::text`, kind, answer).Scan(&id); err != nil {
		t.Fatalf("append the %s of %s: %v", kind, answer, err)
	}
	return id
}

// answeredConversation is a conversation with an agent of the public project that an agent of the private one begins for
// carol. It answers the first post, and then the answer itself, so its second answer names the first post as the root alone.
// The tables' owner stores the answers, as a server does for an agent that received a post which it may not read.
func answeredConversation(t *testing.T, database *Store, request *Pool) (first, second string) {
	t.Helper()
	const carolsAgent, agentWrites = `{"kind":"user","id":"carol","act":{"session":"direct-private"}}`, `{"kind":"session","id":"direct-public"}`
	begins := Viewer{Session: agentOfPrivate, HeldTo: directPrivate, Sees: []string{directPrivate}}
	root := agentPost{author: carolsAgent, session: agentOfPublic, body: "Is this still running?"}.storeAs(t, request, &begins, "comments")
	first = agentPost{author: agentWrites, session: agentOfPublic, body: "It is.", answers: root}.storeAs(t, database.Pool, nil, "comments")
	second = agentPost{author: agentWrites, session: agentOfPublic, body: "It has ended.", answers: first}.storeAs(t, database.Pool, nil, "comments")
	return first, second
}

var answerReaders = []struct {
	name   string
	viewer Viewer
	sees   bool
}{
	{"a reader of both projects", Viewer{Person: "dave", Sees: everyDirectProject}, true},
	{"a reader of the answer's project alone", Viewer{Person: "erin", Sees: publicProjectAlone}, false},
	{"a full member who does not see the private project", Viewer{Person: "erin", Open: true, Sees: publicProjectAlone}, false},
}

// TestTheEventOfAnAnswerIsForWhoReadsTheAnsweredPost: the event names the post that it answers, the first post of the thread
// and the person who began it. The answer itself names no person, so whoever reads the agent's project goes on reading it. An
// event whose answered post nobody finds is as readable as its answer.
func TestTheEventOfAnAnswerIsForWhoReadsTheAnsweredPost(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	first, second := answeredConversation(t, database, request)
	for name, answer := range map[string]string{"the answer to the first post": first, "the answer to that answer": second} {
		for _, reader := range answerReaders {
			if !readsRow(t, request, reader.viewer, "comments", "id = $1::uuid", answer) {
				t.Errorf("%s does not read %s itself, so its event says nothing here", reader.name, name)
			}
		}
		for _, kind := range []string{"comment.answered", "comment.created"} {
			event := appendAnswer(t, database, kind, answer)
			for _, reader := range answerReaders {
				if reads := readsRow(t, request, reader.viewer, "events", "id = $1::bigint", event); reads != reader.sees {
					t.Errorf("%s reads the %s of %s: %t, its keys are %s", reader.name, kind, name, reads, keysHeldIn(t, database, "events", "id = $1::bigint", event))
				}
			}
		}
	}
	lost := appendAnswer(t, database, "comment.answered", first)
	changeRow(t, database, `insert into events (type, actor, payload, notify, seq) select type, actor, payload || '{"answers": "no id", "reply_to": "no id"}', false, 100 from events where id = $1::bigint`, lost)
	if !readsRow(t, request, answerReaders[1].viewer, "events", "seq = 100 and id > $1::bigint", lost) {
		t.Error("an event that names no stored post is hidden from whoever reads its answer")
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comments", "events"})
}

// TestTheFillKeepsTheRuleOfAMessageForOlderRows: the release before stored a notice, a reply that quotes it and the events of
// an answer with whole keys that lack the rule, and its key fill had ended or had not begun. So it did with each row that
// copied the keys of such a comment, and a copy keeps what it took. A reply can also quote a reply that the walk reaches after
// it, and then the next walk finds it. The step of the direct posts runs once every other step has ended, so the keys of each post stand by then. A second pass
// writes nothing.
func TestTheFillKeepsTheRuleOfAMessageForOlderRows(t *testing.T) {
	t.Parallel()
	before := migrationBefore(t, 20270101231500)
	for _, ended := range []bool{true, false} {
		t.Run(fmt.Sprintf("the fill had ended %t", ended), func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, before)
			changeRow(t, database, `insert into projects (key, name, default_assignee, visibility, owner) values
				('DIRPUB', 'direct public', 'alice', 'public', null), ('DIRPRIV', 'direct private', 'alice', 'private', 'alice')`)
			changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, 'DIRPRIV', true, 'bob'), ($2, 'DIRPUB', true, 'bob')`, agentOfPrivate, agentOfPublic)
			changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('DIRPUB-1', 'DIRPUB', 1, 'open', '00000000000000000001', '{"kind":"user","id":"carol"}')`)
			turnRowSecurityOnForTest(t, database)
			if ended {
				changeRow(t, database, `insert into key_fills (table_name, started_at, done_at) select step, now(), now() from unnest($1::text[]) step on conflict (table_name) do update set started_at = now(), done_at = now()`,
					keyFillSteps())
			}
			changeRow(t, database, unpauseKeyFill)
			request, err := OpenRequestPoolForTest(t.Context(), database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			storeOutboxComment(t, database, postedNotice)
			storeOutboxComment(t, database, ordinaryOfOutbox)
			quote := func(answered, words string) (id string) {
				t.Helper()
				if err := database.Pool.QueryRow(t.Context(), `insert into comments (issue_key, author, body, reply_to, answers, replies_to_quote)
					values ('DIRPUB-1', '{"kind":"user","id":"dave"}', 'Seen.', $1::uuid, $2::uuid, $3) returning id::text`, postedNotice, answered, words).Scan(&id); err != nil {
					t.Fatal(err)
				}
				return id
			}
			quoting := quote(postedNotice, noticeWords)
			quotingThat := quote(quoting, "Seen.")
			changeRow(t, database, `update comments set edited_at = now() where id = $1::uuid`, quoting)
			posts := []struct{ id, keys string }{
				{postedNotice, "DIRPUB - - {*}"}, {quoting, "DIRPUB - - {*}"}, {quotingThat, "DIRPUB - - {*}"}, {ordinaryOfOutbox, "DIRPUB - - {}"},
			}
			copying := slices.Concat(slices.Collect(maps.Keys(belowAComment)), slices.Collect(maps.Keys(copiedFromAComment)))
			for name := range RowSecurityClasses.copiesThatLackAMark() {
				if !slices.Contains(copying, name) {
					t.Errorf("%s copies the keys of a comment, and no row of it is filled here", name)
				}
			}
			for _, post := range posts {
				changeRow(t, database, commentSaidAgain, post.id)
				facts.Exec(t, database.Pool, `insert into going_requests (id, author, project, words, ends_at) values ($1::uuid, $2, 'DIRPUB', 'words', now() + interval '1 hour')`, post.id, carolWrites)
				for _, name := range copying {
					plantOfComment(t, database, name, post.id)
				}
			}
			changeRow(t, database, `update comment_deliveries set state = 'failed', error = 'The words of another agent.', error_author = jsonb_build_object('kind', 'session', 'id', $2::text) where comment_id = $1::uuid`, quoting, agentOfPrivate)
			first, second := answeredConversation(t, database, request)
			var events []string
			for _, answer := range []string{first, second} {
				for _, kind := range []string{"comment.answered", "comment.created"} {
					events = append(events, appendAnswer(t, database, kind, answer))
				}
			}
			if held := storedKeys(t, database, "comments", "t.id = '"+postedNotice+"'"); held != "DIRPUB - - {}" {
				t.Fatalf("the release before gives a notice the keys %q, so nothing is left to repair", held)
			}

			migrateAbove(t, database, before, latestVersion)
			var paused bool
			if err := database.Pool.QueryRow(t.Context(), `select paused from key_fill_control`).Scan(&paused); err != nil || paused != ended {
				t.Errorf("the migration leaves the fill paused %t (%v), want %t", paused, err, ended)
			}
			changeRow(t, database, unpauseKeyFill)
			copyMovedPostWriters(t, database, 0)
			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
				t.Fatal(err)
			}
			for _, post := range posts {
				for table, where := range map[string]string{"comments": "t.id = '" + post.id + "'", "events": "t.payload ->> 'id' = '" + post.id + "'"} {
					if held := storedKeys(t, database, table, where); held != post.keys {
						t.Errorf("after the fill the row of %s where %s holds %q, want %q", table, where, held, post.keys)
					}
				}
				marked := strings.HasSuffix(post.keys, "{*}")
				for _, name := range slices.Sorted(slices.Values(copying)) {
					row, read := belowAComment[name]
					where := row.where
					if !read {
						where = copiedFromAComment[name].where
					}
					var held bool
					if err := database.Pool.QueryRow(t.Context(), `select '*' = any(`+RowSecurityClasses[name].TargetColumn()+`) from public.`+name+` where `+where, post.id).Scan(&held); err != nil || held != marked {
						t.Errorf("after the fill the row of %s of the comment %s is for readers of every project alone %t (%v), want %t, its keys are %s", name, post.id, held, err, marked, keysHeldIn(t, database, name, where, post.id))
					}
					for _, reader := range noticeReaders {
						if !read {
							break
						}
						if reads := readsRow(t, request, reader.viewer, name, where, post.id); reads != (reader.every || !marked) {
							t.Errorf("after the fill %s reads the row of %s of the comment %s: %t", reader.name, name, post.id, reads)
						}
					}
				}
			}
			if held := storedKeys(t, database, "comment_deliveries", "t.comment_id = '"+quoting+"'"); held != "DIRPUB - - {*,DIRPRIV}" {
				t.Errorf("after the fill a failed delivery holds %q, want the mark beside the project of whoever wrote its error", held)
			}
			for _, event := range events {
				for _, reader := range answerReaders {
					if reads := readsRow(t, request, reader.viewer, "events", "id = $1::bigint", event); reads != reader.sees {
						t.Errorf("after the fill %s reads the event %s of an answer: %t, its keys are %s", reader.name, event, reads, keysHeldIn(t, database, "events", "id = $1::bigint", event))
					}
				}
			}
			requireRowSecurityExpectedKeys(t, database, []string{"comments", "events"})
			if written := passAgain(t, database, rowSecurityKeyFills()); written != 0 {
				t.Errorf("a second pass over every step writes %d rows, want none", written)
			}
		})
	}
}
