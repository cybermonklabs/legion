// Package sessionanswers is the read model of what people wrote that Dispatch delivered to one
// session: the read of GET /api/v1/agents/{session_id}/answers and of GET
// /api/v2/agents/{session_id}/answers alike (List), which the outbox's tests read back through
// too, so each route reads what the publisher records. On a database of production's size and
// shape, the read finds the session's events in the window through the partial GIN index
// events_person_words_destinations, of published_destinations and created_at, so it reads no
// event that only other sessions' topics received, and no event that the session's topic
// received before the window. Where the window holds far fewer of a person's events, the planner
// can read them all through events_person_words_with_declines and keep the session's, which costs
// fewer buffers there and is still bounded by the window (query). Dispatch's forms of the
// session's copy are read in a statement of their own (formsProbeQuery), so the read of the
// session's topic keeps its plan. An after read (Changes) answers what changed in that list since
// an earlier read's position, rendering the items the events after it name as List renders them.
package sessionanswers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const declinedResolution = `resolution->>'kind' = '` + model.AskResolutionDeclined + `'`

const ownsAsk = `((a.author->>'kind' = 'session' and a.author->>'id' = $1) is true
	       or exists (select 1 from ask_followers f where f.ask_id = a.id and f.session_id = $1))`

const destinationColumns = `select e.type, e.payload->>'id' as id, e.payload->'resolution' as resolution`

const personWords = `e.actor->>'kind' = 'user'
		  and e.type in ` + model.PersonWordsEventTypesSQL

func destinationTest(since, topic string) string {
	return personWords + `
		  and e.created_at >= ` + since + `
		  and e.published_destinations @> array[` + topic + `::text]`
}

func destinationPredicate(since, topic string) string {
	return `
		from events e
		where ` + destinationTest(since, topic)
}

const projectKeysQuery = `select key from public.projects order by key`

func dispatchForms(session string, projects []string) []string {
	forms := []string{}
	for _, project := range append([]string{contracts.NoProject}, projects...) {
		if form, err := native.DispatchAgentSubject(project, session); err == nil {
			forms = append(forms, form)
		}
	}
	return forms
}

func readDispatchForms(ctx context.Context, q store.Queryer, session string) ([]string, error) {
	rows, err := q.Query(ctx, projectKeysQuery)
	if err != nil {
		return nil, fmt.Errorf("read the project keys: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the project keys: %w", err)
	}
	return dispatchForms(session, projects), nil
}

func onForms(forms string) string {
	return personWords + `
			  and e.published_destinations && ` + forms + `::text[]`
}

func formsDestination(columns, since, forms, extra string) string {
	return `select ` + columns + ` from (
			select e.id as event, e.type, e.payload->>'id' as id, e.payload->'resolution' as resolution,
			       e.created_at, e.published_at
			from events e
			where ` + onForms(forms) + `
			offset 0
		) f
		where f.created_at >= ` + since + extra
}

const formsProbeKinds = `distinct case f.type when 'ask.answered' then 'answer' when 'ask.resolved' then 'declined'
		when 'comment.created' then 'comment' else 'message' end, f.id`

const formsProbeItems = ` and f.id is not null and (f.type <> 'ask.resolved' or ` + declinedResolution + `)`

var formsProbeQuery = formsDestination(formsProbeKinds, "$2", "$1", formsProbeItems)

var formsCutProbeQuery = formsDestination(formsProbeKinds, "$2", "$1", formsProbeItems+` and f.published_at <= $3::timestamptz`)

var formsSources = sourceFilter{mentions: ` and false`, deliveries: ` and false`}

var formsQuery = `
	with reached_by_destination as (
		` + formsDestination("f.type, f.id, f.resolution", "$2", "$3", "") + `
	), ` + itemSources(presentAnswerEvents, false, formsSources) + itemRows("$4", false) + itemOrder

var formsCutQuery = `
	with reached_by_destination as (
		` + formsDestination("f.type, f.id, f.resolution", "$2", "$3", ` and f.published_at <= $4::timestamptz`) + `
	), ` + itemSources(cutAnswerEvents, false, formsSources) + itemRows("$5", true) + itemOrder

