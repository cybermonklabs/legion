package storetest

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MessageShapesOn is what SeedMessageShapes writes its shapes on, each of which the caller's
// database already holds or the caller names: an issue, the login of the person who writes the
// person's posts and dismisses and pins them, three sessions, and a role whose posts target
// role:<Role>. Only the first two sessions are sent anything still pending; the third received a
// broadcast copy that was sent, so it need not be live.
type MessageShapesOn struct {
	IssueKey string
	Login    string
	Sessions [3]string
	Role     string
}

// MessageShape is the name of one shape of post that a release before this one stored as a
// message, which the moved posts' tests carry and compare one by one.
type MessageShape string

// The shapes SeedMessageShapes writes, one of each.
const (
	ShapeIssueMessage        MessageShape = "an issue message"
	ShapeReplyToAReply       MessageShape = "a reply that answers a reply"
	ShapeTargetedAttempts    MessageShape = "a targeted message with attempts pending, sent, queued, failed, taken, withdrawn, connected_only and with urgency"
	ShapeCommandOutcome      MessageShape = "a direct message whose taken attempt has a command outcome"
	ShapeDirectFollowUp      MessageShape = "a direct message with its answer and its follow-up reply"
	ShapeRoleTwoSessions     MessageShape = "a direct message to a role whose two attempts reached two sessions in turn"
	ShapeRoleNoSession       MessageShape = "a direct message to a role that no attempt has brought to a session yet"
	ShapePendingDirect       MessageShape = "a person's direct message to a session whose one attempt is pending"
	ShapeUnaddressed         MessageShape = "a direct message whose target names no session or role"
	ShapeBroadcast           MessageShape = "a broadcast with three copies"
	ShapeEdited              MessageShape = "an edited message with its history"
	ShapeDeleted             MessageShape = "a deleted message with its history"
	ShapeCitedBlock          MessageShape = "a message whose block another post cites"
	ShapeCitesMessage        MessageShape = "a post that cites dispatch://KEY/message/<id>"
	ShapeKeyedWrite          MessageShape = "a keyed message write"
	ShapeDismissedDirect     MessageShape = "a dismissal of a direct thread"
	ShapeDismissedIssue      MessageShape = "a dismissal of an issue thread"
	ShapePinned              MessageShape = "an issue pin of a message"
	ShapeQuestionAnswer      MessageShape = "a question map whose answer is a message"
	ShapeOwedMark            MessageShape = "a mark of kind message"
	ShapeAskRewriteQuestion  MessageShape = "an Ask Rewrite side question with its ask_rewrites row"
	ShapeRoleUndeliveredNote MessageShape = "a role-undelivered note"
	ShapeKeptExpiry          MessageShape = "a kept-delivery expiry"
	ShapeGoingPost           MessageShape = "a message a going request posted"
	ShapeNamedPerson         MessageShape = "an issue message that names a person"
)

// MessageShapes is the id of every messages row SeedMessageShapes wrote, by its shape: the
// shape's own post first, then the rest of its conversation in the order they were written.
type MessageShapes map[MessageShape][]string

// ShapeOf is the shape whose rows hold the message id, and false for an id no shape wrote.
func (s MessageShapes) ShapeOf(id string) (MessageShape, bool) {
	for shape, ids := range s {
		if slices.Contains(ids, id) {
			return shape, true
		}
	}
	return "", false
}

// IDs is every message id of every shape, sorted.
func (s MessageShapes) IDs() []string {
	var ids []string
	for _, shape := range slices.Sorted(maps.Keys(s)) {
		ids = append(ids, s[shape]...)
	}
	slices.Sort(ids)
	return ids
}

// SeedMessageShapes writes one post of each MessageShape by SQL into the message tables and the
// tables that name a message, as the base's own writers leave them, on what on names, and answers
// the ids it wrote. Each pending attempt gets the base's delivery_intents row, unclaimed and with
// no event, so a relay can send it: the targeted message's last attempt, the role post no attempt
// has reached, the person's direct message still pending, the broadcast's third copy and the Ask
// Rewrite side question. It writes no project, issue or session, so a database takes it once.
func SeedMessageShapes(t testing.TB, database *store.Store, on MessageShapesOn) MessageShapes {
	t.Helper()
	w := newShapeWriter(t, database, on)
	w.requestedShapes()
	w.unrequestedShapes()
	return w.shapes
}

