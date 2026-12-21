package sessionanswers

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// catchUpRecipients is the catch-up pass of the recipients' rows over db, as a boot runs it before
// it serves: it writes a row for each session subject that published_destinations hold of each
// person's event of the five types. It is nil until a test file of the package sets it, and a test
// that needs it fails while it is nil.
var catchUpRecipients func(ctx context.Context, db *store.Store) error

// baseCutQuery is the whole text that cutQuery sent at commit
// 8e75562e86c73d138d5ff6c1220fc16f7189ec5d, the read at a cut whose S1 reads published_destinations,
// with every constant written out as it was at that commit. It is the oracle at a cut of
// TestTheAnswersReadIsTheSameBeforeAndAfterTheBackfill, held letter for letter, as mainQuery is its
// oracle at the present: a text built from the package's own constants would move with them.
const baseCutQuery = `
	with reached_by_destination as (
		select e.type, e.payload->>'id' as id, e.payload->'resolution' as resolution
		from events e
		where e.actor->>'kind' = 'user'
		  and e.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
		  and e.created_at >= $2
		  and e.published_destinations @> array[$3::text]
		  and e.published_at <= $4::timestamptz
	), mentioned as (
		select cd.comment_id::text as id
		from comment_deliveries cd
		where cd.session_id = $1 and cd.state in ('sent', 'queued') and cd.created_at >= $2 - interval '1 hour'
	), answer_ids as (
		select distinct id from reached_by_destination where type = 'ask.answered'
	), answer_events as materialized (
		select e.payload->>'id' as id, e.actor, e.payload->'answer' as answer
		from (select ev.id, ev.type, ev.created_at, ev.payload, ev.actor
		from (select distinct u.id from unnest(array(select id from answer_ids)) as u(id)) u
		cross join lateral (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = u.id::text and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed') and e.created_at > '-infinity'
			offset 0) ev
		where ev.created_at <= $4::timestamptz) e
		where e.type = 'ask.answered'
	), decline_ids as (
		-- A decline carries its own words, so the arm keeps the resolution the event recorded.
		-- An ask holds at most one decline: a resolved ask is not resolved again (api's
		-- transitionAskTx), and the only resolutions anything takes back are the retraction a
		-- document's settlement wrote when the block left (docs.settlementRetraction) and the
		-- withdrawal an issue's close wrote, which its reopen undoes - never a decline. The
		-- distinct on is what holds the list to one item per ask, the latest decline of it,
		-- whatever the events hold.
		select distinct on (id) id, resolution
		from reached_by_destination
		where type = 'ask.resolved' and resolution->>'kind' = 'declined'
		order by id, (resolution->>'at')::timestamptz desc
	), comment_ids as (
		select id, bool_or(m) as mentioned
		from (
			select id, false as m from reached_by_destination where type = 'comment.created'
			union all
			select id, true from mentioned
		) s
		group by id
	), message_ids as (
		select id from reached_by_destination where type in ('message.created', 'message.answered')
		union
		select md.message_id::text
		from message_deliveries md
		where md.session_id = $1 and md.state in ('sent', 'queued')
		  and md.created_at >= $2 - interval '1 hour'
	), failed_receipt_ids as (
		select null::text as id where false
	)
	select 'answer' as kind, a.id::text as id, (n.answer->>'at')::timestamptz as at,
	       null::timestamptz as edited_at, null::timestamptz as deleted_at, null::jsonb as deleted_by,
	       null::jsonb as author, null::text as body, null::text as dispatch_words, n.answer, a.answer as row_answer,
	       (select count(distinct ae.answer->>'at') from answer_events ae
	         where ae.id = x.id and ae.actor->>'kind' = 'user' and ae.actor->>'id' = ae.answer->>'user') > 1 as replaced,
	       a.id::text as ask_id, a.question as ask_question,
	       i.key as issue_key, i.title as issue_title, ar.project_key, ar.slug, ar.name,
	       false as mentioned, false as in_comment_thread, false as on_document,
	       false as replies_to_session,
	       ((a.author->>'kind' = 'session' and a.author->>'id' = $1) is true
	       or exists (select 1 from ask_followers f where f.ask_id = a.id and f.session_id = $1)) as owns,
	       ''::text as command_outcome,
	       false as targeted
	from answer_ids x
	join asks a on a.id::text = x.id
	cross join lateral (select case when a.node_kind is null then a.answer when (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'answer_state' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0) = 'answered' then jsonb_build_object(
			'user', (select f.to_id from (select distinct on (t.to_kind, t.to_id) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'answered_by' and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc) f where f.asserted limit 1 offset 0),
			'selected', coalesce(((select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'selected' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0))::jsonb, '[]'::jsonb),
			'text', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'answer' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0),
			'at', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'answered_at' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0)) end as answer) n
	left join issues i on i.key = a.issue_key
	left join artifacts ar on ar.id = a.artifact_id
	where n.answer is not null and (n.answer->>'at')::timestamptz >= $2
	union all
	select 'comment', c.id::text, c.created_at, c.edited_at, c.deleted_at, c.deleted_by, c.author, c.body, null, null, null, false,
	       a.id::text, a.question,
	       i.key, i.title, ar.project_key, ar.slug, ar.name,
	       x.mentioned,
	       c.reply_to is not null,
	       c.artifact_id is not null or c.anchor->>'artifact_id' is not null,
	       false,
	       ((a.author->>'kind' = 'session' and a.author->>'id' = $1) is true
	       or exists (select 1 from ask_followers f where f.ask_id = a.id and f.session_id = $1)),
	       '',
	       false
	from comment_ids x
	join comments c on c.id::text = x.id
	left join asks a on a.id = c.ask_id
	left join issues i on i.key = c.issue_key
	left join artifacts ar on ar.id = c.artifact_id
	where c.author->>'kind' = 'user' and c.created_at >= $2
	union all
	select 'message', m.id::text, m.created_at, m.edited_at, m.deleted_at, m.deleted_by, m.author, m.body, null, null, null, false,
	       null, null,
	       i.key, i.title, null, null, null,
	       false, false, false,
	       exists (select 1 from messages p where p.id = m.in_reply_to
	               and p.author->>'kind' = 'session' and p.author->>'id' = $1),
	       false,
	       case when accepted.session_id = $1 then
			coalesce(accepted.command_outcome,
				case when accepted.stopped then 'not_sent' end,
				legacy.outcome, 'not_known')
		    when taken.delivery in ('steer', 'aside')
			 and (m.in_reply_to is null or exists (
		with recursive ancestors as (
			select p.in_reply_to, p.target, p.broadcast_id
			from messages p where p.id = m.in_reply_to
			union all
			select p.in_reply_to, p.target, p.broadcast_id
			from messages p join ancestors a on p.id = a.in_reply_to
		)
		select from ancestors
		where in_reply_to is null and target = 'session:' || $1 and broadcast_id is null
	))
		    then 'not_known' else '' end,
	       m.target is not null
	from message_ids x
	full join failed_receipt_ids s on s.id = x.id
	join messages m on m.id::text = coalesce(x.id, s.id)
	left join issues i on i.key = m.issue_key
	cross join lateral (
		select case when m.issue_key is null and m.broadcast_id is null
			and m.target = 'session:' || $1 and not (m.author ? 'act')
		    then case when left(m.body, 1) in ('/', '!')
		then substring(m.body from U&'^(/[^\0009-\000D\0020\00A0\1680\2000-\200A\2028\2029\202F\205F\3000\FEFF]*|!)') end end as head
	) cmd
	left join lateral (
		-- The one accepted attempt wins, even if someone later tried a different mode.
		select d.session_id, d.state, d.reply_id, d.command_outcome,
		       d.state = 'failed' and d.error = 'The message was not sent: this session closed before the command ran.' as stopped
		from message_deliveries d
		where d.message_id = m.id and d.accepted_at is not null and cmd.head is not null
		limit 1
	) accepted on true
	left join lateral (
		-- Without an accept, the last taken Send or Aside identifies a command but proves no outcome.
		-- Whoever asked for that attempt does not matter, since only the accept route decides a turn.
		-- Keep the attempt walk keyed by message. Pushing the recipient's window into this
		-- subquery lets the planner scan that same window again for every command.
		select d.delivery
		from (
			select attempt, delivery, session_id, state, created_at
			from message_deliveries
			where message_id = m.id and accepted.session_id is null and cmd.head is not null
			order by attempt desc offset 0
		) d
		where d.session_id = $1 and d.state in ('sent', 'queued')
		  and d.created_at >= $2 - interval '1 hour'
		order by d.attempt desc limit 1
	) taken on true
	-- The explicit fact stands without reading the reply. Older replies are classified in
	-- SQL so even the v1 cap and v2 paging (applied after List) need no output bodies.
	left join messages reply on accepted.session_id = $1
		and accepted.command_outcome is null and accepted.stopped is not true
		and reply.id = accepted.reply_id and reply.in_reply_to = m.id
		and reply.author->>'kind' = 'session' and reply.author->>'id' = $1
	left join lateral (
		select classified.outcome
		from (
			select reply.body, reply.created_at, reply.id
			where reply.id is not null and reply.body <> cmd.head || $$ is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply.$$
			union all
			select r.body, r.created_at, r.id from messages r
			where reply.body = cmd.head || $$ is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply.$$
			  and r.in_reply_to = reply.id
			  and r.author->>'kind' = 'session' and r.author->>'id' = $1
		) r
		cross join lateral (
			select case
	when r.body in ('The message was not sent: this session closed before the command ran.', 'The message was not sent: this session is no longer the one open here.') then 'not_sent'
	when r.body like 'Your command ran, and Dispatch refused its output: _%' then 'ran'
	when cmd.head = '!' then (
	select case
		when report like 'The command was not run: _%' then 'refused'
		when report = 'The command printed nothing.' then 'ran'
		when starts_with(report, E'The command printed nothing.\n\n') then case
			when report like E'The command printed nothing.\n\nThe command could not start: _%' then 'refused'
			else 'ran' end
		when closing > 1 and substr(output, closing - 1, 1) = E'\n' and
			(length(output) = closing + length(fence) - 1 or substr(output, closing + length(fence), 2) = E'\n\n') then 'ran'
		end
	from (select substr(r.body, length(m.body) + 3) as report
		where starts_with(r.body, m.body || E'\n\n')) shell
	cross join lateral (select substring(report from '^(\x60{3,})\n') as fence offset 0) f
	cross join lateral (select substr(report, length(fence) + 2) as output offset 0) o
	cross join lateral (select strpos(output, fence) as closing offset 0) c)
	when cmd.head = '/' and r.body = 'This message was not run: the mod could not command.run: claude-envoy: $.command.run takes { command, args? } (the command''s name without the slash)' then 'refused'
	when r.body in (cmd.head || ' was not run: the mod link is closed',
			cmd.head || ' was not run: the mod link closed before the request was sent')
		or (starts_with(r.body, cmd.head || ' was not run: the mod request ')
			and substr(r.body, length(cmd.head || ' was not run: the mod request ') + 1)
				~ '^[a-z.-]+ was not sent before its [0-9]+ ms timeout$') then 'not_sent'
	when starts_with(r.body, cmd.head || ' was not run: the mod did not answer ')
		or r.body = cmd.head || ' was not run: the mod link closed before the mod answered' then null
	when r.body = cmd.head || ' runs only in the session''s own terminal; nothing was sent.'
		or (starts_with(r.body, cmd.head || ' was not run: ') and r.body <> cmd.head || ' was not run: ') then 'refused'
	when r.body = cmd.head || ' ran in this session and printed nothing.' then 'ran'
	when split_part(cmd.head, ':', 1) in ('/model', '/models') then case
		when starts_with(r.body, 'Failed to set model: ') or starts_with(r.body, 'Unknown model: ') then 'refused'
		when r.body like 'The session''s model is now _%.' or r.body like 'Model set to _%.'
			or (m.body ~ U&'^/models?:?[\0009-\000D\0020\00A0\1680\2000-\200A\2028\2029\202F\205F\3000\FEFF]*$' and starts_with(r.body, 'Current model: ')) then 'ran' end
	when split_part(cmd.head, ':', 1) = '/effort' then case
		when starts_with(r.body, 'Unknown thinking level: ') then 'refused'
		when cmd.head = '/effort' and r.body ~ E'^Invalid argument: [^\\r\\n]+\\. Valid options are: [^\\r\\n]+$' then 'refused'
		when r.body like 'The session''s thinking level is now _%.' or r.body like 'Thinking set to _%.'
			or (m.body ~ U&'^/effort:?[\0009-\000D\0020\00A0\1680\2000-\200A\2028\2029\202F\205F\3000\FEFF]*$' and (r.body ~ E'^Thinking: [^\\r\\n]+\\nAvailable: [^\\r\\n]+$'
				or (cmd.head = '/effort' and r.body = 'Usage: /effort <low|medium|high|xhigh|max|auto>'))) then 'ran' end
	when cmd.head = '/session' and split_part(r.body, E'\n', 1) = 'Session: ' || $1 then 'ran'
	when cmd.head = '/compact' and starts_with(r.body, 'Compaction complete') then 'ran'
	end as outcome offset 0
		) classified
		where classified.outcome is not null
		order by r.created_at desc, r.id desc limit 1
	) legacy on true
	where m.author->>'kind' = 'user' and m.created_at >= $2
	  and (x.id is not null or (accepted.session_id = $1
		and accepted.state = 'failed' and (accepted.command_outcome is not null or accepted.stopped)))
	union all
	-- A decline has no answer to take a time from, so it sits at the resolution's own time, and
	-- that time, not the event's, is what the window holds it to: the event is written moments
	-- after the resolution it carries.
	select 'declined', a.id::text, (x.resolution->>'at')::timestamptz, null, null, null,
	       x.resolution->'actor', x.resolution->>'reason', x.resolution->>'dispatch_words',
	       null, null, false,
	       a.id::text, a.question,
	       i.key, i.title, ar.project_key, ar.slug, ar.name,
	       false, false, false,
	       false,
	       ((a.author->>'kind' = 'session' and a.author->>'id' = $1) is true
	       or exists (select 1 from ask_followers f where f.ask_id = a.id and f.session_id = $1)),
	       '',
	       false
	from decline_ids x
	join asks a on a.id::text = x.id
	left join issues i on i.key = a.issue_key
	left join artifacts ar on ar.id = a.artifact_id
	where (x.resolution->>'at')::timestamptz >= $2
	 order by at desc, id desc`

