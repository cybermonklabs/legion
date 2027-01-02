//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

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

// laterEventsOfAComment are the events that hold a comment again after its first one.
var laterEventsOfAComment = []string{"comment.edited", "comment.deleted", "comment.resolved", "comment.reopened", "comment.anchor_refreshed"}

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

// plantCopyOfAComment stores such a row for the comment, stamped as the schema of that moment stamps it.
func plantCopyOfAComment(t *testing.T, database *Store, name, post string) {
	t.Helper()
	row := copiedFromAComment[name]
	plant(t, database, name, row.values(post))
	key := RowSecurityClasses[name].KeyColumn()
	changeRow(t, database, "update public."+name+" set "+key+" = "+key+" where "+row.where, post)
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
			plantBelowAComment(t, database, name, post.id, directPublic)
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
// it, and then the next walk finds it. The step of the direct posts runs once every other step has ended, so the keys of each
// post stand by then. A second pass writes nothing.
func TestTheFillKeepsTheRuleOfAMessageForOlderRows(t *testing.T) {
	t.Parallel()
	before := migrationBefore(t, 20270102060000)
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
				for _, kind := range laterEventsOfAComment {
					changeRow(t, database, `insert into events (issue_key, type, actor, payload, notify, seq) select issue_key, $2, actor, payload, false, (select count(*) + 1 from events)
						from events where type = 'comment.created' and payload ->> 'id' = $1`, post.id, kind)
				}
				facts.Exec(t, database.Pool, `insert into going_requests (id, author, project, words, ends_at) values ($1::uuid, $2, 'DIRPUB', 'words', now() + interval '1 hour')`, post.id, carolWrites)
				for name := range belowAComment {
					plantBelowAComment(t, database, name, post.id, directPublic)
				}
				for name := range copiedFromAComment {
					plantCopyOfAComment(t, database, name, post.id)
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
			if err := database.Pool.QueryRow(t.Context(), `select paused from key_fill_control`).Scan(&paused); err != nil || !paused {
				t.Errorf("the migration leaves the fill paused %t (%v), want it paused beside a notice without the mark", paused, err)
			}
			changeRow(t, database, unpauseKeyFill)
			copyMovedPostWriters(t, database, 0)
			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
				t.Fatal(err)
			}
			for _, post := range posts {
				if held := storedKeys(t, database, "comments", "t.id = '"+post.id+"'"); held != post.keys {
					t.Errorf("after the fill the comment %s holds %q, want %q", post.id, held, post.keys)
				}
				for _, kind := range append([]string{"comment.created"}, laterEventsOfAComment...) {
					if held := storedKeys(t, database, "events", "t.type = '"+kind+"' and t.payload ->> 'id' = '"+post.id+"'"); held != post.keys {
						t.Errorf("after the fill the %s of the comment %s holds %q, want %q", kind, post.id, held, post.keys)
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

// TestACopiedMessageHasItsRuleAtOnce: the comment that message_comments_make makes of an older message has the keys of that
// message with the write itself, so nothing has to walk over it again.
func TestACopiedMessageHasItsRuleAtOnce(t *testing.T) {
	t.Parallel()
	database, request := openNoticeStore(t)
	changeRow(t, database, messageBridgeOffForTest)
	const quotingNotice, quotingThat = "6d3f4b2e-9a0c-4e1f-8b7a-2c4d6e8f0a21", "6d3f4b2e-9a0c-4e1f-8b7a-2c4d6e8f0a22"
	const daveWrites = `{"kind":"user","id":"dave"}`
	for _, post := range []struct{ id, author, body, answers, quote any }{
		{bridgedNotice, outboxWrites, noticeWords, nil, nil},
		{quotingNotice, daveWrites, "Seen.", bridgedNotice, noticeWords},
		{quotingThat, daveWrites, "Seen too.", quotingNotice, "Seen."},
		{ordinaryOfOutbox, daveWrites, "A word.", nil, nil},
	} {
		changeRow(t, database, `insert into messages (id, issue_key, author, body, in_reply_to, replies_to_quote) values ($1, 'DIRPUB-1', $2, $3, $4::uuid, $5)`, post.id, post.author, post.body, post.answers, post.quote)
	}
	ids := []string{bridgedNotice, quotingNotice, quotingThat, ordinaryOfOutbox}
	if _, err := database.Pool.Exec(t.Context(), `select message_comments_make($1::uuid[])`, ids); err != nil {
		t.Fatalf("copy the messages: %v", err)
	}
	// A reply names the project of the post that it answers as a second one. On the same issue that is its own project.
	keys := func(table, id string) (held string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select jsonb_build_object('project', project_key, 'owner', owner, 'parties', parties, 'others', array_remove(target_project_keys, project_key),
			'their owner', target_owner_required, 'their parties', target_parties)::text from `+table+` where id = $1::uuid`, id).Scan(&held); err != nil {
			t.Fatalf("read the keys of %s in %s: %v", id, table, err)
		}
		return held
	}
	for _, id := range ids {
		if message, comment := keys("messages", id), keys("comments", id); message != comment {
			t.Errorf("the comment made of %s holds %s, and the message %s", id, comment, message)
		}
		for _, reader := range noticeReaders {
			if reads := readsRow(t, request, reader.viewer, "comments", "id = $1::uuid", id); reads != (reader.every || id == ordinaryOfOutbox) {
				t.Errorf("%s reads the comment made of %s: %t", reader.name, id, reads)
			}
		}
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comments"})
}

// watchedStep is a step of the key fill that looks at each of its batches, once it has committed.
func watchedStep(step keyFill, look func()) []keyFill {
	step.around = func(_ context.Context, batch func() (bool, error)) (bool, error) {
		done, err := batch()
		look()
		return done, err
	}
	return []keyFill{step}
}

// TestTheLastStepAddsToWhatAnEventHolds: the event of an answer took a project, and some a requirement of persons, when it was
// written, and no source of it names them any more. The step finds the event because it lacks the keys of a post that it
// answers. It adds those and takes nothing away. Nobody who did not read the event before reads it after any batch, also not
// where the answered post is closed or has no keys itself.
func TestTheLastStepAddsToWhatAnEventHolds(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility, owner) values ('DIRGONE', 'direct gone', 'alice', 'private', 'alice')`)
	const answering = `{"kind":"session","id":"direct-unplaced"}`
	rootOf := func(answer string) (root string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select reply_to::text from comments where id = $1::uuid`, answer).Scan(&root); err != nil {
			t.Fatal(err)
		}
		return root
	}
	across, _ := answeredConversation(t, database, request)
	closed, _ := answeredConversation(t, database, request)
	closedForEvery, _ := answeredConversation(t, database, request)
	unkeyed, besideUnkeyed := answeredConversation(t, database, request)
	var roots [2]string
	for index := range roots {
		roots[index] = agentPost{author: carolWrites, session: agentUnplaced, body: "Is it running?"}.storeAs(t, database.Pool, nil, "comments")
	}
	var admitted []string
	if err := database.Pool.QueryRow(t.Context(), `select parties from comments where id = $1::uuid and project_key is null`, roots[0]).Scan(&admitted); err != nil || len(admitted) < 2 {
		t.Fatalf("the post to an agent without a project admits %v (%v), want two persons or more", admitted, err)
	}
	changeRow(t, database, `update agent_sessions set project_key = 'DIRPUB', placed_by_broker = true where id = $1`, agentUnplaced)
	var toPersons [2]string
	for index, root := range roots {
		toPersons[index] = agentPost{author: answering, session: agentUnplaced, body: "It is.", answers: root}.storeAs(t, database.Pool, nil, "comments")
	}
	type keys struct {
		projects []string
		required bool
		persons  []string
	}
	gone := keys{projects: []string{"DIRGONE"}}
	events := map[string]struct {
		answer     string
		held, want keys
		id         string
	}{
		"a post of another project":                           {answer: across, held: gone, want: keys{projects: []string{"DIRGONE", directPrivate}}},
		"a post of persons":                                   {answer: toPersons[0], held: keys{[]string{"DIRGONE"}, true, []string{admitted[0], "person:zoe"}}, want: keys{[]string{"DIRGONE"}, true, admitted[:1]}},
		"a post of persons, none of them the same":            {answer: toPersons[1], held: keys{[]string{"DIRGONE"}, true, []string{"person:zoe"}}, want: keys{[]string{"DIRGONE"}, true, nil}},
		"a closed post":                                       {answer: closed, held: gone, want: keys{projects: []string{NobodyTarget, "DIRGONE", directPrivate}}},
		"a closed post, for readers of every project before":  {answer: closedForEvery, want: keys{projects: []string{NobodyTarget, directPrivate}}},
		"a post without keys, in a thread of another project": {answer: besideUnkeyed, held: gone, want: keys{projects: []string{"DIRGONE", directPrivate}}},
	}
	for name, event := range events {
		event.id = appendAnswer(t, database, "comment.answered", event.answer)
		events[name] = event
		changeRow(t, database, `update events set copied_project_keys = coalesce($2::text[], '{}'), copied_owner_required = $3, copied_parties = coalesce($4::text[], '{}') where id = $1::bigint`,
			event.id, event.held.projects, event.held.required, event.held.persons)
	}
	storeWithoutKeys(t, database, `update events set target_project_keys = '{*}' where id = $1::bigint`, events["a closed post, for readers of every project before"].id)
	storeWithoutKeys(t, database, `update comments set target_project_keys = array['!', 'DIRPRIV'] where id = any($1::uuid[])`, []string{rootOf(closed), rootOf(closedForEvery)})
	storeWithoutKeys(t, database, `update comments set project_key = null, owner = null, parties = null, target_project_keys = null where id = $1::uuid`, unkeyed)

	publicAlone, batches := Viewer{Person: "erin", Open: true, Sees: publicProjectAlone}, 0
	nobodyNew := func() {
		batches++
		for name, event := range events {
			if readsRow(t, request, publicAlone, "events", "id = $1::bigint", event.id) {
				t.Errorf("after %d batches a full member who sees the public project alone reads the event of the answer to %s, its keys are %s", batches-1, name, keysHeldIn(t, database, "events", "id = $1::bigint", event.id))
			}
		}
	}
	nobodyNew()
	copyMovedPostWriters(t, database, 0)
	setKeyFillSteps(t, database, nil, 0, slices.DeleteFunc(keyFillSteps(), func(step string) bool { return step == directPostsStep }))
	changeRow(t, database, unpauseKeyFill)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, watchedStep(RowSecurityClasses.directPostsStep(), nobodyNew)); err != nil {
		t.Fatal(err)
	}
	requireDirectPostsStep(t, database, "beside events that lack a source", true)
	if batches < 2 {
		t.Errorf("the step was looked at after %d batches, want one or more", batches-1)
	}
	for name, event := range events {
		var held keys
		if err := database.Pool.QueryRow(t.Context(), `select array(select unnest(target_project_keys) except select subject_project order by 1), target_owner_required, array(select unnest(target_parties) order by 1) from events where id = $1::bigint`, event.id).
			Scan(&held.projects, &held.required, &held.persons); err != nil {
			t.Fatal(err)
		}
		slices.Sort(held.projects)
		if !slices.Equal(held.projects, event.want.projects) || held.required != event.want.required || !slices.Equal(held.persons, event.want.persons) {
			t.Errorf("after the step the event of the answer to %s holds %+v, want %+v", name, held, event.want)
		}
	}
	if !readsRow(t, request, Viewer{Person: "dave", Sees: append([]string{"DIRGONE"}, everyDirectProject...)}, "events", "id = $1::bigint", events["a post of another project"].id) {
		t.Error("who sees each project that the event holds does not read it")
	}
}

// TestNoStepShowsARowWhoseSourceIsClosed: two other steps give a whole row a further source. The event of an answer to a message
// takes that message's keys, and the kept answer of a broadcast those of the broadcast, beside what each held. Where the source
// is closed the row is closed too at the end, and after no batch is it without keys.
func TestNoStepShowsARowWhoseSourceIsClosed(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility, owner) values ('DIRGONE', 'direct gone', 'alice', 'private', 'alice')`)
	const asked, answer, sent, copied = "9f000000-0000-4000-8000-0000000000a1", "9f000000-0000-4000-8000-0000000000a2", "9f000000-0000-4000-8000-0000000000a3", "9f000000-0000-4000-8000-0000000000a4"
	const answers = `{"kind":"session","id":"direct-public"}`
	changeRow(t, database, `insert into messages (id, author, body, target) values ($1, $2, 'Is it running?', 'session:direct-public')`, asked, carolWrites)
	changeRow(t, database, `insert into messages (id, author, body, target, in_reply_to) values ($1, $2, 'It is.', 'session:direct-public', $3)`, answer, answers, asked)
	var event string
	if err := database.Pool.QueryRow(t.Context(), `insert into events (type, actor, payload, notify, seq) values ('message.answered', $1::jsonb, jsonb_build_object('id', $2::text, 'in_reply_to', $3::text, 'reply_body', 'Is it'), false, 1) returning id::text`, answers, answer, asked).Scan(&event); err != nil {
		t.Fatal(err)
	}
	plant(t, database, "broadcasts", map[string]any{"id": sent, "author": map[string]any{"kind": "user", "id": "carol"}})
	changeRow(t, database, `insert into comments (id, direct_session_id, author, body, broadcast_id) values ($1, $2, $3, 'To all.', $4)`, copied, agentOfPublic, carolWrites, sent)
	plant(t, database, "request_keys", map[string]any{"login": "carol", "idempotency_key": "kept", "recovery": map[string]any{"broadcast_id": sent}})
	changeRow(t, database, `update events set copied_project_keys = '{DIRGONE}', copied_owner_required = false, copied_parties = '{}' where id = $1::bigint`, event)
	changeRow(t, database, `update request_keys set copied_project_keys = '{DIRGONE}', copied_owner_required = false, copied_parties = '{}'`)
	storeWithoutKeys(t, database, `update messages set target_project_keys = '{!,DIRPRIV}' where id = $1::uuid`, asked)
	storeWithoutKeys(t, database, `update broadcasts set target_project_keys = '{!,DIRPRIV}' where id = $1::uuid`, sent)
	changeRow(t, database, unpauseKeyFill)
	keptAnswers, found := RowSecurityClasses.directPostStep("request_keys")
	if !found {
		t.Fatal("no step gives a kept answer the keys of its broadcast")
	}
	closedKeys := map[string]string{"events": "{!,DIRGONE,DIRPRIV}", "request_keys": "{!,DIRGONE,DIRPRIV,DIRPUB}"}
	for _, step := range []keyFill{RowSecurityClasses.replyPreviews(), keptAnswers} {
		changeRow(t, database, `insert into key_fills (table_name) values ($1) on conflict (table_name) do update set started_at = null, done_at = null, next_block = 0, stale = 0`, step.progress)
		batches := 0
		if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, watchedStep(step, func() {
			batches++
			contentWant(t, database, `select count(*) || ' ' || count(*) filter (where target_project_keys is null) from `+step.table+` where target_project_keys && '{DIRGONE}' or target_project_keys is null`, "1 0")
			if readsRow(t, request, Viewer{Person: "erin", Open: true, Sees: publicProjectAlone}, "events", "id = $1::bigint", event) {
				t.Errorf("after %d batches of the step %s a full member who sees the public project alone reads the event of the answer", batches, step.progress)
			}
		})); err != nil {
			t.Fatalf("the step %s: %v", step.progress, err)
		}
		if batches == 0 {
			t.Errorf("the step %s ran no batch", step.progress)
		}
		contentWant(t, database, `select target_project_keys::text from `+step.table+` where target_project_keys && '{DIRGONE}'`, closedKeys[step.table])
		contentWant(t, database, `select (done_at is not null)::text from key_fills where table_name = '`+step.progress+`'`, "true")
	}
}

// TestTheFillBeginsAgainOnlyForARowThatTheRuleChanges: the migration comes while a key fill is under way. Beside rows that
// have the same keys by either rule it writes to no row of the fill, so the fill goes on. Otherwise it begins the steps again
// that find the rows with other keys, each where it has begun, and pauses the fill wherever that is.
func TestTheFillBeginsAgainOnlyForARowThatTheRuleChanges(t *testing.T) {
	t.Parallel()
	const ours = 20270102060000
	before := migrationBefore(t, ours)
	stepsBesideANotice := []string{"comment_deliveries", "comments", "delivery_intents", "direct_posts", "going_events", "going_request_posts", "going_request_sources", "post_body_history", "request_keys"}
	const stateOfTheFill = `select jsonb_build_object('steps', (select jsonb_object_agg(f.table_name, to_jsonb(f) || jsonb_build_object('written by', f.xmin::text)) from key_fills f),
		'control', (select jsonb_agg(to_jsonb(c) || jsonb_build_object('written by', c.xmin::text)) from key_fill_control c))::text`
	for _, stored := range []struct {
		name   string
		store  func(t *testing.T, database *Store, request *Pool)
		ahead  []string
		again  []string
		paused bool
	}{
		{"rows that the rule leaves as they are", func(t *testing.T, database *Store, _ *Pool) {
			t.Helper()
			storeOutboxComment(t, database, ordinaryOfOutbox)
			changeRow(t, database, `insert into messages (id, issue_key, author, body) values ($1, 'DIRPUB-1', $2, $3)`, bridgedNotice, outboxWrites, noticeWords)
			const asked, answer, answering = "6d3f4b2e-9a0c-4e1f-8b7a-2c4d6e8f0a31", "6d3f4b2e-9a0c-4e1f-8b7a-2c4d6e8f0a32", `{"kind":"session","id":"direct-public"}`
			changeRow(t, database, `insert into messages (id, author, body, target) values ($1, $2, 'Is it running?', 'session:direct-public')`, asked, carolWrites)
			changeRow(t, database, `insert into messages (id, author, body, target, in_reply_to) values ($1, $2, 'It is.', 'session:direct-public', $3)`, answer, answering, asked)
			changeRow(t, database, `select message_comments_make(array[$1::uuid])`, answer)
			inOneProject := agentPost{author: answering, session: agentOfPublic, body: "It has ended.", answers: asked}.storeAs(t, database.Pool, nil, "comments")
			appendAnswer(t, database, "comment.answered", inOneProject)
		}, nil, nil, false},
		{"the comment of a notice", func(t *testing.T, database *Store, _ *Pool) {
			t.Helper()
			storeOutboxComment(t, database, postedNotice)
		}, nil, stepsBesideANotice, true},
		{"the comment of a notice ahead of the walk over the comments", func(t *testing.T, database *Store, _ *Pool) {
			t.Helper()
			storeOutboxComment(t, database, postedNotice)
		}, stepsBesideANotice, nil, true},
		{"the event of an answer across two projects", func(t *testing.T, database *Store, request *Pool) {
			t.Helper()
			first, _ := answeredConversation(t, database, request)
			appendAnswer(t, database, "comment.answered", first)
		}, nil, []string{directPostsStep}, true},
		{"the event of an answer to a post without keys", func(t *testing.T, database *Store, _ *Pool) {
			t.Helper()
			const asked = "6d3f4b2e-9a0c-4e1f-8b7a-2c4d6e8f0a31"
			storeWithoutKeys(t, database, `insert into comments (id, direct_session_id, author, body) values ($1, $2, $3, 'Is it running?')`, asked, agentOfPublic, `{"kind":"session","id":"direct-private"}`)
			answer := agentPost{author: `{"kind":"session","id":"direct-public"}`, session: agentOfPublic, body: "It is.", answers: asked}.storeAs(t, database.Pool, nil, "comments")
			appendAnswer(t, database, "comment.answered", answer)
		}, nil, []string{directPostsStep}, true},
	} {
		t.Run(stored.name, func(t *testing.T) {
			t.Parallel()
			database, request := openFillUnderWay(t, before, stored.ahead)
			stored.store(t, database, request)
			var held, left string
			if err := database.Pool.QueryRow(t.Context(), stateOfTheFill).Scan(&held); err != nil {
				t.Fatal(err)
			}
			migrateAbove(t, database, before, ours)
			if err := database.Pool.QueryRow(t.Context(), stateOfTheFill).Scan(&left); err != nil {
				t.Fatal(err)
			}
			if !stored.paused && held != left {
				t.Errorf("the migration leaves the fill as %s, want it untouched as %s", left, held)
			}
			if again := readNames(t, database.Pool, `select table_name from key_fills where next_block = 0 and stale = 0 and done_at is null and started_at is not null order by table_name collate "C"`); !slices.Equal(again, stored.again) {
				t.Errorf("the steps %v begin again, want %v", again, stored.again)
			}
			requireKeyFillPaused(t, database, "after the migration", stored.paused)
		})
	}
}

// TestTheMigrationLeavesAPauseThatStands: a fill that a migration paused goes on by itself once every server has the new build,
// which is read from the transaction that wrote the pause. One that somebody else paused must not, so the migration does not
// write the pause again.
func TestTheMigrationLeavesAPauseThatStands(t *testing.T) {
	t.Parallel()
	const ours = 20270102060000
	before := migrationBefore(t, ours)
	database, _ := openFillUnderWay(t, before, nil)
	storeOutboxComment(t, database, postedNotice)
	changeRow(t, database, `update key_fill_control set paused = true`)
	const writtenBy = `select xmin::text from key_fill_control`
	paused := readNames(t, database.Pool, writtenBy)
	migrateAbove(t, database, before, ours)
	if left := readNames(t, database.Pool, writtenBy); !slices.Equal(left, paused) {
		t.Errorf("the pause was written by the transaction %v, and after the migration by %v", paused, left)
	}
	contentWant(t, database, `select (done_at is null and next_block = 0)::text from key_fills where table_name = 'comments'`, "true")
}

// openFillUnderWay is a database of an earlier release whose key fill has not come to the steps ahead. It has ended every
// second one of the others and walks the rest.
func openFillUnderWay(t *testing.T, version int, ahead []string) (database *Store, request *Pool) {
	t.Helper()
	database = openMigratedTestStore(t, version)
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility, owner) values
		('DIRPUB', 'direct public', 'alice', 'public', null), ('DIRPRIV', 'direct private', 'alice', 'private', 'alice')`)
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, 'DIRPRIV', true, 'bob'), ($2, 'DIRPUB', true, 'bob')`, agentOfPrivate, agentOfPublic)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('DIRPUB-1', 'DIRPUB', 1, 'open', '00000000000000000001', '{"kind":"user","id":"carol"}')`)
	changeRow(t, database, messageBridgeOffForTest)
	turnRowSecurityOnForTest(t, database)
	changeRow(t, database, `insert into key_fills (table_name, next_block, stale, filled, started_at, done_at)
		select step, 7, 2, 5, now(), case when place % 2 = 0 then now() end from unnest($1::text[]) with ordinality steps (step, place)
		on conflict (table_name) do update set next_block = excluded.next_block, stale = excluded.stale, filled = excluded.filled, started_at = excluded.started_at, done_at = excluded.done_at`,
		slices.DeleteFunc(keyFillSteps(), func(step string) bool { return slices.Contains(ahead, step) }))
	changeRow(t, database, unpauseKeyFill)
	request, err := OpenRequestPoolForTest(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return database, request
}

// olderWalkOverComments is the step that a server of the release before runs over the comments. It looks at the pause before
// each batch, as that server does.
func olderWalkOverComments(t *testing.T, database *Store) (older RowSecurityList, walk []keyFill) {
	t.Helper()
	older = beforeMessageRules(RowSecurityClasses)
	walk = slices.DeleteFunc(older.keyFills(), func(fill keyFill) bool { return fill.table != "comments" || fill.progress != "" })
	if len(walk) != 1 {
		t.Fatalf("the release before has %d walks over the comments, want 1", len(walk))
	}
	walk[0].around = database.pausedAndPaced(database.clk(), func(float64, int64, time.Duration, int64) time.Duration { return 0 })
	return older, walk
}

// TestAnOlderServersWalkMeetsThePause: the release before stored a notice with whole keys, and its key fill has not come to the
// comments when the migration runs. Its walk would pass by the notice and end the step, so it has to meet the pause. Once the
// fill goes on, the walk of the new server gives the notice its mark.
func TestAnOlderServersWalkMeetsThePause(t *testing.T) {
	t.Parallel()
	const ours = 20270102060000
	before := migrationBefore(t, ours)
	database, _ := openFillUnderWay(t, before, RowSecurityClasses.stepsOfMessageRules())
	storeOutboxComment(t, database, postedNotice)
	migrateAbove(t, database, before, ours)
	older, walk := olderWalkOverComments(t, database)
	if err := database.fillKeys(t.Context(), discardLog, older, walk); !errors.Is(err, ErrKeyFillPaused) {
		t.Errorf("the walk of the release before answers %v, want %v", err, ErrKeyFillPaused)
	}
	contentWant(t, database, `select count(*)::text from key_fills where table_name = 'comments' and done_at is not null`, "0")
	changeRow(t, database, unpauseKeyFill)
	newer := slices.DeleteFunc(rowSecurityKeyFills(), func(fill keyFill) bool { return fill.table != "comments" || fill.progress != "" })
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, newer); err != nil {
		t.Fatal(err)
	}
	if held := storedKeys(t, database, "comments", "t.id = '"+postedNotice+"'"); held != "DIRPUB - - {*}" {
		t.Errorf("the fill leaves the notice with the keys %q, want the mark", held)
	}
}

// TestAnOlderServersWalkGivesANoticeItsMark: beside the new server one of the release before can still walk over the comments.
// It works out the keys without the mark, and the stamp, which every server shares, gives the mark to the row.
func TestAnOlderServersWalkGivesANoticeItsMark(t *testing.T) {
	t.Parallel()
	database, _ := openNoticeStore(t)
	const quoting = "6d3f4b2e-9a0c-4e1f-8b7a-2c4d6e8f0a21"
	storeWithoutKeys(t, database, `insert into comments (id, issue_key, author, body) values ($1, 'DIRPUB-1', $2, $3)`, postedNotice, outboxWrites, noticeWords)
	storeWithoutKeys(t, database, `insert into comments (id, issue_key, author, body, reply_to, answers, replies_to_quote) values ($1, 'DIRPUB-1', $2, 'Seen.', $3, $3, $4)`, quoting, carolWrites, postedNotice, noticeWords)
	changeRow(t, database, `insert into key_fills (table_name, started_at) values ('comments', now()) on conflict (table_name) do update set next_block = 0, stale = 0, done_at = null`)
	changeRow(t, database, unpauseKeyFill)
	older, walk := olderWalkOverComments(t, database)
	if err := database.fillKeys(t.Context(), discardLog, older, walk); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{postedNotice, quoting} {
		if held := storedKeys(t, database, "comments", "t.id = '"+id+"'"); held != "DIRPUB - - {*}" {
			t.Errorf("the walk of the release before leaves the comment %s with the keys %q, want the mark", id, held)
		}
	}
	contentWant(t, database, `select (done_at is not null)::text from key_fills where table_name = 'comments'`, "true")
}