// SeedUnrequestedMessageShapes writes the shapes of SeedMessageShapes that no request to the base
// makes, for a test that has a running base make the others. The base has no route for a message to
// a role with no issue (ShapeRoleTwoSessions, ShapeRoleNoSession, ShapeKeptExpiry), and each route
// refuses a target that names no session or role (ShapeUnaddressed). The others are written by the
// base's own passes: the block index (ShapeCitedBlock), the question map (ShapeQuestionAnswer), the
// queues' owed marks (ShapeOwedMark), an Ask Rewrite's run (ShapeAskRewriteQuestion), the outbox
// (ShapeRoleUndeliveredNote) and a going run (ShapeGoingPost).
func SeedUnrequestedMessageShapes(t testing.TB, database *store.Store, on MessageShapesOn) MessageShapes {
	t.Helper()
	w := newShapeWriter(t, database, on)
	w.unrequestedShapes()
	return w.shapes
}

func newShapeWriter(t testing.TB, database *store.Store, on MessageShapesOn) *shapeWriter {
	t.Helper()
	w := &shapeWriter{t: t, ctx: context.Background(), database: database, on: on, shapes: MessageShapes{}}
	w.person = w.actor("user", on.Login)
	w.sessions = [3]string{w.actor("session", on.Sessions[0]), w.actor("session", on.Sessions[1]), w.actor("session", on.Sessions[2])}
	return w
}