// answerItem is an item of a session's list, by its kind and its id.
type answerItem struct {
	kind, id string
}

func (i answerItem) String() string { return i.kind + " " + i.id }

func itemSet(items ...answerItem) map[answerItem]bool {
	set := make(map[answerItem]bool, len(items))
	for _, item := range items {
		set[item] = true
	}
	return set
}

// listedItems is each item of items, by its kind and its id.
func listedItems(items []model.SessionAnswer) map[answerItem]bool {
	set := make(map[answerItem]bool, len(items))
	for _, item := range items {
		set[answerItem{item.Kind, item.ID}] = true
	}
	return set
}

// sortedItems is items in the order of their text, so a failure names them in one order.
func sortedItems(items map[answerItem]bool) []answerItem {
	return slices.SortedFunc(maps.Keys(items), func(a, b answerItem) int { return strings.Compare(a.String(), b.String()) })
}

// requireListedItems fails t unless got lists exactly want, naming each item the read lost and
// each it added.
func requireListedItems(t *testing.T, read string, got, want map[answerItem]bool) {
	t.Helper()
	for _, item := range sortedItems(want) {
		if !got[item] {
			t.Errorf("%s lost %s", read, item)
		}
	}
	for _, item := range sortedItems(got) {
		if !want[item] {
			t.Errorf("%s added %s", read, item)
		}
	}
}

