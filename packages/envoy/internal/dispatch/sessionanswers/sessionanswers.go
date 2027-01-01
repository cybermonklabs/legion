// Package sessionanswers is the read model of what people wrote that Dispatch delivered to one
// session: the read of GET /api/v1/agents/{session_id}/answers and of GET
// /api/v2/agents/{session_id}/answers alike (List), which the outbox's tests read back through
// too, so each route reads what the publisher records. On a database of production's size and
// shape, the read finds the session's events in the window through the partial GIN index
// events_person_words_destinations, of published_destinations and created_at, so it reads no
// event that only other sessions' topics received, and no event that the session's topic
// received before the window. Where the window holds far fewer of a person's events, the planner
// can read them all through events_person_words_with_declines and keep the session's, which costs
// fewer buffers there and is still bounded by the window (queries). The other forms of the
// session's copy (subjectnames.OtherAgentForms, under the projects the store holds) are read in a
// statement of their own (formsProbeQuery), so the read of the session's topic keeps its plan. That
// statement holds each of its values in a subselect, so both its plans find the events through
// events_person_words_destinations, by the forms and the window's start in one index condition. An
// after read (Changes) answers what changed in that list since an earlier read's position,
// rendering the items the events after it name as List renders them.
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
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

// declinedResolution is the SQL predicate, on a resolution the events carry, that holds for an
// ask a person declined to answer (model.AskResolutionDeclined).
const declinedResolution = `resolution->>'kind' = '` + model.AskResolutionDeclined + `'`

// ownsAsk is the SQL predicate, on the ask that the alias a names, that holds when the session $1
// owns that ask: it wrote the ask (asks.author) or follows it, read through the primary
// key of its followers (ask_id, session_id). It is false, never null, where a is null: a comment outside an
// ask's thread.
const ownsAsk = `((a.author->>'kind' = 'session' and a.author->>'id' = $1) is true
	       or exists (select 1 from ` + askrows.FollowersUnchecked + ` f where f.ask_id = a.id and f.session_id = $1))`

// destinationColumns are the columns that the destination arm of queries and cutQueries reads of each
// event: its type, the id its payload names, and the resolution an ask.resolved carries.
const destinationColumns = `select e.type, e.payload->>'id' as id, e.payload->'resolution' as resolution`

// personWords is the SQL predicate, on the event e, of a person's event of a type that carries a
// person's words to a session (model.PersonWordsEventTypesSQL).
const personWords = `e.actor->>'kind' = 'user'
		  and e.type in ` + model.PersonWordsEventTypesSQL

// destinationTest is the SQL predicate, on e, of the queries' S1: personWords, created since the
// parameter since, whose published_destinations hold the session's topic, the parameter topic.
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

func readOtherForms(ctx context.Context, q store.Queryer, session string) ([]string, error) {
	rows, err := q.Query(ctx, projectKeysQuery)
	if err != nil {
		return nil, fmt.Errorf("read the project keys: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the project keys: %w", err)
	}
	return subjectnames.OtherAgentForms(session, projects), nil
}

func onForms(since, forms string) string {
	return personWords + `
			  and e.published_destinations && ` + forms + `
			  and e.created_at >= ` + since
}

func formsDestination(columns, since, forms, where string) string {
	return `select ` + columns + ` from (
			select e.id as event, e.type, e.payload->>'id' as id, e.payload->'resolution' as resolution, e.published_at
			from events e
			where ` + onForms(`(select `+since+`::timestamptz)`, `(select `+forms+`::text[])`) + `
		) f` + where
}

const formsProbeKinds = `distinct case f.type when 'ask.answered' then 'answer' when 'ask.resolved' then 'declined'
		else 'comment' end, f.id`

const formsProbeItems = `
		where f.id is not null and (f.type <> 'ask.resolved' or ` + declinedResolution + `)`

var formsProbeQuery = formsDestination(formsProbeKinds, "$2", "$1", formsProbeItems)

var formsCutProbeQuery = formsDestination(formsProbeKinds, "$2", "$1", formsProbeItems+` and f.published_at <= $3::timestamptz`)

var formsSources = sourceFilter{mentions: ` and false`}

var formsQueries = statementsOf(formsQuery)

func formsQuery(reader readerFlags) string {
	return `
	with reached_by_destination as (
		` + formsDestination("f.type, f.id, f.resolution", "$2", "$3", "") + `
	), ` + itemSources(presentAnswerEvents, false, formsSources) + itemRows("$4", false, reader) + itemOrder
}

var formsCutQueries = statementsOf(formsCutQuery)