// requestedShapes writes the shapes that a request to the base makes.
func (w *shapeWriter) requestedShapes() {
	w.t.Helper()
	on, issue := w.on, &w.on.IssueKey
	toSession := func(index int) *string { target := "session:" + on.Sessions[index]; return &target }

	w.message(ShapeIssueMessage, seededMessage{issue: issue, author: w.person, body: "An issue message."})

	root := w.message(ShapeReplyToAReply, seededMessage{issue: issue, author: w.person, body: "The thread's root."})
	reply := w.message(ShapeReplyToAReply, seededMessage{issue: issue, author: w.sessions[0], body: "A reply to the root.", inReplyTo: &root})
	w.message(ShapeReplyToAReply, seededMessage{issue: issue, author: w.person, body: "A reply that answers the reply.", inReplyTo: &reply})

	targeted := w.message(ShapeTargetedAttempts, seededMessage{issue: issue, author: w.person, body: "A message to a session on the issue.", target: toSession(0)})
	failed, queuedOnly, high := "the listener refused the send", "connected_only", "high"
	for _, attempt := range []seededAttempt{
		{delivery: "btw", session: on.Sessions[0], state: "failed", errorText: &failed, connectedOnly: &queuedOnly},
		{delivery: "aside", session: on.Sessions[0], state: "queued", envelope: true},
		{delivery: "steer", session: on.Sessions[0], state: "sent", envelope: true, urgency: &high},
		{delivery: "btw", session: on.Sessions[0], state: "sent", envelope: true, withdrawn: true},
		{delivery: "steer", session: on.Sessions[0], state: "sent", envelope: true, taken: true},
		{delivery: "btw", session: on.Sessions[0], state: "pending"},
	} {
		w.attempt(targeted, issue, *toSession(0), attempt)
	}

	command := w.message(ShapeCommandOutcome, seededMessage{author: w.person, body: "/compact", target: toSession(0)})
	ran := "ran"
	w.attempt(command, nil, *toSession(0), seededAttempt{delivery: "steer", session: on.Sessions[0], state: "sent", envelope: true, taken: true, commandOutcome: &ran})

	direct := w.message(ShapeDirectFollowUp, seededMessage{author: w.person, body: "A direct message.", target: toSession(0)})
	answer := w.message(ShapeDirectFollowUp, seededMessage{author: w.sessions[0], body: "The session's answer.", target: toSession(0), inReplyTo: &direct})
	w.message(ShapeDirectFollowUp, seededMessage{author: w.sessions[0], body: "The session's follow-up.", target: toSession(0), inReplyTo: &direct})
	w.attempt(direct, nil, *toSession(0), seededAttempt{delivery: "steer", session: on.Sessions[0], state: "sent", envelope: true, reply: &answer})

	pending := w.message(ShapePendingDirect, seededMessage{author: w.person, body: "A direct message still on its way.", target: toSession(0)})
	w.attempt(pending, nil, *toSession(0), seededAttempt{delivery: "steer", session: on.Sessions[0], state: "pending"})

	broadcast := w.id("the broadcast", `
		insert into broadcasts (author, body, delivery) values ($1::jsonb, 'A broadcast.', 'steer') returning id::text`, w.person)
	for position, session := range []int{2, 0, 1} {
		copied := w.message(ShapeBroadcast, seededMessage{author: w.person, body: "A broadcast.", target: toSession(session), broadcast: &broadcast, position: &position})
		state, envelope := "sent", true
		if position == 2 {
			state, envelope = "pending", false
		}
		w.attempt(copied, nil, *toSession(session), seededAttempt{delivery: "steer", session: on.Sessions[session], state: state, envelope: envelope, broadcast: true})
	}

	edited := w.message(ShapeEdited, seededMessage{issue: issue, author: w.person, body: "The first text."})
	w.history(edited, "The first text.")
	w.exec("the edit", `update messages set body = 'The edited text.', edited_at = now() where id = $1`, edited)

	deleted := w.message(ShapeDeleted, seededMessage{issue: issue, author: w.person, body: "The deleted text."})
	w.history(deleted, "The deleted text.")
	w.exec("the delete", `update messages set body = '', deleted_at = now(), deleted_by = $2::jsonb where id = $1`, deleted, w.person)

	cited := w.id("the cited message", `
		insert into messages (issue_key, author, body) values ($1, $2::jsonb, 'The cited message.') returning id::text`, on.IssueKey, w.person)
	citing := w.message(ShapeCitesMessage, seededMessage{issue: issue, author: w.person, body: "See dispatch://" + on.IssueKey + "/message/" + cited + "."})
	w.shapes[ShapeCitesMessage] = append(w.shapes[ShapeCitesMessage], cited)
	w.exec("the citing message's reference", `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('message', $1, 'message', $2)`, citing, cited)

	keyed := w.message(ShapeKeyedWrite, seededMessage{issue: issue, author: w.person, body: "A keyed message."})
	w.exec("the keyed write's recovery point", `
		insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, recovery, committed_at)
		values ($1, 'seed-' || $2, 'seed-digest', 'POST', '/api/v1/issues/' || $3 || '/messages', null, 201,
		        jsonb_build_object('message_id', $2::text, 'delivery', ''), now())`, on.Login, keyed, on.IssueKey)
	w.exec("the keyed write's send key", `
		insert into message_send_request_keys (message_id, send_request_key) values ($1::uuid, 'send-' || $1::uuid)`, keyed)

	dismissedDirect := w.message(ShapeDismissedDirect, seededMessage{author: w.person, body: "A direct thread the person dismisses.", target: toSession(1)})
	dismissedAnswer := w.message(ShapeDismissedDirect, seededMessage{author: w.sessions[1], body: "An answer before the dismissal.", target: toSession(1), inReplyTo: &dismissedDirect})
	w.attempt(dismissedDirect, nil, *toSession(1), seededAttempt{delivery: "steer", session: on.Sessions[1], state: "sent", envelope: true, reply: &dismissedAnswer})
	w.exec("the direct thread's dismissal", `
		insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ($1, $2, now())`, on.Login, dismissedDirect)

	dismissedIssue := w.message(ShapeDismissedIssue, seededMessage{issue: issue, author: w.sessions[0], body: "An issue thread the person dismisses."})
	w.message(ShapeDismissedIssue, seededMessage{issue: issue, author: w.sessions[1], body: "A reply in it.", inReplyTo: &dismissedIssue})
	w.exec("the issue thread's dismissal", `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, dismissed_at)
		values ($1, $2, 'message', (select project_key from issues where key = $3), $3, now(), now())
		on conflict (login, thread_id) do update set dismissed_at = now()`, on.Login, dismissedIssue, on.IssueKey)

	pinned := w.message(ShapePinned, seededMessage{issue: issue, author: w.person, body: "A pinned message."})
	w.exec("the pin", `
		insert into user_issue_state (login, issue_key, dismissed) values ($1, $2, jsonb_build_array('pinned_items:message:' || $3))
		on conflict (login, issue_key) do update set dismissed = user_issue_state.dismissed || excluded.dismissed`, on.Login, on.IssueKey, pinned)

	named := w.message(ShapeNamedPerson, seededMessage{issue: issue, author: w.sessions[0], body: "@" + on.Login + " look at this."})
	w.exec("the person the message names", `
		insert into item_person_mentions (message_id, login, writer) values ($1, $2, $3::jsonb)`, named, on.Login, w.sessions[0])
}