// listItems is List's items for session since since, at the cut ctx holds where it holds one.
func listItems(t *testing.T, ctx context.Context, f *answersFixture, session string, since time.Time) map[answerItem]bool {
	t.Helper()
	items, err := List(ctx, f.database.Pool, session, since, false)
	if err != nil {
		t.Fatalf("list session %s's answers since %s: %v", session, since, err)
	}
	return listedItems(items)
}

// topic is the topic the outbox publishes an event of eventType of o to.
func (o eventOwner) topic(eventType string) string { return o.topicStem + eventType }

// recipientsEvent is an event the fixture writes with the outbox's columns its test names: its
// publish (publishedAt, nil while it is unpublished), the topics it reached (destinations), and the
// subjects NATS refused for good, each with its error (refused).
type recipientsEvent struct {
	owner        eventOwner
	eventType    string
	actor        model.Actor
	payload      any
	at           time.Time
	publishedAt  *time.Time
	destinations []string
	refused      map[string]string
}

// writeEvent writes e as the broker appends it, with the next sequence of its owner (0 for an event
// with no owner), and with the outbox's columns e names.
func (f *answersFixture) writeEvent(e recipientsEvent) {
	seq := 0
	if e.owner.key != "" {
		f.seqs[e.owner.key]++
		seq = f.seqs[e.owner.key]
	}
	destinations := e.destinations
	if destinations == nil {
		destinations = []string{}
	}
	var refused []byte
	if e.refused != nil {
		refused = f.encode(e.refused)
	}
	f.exec(`
		insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, created_at, published_at,
		                    published_destinations, refused_destinations)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
	`, e.owner.issueKey, e.owner.artifactID, seq, e.eventType, f.encode(e.actor), f.encode(e.payload), e.actor.Kind == "user",
		e.at, e.publishedAt, destinations, refused)
}