var query = currentQuery(false)
var commandQuery = currentQuery(true)

func currentQuery(commandOutcomes bool) string {
	return `
	with reached_by_destination as (
		` + destinationColumns + destinationPredicate("$2", "$3") + `
	), ` + itemSources(presentAnswerEvents, commandOutcomes, sourceFilter{}) + itemRows("$4", false) + itemOrder
}

var cutPublicationQuery = cutPublicationOf(`select e.type, e.payload->>'id' as id, e.payload->'resolution' as resolution, e.published_at
		` + destinationPredicate("$1", "$2"))

var cutFormsPublicationQuery = cutPublicationOf(formsDestination("f.type, f.id, f.resolution, f.published_at", "$1", "$2", ""))

func cutPublicationOf(destinationEvents string) string {
	return `
	with destination_events as materialized (
		` + destinationEvents + `
	)
	select exists (
		select 1 from destination_events x
		where (type <> 'ask.resolved' or ` + declinedResolution + `)
		  and (published_at <= $3::timestamptz) is not true
		  and (` + access.ViewerFlag("$4", "all") + ` or case
		    when x.type in ('ask.answered', 'ask.resolved') then exists (
		      select 1 from asks a` + postOwnerJoins("a", true) + `
		      where a.id::text = x.id and ` + readablePost("$4", true) + `
		    )
		    when x.type = 'comment.created' then exists (
		      select 1 from comments c` + postOwnerJoins("c", true) + `
		      where c.id::text = x.id and ` + readablePost("$4", true) + `
		    )
		    when x.type in ('message.created', 'message.answered') then exists (
		      select 1 from messages m` + issueOwnerJoin("m", true) + `
		      where m.id::text = x.id and ` + readableMessage("$4", true) + `
		    )
		    else false end)
	)`
}

var cutQuery = queryAtCut(false)
var commandCutQuery = queryAtCut(true)

func queryAtCut(commandOutcomes bool) string {
	return `
	with reached_by_destination as (
		` + destinationColumns + destinationPredicate("$2", "$3") + `
		  and e.published_at <= $4::timestamptz
	), ` + itemSources(cutAnswerEvents, commandOutcomes, sourceFilter{}) + itemRows("$5", true) + itemOrder
}

const presentAnswerEvents = `events e
		where e.type = 'ask.answered' and e.payload->>'id' in (select id from answer_ids)`

var cutAnswerEvents = asof.AskEventsAtCut(`array(select id from answer_ids)`, `$4::timestamptz`) + `
		where e.type = 'ask.answered'`

func itemSources(answerEvents string, commandOutcomes bool, filter sourceFilter) string {
	failedReceipts := `select null::text as id where false`
	if commandOutcomes {
		failedReceipts = `select distinct e.payload->>'message_id' as id
		from events e
		where e.actor->>'kind' = 'session' and e.actor->>'id' = $1
		  and e.created_at >= $2 - interval '1 hour'
		  and e.type = 'message.delivery' and e.payload->>'state' = 'failed'` + filter.failedReceipts
	}
	return `mentioned as (
		select cd.comment_id::text as id
		from comment_deliveries cd
		where cd.session_id = $1 and cd.state in ` + model.DeliveryTakenStatesSQL + ` and cd.created_at >= $2 - interval '1 hour'` + filter.mentions + `
	), answer_ids as (
		select distinct id from reached_by_destination where type = 'ask.answered'
	), answer_events as materialized (
		select e.payload->>'id' as id, e.actor, e.payload->'answer' as answer
		from ` + answerEvents + `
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
		where type = 'ask.resolved' and ` + declinedResolution + `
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
		where md.session_id = $1 and md.state in ` + model.DeliveryTakenStatesSQL + `
		  and md.created_at >= $2 - interval '1 hour'` + filter.deliveries + `
	), failed_receipt_ids as (
		` + failedReceipts + `
	)`
}