// unrequestedShapes writes the shapes that no request to the base makes (SeedUnrequestedMessageShapes).
func (w *shapeWriter) unrequestedShapes() {
	w.t.Helper()
	on, issue := w.on, &w.on.IssueKey
	toRole, toFirst := "role:"+on.Role, "session:"+on.Sessions[0]

	roleTwo := w.message(ShapeRoleTwoSessions, seededMessage{author: w.person, body: "A message to the role.", target: &toRole})
	w.attempt(roleTwo, nil, toRole, seededAttempt{delivery: "steer", session: on.Sessions[0], state: "sent", envelope: true})
	w.attempt(roleTwo, nil, toRole, seededAttempt{delivery: "steer", session: on.Sessions[1], state: "sent", envelope: true})

	roleNone := w.message(ShapeRoleNoSession, seededMessage{author: w.person, body: "A message to the role that has reached no session.", target: &toRole})
	w.attempt(roleNone, nil, toRole, seededAttempt{delivery: "steer", session: "", state: "pending"})

	unaddressedTarget := "seed-target"
	unaddressed := w.message(ShapeUnaddressed, seededMessage{author: w.person, body: "A message whose target names no session or role.", target: &unaddressedTarget})
	w.attempt(unaddressed, nil, unaddressedTarget, seededAttempt{delivery: "steer", session: on.Sessions[0], state: "sent", envelope: true})

	w.citedBlock(issue)

	answered := w.message(ShapeQuestionAnswer, seededMessage{issue: issue, author: w.sessions[0], body: "A message that answers a question about words."})
	w.exec("the question whose answer is the message", `
		insert into word_questions (source, text_key, person, project, written_at, day, answers, verdict, state, words)
		values ('define', 'define:' || gen_random_uuid(), $1, (select project_key from issues where key = $2), now(), current_date,
		        'message:' || $3, 'asks_word_meaning', 'done', '{seed}')`, on.Login, on.IssueKey, answered)

	owed := w.message(ShapeOwedMark, seededMessage{issue: issue, author: w.person, body: "A message every queue owes, citing #b-1."})
	w.exec("the mark of block_grammar_owed", `insert into block_grammar_owed (kind, id) values ('message', $1) on conflict do nothing`, owed)
	w.exec("the mark of refs_grammar_owed", `insert into refs_grammar_owed (kind, id) values ('message', $1) on conflict do nothing`, owed)
	w.exec("the mark of refs_forms_owed", `insert into refs_forms_owed (kind, id) values ('message', $1) on conflict do nothing`, owed)
	w.exec("the mark of refs_decisions_forms_owed", `insert into refs_decisions_forms_owed (kind, id) values ('message', $1) on conflict do nothing`, owed)
	w.exec("the mark of refs_decisions_forms_seed_owed", `insert into refs_decisions_forms_seed_owed (kind, id) values ('message', $1) on conflict do nothing`, owed)
	w.exec("the mark of refs_result_forms_owed", `insert into refs_result_forms_owed (kind, id) values ('message', $1) on conflict do nothing`, owed)
	w.exec("the mark of refs_store_forms_owed", `insert into refs_store_forms_owed (kind, id) values ('message', $1) on conflict do nothing`, owed)
	w.exec("the mark of refs_one_source_owed", `insert into refs_one_source_owed (kind, id) values ('message', $1) on conflict do nothing`, owed)
	w.exec("the mark of refs_one_source_seed_owed", `insert into refs_one_source_seed_owed (kind, id) values ('message', $1) on conflict do nothing`, owed)

	ask := w.id("the rewritten ask", `
		insert into asks (issue_key, author, question) values ($1, $2::jsonb, 'Ship it?') returning id::text`, on.IssueKey, w.sessions[0])
	question := w.message(ShapeAskRewriteQuestion, seededMessage{author: w.actor("system", "dispatch-reviewer"), body: "What does your ask mean by it?", target: &toFirst})
	w.attempt(question, nil, toFirst, seededAttempt{delivery: "btw", session: on.Sessions[0], state: "pending"})
	w.exec("the ask rewrite", `
		insert into ask_rewrites (ask_id, run, state, asked_by, original, question_message)
		values ($1, gen_random_uuid(), 'rewriting', $2::jsonb, '{}', $3)`, ask, w.sessions[0], question)

	note := w.message(ShapeRoleUndeliveredNote, seededMessage{issue: issue, author: w.actor("system", "dispatch"), body: "Events of the issue reached no holder of the role."})
	w.exec("the role-undelivered note", `
		insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at, posted_at, message_id)
		values (nextval('events_id_seq'), $1, $2, 'comment.created', 1, 'expired', now(), now(), $3)`, on.Role, on.IssueKey, note)

	kept := w.message(ShapeKeptExpiry, seededMessage{author: w.person, body: "A message to the role that its holder kept.", target: &toRole})
	w.attempt(kept, nil, toRole, seededAttempt{delivery: "steer", session: on.Sessions[0], state: "sent", envelope: true})
	w.exec("the kept-delivery expiry", `
		insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('env-' || $1::uuid || '-1', $2, 'message', $1::uuid)`, kept, on.Role)

	request := w.id("the going request", `
		insert into going_requests (author, project, words, ends_at)
		values ($1::jsonb, (select project_key from issues where key = $2), 'seed words', now() + interval '1 day') returning id::text`,
		w.person, on.IssueKey)
	going := w.message(ShapeGoingPost, seededMessage{issue: issue, author: w.person, body: "A message the going request posted."})
	w.exec("the going request's post", `insert into going_request_posts (request_id, message_id) values ($1, $2)`, request, going)
}