func formsCutQuery(reader readerFlags) string {
	return `
	with reached_by_destination as (
		` + formsDestination("f.type, f.id, f.resolution", "$2", "$3", ` where f.published_at <= $4::timestamptz`) + `
	), ` + itemSources(cutAnswerEvents, false, formsSources) + itemRows("$5", true, reader) + itemOrder
}

// queries read, in one statement for each reader (readerFlags), every item a person wrote that
// Dispatch delivered to the session $1 since $2, $3 being the session's own topic
// (contracts.LegacyAgentSubject). It reads posts as comments alone: a message a build before
// release 1 writes is a comment with the same id, so each post is one row. Its two sources:
//
//   - S1 (reached_by_destination): events a person wrote of a type that carries a person's words
//     to a session - ask.answered, comment.created, message.created and message.answered (a post
//     a build before release 1 wrote, whose id is its comment's) and ask.resolved, of which the
//     list takes the declines alone (an ask a person chose not to answer) - created since the
//     window's start, whose published_destinations hold the session's topic: the outbox's own
//     record of each topic it published the event to (outbox.recordBatch), so the list holds what
//     the follower, author and session routes delivered, and never what an issue's role: route
//     delivered to a role topic, which names no session. On a database of production's size and
//     shape it finds them through the partial GIN index events_person_words_destinations: it holds
//     a person's events of these five types by (published_destinations, created_at), so one index
//     condition holds both the session's topic and the window's start, and the read reads only the
//     session's events in the window.
//     Where the window holds far fewer of a person's events, the planner can instead read all of
//     them through events_person_words_with_declines, by time alone, and keep the session's: that
//     read costs fewer buffers there, and it too reads no event before the window. The test is
//     published_destinations @> array[$3], because GIN's array_ops serves @> and not = any.
//     published_destinations is not null (0020_outbox_retry), and for an array that is not null
//     the two tests hold for the same rows. events_person_words_with_declines stays for two
//     reasons: this read takes it on such a window, as above, and a pod of the release before,
//     whose text still tests = any, reads through it while the new release rolls out.
//   - S2 (mentioned): the session's comment deliveries the listener took
//     (comment_deliveries_session, 0146): a mention's, and each attempt of a post of a direct
//     conversation, which a build before release 1 writes as a message's attempt that the bridge
//     carries. `sent` is one it handed to the running session, `queued` one
//     it stored for a session that is not running and hands over when it runs again
//     (api/envoy_resolve.go, deliveryOutcome); both are words a person wrote that reach the
//     session, so both are read (model.DeliveryTakenStatesSQL).
//     Readers that declare commandOutcomes also list failed accepted commands with an explicit
//     outcome or the exact stopped receipt. Their failed_receipt_ids arm reads the session's failed
//     attempts in the window through the same index. Other readers omit this source.
//
// A delivery row's created_at is its transaction's now(), which for a first attempt can precede the
// post's own clock_timestamp() created_at by as long as that transaction ran, so the window is
// applied to the post and not to its delivery. Each delivery arm still reads only the session's
// rows created since an hour before the window, a range of its index on
// (session_id, created_at desc), so a long-lived session's earlier deliveries - a session that
// receives every broadcast copy holds tens of thousands - are not read on every request: a
// delivery of an item in the window was created in or after the transaction that wrote the item,
// and no such transaction runs for an hour.
//
// Each source names a row by its id, and each kind's ids are a set, so an item reached several ways
// is one row. Every row is then read at its current words: an ask's current answer as every read
// of an answer shows it (R3, askrows.NodeAnswerJSONOf) - the answer its node holds on an ask it holds
// answered, null on an ask it holds otherwise, and the row's own answer where the row names no
// node, its answer's one record until the boot step's backfill marks it - when that answer's own
// time is in the window; a comment's current body, with its edit time and deletion mark. The
// answer is read in the statement rather than through the decoder every reader in Go
// shares (asks.NodeAnswer), since the window and the order take its time (the answer arm's
// `(a.answer->>'at')::timestamptz`), whose cast refuses an answered_at that is no time and so
// fails the read as that decoder fails it. A decline is read from its ask.resolved event, whose
// published_destinations hold the session's topic. The asks row supplies the question, owner and
// whether the session owns the ask. The read excludes agent and system posts. IDs are compared as
// text through the asks_id_text and comments_id_text indexes, so an event with a non-UUID payload
// ID cannot fail the read.
//
// owns, on the three arms that name an ask, says whether the session owns that ask (ownsAsk): the
// answer's ask, the decline's ask, and the ask whose thread a comment is in (none outside one).
// scan tells the session that an ask is its own only then. The follower route reaches the ask's
// followers, but the session route, the claimant route, a credit on the issue's primary document
// and a mention reach other sessions too, and each of those reads the item by its own reason.
//
// replaced counts an ask's real answers as askrows.AnswerEvents does: the ask.answered events
// whose actor is the user the answer names, one per answer time (a settlement that restores an
// answered block writes the same answer again under its editor). answer_events reads the listed
// asks' ask.answered events by their payload id alone (presentAnswerEvents, through
// events_ask_payload_id; cutAnswerEvents at a cut) and is materialized, so the actor check runs on
// those few rows: with it inside the scan, the planner ANDs in events_person_words_with_declines,
// whose predicate the check implies, and reads every entry of that index for each ask. row_answer
// is the row's own answer beside it, whose act scan lays on the node's answer; it is null on every
// other arm.
var queries = statementsOf(currentQuery)