type sourceFilter struct {
	mentions, deliveries, failedReceipts string
}

const directCommandThread = `exists (
		with recursive ancestors as (
			select p.in_reply_to, p.target, p.broadcast_id
			from messages p where p.id = m.in_reply_to
			union all
			select p.in_reply_to, p.target, p.broadcast_id
			from messages p join ancestors a on p.id = a.in_reply_to
		)
		select from ancestors
		where in_reply_to is null and target = 'session:' || $1 and broadcast_id is null
	)`

func issueOwnerJoin(post string, atCut bool) string {
	key := post + ".issue_key"
	join := "\n\tleft join issues i on i.key = " + key
	if atCut {
		join += `
	left join lateral (
		select project_key from public.issues where i.key is null and key = ` + key + ` offset 0
	) current_issue on true`
	}
	return join
}

func postOwnerJoins(post string, atCut bool) string {
	id := post + ".artifact_id"
	join := issueOwnerJoin(post, atCut) + "\n\tleft join artifacts ar on ar.id = " + id
	if atCut {
		join += `
	left join lateral (
		select project_key, session_id from public.artifacts where ar.id is null and id = ` + id + ` offset 0
	) current_artifact on true`
	}
	return join
}

func readablePost(viewer string, atCut bool) string {
	project := "coalesce(i.project_key, ar.project_key)"
	session := "ar.session_id"
	if atCut {
		project = "coalesce(i.project_key, ar.project_key, current_issue.project_key, current_artifact.project_key)"
		session = "coalesce(ar.session_id, current_artifact.session_id)"
	}
	return access.ConversationFilePostClause(project, session, viewer)
}

func readableMessage(viewer string, atCut bool) string {
	project := "i.project_key"
	if atCut {
		project = "coalesce(i.project_key, current_issue.project_key)"
	}
	return `(m.issue_key is null or ` + access.ProjectClause(project, viewer) + `)`
}