// citedBlock writes ShapeCitedBlock: an issue message the base indexed, with two blocks, a block
// a later revision removed, a block's reference to the issue and the block's window, and a
// second message whose reference cites the first block.
func (w *shapeWriter) citedBlock(issue *string) {
	w.t.Helper()
	body := "The first block cites " + w.on.IssueKey + ".\n\nThe second block."
	message := w.message(ShapeCitedBlock, seededMessage{issue: issue, author: w.person, body: body})
	w.exec("the indexed block state", `
		insert into message_block_state (message_id, body_sha256) values ($1, encode(sha256(convert_to($2, 'UTF8')), 'hex'))
		on conflict (message_id) do update set body_sha256 = excluded.body_sha256, owed_at = null`, message, body)
	w.exec("the blocks", `
		insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at, removed_at)
		values ($1::uuid, 'b1', 'message/' || $1::uuid || '#b1', 0, 'paragraph', 'sha-b1', 'The first block cites', now(), now(), null),
		       ($1::uuid, 'b2', 'message/' || $1::uuid || '#b2', 1, 'paragraph', 'sha-b2', 'The second block.', now(), now(), null),
		       ($1::uuid, 'b3', 'message/' || $1::uuid || '#b3', null, 'paragraph', 'sha-b3', 'A removed block.', now(), now(), now())`, message)
	w.exec("the block's reference", `
		insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id)
		values ($1::uuid, 'b1', 'message/' || $1::uuid || '#b1', 'issue', $2)`, message, w.on.IssueKey)
	w.exec("the block's window", `
		insert into embeddings (kind, id, text_snapshot, content_hash, covers)
		values ('message_block', 'message/' || $1 || '#b1', 'The first block cites', 'hash-b1', array['message/' || $1 || '#b1'])`, message)
	w.exec("the window's state", `
		insert into embedding_window_states (kind, owner_key, block_state)
		values ('message_block', 'message/' || $1, encode(sha256(convert_to($2, 'UTF8')), 'hex'))`, message, body)
	citer := w.message(ShapeCitedBlock, seededMessage{issue: issue, author: w.person, body: "That block says it."})
	w.exec("the citing message's reference", `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('message', $1, 'message_block', 'message/' || $2 || '#b1')`,
		citer, message)
}

// shapeWriter is one SeedMessageShapes call: where it writes, and what it wrote.
type shapeWriter struct {
	t        testing.TB
	ctx      context.Context
	database *store.Store
	on       MessageShapesOn
	shapes   MessageShapes
	// person and sessions are the authors' actors, as messages.author stores them.
	person   string
	sessions [3]string
}

// seededMessage is one messages row as a base writer stores it; a nil pointer is a null column.
type seededMessage struct {
	issue     *string
	author    string
	body      string
	target    *string
	inReplyTo *string
	broadcast *string
	position  *int
}

