//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const (
	outboxWrites = `{"kind":"system","id":"dispatch-outbox"}`
	noticeWords  = "Dispatch did not deliver 1 event."

	noticeAsMessage, postedNotice   = "6d3f4b2e-9a0c-5e1f-8b7a-2c4d6e8f0a11", "6d3f4b2e-9a0c-5e1f-8b7a-2c4d6e8f0a12"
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

// TestACommentOfANoticeIsForReadersOfEveryProject: a notice of the outbox that is stored as a comment has the rule of one that
// is stored as a message. The outbox's ordinary comment leaves another project's role out, so whoever reads the issue reads it.
// An id of another kind is no reason to show a comment.
func TestACommentOfANoticeIsForReadersOfEveryProject(t *testing.T) {
	t.Parallel()
	database, request := openNoticeStore(t)
	changeRow(t, database, `insert into messages (id, issue_key, author, body) values ($1, 'DIRPUB-1', $2, $3)`, noticeAsMessage, outboxWrites, noticeWords)
	for _, id := range []string{noticeAsMessage, postedNotice, unknownNotice, ordinaryOfOutbox} {
		storeOutboxComment(t, database, id)
	}
	if kept, copied := keysHeldIn(t, database, "messages", "id = $1", noticeAsMessage), keysHeldIn(t, database, "comments", "id = $1", noticeAsMessage); kept != copied {
		t.Errorf("the comment of a notice holds %s, and the message with the same words %s", copied, kept)
	}
	for _, row := range []struct {
		name, id, keys string
		every          bool
	}{
		{"the comment of a notice that is a message too", noticeAsMessage, "DIRPUB - - {*}", true},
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
	"Parents": "a comment can be on a document", "WriterWhen": "a comment of an issue or a document has a parent", "WriterFactsFrom": "the writer of a message that became a comment is the message's",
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