func itemRows(viewer string, atCut bool) string {
	return `
	select 'answer' as kind, a.id::text as id, (n.answer->>'at')::timestamptz as at,
	       null::timestamptz as edited_at, null::timestamptz as deleted_at, null::jsonb as deleted_by,
	       null::jsonb as author, null::text as body, null::text as dispatch_words, n.answer, a.answer as row_answer,
	       (select count(distinct ae.answer->>'at') from answer_events ae
	         where ae.id = x.id and ae.actor->>'kind' = 'user' and ae.actor->>'id' = ae.answer->>'user') > 1 as replaced,
	       a.id::text as ask_id, a.question as ask_question,
	       i.key as issue_key, i.title as issue_title, ar.project_key, ar.slug, ar.name,
	       false as mentioned, false as in_comment_thread, false as on_document,
	       false as replies_to_session,
	       ` + ownsAsk + ` as owns,
	       ''::text as command_outcome,
	       false as targeted
	from answer_ids x
	join asks a on a.id::text = x.id
	cross join lateral (select ` + asks.NodeAnswerJSONOf("a") + ` as answer) n` + postOwnerJoins("a", atCut) + `
	where n.answer is not null and (n.answer->>'at')::timestamptz >= $2
	  and ` + readablePost(viewer, atCut) + `
	union all
	select 'comment', c.id::text, c.created_at, c.edited_at, c.deleted_at, c.deleted_by, c.author, c.body, null, null, null, false,
	       a.id::text, a.question,
	       i.key, i.title, ar.project_key, ar.slug, ar.name,
	       x.mentioned,
	       c.reply_to is not null,
	       c.artifact_id is not null or c.anchor->>'artifact_id' is not null,
	       false,
	       ` + ownsAsk + `,
	       '',
	       false
	from comment_ids x
	join comments c on c.id::text = x.id
	left join asks a on a.id = c.ask_id` + postOwnerJoins("c", atCut) + `
	where c.author->>'kind' = 'user' and c.created_at >= $2
	  and ` + readablePost(viewer, atCut) + `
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
				case when accepted.stopped or accepted.withdrawn then ` + notSent + ` end,
				legacy.outcome, ` + notKnown + `)
		    when taken.delivery in ('steer', 'aside')
			 and (m.in_reply_to is null or ` + directCommandThread + `)
		    then case when taken.withdrawn then ` + notSent + ` else ` + notKnown + ` end
		    else '' end,
	       m.target is not null
	from message_ids x
	full join failed_receipt_ids s on s.id = x.id
	join messages m on m.id::text = coalesce(x.id, s.id)` + issueOwnerJoin("m", atCut) + `
	cross join lateral (
		select case when m.issue_key is null and m.broadcast_id is null
			and m.target = 'session:' || $1 and not (m.author ? 'act')
		    then ` + model.CommandHeadSQL("m.body") + ` end as head
	) cmd
	left join lateral (
		-- The one accepted attempt wins, even if someone later tried a different mode.
		-- withdrawn is a Stop that withdrew the attempt before the session stored a reply or a
		-- command outcome, so the command never ran. A reply or a command outcome stored first
		-- means the Send reached the session, so either one wins over a withdrawal beside it.
		select d.session_id, d.state, d.reply_id, d.command_outcome,
		       d.state = 'failed' and d.error = '` + stoppedBeforeCommand + `' as stopped,
		       d.withdrawn_at is not null and d.reply_id is null and d.command_outcome is null as withdrawn
		from message_deliveries d
		where d.message_id = m.id and d.accepted_at is not null and cmd.head is not null
		limit 1
	) accepted on true
	left join lateral (
		-- Without an accept, the last taken Send or Aside identifies a command but proves no outcome.
		-- Whoever asked for that attempt does not matter, since only the accept route decides a turn.
		-- A Stop can withdraw that attempt before any accept, and then the command never ran:
		-- withdrawn reads that withdrawal, on the same terms as the accepted attempt's, so a reply
		-- stored first still wins over it (a command outcome needs an accept).
		-- Keep the attempt walk keyed by message. Pushing the recipient's window into this
		-- subquery lets the planner scan that same window again for every command.
		select d.delivery,
		       d.withdrawn_at is not null and d.reply_id is null and d.command_outcome is null as withdrawn
		from (
			select attempt, delivery, session_id, state, created_at, withdrawn_at, reply_id, command_outcome
			from message_deliveries
			where message_id = m.id and accepted.session_id is null and cmd.head is not null
			order by attempt desc offset 0
		) d
		where d.session_id = $1 and d.state in ` + model.DeliveryTakenStatesSQL + `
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
			where reply.id is not null and reply.body <> cmd.head || $$` + commandWaitingSuffix + `$$
			union all
			select r.body, r.created_at, r.id from messages r
			where reply.body = cmd.head || $$` + commandWaitingSuffix + `$$
			  and r.in_reply_to = reply.id
			  and r.author->>'kind' = 'session' and r.author->>'id' = $1
		) r
		cross join lateral (
			select ` + legacyReplyOutcome + ` as outcome offset 0
		) classified
		where classified.outcome is not null
		order by r.created_at desc, r.id desc limit 1
	) legacy on true
	where m.author->>'kind' = 'user' and m.created_at >= $2
	  and (x.id is not null or (accepted.session_id = $1
		and accepted.state = 'failed' and (accepted.command_outcome is not null or accepted.stopped)))
	  and ` + readableMessage(viewer, atCut) + `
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
	       ` + ownsAsk + `,
	       '',
	       false
	from decline_ids x
	join asks a on a.id::text = x.id` + postOwnerJoins("a", atCut) + `
	where (x.resolution->>'at')::timestamptz >= $2
	  and ` + readablePost(viewer, atCut)
}

const itemOrder = ` order by at desc, id desc`

func compareItems(a, b model.SessionAnswer) int {
	if order := b.At.Compare(a.At); order != 0 {
		return order
	}
	return strings.Compare(b.ID, a.ID)
}