// seededAttempt is one message_deliveries row: its state and the marks the base leaves on it.
// envelope gives a sent, queued or kept attempt the envelope the listener answered; taken
// records the session's acceptance as its own turn; broadcast makes a pending attempt's intent a
// broadcast copy's.
type seededAttempt struct {
	delivery       string
	session        string
	state          string
	envelope       bool
	errorText      *string
	reply          *string
	urgency        *string
	connectedOnly  *string
	withdrawn      bool
	taken          bool
	commandOutcome *string
	broadcast      bool
}

// actor is an actor as the base's writers store it: a person's carries proven, since the base
// stores the actor its header identity resolves to, which is proven (api/server.go at the base pin).
func (w *shapeWriter) actor(kind, id string) string {
	w.t.Helper()
	actor := map[string]any{"kind": kind, "id": id}
	if kind == "user" {
		actor["proven"] = true
	}
	encoded, err := json.Marshal(actor)
	if err != nil {
		w.t.Fatalf("encode the actor %s %s: %v", kind, id, err)
	}
	return string(encoded)
}

func (w *shapeWriter) exec(what, sql string, args ...any) {
	w.t.Helper()
	if _, err := w.database.Pool.Exec(w.ctx, sql, args...); err != nil {
		w.t.Fatalf("seed %s: %v", what, err)
	}
}

func (w *shapeWriter) id(what, sql string, args ...any) string {
	w.t.Helper()
	var id string
	if err := w.database.Pool.QueryRow(w.ctx, sql, args...).Scan(&id); err != nil {
		w.t.Fatalf("seed %s: %v", what, err)
	}
	return id
}

// message writes one messages row of shape and answers its id.
func (w *shapeWriter) message(shape MessageShape, m seededMessage) string {
	w.t.Helper()
	id := w.id(string(shape), `
		insert into messages (issue_key, author, body, target, in_reply_to, broadcast_id, broadcast_position)
		values ($1, $2::jsonb, $3, $4, $5, $6, $7) returning id::text`,
		m.issue, m.author, m.body, m.target, m.inReplyTo, m.broadcast, m.position)
	w.shapes[shape] = append(w.shapes[shape], id)
	return id
}

// attempt writes the next attempt of message to target, and a pending attempt's delivery intent,
// whose event owner is the message's issue or, with none, the addressed agent.
func (w *shapeWriter) attempt(message string, issue *string, target string, a seededAttempt) {
	w.t.Helper()
	var attempt int
	if err := w.database.Pool.QueryRow(w.ctx, `
		with next as (select coalesce(max(attempt), 0) + 1 as attempt from message_deliveries where message_id = $1)
		insert into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, error, reply_id, requested_by,
		                                accepted_at, accepted_as, urgency, connected_only, withdrawn_at, command_outcome, command_outcome_at)
		select $1, next.attempt, $2, $3, case when $4 then 'env-' || $1 || '-' || next.attempt end, $5, $6, $7, $8::jsonb,
		       case when $9 then now() end, case when $9 then 'user_turn' end, $10, $11, case when $12 then now() end,
		       $13::text, case when $13::text is not null then now() end
		from next
		returning attempt`,
		message, a.delivery, a.session, a.envelope, a.state, a.errorText, a.reply, w.person,
		a.taken, a.urgency, a.connectedOnly, a.withdrawn, a.commandOutcome).Scan(&attempt); err != nil {
		w.t.Fatalf("seed attempt of message %s in state %s: %v", message, a.state, err)
	}
	if a.state != "pending" {
		return
	}
	postKind, reason := "message", "direct"
	if a.broadcast {
		postKind, reason = "broadcast", "broadcast"
	}
	addressee := strings.TrimPrefix(target, "session:")
	if role, ok := strings.CutPrefix(target, "role:"); ok {
		addressee = role
	}
	owner := "agent:" + addressee
	if issue != nil {
		owner = store.IssueOwner(*issue).LockKey()
	}
	w.exec("the delivery intent of message "+message, `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery, connected_only, dedupe_id)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		postKind, message, target, attempt, owner, addressee, reason, a.delivery, a.connectedOnly != nil, message+":"+a.delivery)
}

// history writes the post_body_history row an edit or a delete of message keeps of the body it
// replaces.
func (w *shapeWriter) history(message, body string) {
	w.t.Helper()
	w.exec("the body history of message "+message, `
		insert into post_body_history (message_id, body, edited_by) values ($1, $2, $3::jsonb)`, message, body, w.person)
}