func currentQuery(reader readerFlags) string {
	return `
	with reached_by_destination as (
		` + destinationColumns + destinationPredicate("$2", "$3") + `
	), ` + itemSources(presentAnswerEvents, reader.commandOutcomes, sourceFilter{}) + itemRows("$4", false, reader) + itemOrder
}

type readerFlags struct {
	commandOutcomes, targetedComments bool
}

var readers = [...]readerFlags{{}, {commandOutcomes: true}, {targetedComments: true}, {commandOutcomes: true, targetedComments: true}}

type statements [len(readers)]string

func statementsOf(build func(readerFlags) string) (built statements) {
	for index, reader := range readers {
		built[index] = build(reader)
	}
	return built
}

func (s *statements) of(reader readerFlags) string {
	index := 0
	if reader.commandOutcomes {
		index = 1
	}
	if reader.targetedComments {
		index += 2
	}
	return s[index]
}

// A delivery of a readable item can leave the list unknown at a cut: once the outbox adds a
// destination, it cannot say whether it reached that destination before it settled the event.
// Keep the destination scan materialized so even when no row qualifies PostgreSQL uses the
// destination index rather than walking the window by time and looking for an early match.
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
		      select 1 from ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID) + ` a` + postOwnerJoins("a", "$4", true) + `
		      where a.id::text = x.id and ` + readablePost("$4", true) + `
		    )
		    when x.type in ('comment.created', 'message.created', 'message.answered') then exists (
		      select 1 from comments c` + postOwnerJoins("c", "$4", true) + `
		      where c.id::text = x.id and ` + readableComment("$4", true) + `
		    )
		    else false end)
	)`
}

// cutQueries are queries at the cut $4, which List reads only where cutPublicationQuery answers
// false. The events shadow supplies the upper created_at bound, and an event of the destination
// arm counts only where its published_at is at or before the cut. The outbox can record a
// destination between the two statements. The write that settles an event (outbox.recordBatch)
// sets the event's published_at too, to its transaction's time where it settles the event and to
// null where it does not, so this read counts such an event only where each later read at the
// cut counts it. One later write adds a destination and leaves published_at as it is: a process
// that could not record a session's copy in time names the session once the event is published
// (outbox's late_copies.go), so a later read at the cut can list an item that an earlier one did
// not. answer_events reads the answered asks' events at the cut $4 (cutAnswerEvents), and
// the delivery arms build the attempts on the session's posts alone (cutSources).
var cutQueries = statementsOf(queryAtCut)

func queryAtCut(reader readerFlags) string {
	return `
	with reached_by_destination as (
		` + destinationColumns + destinationPredicate("$2", "$3") + `
		  and e.published_at <= $4::timestamptz
	), ` + itemSources(cutAnswerEvents, reader.commandOutcomes, cutSources) + itemRows("$5", true, reader) + itemOrder
}

var cutSources = sourceFilter{mentions: onAttemptedPosts("cd"), failedReceipts: onAttemptedPosts("failed")}

func onAttemptedPosts(attempt string) string {
	return ` and ` + attempt + `.comment_id = any(array(` + asof.PostsAttemptedTo("$1", deliveredSince, "$4::timestamptz") + `))`
}

const deliveredSince = `$2 - interval '1 hour'`

// presentAnswerEvents is the from item and the where clause of answer_events at the present: the
// ask.answered events of the asks answer_ids lists, read by their type and their payload id
// through events_ask_payload_id.
const presentAnswerEvents = `events e
		where e.type = 'ask.answered' and e.payload->>'id' in (select id from answer_ids)`

var cutAnswerEvents = asof.AskEventsAtCut(`array(select id from answer_ids)`, `$4::timestamptz`) + `
		where e.type = 'ask.answered'`

