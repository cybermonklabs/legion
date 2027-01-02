package store

import "slices"

const replyPreviewsStep = "messages_reply_previews"

var answeredMessage = rowOf("messages", "t.type like 'message.%' and t.payload ->> 'reply_body' <> '' and "+uuidNamed("id", "t.payload ->> 'in_reply_to'"))

func isAnsweredMessage(edge RowSecurityParent) bool { return edge.On == answeredMessage.On }

func judgeReplyPreviews(classes RowSecurityList) {
	events := classes["events"]
	events.Targets = slices.Concat(events.Targets, copiedRowsOf(from{answeredMessage, secondProjectOf(answeredMessage)}))
	classes["events"] = events
}

func (l RowSecurityList) judgesReplyPreviews() bool {
	return slices.ContainsFunc(l["events"].Targets, isAnsweredMessage)
}

func (l RowSecurityList) replyPreviews() keyFill {
	const guards = `select guard.parties from (values (p.project_key is null and p.owner is not null, p.parties),
		(p.target_owner_required, p.target_parties)) guard(required, parties) where guard.required`
	const kept = guards + ` union all select t.copied_parties where t.copied_owner_required`
	return keyFill{table: "events", over: "messages", progress: replyPreviewsStep, twice: true, statement: `
	with owed as materialized (
		select t.ctid as row_place, t.id,
			array(select distinct project from unnest(t.copied_project_keys || answered.projects) project order by project)
				|| case when answered.finished then '{}'::text[] else array[null::text] end as projects,
			exists (` + kept + `) as owner_required, ` + ownerIntersection(kept) + ` as parties
		from public.messages reply
		join public.messages p on p.id = reply.in_reply_to
		join public.events t on t.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
			and t.payload ->> 'id' = reply.id::text and ` + answeredMessage.On + `
		cross join lateral (
			select array(select held from unnest(p.project_key || p.target_project_keys) held where held <> '` + NobodyTarget + `') as projects,
				not (` + l.unfilledKeys("messages", "p") + `) and not ('` + NobodyTarget + `' = any(p.target_project_keys)) as finished
		) answered
		where reply.ctid >= $1::tid and reply.ctid < $2::tid and ` + plannedAsFewRows("reply") + `
			and (t.copied_project_keys is not null and array_position(t.copied_project_keys, null) is null
				or t.target_project_keys is null and '` + NobodyTarget + `' = any(p.target_project_keys))
			and (answered.finished is not true or not answered.projects <@ (t.copied_project_keys || t.subject_project)
				or exists (select from (` + guards + `) required where not (t.copied_owner_required and t.copied_parties <@ required.parties)
					and not coalesce(t.subject_project is null and t.parties <@ required.parties, false)))
	), changed as (
		update public.events event set copied_project_keys = owed.projects, copied_owner_required = owed.owner_required, copied_parties = owed.parties
		from owed
		where event.ctid = owed.row_place and event.id = owed.id
		returning 1
	)
	select (select count(*) from owed), (select count(*) from changed), 0
`}
}