// mark writes the mark of the event of eventType whose payload names id, as the write of this
// build marks each event it appends (event_recipients_written).
func (f *answersFixture) mark(eventType, id string) {
	f.exec(`
		insert into event_recipients_written (event_id) select e.id from events e where e.type = $1 and e.payload->>'id' = $2
	`, eventType, id)
}

// recipient writes a row of event_recipients for the event of eventType whose payload names id:
// its addressee (kind, addressee), its reason and place, and whether the write wrote it at the
// event's commit. Its person_words and event_at are the event's, as each writer computes them.
func (f *answersFixture) recipient(eventType, id, kind, addressee, reason string, place int, atCommit bool) {
	f.exec(`
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select e.id, $3, $4, $5, $6, e.actor->>'kind' = 'user' and e.type in `+model.PersonWordsEventTypesSQL+`, $7, e.created_at
		from events e where e.type = $1 and e.payload->>'id' = $2
	`, eventType, id, kind, addressee, reason, place, atCommit)
}

// intent writes the delivery intent of attempt 1 of the comment or message (postKind) id to target,
// addressed to addressee for reason, with the key its send carries, in state, created at createdAt
// and settled at settledAt where that is set.
func (f *answersFixture) intent(postKind, id, target, addressee, reason, delivery, state string, createdAt time.Time, settledAt *time.Time) {
	key := id + ":" + delivery
	if postKind == "comment" {
		key = model.CommentMentionIdempotencyKey(id, target, delivery)
	}
	f.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, addressee, reason, delivery, dedupe_id,
		                              state, created_at, settled_at)
		values ($1, $2::uuid, $3, 1,
		        (select e.id from events e where e.type in ('comment.created', 'message.created') and e.payload->>'id' = $2::text),
		        $4, $5, $6, $7, $8, $9, $10)
	`, postKind, id, target, addressee, reason, delivery, key, state, createdAt, settledAt)
}

// mentionedComment writes a person's comment on issue at time at that mentions target, with the
// mention's row (comment_mentions), its comment.created as the outbox leaves it (publishedAt and
// destinations) and the mark of that event.
func (f *answersFixture) mentionedComment(issue, body, target string, at time.Time, publishedAt *time.Time, destinations ...string) *writtenComment {
	comment := f.comment(fixtureComment{issue: issue, author: alice, body: body, at: at})
	comment.Mentions = []model.Mention{{Target: target, Delivery: "steer"}}
	f.exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, comment.ID, target)
	f.writeEvent(recipientsEvent{
		owner: comment.owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(comment), at: at,
		publishedAt: publishedAt, destinations: destinations,
	})
	f.mark("comment.created", comment.ID)
	return comment
}

// A session's list holds an item from the commit of the write that addressed it, before the outbox
// publishes the event's hint or the relay sends anything: a person's comment on the issue routed
// to the session, read from the row its write recorded with the mark; a mention of the session, a
// comment whose delivery intent to session:<id> is still pending; and a person's direct message to
// the session, whose intent is still pending too. None of the three events is published, and no
// attempt is taken.
func TestASessionItemIsReadableInItsAnswersBeforeItsHintIsPublished(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	const session = "session-before-publish"
	target := "session:" + session
	at := f.now.Add(-time.Minute)
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "Routed to the session", &target, nil)
	f.issue("AN-2", 2, "Routed nowhere", nil, nil)

	routed := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The pool needs a resize.", at: at})
	f.writeEvent(recipientsEvent{owner: routed.owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(routed), at: at})
	f.mark("comment.created", routed.ID)
	f.recipient("comment.created", routed.ID, "session", session, "route", 1, true)

	mention := f.mentionedComment("AN-2", "Can you read the plan?", target, at.Add(time.Second), nil)
	f.commentDelivery(mention, session, "pending", mention.CreatedAt)
	f.intent("comment", mention.ID, target, session, "mention", "steer", "pending", mention.CreatedAt, nil)

	direct := f.message(fixtureMessage{author: alice, body: "Are you free?", target: &target, at: at.Add(2 * time.Second)})
	f.writeEvent(recipientsEvent{
		owner: direct.owner, eventType: "message.created", actor: alice, payload: model.MessageEventPayload{Message: direct.Message}, at: direct.CreatedAt,
	})
	f.mark("message.created", direct.ID)
	f.messageDelivery(direct, session, "aside", "pending", direct.CreatedAt)
	f.intent("message", direct.ID, target, session, "direct", "aside", "pending", direct.CreatedAt, nil)
	f.send()

	requireListedItems(t, "the session's list", listItems(t, t.Context(), f, session, f.now.Add(-72*time.Hour)),
		itemSet(answerItem{"comment", routed.ID}, answerItem{"comment", mention.ID}, answerItem{"message", direct.ID}))
}

// A role's row names no session, so it adds no item to any session's list: not to the holder's,
// nor to that of a session whose id is the role's name, which a read that took the role's name for
// a session's would list it in. A mention of the role whose intent is still pending is no session's
// item either. The holder's taken attempt of a role mention stays an item of the holder's list.
func TestARoleDeliveryAddsNoItemToAnySessionsAnswers(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	const holder = "session-role-holder"
	role := strings.TrimPrefix(roleTopic, contracts.RoleTopicPrefix)
	toRole := "role:" + role
	at := f.now.Add(-time.Minute)
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "Routed to the role", &toRole, nil)
	f.issue("AN-2", 2, "Routed nowhere", nil, nil)

	routed := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The review is due.", at: at})
	f.writeEvent(recipientsEvent{
		owner: routed.owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(routed), at: at,
		publishedAt: new(at.Add(time.Second)), destinations: []string{routed.owner.topic("comment.created"), roleTopic},
	})
	f.mark("comment.created", routed.ID)
	f.recipient("comment.created", routed.ID, "role", role, "route", 1, true)

	taken := f.mentionedComment("AN-2", "Reviewer, please look.", toRole, at.Add(time.Second), new(at.Add(2*time.Second)),
		issueOwner("AN-2").topic("comment.created"))
	f.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
		values ($1, $2, 1, 'steer', $3, 'sent', $4)
	`, taken.ID, toRole, holder, at.Add(2*time.Second))
	f.intent("comment", taken.ID, toRole, role, "mention", "steer", "sent", taken.CreatedAt, new(at.Add(2*time.Second)))

	pending := f.mentionedComment("AN-2", "Reviewer, one more.", toRole, at.Add(3*time.Second), nil)
	f.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, created_at)
		values ($1, $2, 1, 'steer', 'pending', $3)
	`, pending.ID, toRole, pending.CreatedAt)
	f.intent("comment", pending.ID, toRole, role, "mention", "steer", "pending", pending.CreatedAt, nil)
	f.send()

	since := f.now.Add(-72 * time.Hour)
	requireListedItems(t, "the holder's list", listItems(t, t.Context(), f, holder, since), itemSet(answerItem{"comment", taken.ID}))
	requireListedItems(t, "the list of the session named "+role, listItems(t, t.Context(), f, role, since), itemSet())
}

// The sessions whose lists the backfill test reads: the reader, the other session, which asks the
// asks and receives some items beside the reader, and the session whose id is the role's name.
const (
	backfillReader = "session-backfill-reader"
	backfillOther  = "session-backfill-other"
)

// writeBaseShapes writes, for a read at the time read with the window of 72 hours before it, the
// rows the base wrote for each shape of what the outbox recorded, with no row of event_recipients:
// a person's comment, message, answer and decline whose published_destinations hold the reader's
// and the other session's subjects in the legacy form; a copy the batch left out for a mention,
// with no subject and a taken attempt, dated for a read at a cut by its comment.delivery receipt;
// an intent: subject; a role's subject; a subject NATS refused, in refused_destinations alone; a
// person's comment in the window's extra hour and one just before it; and an agent's comment and a
// person's issue.updated, which are no person's words. It answers the items the base's read lists
// for the reader and for the other session.
func (f *answersFixture) writeBaseShapes(read time.Time) (reader, other map[answerItem]bool) {
	rowless := f.rowless
	f.rowless = true
	defer func() { f.rowless = rowless }()
	since := read.Add(-72 * time.Hour)
	at := read.Add(-2 * time.Hour)
	toReader, toOther := agentTopic(backfillReader), agentTopic(backfillOther)
	asker := model.Actor{Kind: "session", ID: backfillOther}
	routedOwner, roleOwner, quietOwner := issueOwner("AN-1"), issueOwner("AN-2"), issueOwner("AN-3")
	comment := func(owner eventOwner, author model.Actor, body string, at time.Time, publishedAt *time.Time, refused map[string]string, topics ...string) *writtenComment {
		written := f.comment(fixtureComment{issue: *owner.issueKey, author: author, body: body, at: at})
		f.writeEvent(recipientsEvent{
			owner: owner, eventType: "comment.created", actor: author, payload: f.commentPayload(written), at: at,
			publishedAt: publishedAt, destinations: append([]string{owner.topic("comment.created")}, topics...), refused: refused,
		})
		return written
	}
	published := func(at time.Time) *time.Time { return new(at.Add(time.Second)) }

	routed := comment(routedOwner, alice, "The pool needs a resize.", at, published(at), nil, toReader, toOther)
	message := f.message(fixtureMessage{issue: "AN-1", author: alice, body: "Ship it today.", at: at.Add(time.Second)})
	f.writeEvent(recipientsEvent{
		owner: routedOwner, eventType: "message.created", actor: alice, payload: model.MessageEventPayload{Message: message.Message},
		at: message.CreatedAt, publishedAt: published(message.CreatedAt), destinations: []string{routedOwner.topic("message.created"), toReader},
	})
	answered := f.ask(routedOwner, asker, "Which region takes the pool?", at.Add(-time.Hour))
	f.answer(answered, alice, "The west one.", at.Add(2*time.Second), toOther, toReader)
	declined := f.ask(routedOwner, asker, "May I drop the cache?", at.Add(-time.Hour))
	f.decline(declined, alice, "Not this week.", at.Add(3*time.Second), toOther, toReader)

	mention := comment(quietOwner, alice, "Can the reader look at the plan?", at.Add(4*time.Second), published(at.Add(4*time.Second)), nil)
	delivered := at.Add(5 * time.Second)
	f.commentDelivery(mention, backfillReader, "sent", delivered)
	f.event(quietOwner, "comment.delivery", alice, model.CommentDeliveryEventPayload{
		CommentID: mention.ID, Target: "session:" + backfillReader, Attempt: 1, Delivery: "steer", SessionID: new(backfillReader), State: "sent",
	}, delivered)

	comment(quietOwner, alice, "The relay owes this one.", at.Add(6*time.Second), published(at.Add(6*time.Second)), nil, "intent:"+uuid.NewString())
	comment(roleOwner, alice, "The reviewer reads this.", at.Add(7*time.Second), published(at.Add(7*time.Second)), nil, roleTopic)
	comment(routedOwner, alice, "This one was too large to send.", at.Add(8*time.Second), published(at.Add(8*time.Second)),
		map[string]string{toReader: "nats: maximum payload exceeded"})
	comment(routedOwner, asker, "An agent's note.", at.Add(9*time.Second), published(at.Add(9*time.Second)), nil, toReader)
	f.writeEvent(recipientsEvent{
		owner: routedOwner, eventType: "issue.updated", actor: alice, payload: map[string]any{}, at: at.Add(10 * time.Second),
		publishedAt: published(at.Add(10 * time.Second)), destinations: []string{routedOwner.topic("issue.updated"), toReader},
	})
	extraHour := since.Add(-30 * time.Minute)
	comment(routedOwner, alice, "Written in the extra hour.", extraHour, published(extraHour), nil, toReader)
	outside := since.Add(-61 * time.Minute)
	comment(routedOwner, alice, "Written just before the extra hour.", outside, published(outside), nil, toReader)

	reader = itemSet(answerItem{"comment", routed.ID}, answerItem{"message", message.ID}, answerItem{"answer", answered.ID},
		answerItem{"declined", declined.ID}, answerItem{"comment", mention.ID})
	other = itemSet(answerItem{"comment", routed.ID}, answerItem{"answer", answered.ID}, answerItem{"declined", declined.ID})
	return reader, other
}

// oracleItems is each item that statement, a read of the base over published_destinations, lists
// with args, at the cut ctx holds where it holds one.
func oracleItems(t *testing.T, ctx context.Context, f *answersFixture, statement string, args ...any) map[answerItem]bool {
	t.Helper()
	rows, err := f.database.Pool.Query(ctx, statement, args...)
	if err != nil {
		t.Fatalf("run the base's read: %v", err)
	}
	defer rows.Close()
	items := map[answerItem]bool{}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("read a row of the base's read: %v", err)
		}
		kind, kindOK := values[0].(string)
		id, idOK := values[1].(string)
		if !kindOK || !idOK {
			t.Fatalf("the base's read answered a row whose kind and id are %v and %v", values[0], values[1])
		}
		items[answerItem{kind, id}] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("run the base's read: %v", err)
	}
	return items
}

// The catch-up pass brings the answers read over the rows of event_recipients to the base's
// lists over published_destinations, as the base wrote them, with no row of event_recipients: a
// boot that runs it before it serves lists the same items before and after the switch. The oracle
// is the base's read itself, mainQuery at the present and baseCutQuery at a cut, run over the
// same database before the pass. After the pass, List lists each read's oracle items, for the
// reader, for the other session and for the session whose id is the role's name, at the present
// and at two cuts older than the window, whose windows hold none of the present's events. Beside
// the shapes of writeBaseShapes: at the present, a person's comment that is still unpublished and
// already reached the reader, and a person's comment whose published_destinations hold the reader's
// subject in the project form, which the base's read does not list and List lists; at the first
// cut, a person's comment in its window published after it, which neither lists at that cut.
func TestTheAnswersReadIsTheSameBeforeAndAfterTheBackfill(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	role := strings.TrimPrefix(roleTopic, contracts.RoleTopicPrefix)
	toReader, toRole := "session:"+backfillReader, "role:"+role
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "Routed to the reader", &toReader, nil)
	f.issue("AN-2", 2, "Routed to the role", &toRole, nil)
	f.issue("AN-3", 3, "Routed nowhere", nil, nil)
	present, firstCut, secondCut := f.now, f.now.Add(-96*time.Hour), f.now.Add(-192*time.Hour)

	// baseRead is one read the test holds List to: at the time at, a cut where cut is set; the items
	// the fixture wrote for the reader and the other session that the base's read must list; and the
	// items of the reader that List lists and the base's read does not.
	type baseRead struct {
		name          string
		at            time.Time
		cut           bool
		reader, other map[answerItem]bool
		beyondTheBase map[answerItem]bool
	}
	reads := []*baseRead{{name: "at the present", at: present}, {name: "at the first cut", at: firstCut, cut: true}, {name: "at the second cut", at: secondCut, cut: true}}
	for _, read := range reads {
		read.reader, read.other = f.writeBaseShapes(read.at)
		read.beyondTheBase = itemSet()
	}
	routedOwner := issueOwner("AN-1")
	writeComment := func(body string, at time.Time, publishedAt *time.Time, topic string) *writtenComment {
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: body, at: at})
		f.writeEvent(recipientsEvent{
			owner: routedOwner, eventType: "comment.created", actor: alice, payload: f.commentPayload(comment), at: at,
			publishedAt: publishedAt, destinations: []string{routedOwner.topic("comment.created"), topic},
		})
		return comment
	}
	unpublished := writeComment("Still owed its other copies.", present.Add(-5*time.Minute), nil, agentTopic(backfillReader))
	reads[0].reader[answerItem{"comment", unpublished.ID}] = true
	projectForm := writeComment("Published in the project form.", present.Add(-4*time.Minute), new(present.Add(-4*time.Minute+time.Second)),
		contracts.AgentSubject("AN", backfillReader))
	reads[0].beyondTheBase[answerItem{"comment", projectForm.ID}] = true
	writeComment("Published after the first cut.", firstCut.Add(-time.Hour), new(firstCut.Add(time.Hour)), agentTopic(backfillReader))
	f.send()

	sessions := []string{backfillReader, backfillOther, role}
	oracles := map[string]map[string]map[answerItem]bool{}
	for _, read := range reads {
		oracles[read.name] = map[string]map[answerItem]bool{}
		for _, session := range sessions {
			since := read.at.Add(-72 * time.Hour)
			if read.cut {
				cut := asof.CutAt(read.at)
				oracles[read.name][session] = oracleItems(t, asof.WithCut(t.Context(), cut), f, baseCutQuery, session, since, agentTopic(session), cut.Time())
			} else {
				oracles[read.name][session] = oracleItems(t, t.Context(), f, mainQuery, session, since, agentTopic(session))
			}
		}
		for _, seeded := range []struct {
			session string
			items   map[answerItem]bool
		}{{backfillReader, read.reader}, {backfillOther, read.other}} {
			for _, item := range sortedItems(seeded.items) {
				if !oracles[read.name][seeded.session][item] {
					t.Fatalf("the base's read %s for %s does not list %s, which the fixture wrote for it", read.name, seeded.session, item)
				}
			}
		}
		for _, item := range sortedItems(read.beyondTheBase) {
			if oracles[read.name][backfillReader][item] {
				t.Fatalf("the base's read %s for %s lists %s, whose only subject is in the project form", read.name, backfillReader, item)
			}
		}
	}

	if catchUpRecipients == nil {
		t.Fatal("catchUpRecipients is nil: no test file of the package sets the recipients' catch-up pass")
	}
	if err := catchUpRecipients(t.Context(), f.database); err != nil {
		t.Fatalf("run the catch-up pass: %v", err)
	}
	for _, read := range reads {
		for _, session := range sessions {
			since := read.at.Add(-72 * time.Hour)
			ctx := t.Context()
			if read.cut {
				ctx = asof.WithCut(ctx, asof.CutAt(read.at))
			}
			want := maps.Clone(oracles[read.name][session])
			if session == backfillReader {
				maps.Copy(want, read.beyondTheBase)
			}
			requireListedItems(t, fmt.Sprintf("the list of %s %s", session, read.name), listItems(t, ctx, f, session, since), want)
		}
	}
}

// At a cut, the list holds an item of a row the write wrote at its event's commit where the events
// shadow holds that event, whenever it was published; an item of a row written at the publish, by
// the lookup path or the catch-up pass, only where its event was published by the cut; a mention
// whose delivery intent was pending at the cut and failed after it; and no item of an event made
// after the cut, though its row was written at its commit. At the present the same rows list every
// item but the mention, whose intent ended failed.
func TestAnIntentCountsAtACutWhereItsEventDoes(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	// The test writes each row of event_recipients it reads itself (recipient).
	f.rowless = true
	const session = "session-at-a-cut"
	target := "session:" + session
	cut := f.now.Add(-2 * time.Hour)
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "Routed to the session", &target, nil)
	f.issue("AN-2", 2, "Routed nowhere", nil, nil)
	owner := issueOwner("AN-1")
	routedComment := func(body string, at, publishedAt time.Time) *writtenComment {
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: body, at: at})
		f.writeEvent(recipientsEvent{
			owner: owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(comment), at: at,
			publishedAt: &publishedAt, destinations: []string{owner.topic("comment.created"), agentTopic(session)},
		})
		return comment
	}

	atCommit := routedComment("Written before the cut, published after it.", cut.Add(-30*time.Minute), cut.Add(10*time.Minute))
	f.mark("comment.created", atCommit.ID)
	f.recipient("comment.created", atCommit.ID, "session", session, "route", 1, true)
	publishedBefore := routedComment("Published by an older build before the cut.", cut.Add(-40*time.Minute), cut.Add(-39*time.Minute))
	f.recipient("comment.created", publishedBefore.ID, "session", session, "published", 1, false)
	publishedAfter := routedComment("Published by an older build after the cut.", cut.Add(-35*time.Minute), cut.Add(5*time.Minute))
	f.recipient("comment.created", publishedAfter.ID, "session", session, "published", 1, false)

	mentionedAt, failedAt := cut.Add(-20*time.Minute), cut.Add(15*time.Minute)
	mention := f.mentionedComment("AN-2", "Can you read the plan?", target, mentionedAt, new(mentionedAt.Add(time.Minute)),
		issueOwner("AN-2").topic("comment.created"))
	f.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, created_at)
		values ($1, $2, 1, 'steer', $3, 'failed', 'the session refused the send', $4)
	`, mention.ID, target, session, mentionedAt)
	f.event(mention.owner, "comment.delivery", alice, model.CommentDeliveryEventPayload{
		CommentID: mention.ID, Target: target, Attempt: 1, Delivery: "steer", SessionID: new(session), State: "failed",
	}, failedAt)
	f.intent("comment", mention.ID, target, session, "mention", "steer", "failed", mentionedAt, &failedAt)

	ask := f.ask(owner, model.Actor{Kind: "session", ID: "session-asker"}, "May I drop the cache?", cut.Add(-3*time.Hour))
	f.decline(ask, alice, "Not this week.", cut.Add(20*time.Minute), agentTopic(session))
	f.mark("ask.resolved", ask.ID)
	f.recipient("ask.resolved", ask.ID, "session", session, "route", 1, true)
	f.send()

	requireListedItems(t, "the list at the cut", listItems(t, asof.WithCut(t.Context(), asof.CutAt(cut)), f, session, cut.Add(-72*time.Hour)),
		itemSet(answerItem{"comment", atCommit.ID}, answerItem{"comment", publishedBefore.ID}, answerItem{"comment", mention.ID}))
	requireListedItems(t, "the list at the present", listItems(t, t.Context(), f, session, f.now.Add(-72*time.Hour)),
		itemSet(answerItem{"comment", atCommit.ID}, answerItem{"comment", publishedBefore.ID}, answerItem{"comment", publishedAfter.ID},
			answerItem{"declined", ask.ID}))
}