// itemSources lists the items of each source of queries and cutQueries, answerEvents being the
// from item and the where clause of answer_events (presentAnswerEvents or cutAnswerEvents), and
// each delivery arm narrowed by filter (sourceFilter).
// Only readers that can mark commands include failed receipts.
func itemSources(answerEvents string, commandOutcomes bool, filter sourceFilter) string {
	failedReceipts := `select null::text as id where false`
	if commandOutcomes {
		failedReceipts = `select distinct failed.comment_id::text as id
		from comment_deliveries failed
		where failed.session_id = $1 and failed.state = 'failed' and failed.created_at >= ` + deliveredSince + filter.failedReceipts
	}
	return `mentioned as (
		select cd.comment_id::text as id
		from comment_deliveries cd
		where cd.session_id = $1 and cd.state in ` + model.DeliveryTakenStatesSQL + ` and cd.created_at >= ` + deliveredSince + filter.mentions + `
	), answer_ids as (
		select distinct id from reached_by_destination where type = 'ask.answered'
	), answer_events as materialized (
		select e.payload->>'id' as id, e.actor, e.payload->'answer' as answer
		from ` + answerEvents + `
	), decline_ids as (
		-- A decline carries its own words, so the arm keeps the resolution the event recorded.
		-- An ask holds at most one decline: a resolved ask is not resolved again
		-- (usecases/asking), and the only resolutions anything takes back are the retraction a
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
			select id, false as m from reached_by_destination
			where type in ('comment.created', 'message.created', 'message.answered')
			union all
			select id, true from mentioned
		) s
		group by id
	), failed_receipt_ids as (
		` + failedReceipts + `
	)`
}

// sourceFilter narrows the delivery arms of itemSources, each to a condition appended to its where
// clause: mentions to the mention arm's comment_deliveries cd, and failedReceipts to the failed
// receipts' comment_deliveries failed. The zero value narrows nothing, which the present statements
// of List take; cutQueries narrow both to the posts with an attempt to the session (cutSources), so a
// read at a cut builds no attempt on another post; an after read narrows each to the items it touched
// (touchedFilter).
type sourceFilter struct {
	mentions, failedReceipts string
}

const directCommandThread = `exists (
		select from comments h
		where h.id = c.reply_to and h.direct_session_id = $1 and h.broadcast_id is null
	)`

func issueOwnerJoin(post string, atCut bool) string {
	key := post + ".issue_key"
	join := "\n\tleft join issues i on i.key = " + key
	if atCut {
		// The issue's project does not change. If no state event supplies an issue at the cut,
		// read only its project from the current row, not the issue's present title.
		join += `
	left join lateral (
		select project_key from public.issues where i.key is null and key = ` + key + ` offset 0
	) current_issue on true`
	}
	return join
}

func postOwnerJoins(post, viewer string, atCut bool) string {
	id := post + ".artifact_id"
	join := issueOwnerJoin(post, atCut) + "\n\tleft join artifacts ar on ar.id = " + id
	if atCut {
		join += `
	left join lateral (
		select project_key, session_id from public.artifacts where ar.id is null and id = ` + id + ` offset 0
	) current_artifact on true`
	}
	project, session := postOwner(atCut)
	return join + `
	left join lateral (
		select true where ` + project + ` is null and ` + access.HiddenSessionClause(session, viewer) + ` offset 0
	) out_of_sight (hides) on true`
}

func postOwner(atCut bool) (project, session string) {
	if atCut {
		return "coalesce(i.project_key, ar.project_key, current_issue.project_key, current_artifact.project_key)",
			"coalesce(ar.session_id, current_artifact.session_id)"
	}
	return "coalesce(i.project_key, ar.project_key)", "ar.session_id"
}

func readablePost(viewer string, atCut bool) string {
	project, session := postOwner(atCut)
	return access.ConversationFilePostClause(project, session, viewer) + ` and out_of_sight.hides is null`
}

// readableComment judges a direct post by its parties of now, also at a cut: who may see an agent is no question of the past. A
// case in place of the two conditions makes the planner read a whole index of issues.
func readableComment(viewer string, atCut bool) string {
	return `((c.issue_key is null and c.artifact_id is null or ` + readablePost(viewer, atCut) + `)
	  and (c.issue_key is not null or c.artifact_id is not null or not ` + access.ViewerFlag(viewer, "private") + ` or ` + access.CommentClause("c", "true", viewer) + `))`
}