// ErrPublicationAtCutUnknown means an event in the window names the session's topic, but
// the outbox's settlement does not confirm its publication by the cut (cutPublicationQuery). No
// items are returned.
var ErrPublicationAtCutUnknown = errors.New("session answers publication at the cut is unknown")

// Window is the window a full read of a session's answers reads when it names no start (api's
// sessionAnswersWindow). An after read re-reads the publications it may have missed
// (touchedQuery's destination arm) from no further back than Window before its cursor's event:
// an event the outbox has not settled for longer reads as one the session's default list no
// longer holds.
const Window = 72 * time.Hour

// List lists what people wrote that Dispatch delivered to session since since, newest first by
// time, then by id descending: an ask's current answer, a comment or a message at its current
// body with the mark of a delete, or a person's decline of an ask, each (kind, id) once (query).
// At a cut it first reads cutPublicationQuery, then cutFormsPublicationQuery. Where either answers
// true, List answers ErrPublicationAtCutUnknown and reads no item; else it reads cutQuery.
// Dispatch's forms of the session's copy (dispatchForms) are read apart from its topic: a probe of
// the window's events on them (formsProbeQuery), and, only where it finds an item the read of the
// topic did not list, a read of those events alone (formsQuery), whose items join the list in its
// order. An item both reads list keeps the row of the read of the topic, which also reads the
// session's mentions and message deliveries.
// Readers that declare commandOutcomes also receive failed accepted commands with a recorded
// outcome or the exact stopped receipt. Other readers omit them unless another source lists them.
// A message that has a target, which reaches a session only through a delivery attempt to it, is
// marked Targeted, whatever its target names and however else it reached the list, at the present
// and at a cut alike (model.SessionAnswer.Targeted).
//
// An item reached several ways carries one relation, the most specific to the session, in this
// order of precedence. A session owns an ask when it wrote the ask or follows it (ownsAsk), and
// only an owner is told that an ask is its own. A comment is replied_on_your_ask when it is in the
// thread of an ask the session owns, else mentioned_you when a mention delivered it to the session
// (it named this session in particular), else replied_in_a_comment_thread when it replies to
// another comment, else commented_on_a_document when it is on a document (anchored on one, or on
// a project document), else commented_on_an_issue. A message is replied_to_your_message when it
// replies to a message the session wrote, else sent_you_a_message. An answer is answered_your_ask
// for an owner and answered_an_ask for any other session. A decline is declined_your_ask for an
// owner, with the words Dispatch wrote for the asking agent, and declined_an_ask, without those
// words, for any other session. The follower route delivers an ask's answer, decline and replies
// to its followers; the session route, the claimant route and a credit on the issue's primary
// document each deliver some of them to sessions that do not own the ask.
func List(ctx context.Context, pool *store.Pool, viewer model.Viewer, session string, since time.Time, commandOutcomes bool) ([]model.SessionAnswer, error) {
	topic := contracts.LegacyAgentSubject(session)
	forms, err := readDispatchForms(ctx, pool, session)
	if err != nil {
		return nil, fmt.Errorf("read session %q answers: %w", session, err)
	}
	seen := access.VisibilityArgument(viewer)
	var rows pgx.Rows
	cut, atCut := asof.CutFrom(ctx)
	if atCut {
		for _, check := range []struct {
			statement   string
			destination any
		}{{cutPublicationQuery, topic}, {cutFormsPublicationQuery, forms}} {
			var unknown bool
			if err := pool.QueryRow(ctx, check.statement, since, check.destination, cut.Time(), seen).Scan(&unknown); err != nil {
				return nil, fmt.Errorf("read session %q answers: %w", session, err)
			}
			if unknown {
				return nil, fmt.Errorf("read session %q answers: %w", session, ErrPublicationAtCutUnknown)
			}
		}
		statement := cutQuery
		if commandOutcomes {
			statement = commandCutQuery
		}
		rows, err = pool.Query(ctx, statement, session, since, topic, cut.Time(), seen)
	} else {
		statement := query
		if commandOutcomes {
			statement = commandQuery
		}
		rows, err = pool.Query(ctx, statement, session, since, topic, seen)
	}
	if err != nil {
		return nil, fmt.Errorf("read session %q answers: %w", session, err)
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.SessionAnswer, error) {
		return scan(row, session)
	})
	if err != nil {
		return nil, fmt.Errorf("read session %q answers: %w", session, err)
	}
	probe, probeArguments := formsProbeQuery, []any{forms, since}
	render, renderArguments := formsQuery, []any{session, since, forms, seen}
	if atCut {
		probe, probeArguments = formsCutProbeQuery, []any{forms, since, cut.Time()}
		render, renderArguments = formsCutQuery, []any{session, since, forms, cut.Time(), seen}
	}
	if items, err = withFormsItems(ctx, pool, session, items, probe, probeArguments, render, renderArguments); err != nil {
		return nil, fmt.Errorf("read session %q answers on Dispatch's forms: %w", session, err)
	}
	if items == nil {
		items = []model.SessionAnswer{}
	}
	return items, nil
}

