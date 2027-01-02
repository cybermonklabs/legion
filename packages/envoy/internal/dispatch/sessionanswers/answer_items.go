package sessionanswers

import (
	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ownsAsk is the SQL predicate, on the ask that the alias a names, that holds when the session $1
// owns that ask: it wrote the ask (asks.author) or follows it, read through the primary
// key of its followers (ask_id, session_id). It is false, never null, where a is null: a comment outside an
// ask's thread.
const ownsAsk = `((a.author->>'kind' = 'session' and a.author->>'id' = $1) is true
	       or exists (select 1 from ` + askrows.FollowersUnchecked + ` f where f.ask_id = a.id and f.session_id = $1))`

const directCommandThread = `exists (
		select from comments h
		where h.id = c.reply_to and h.direct_session_id = $1 and h.broadcast_id is null
	)`

func issueOwnerJoin(post string, atCut bool) string {
	key := post + ".issue_key"
	if !atCut {
		return ownerOf("issues", "i", "key", key)
	}
	// The issue's project does not change. If no state event supplies an issue at the cut,
	// read only its project from the current row, not the issue's present title.
	return "\n\tleft join issues i on i.key = " + key + `
	left join lateral (
		select project_key from public.issues where i.key is null and key = ` + key + ` offset 0
	) current_issue on true`
}

// ownerOf joins to each post the row of table whose key column holds id, as one lookup for each post by the same offset as
// commentOf, and for its reason.
func ownerOf(table, alias, column, id string) string {
	return `
	left join lateral (select * from ` + table + ` where ` + table + `.` + column + ` = ` + id + ` offset 0) ` + alias + ` on true`
}

func postOwnerJoins(post, logins, viewer string, atCut bool) string {
	id := post + ".artifact_id"
	artifact := ownerOf("artifacts", "ar", "id", id)
	if atCut {
		artifact = "\n\tleft join artifacts ar on ar.id = " + id + `
	left join lateral (
		select project_key, session_id from public.artifacts where ar.id is null and id = ` + id + ` offset 0
	) current_artifact on true`
	}
	project, session := postOwner(atCut)
	return issueOwnerJoin(post, atCut) + artifact + outOfSightJoin(project, session, viewer) + loginJoin(logins, project, viewer)
}

// outOfSightJoin asks whether the viewer sees every row before the function of a hidden agent: that function's declared cost is so
// small that PostgreSQL would call it first in a plain condition.
func outOfSightJoin(project, session, viewer string) string {
	return `
	left join lateral (
		select true where ` + project + ` is null and case when ` + access.SeesEveryRowClause(viewer) + ` then false
			else ` + access.HiddenSessionOfRequestClause(session, viewer) + ` end offset 0
	) out_of_sight (hides) on true`
}

// loginJoin is a query of its own, as outOfSightJoin is: where access.LoginClause stands in the condition of the statement,
// the planner reads a whole index of artifacts.
func loginJoin(logins, project, viewer string) string {
	return `
	left join lateral (
		select true where not ` + access.LoginClause(logins, project, viewer) + ` offset 0
	) not_for_login (hides) on true`
}

func postOwner(atCut bool) (project, session string) {
	if atCut {
		return "coalesce(i.project_key, ar.project_key, current_issue.project_key, current_artifact.project_key)",
			"coalesce(ar.session_id, current_artifact.session_id)"
	}
	return "coalesce(i.project_key, ar.project_key)", "ar.session_id"
}

func answeredBy(user string) string {
	return `jsonb_build_object('kind', 'user', 'id', ` + user + `)`
}

// askedBy is the logins of the people behind the question of the ask aliased a, but for what the session of viewer wrote
// itself: an agent has its own question already, unless another person changed its words.
func askedBy(viewer string) string {
	return access.OthersLoginsSQL(askrows.AskersSQL("a", "null"), viewer+`::jsonb->>'session'`)
}

// readablePost passes a post of postOwnerJoins where viewer may read its project or its session's file, and where an agent's
// login gets what a limited member wrote (access.LoginClause).
func readablePost(viewer string, atCut bool) string {
	project, session := postOwner(atCut)
	return access.ConversationFilePostClause(project, session, viewer) + ` and out_of_sight.hides is null and not_for_login.hides is null`
}

// readableComment judges a direct post by its parties of now, also at a cut: who may see an agent is no question of the past. A
// case in place of the two conditions makes the planner read a whole index of issues. It judges a
// limited member's direct post as readablePost judges another post.
func readableComment(viewer string, atCut bool) string {
	return `((c.issue_key is null and c.artifact_id is null or ` + readablePost(viewer, atCut) + `)
	  and (c.issue_key is not null or c.artifact_id is not null or ` + access.EveryRowSeen(viewer) + ` or ` + access.CommentClause("c", "true", viewer) + `)
	  and not_for_login.hides is null)`
}

// commentOf joins to each item the comment c whose id is the text expression id. The offset makes that one lookup of
// comments_id_text for each item: as a plain join the planner reads the whole index where it prices the table as small or the
// items as many, and every session asks for its answers all the time. At a cut comments is the shadow of that moment, which
// has no index to look an id up in.
func commentOf(id string, atCut bool) string {
	if atCut {
		return `join comments c on c.id::text = ` + id
	}
	return `cross join lateral (select * from comments where comments.id::text = ` + id + ` offset 0) c`
}

func deliveredAsMessage(bound string) string {
	receipts := postReceipts("reached", "c.id::text")
	if bound != "" {
		receipts += ` and reached.id <= ` + bound
	}
	return `coalesce((
		select reached.type = 'message.delivery' or coalesce((reached.payload->>'delivered_as_message')::boolean, false)
		from ` + receipts + `
			  and coalesce(nullif(reached.payload->>'session_id', ''), $1) = $1
			  and (reached.payload->>'state' in ` + model.DeliveryTakenStatesSQL + `
			       or reached.actor->>'kind' = 'session' and reached.actor->>'id' = $1)
		order by reached.payload->'attempt' desc, reached.id limit 1
	), false)`
}

func postKind(reader readerFlags, bound string) string {
	if reader.targetedComments {
		return `'` + model.SessionAnswerKindComment + `'`
	}
	return `case when ` + deliveredAsMessage(bound) + ` then '` + model.SessionAnswerKindMessage + `' else '` + model.SessionAnswerKindComment + `' end`
}

// itemRows reads each item that itemSources lists at its current words, an ask's answer as its node
// holds it (askrows.Answer). At a cut the asks shadow names no node, so that read takes the answer
// that the ask's newest state event at the cut carries. A comment's kind and its targeted mark
// depend on the reader: one that does not declare targetedComments is given a message where the
// newest attempt that reached the session reached it by a message's frame, as the first receipt of
// that attempt at or below bound says (deliveredAsMessage). A later receipt of the attempt, such as
// the one beside its reply, says nothing of the frame. A comment that only a failed attempt names is
// listed where the session's accepted attempt of the command had failed with an outcome or stopped:
// as of the position's event id bound where bound is not empty (failedCommandAt), else as the
// attempt, or at a cut its shadow, holds it now, and either way with its outcome as the attempt
// holds it. A command that its own write's intent lists (comment_ids' pending_delivery) has the
// outcome it has once its newest attempt is taken.
func itemRows(viewer string, atCut bool, reader readerFlags, bound string) string {
	failedCommand := `accepted.state = 'failed' and (accepted.command_outcome is not null or accepted.stopped)`
	if bound != "" {
		failedCommand = failedCommandAt("c.id::text", "accepted.target", "accepted.attempt::text", "accepted.command_outcome_at", bound)
	}
	targeted := `post.kind = '` + model.SessionAnswerKindMessage + `'`
	if reader.targetedComments {
		targeted = `coalesce(x.mentioned, false) or coalesce(s.id is not null and accepted.session_id = $1 and ` + failedCommand + `, false)`
	}
	asked := askedBy(viewer)
	var withdrawalJoin string
	answer := "a.answer"
	eventsCut := ""
	if atCut {
		eventsCut = ` and e.created_at <= $3::timestamptz`
	} else if bound != "" {
		eventsCut = ` and e.id <= ` + bound
	}
	if bound != "" {
		answer = `case when not (x.event_answer ? 'withdrawn_at') and a.answer->>'at' = x.answer_at and a.answer->>'user' = x.answer_by
		               then a.answer else x.event_answer end`
	} else {
		withdrawalJoin = `
	left join lateral (
		select (array_agg(case when e.type = 'ask.opened' then ` + withdrawnAnswerWithTime("e") + ` end order by e.id desc))[1] as answer
		from events e
		where a.answer is null and e.type in ('ask.answered', 'ask.opened') and e.payload->>'id' = x.id
		  and (e.type = 'ask.answered' or e.payload ? 'withdrawn_answer')` + eventsCut + `
	) withdrawn on true`
		answer = `coalesce(a.answer, withdrawn.answer)`
	}
	return `
	select 'answer' as kind, a.id::text as id, (shown.answer->>'at')::timestamptz as at,
	       null::timestamptz as edited_at, null::timestamptz as deleted_at, null::jsonb as deleted_by,
	       null::jsonb as author, null::text as body, null::text as dispatch_words, shown.answer, a.row_answer,
	       (select count(distinct ae.answer->>'at') from answer_events ae
	         where ae.id = x.id and ae.actor->>'kind' = 'user' and ae.actor->>'id' = ae.answer->>'user'
	           and ae.event_id > coalesce((
	             select max(e.id) filter (where e.payload ? 'withdrawn_answer' and (
	               not (shown.answer ? 'withdrawn_at') or
	               (e.payload->'withdrawn_answer'->>'at', e.payload->'withdrawn_answer'->>'user')
	               is distinct from (shown.answer->>'at', shown.answer->>'user')))
	             from events e where e.type = 'ask.opened' and e.payload->>'id' = x.id` + eventsCut + `
	           ), 0)) > 1 as replaced,
	       a.id::text as ask_id, a.question as ask_question,
	       i.key as issue_key, i.title as issue_title, ar.project_key, ar.slug, ar.name,
	       false as mentioned, false as in_comment_thread, false as on_document,
	       false as replies_to_session,
	       ` + ownsAsk + ` as owns,
	       ''::text as command_outcome,
	       false as direct,
	       false as targeted
	from answer_ids x
	join lateral (
		select a.* from ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.Author, askrows.EditedAt, askrows.Question, askrows.State, askrows.Answer, askrows.RowAnswer) + ` a
		where a.id::text = x.id offset 0
	) a on true` + withdrawalJoin + `
	cross join lateral (select ` + answer + ` as answer) shown` +
		postOwnerJoins("a", access.WriterLoginsSQL(answeredBy("shown.answer->>'user'"), asked), viewer, atCut) + `
	where shown.answer is not null and (shown.answer->>'at')::timestamptz >= $2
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
	` + commentOf("coalesce(x.id, s.id)", atCut) + `
	left join ` + askrows.Judged(askrows.ID, askrows.Author, askrows.EditedAt, askrows.Question) + ` a on a.id = c.ask_id` +
		postOwnerJoins("c", access.WriterLoginsSQL("c.author", asked), viewer, atCut) + `
	-- offset 0 keeps the planner from repeating the receipt's read at each use of the kind.
	cross join lateral (select ` + postKind(reader, bound) + ` as kind offset 0) post
	cross join lateral (
		select case when c.direct_session_id = $1 and c.broadcast_id is null
			and not (c.author ? 'act')
		    then ` + model.CommandHeadSQL("c.body") + ` end as head
	) cmd
	left join lateral (
		-- The one accepted attempt wins, even if someone later tried a different mode. At a cut
		-- between the accept and the receipt the attempt's shadow names no session. It is $1: a
		-- command (cmd.head) is addressed to $1, and only an attempt's own session accepts it.
		select coalesce(d.session_id, $1) as session_id, d.target, d.attempt, d.state, d.reply_id, d.command_outcome, d.command_outcome_at,
		       d.state = 'failed' and d.error = '` + stoppedBeforeCommand + `' as stopped
		from comment_deliveries d
		where d.comment_id = c.id and d.accepted_at is not null and cmd.head is not null
		limit 1
	) accepted on true
	left join lateral (
		-- Without an accept, the last taken Send or Aside identifies a command but proves no outcome,
		-- and so does the newest attempt of a post that its own intent still lists. At a cut the
		-- shadow of an attempt with no receipt holds no mode, so its intent's stands in.
		-- Whoever asked for that attempt does not matter, since only the accept route decides a turn.
		-- Keep the attempt walk keyed by post. Pushing the recipient's window into this subquery
		-- lets the planner scan that same window again for every command.
		select coalesce(nullif(d.delivery, ''), x.pending_delivery) as delivery
		from (
			select attempt, delivery, session_id, state, created_at
			from comment_deliveries
			where comment_id = c.id and accepted.session_id is null and cmd.head is not null
			order by attempt desc offset 0
		) d
		cross join lateral (
			select coalesce(d.session_id = $1, false) and d.state in ` + model.DeliveryTakenStatesSQL + `
			   and d.created_at >= ` + deliveredSince + ` as took
		) t
		where t.took or x.pending_delivery is not null
		order by t.took desc, d.attempt desc limit 1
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
	  and (x.id is not null or (accepted.session_id = $1 and ` + failedCommand + `))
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
	join ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.Author, askrows.EditedAt, askrows.Question) + ` a on a.id::text = x.id` +
		postOwnerJoins("a", access.WriterLoginsSQL("x.resolution->'actor'", asked), viewer, atCut) + `
	where (x.resolution->>'at')::timestamptz >= $2
	  and ` + readablePost(viewer, atCut)
}