var deliveredAsMessage = `coalesce((
		select sent.type = 'message.delivery' or coalesce((sent.payload->>'delivered_as_message')::boolean, false)
		from events sent
		where sent.id = (
			select max(i.receipt_event_id)
			from (
				select d.comment_id, d.target, d.attempt
				from comment_deliveries d
				where d.comment_id = c.id and d.session_id = $1
				  and (d.state in ` + model.DeliveryTakenStatesSQL + ` or d.state = 'failed' and d.accepted_at is not null)
				order by d.created_at desc, d.attempt desc, d.target limit 1
			) reached
			join delivery_intents i on ` + model.IntentAttemptSQL("i", "reached") + `
		)
	), false)`

func postKind(reader readerFlags) string {
	if reader.targetedComments {
		return `'` + model.SessionAnswerKindComment + `'`
	}
	return `case when ` + deliveredAsMessage + ` then '` + model.SessionAnswerKindMessage + `' else '` + model.SessionAnswerKindComment + `' end`
}

// itemRows reads each item that itemSources lists at its current words, an ask's answer as its
// node holds it (askrows.Answer). At a cut the asks shadow names no node, so that read takes
// the answer that the ask's newest state event at the cut carries. A comment's targeted mark
// depends on the reader (queries).
func itemRows(viewer string, atCut bool, reader readerFlags) string {
	targeted := `post.kind = '` + model.SessionAnswerKindMessage + `'`
	if reader.targetedComments {
		targeted = `coalesce(x.mentioned, false) or coalesce(s.id is not null and accepted.session_id = $1
		       and accepted.state = 'failed' and (accepted.command_outcome is not null or accepted.stopped), false)`
	}
	return `
	select 'answer' as kind, a.id::text as id, (a.answer->>'at')::timestamptz as at,
	       null::timestamptz as edited_at, null::timestamptz as deleted_at, null::jsonb as deleted_by,
	       null::jsonb as author, null::text as body, null::text as dispatch_words, a.answer, a.row_answer,
	       (select count(distinct ae.answer->>'at') from answer_events ae
	         where ae.id = x.id and ae.actor->>'kind' = 'user' and ae.actor->>'id' = ae.answer->>'user') > 1 as replaced,
	       a.id::text as ask_id, a.question as ask_question,
	       i.key as issue_key, i.title as issue_title, ar.project_key, ar.slug, ar.name,
	       false as mentioned, false as in_comment_thread, false as on_document,
	       false as replies_to_session,
	       ` + ownsAsk + ` as owns,
	       ''::text as command_outcome,
	       false as direct,
	       false as targeted
	from answer_ids x
	join ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.Author, askrows.Question, askrows.Answer, askrows.RowAnswer) + ` a on a.id::text = x.id` + postOwnerJoins("a", viewer, atCut) + `
	where a.answer is not null and (a.answer->>'at')::timestamptz >= $2
	  and ` + readablePost(viewer, atCut) + `
	union all
	select post.kind, c.id::text, c.created_at, c.edited_at, c.deleted_at, c.deleted_by, c.author, c.body, null, null, null, false,
	       a.id::text, a.question,
	       i.key, i.title, ar.project_key, ar.slug, ar.name,
	       coalesce(x.mentioned, false),
	       c.reply_to is not null,
	       c.artifact_id is not null or c.anchor->>'artifact_id' is not null,
	       (c.issue_key is null and c.artifact_id is null or post.kind = '` + model.SessionAnswerKindMessage + `')
	       and exists (select 1 from comments p where p.id = c.answers
	               and p.author->>'kind' = 'session' and p.author->>'id' = $1),
	       ` + ownsAsk + `,
	       case when accepted.session_id = $1 then
			coalesce(accepted.command_outcome,
				case when accepted.stopped then ` + notSent + ` end,
				legacy.outcome, ` + notKnown + `)
		    when taken.delivery in ('steer', 'aside')
			 and (c.reply_to is null or ` + directCommandThread + `)
		    then ` + notKnown + ` else '' end,
	       c.issue_key is null and c.artifact_id is null,
	       ` + targeted + `
	from comment_ids x
	full join failed_receipt_ids s on s.id = x.id
	join comments c on c.id::text = coalesce(x.id, s.id)
	left join ` + askrows.Judged(askrows.ID, askrows.Author, askrows.Question) + ` a on a.id = c.ask_id` + postOwnerJoins("c", viewer, atCut) + `
	-- offset 0 keeps the planner from repeating the receipt's read at each use of the kind.
	cross join lateral (select ` + postKind(reader) + ` as kind offset 0) post
	cross join lateral (
		select case when c.direct_session_id = $1 and c.broadcast_id is null
			and not (c.author ? 'act')
		    then ` + model.CommandHeadSQL("c.body") + ` end as head
	) cmd
	left join lateral (
		-- The one accepted attempt wins, even if someone later tried a different mode.
		select d.session_id, d.state, d.reply_id, d.command_outcome,
		       d.state = 'failed' and d.error = '` + stoppedBeforeCommand + `' as stopped
		from comment_deliveries d
		where d.comment_id = c.id and d.accepted_at is not null and cmd.head is not null
		limit 1
	) accepted on true
	left join lateral (
		-- Without an accept, the last taken Send or Aside identifies a command but proves no outcome.
		-- Whoever asked for that attempt does not matter, since only the accept route decides a turn.
		-- Keep the attempt walk keyed by post. Pushing the recipient's window into this subquery
		-- lets the planner scan that same window again for every command.
		select d.delivery
		from (
			select attempt, delivery, session_id, state, created_at
			from comment_deliveries
			where comment_id = c.id and accepted.session_id is null and cmd.head is not null
			order by attempt desc offset 0
		) d
		where d.session_id = $1 and d.state in ` + model.DeliveryTakenStatesSQL + `
		  and d.created_at >= ` + deliveredSince + `
		order by d.attempt desc limit 1
	) taken on true
	-- The explicit fact stands without reading the reply. Older replies are classified in
	-- SQL so even the v1 cap and v2 paging (applied after List) need no output bodies.
	left join comments reply on accepted.session_id = $1
		and accepted.command_outcome is null and accepted.stopped is not true
		and reply.id = accepted.reply_id and reply.answers = c.id
		and reply.author->>'kind' = 'session' and reply.author->>'id' = $1
	left join lateral (
		select classified.outcome
		from (
			select reply.body, reply.created_at, reply.id
			where reply.id is not null and reply.body <> cmd.head || $$` + commandWaitingSuffix + `$$
			union all
			select r.body, r.created_at, r.id from comments r
			where reply.body = cmd.head || $$` + commandWaitingSuffix + `$$
			  and r.answers = reply.id
			  and r.author->>'kind' = 'session' and r.author->>'id' = $1
		) r
		cross join lateral (
			select ` + legacyReplyOutcome + ` as outcome offset 0
		) classified
		where classified.outcome is not null
		order by r.created_at desc, r.id desc limit 1
	) legacy on true
	where c.author->>'kind' = 'user' and c.created_at >= $2
	  and (x.id is not null or (accepted.session_id = $1
		and accepted.state = 'failed' and (accepted.command_outcome is not null or accepted.stopped)))
	  and ` + readableComment(viewer, atCut) + `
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
	       false,
	       false
	from decline_ids x
	join ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.Author, askrows.Question) + ` a on a.id::text = x.id` + postOwnerJoins("a", viewer, atCut) + `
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

var outOfSightQuery = `select ` + access.HiddenSessionClause("$1::text", "$2")

// OutOfSight reports whether session works in a private project that viewer does not see
// (access.HiddenSessionClause). Such a session lists nothing to viewer, as one Dispatch holds nothing
// for.
func OutOfSight(ctx context.Context, q queryRower, viewer model.Viewer, session string) (bool, error) {
	return judgeSession(ctx, q, outOfSightQuery, viewer, session)
}

var unfoundQuery = `select ` + access.UnfoundSessionClause("$1::text", "$2")

// Unfound reports whether session is one that OutOfSight reports, or one that Dispatch has no record of
// for a viewer that names a person (access.UnfoundSessionClause).
func Unfound(ctx context.Context, q queryRower, viewer model.Viewer, session string) (bool, error) {
	return judgeSession(ctx, q, unfoundQuery, viewer, session)
}

func judgeSession(ctx context.Context, q queryRower, query string, viewer model.Viewer, session string) (bool, error) {
	if access.SeesEveryRow(viewer) {
		return false, nil
	}
	defer access.Span(ctx)()
	var passes bool
	if err := q.QueryRow(asof.WithoutCut(ctx), query, session, access.VisibilityArgument(viewer)).Scan(&passes); err != nil {
		return false, fmt.Errorf("read whether the reader finds the session: %w", err)
	}
	return passes, nil
}

// List lists what people wrote that Dispatch delivered to session since since, newest first by
// time, then by id descending: an ask's current answer, a comment at its current body with the
// mark of a delete, or a person's decline of an ask, each (kind, id) once (queries). A message a
// build before release 1 writes is listed once, as the comment of the same id.
// At a cut it first reads cutPublicationQuery, then cutFormsPublicationQuery. Where either answers
// true, List answers ErrPublicationAtCutUnknown and reads no item; else it reads cutQueries.
// The other forms of the session's copy (readOtherForms) are read apart from its topic: a probe of
// the window's events on them (formsProbeQuery), and, only where it finds an item the read of the
// topic did not list, a read of those events alone (formsQueries), whose items join the list in its
// order. An item both reads list keeps the row of the read of the topic, which also reads the
// session's deliveries.
// Readers that declare commandOutcomes also receive failed accepted commands with a recorded
// outcome or the exact stopped receipt. Other readers omit them unless another source lists them.
// A reader that declares targetedComments gets each item the session's own attempt reached as a
// comment marked Targeted. Without it, an item that a message frame brought to the session
// (deliveredAsMessage) comes as a build before release 1 gives it, a message marked Targeted, and
// every other post as a comment with no mark, since the session saw it as a mention.
// A session that a session_projects pair, a session_reached_projects pair, a credential it used
// (agent_sessions) or the listener's stored list places in a private project viewer does not see
// lists nothing, unless viewer is that session; one that none of them places there keeps its list but
// for the direct posts that viewer may not read (readableComment).
// A post on a file of such a session's conversation is left out of every other session's list by
// the same rule. List reads in one repeatable-read snapshot, so the session's place and the items
// are of the same moment.
//
// An item reached several ways carries one relation, the most specific to the session, in this
// order of precedence. A session owns an ask when it wrote the ask or follows it (ownsAsk), and
// only an owner is told that an ask is its own. A comment is replied_on_your_ask when it is in the
// thread of an ask the session owns. Else a message, or a comment with no issue and no document (a
// post of a direct conversation), is replied_to_your_message when it answers a post the session wrote and
// sent_you_a_message otherwise, as a direct message is. Else a comment is mentioned_you when a
// mention delivered it to the session (it named this session in particular), else
// replied_in_a_comment_thread when it replies to another comment, else commented_on_a_document
// when it is on a document (anchored on one, or on a project document), else
// commented_on_an_issue. An answer is answered_your_ask for an owner and answered_an_ask for any
// other session. A decline is declined_your_ask for an owner, with the words Dispatch wrote for the
// asking agent, and declined_an_ask, without those words, for any other session. The follower route
// delivers an ask's answer, decline and replies to its followers; the session route, the claimant
// route and a credit on the issue's primary document each deliver some of them to sessions that do
// not own the ask.
func List(ctx context.Context, pool *store.Pool, viewer model.Viewer, session string, since time.Time, commandOutcomes, targetedComments bool) ([]model.SessionAnswer, error) {
	var items []model.SessionAnswer
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		items, err = list(ctx, tx, viewer, session, since, commandOutcomes, targetedComments)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read session %q answers: %w", session, err)
	}
	return items, nil
}

func list(ctx context.Context, q store.Queryer, viewer model.Viewer, session string, since time.Time, commandOutcomes, targetedComments bool) ([]model.SessionAnswer, error) {
	hidden, err := OutOfSight(ctx, q, viewer, session)
	if err != nil {
		return nil, err
	}
	if hidden {
		return []model.SessionAnswer{}, nil
	}
	reader := readerFlags{commandOutcomes: commandOutcomes, targetedComments: targetedComments}
	topic := contracts.LegacyAgentSubject(session)
	forms, err := readOtherForms(ctx, q, session)
	if err != nil {
		return nil, err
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
			if err := q.QueryRow(ctx, check.statement, since, check.destination, cut.Time(), seen).Scan(&unknown); err != nil {
				return nil, err
			}
			if unknown {
				return nil, ErrPublicationAtCutUnknown
			}
		}
		rows, err = q.Query(ctx, cutQueries.of(reader), session, since, topic, cut.Time(), seen)
	} else {
		rows, err = q.Query(ctx, queries.of(reader), session, since, topic, seen)
	}
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.SessionAnswer, error) {
		return scan(row, session)
	})
	if err != nil {
		return nil, err
	}
	probe, probeArguments := formsProbeQuery, []any{forms, since}
	render, renderArguments := formsQueries.of(reader), []any{session, since, forms, seen}
	if atCut {
		probe, probeArguments = formsCutProbeQuery, []any{forms, since, cut.Time()}
		render, renderArguments = formsCutQueries.of(reader), []any{session, since, forms, cut.Time(), seen}
	}
	if items, err = withFormsItems(ctx, q, session, items, probe, probeArguments, render, renderArguments); err != nil {
		return nil, fmt.Errorf("read the other forms: %w", err)
	}
	if items == nil {
		items = []model.SessionAnswer{}
	}
	return items, nil
}

type itemKey struct{ kind, id string }

func itemKeyOf(item model.SessionAnswer) itemKey {
	kind := item.Kind
	if kind == model.SessionAnswerKindMessage {
		kind = model.SessionAnswerKindComment
	}
	return itemKey{kind, item.ID}
}

func withFormsItems(ctx context.Context, q store.Queryer, session string, items []model.SessionAnswer, probe string, probeArguments []any, render string, renderArguments []any) ([]model.SessionAnswer, error) {
	listed := make(map[itemKey]bool, len(items))
	for _, item := range items {
		listed[itemKeyOf(item)] = true
	}
	rows, err := q.Query(ctx, probe, probeArguments...)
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
	rows, err = q.Query(ctx, render, renderArguments...)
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
		if !listed[itemKeyOf(item)] {
			items = append(items, item)
			added = true
		}
	}
	if added {
		slices.SortStableFunc(items, compareItems)
	}
	return items, nil
}

// scan decodes one query row into the item it is to session.
func scan(row pgx.Row, session string) (model.SessionAnswer, error) {
	var (
		item                                               model.SessionAnswer
		author, answer, rowAnswer, deletedBy               []byte
		deletedAt                                          *time.Time
		body, dispatchWords, askID, askQuestion            *string
		issueKey, issueTitle, docProject, docSlug, docName *string
		mentioned, inCommentThread, onDocument             bool
		repliesToSession, owns, direct                     bool
	)
	if err := row.Scan(
		&item.Kind, &item.ID, &item.At, &item.EditedAt, &deletedAt, &deletedBy,
		&author, &body, &dispatchWords, &answer, &rowAnswer, &item.Replaced,
		&askID, &askQuestion, &issueKey, &issueTitle, &docProject, &docSlug, &docName,
		&mentioned, &inCommentThread, &onDocument, &repliesToSession, &owns,
		&item.CommandOutcome, &direct, &item.Targeted,
	); err != nil {
		return model.SessionAnswer{}, err
	}
	// The mark of a deleted post, as every other read of one carries it: the time in UTC and
	// the actor that deleted it, from the one decode that stands behind them all.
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
		// The node holds no act: the answer carries the row's where the node holds the row's answer
		// (asks.NodeAnswer.Gave), the one test asks.NodeAnswer.ApplyTo lays the act by.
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
		// The answer's own act, which a comment's or a message's author carries in its stored
		// JSON: the person answered, and the agent that answered for them is named beside them.
		item.Author = model.Actor{Kind: "user", ID: current.User, Act: current.Act}
		if current.Text != nil {
			item.Text = *current.Text
		}
		item.Selected = current.Selected
	case model.SessionAnswerKindDeclined:
		// The person who declined, with the agent that acted for them beside them where the
		// resolution's actor carries one, as an answer's author carries its act.
		if err := json.Unmarshal(author, &item.Author); err != nil {
			return model.SessionAnswer{}, fmt.Errorf("decode ask %s resolution actor: %w", item.ID, err)
		}
		// The person's own note, which they need not write. Nobody chose an option, so the item
		// draws none.
		if body != nil {
			item.Text = *body
		}
		item.Relation = model.SessionAnswerRelationDeclinedAnAsk
		// The words Dispatch wrote for the asking agent go to the ask's owners alone: they tell
		// the asker to decide its next step, which is no other session's to decide.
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
		case item.Kind == model.SessionAnswerKindMessage && !repliesToSession:
			item.Relation = model.SessionAnswerRelationSentYouMessage
		// A reply in the thread of an ask the session owns outranks a mention: it is a reply on
		// the session's own ask however it arrived. owns is false for a comment outside an ask's
		// thread, whose ask the comment arm's left join leaves null (ownsAsk), so owns alone says
		// the comment is in such a thread. Any other session reads the reason that delivered it.
		case owns:
			item.Relation = model.SessionAnswerRelationRepliedOnYourAsk
		case repliesToSession:
			item.Relation = model.SessionAnswerRelationRepliedToYourMessage
		case direct:
			item.Relation = model.SessionAnswerRelationSentYouMessage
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

// place is where an item lives: its owner, its dispatch:// address and its relative deep link, in
// the shapes DISPATCH_HREF_REFERENCES (packages/contracts/src/dispatch-href.ts) lists - under its
// issue, or under the project document holding it. A comment on no issue and no document is a
// post of the session's direct conversation: it has no owner and no address, and links to the
// session's conversation.
func place(kind, id, session string, issueKey, issueTitle, docProject, docSlug, docName *string) (*model.OpenAskOwner, *string, string) {
	segment := kind
	// A decline is about an ask, as an answer is, so it lives at that ask's address.
	if kind == model.SessionAnswerKindAnswer || kind == model.SessionAnswerKindDeclined {
		segment = "ask"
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