type itemKey struct{ kind, id string }

func withFormsItems(ctx context.Context, pool *store.Pool, session string, items []model.SessionAnswer, probe string, probeArguments []any, render string, renderArguments []any) ([]model.SessionAnswer, error) {
	listed := make(map[itemKey]bool, len(items))
	for _, item := range items {
		listed[itemKey{item.Kind, item.ID}] = true
	}
	rows, err := pool.Query(ctx, probe, probeArguments...)
	if err != nil {
		return nil, err
	}
	var key itemKey
	unlisted := false
	if _, err := pgx.ForEachRow(rows, []any{&key.kind, &key.id}, func() error {
		unlisted = unlisted || !listed[key]
		return nil
	}); err != nil {
		return nil, err
	}
	if !unlisted {
		return items, nil
	}
	rows, err = pool.Query(ctx, render, renderArguments...)
	if err != nil {
		return nil, err
	}
	reached, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.SessionAnswer, error) {
		return scan(row, session)
	})
	if err != nil {
		return nil, err
	}
	added := false
	for _, item := range reached {
		if !listed[itemKey{item.Kind, item.ID}] {
			items = append(items, item)
			added = true
		}
	}
	if added {
		slices.SortStableFunc(items, compareItems)
	}
	return items, nil
}

func scan(row pgx.Row, session string) (model.SessionAnswer, error) {
	var (
		item                                               model.SessionAnswer
		author, answer, rowAnswer, deletedBy               []byte
		deletedAt                                          *time.Time
		body, dispatchWords, askID, askQuestion            *string
		issueKey, issueTitle, docProject, docSlug, docName *string
		mentioned, inCommentThread, onDocument             bool
		repliesToSession, owns                             bool
	)
	if err := row.Scan(
		&item.Kind, &item.ID, &item.At, &item.EditedAt, &deletedAt, &deletedBy,
		&author, &body, &dispatchWords, &answer, &rowAnswer, &item.Replaced,
		&askID, &askQuestion, &issueKey, &issueTitle, &docProject, &docSlug, &docName,
		&mentioned, &inCommentThread, &onDocument, &repliesToSession, &owns,
		&item.CommandOutcome, &item.Targeted,
	); err != nil {
		return model.SessionAnswer{}, err
	}
	var err error
	if item.DeletedAt, item.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
		return model.SessionAnswer{}, fmt.Errorf("%s %s: %w", item.Kind, item.ID, err)
	}
	switch item.Kind {
	case model.SessionAnswerKindAnswer:
		var current model.AskAnswer
		if err := json.Unmarshal(answer, &current); err != nil {
			return model.SessionAnswer{}, fmt.Errorf("decode ask %s answer: %w", item.ID, err)
		}
		if current.Act == nil && len(rowAnswer) > 0 {
			var row model.AskAnswer
			if err := json.Unmarshal(rowAnswer, &row); err != nil {
				return model.SessionAnswer{}, fmt.Errorf("decode ask %s row answer: %w", item.ID, err)
			}
			if (asks.NodeAnswer{AnsweredAt: &current.At, AnsweredBy: current.User}).Gave(row) {
				current.Act = row.Act
			}
		}
		item.Relation = model.SessionAnswerRelationAnsweredAnAsk
		if owns {
			item.Relation = model.SessionAnswerRelationAnsweredYourAsk
		}
		item.At = current.At
		item.Author = model.Actor{Kind: "user", ID: current.User, Act: current.Act}
		if current.Text != nil {
			item.Text = *current.Text
		}
		item.Selected = current.Selected
	case model.SessionAnswerKindDeclined:
		if err := json.Unmarshal(author, &item.Author); err != nil {
			return model.SessionAnswer{}, fmt.Errorf("decode ask %s resolution actor: %w", item.ID, err)
		}
		if body != nil {
			item.Text = *body
		}
		item.Relation = model.SessionAnswerRelationDeclinedAnAsk
		if owns {
			item.Relation = model.SessionAnswerRelationDeclinedYourAsk
			if dispatchWords != nil {
				item.DispatchWords = *dispatchWords
			}
		}
	case model.SessionAnswerKindComment, model.SessionAnswerKindMessage:
		if err := json.Unmarshal(author, &item.Author); err != nil {
			return model.SessionAnswer{}, fmt.Errorf("decode %s %s author: %w", item.Kind, item.ID, err)
		}
		item.Text = *body
		switch {
		case item.Kind == model.SessionAnswerKindMessage && repliesToSession:
			item.Relation = model.SessionAnswerRelationRepliedToYourMessage
		case item.Kind == model.SessionAnswerKindMessage:
			item.Relation = model.SessionAnswerRelationSentYouMessage
		case owns:
			item.Relation = model.SessionAnswerRelationRepliedOnYourAsk
		case mentioned:
			item.Relation = model.SessionAnswerRelationMentionedYou
		case inCommentThread:
			item.Relation = model.SessionAnswerRelationRepliedInCommentThread
		case onDocument:
			item.Relation = model.SessionAnswerRelationCommentedOnDocument
		default:
			item.Relation = model.SessionAnswerRelationCommentedOnIssue
		}
	default:
		return model.SessionAnswer{}, fmt.Errorf("session answer %s has kind %q", item.ID, item.Kind)
	}
	item.At = item.At.UTC()
	if item.EditedAt != nil {
		edited := item.EditedAt.UTC()
		item.EditedAt = &edited
	}
	if askID != nil {
		item.Ask = &model.SessionAnswerAsk{ID: *askID, Question: *askQuestion}
	}
	item.Owner, item.Ref, item.Href = place(item.Kind, item.ID, session, issueKey, issueTitle, docProject, docSlug, docName)
	return item, nil
}

func place(kind, id, session string, issueKey, issueTitle, docProject, docSlug, docName *string) (*model.OpenAskOwner, *string, string) {
	var segment string
	switch kind {
	case model.SessionAnswerKindAnswer, model.SessionAnswerKindDeclined:
		segment = "ask"
	case model.SessionAnswerKindComment:
		segment = "comment"
	case model.SessionAnswerKindMessage:
		segment = "message"
	}
	switch {
	case issueKey != nil:
		ref := "dispatch://" + *issueKey + "/" + segment + "/" + id
		return &model.OpenAskOwner{Issue: &model.OpenAskIssue{Key: *issueKey, Title: *issueTitle}},
			&ref, "/issues/" + *issueKey + "/" + segment + "s/" + id
	case docProject != nil:
		ref := "dispatch://" + *docProject + "/artifact/" + *docSlug + "/" + segment + "/" + id
		return &model.OpenAskOwner{Document: &model.OpenAskDocument{Project: *docProject, Slug: *docSlug, Name: *docName}},
			&ref, "/projects/" + *docProject + "/documents/" + *docSlug + "?" + segment + "=" + id
	default:
		return nil, nil, "/agents/" + url.PathEscape(session) + "/live"
	}
}
