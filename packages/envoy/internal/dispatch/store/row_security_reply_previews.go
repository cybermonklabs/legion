package store

import (
	"maps"
	"slices"
)

const replyPreviewsStep = "messages_reply_previews"

const replyPreviewKeysHead = `-- 20261230225900_reply_preview_event_keys.up.sql: the event of a reply takes the keys of the message that it answers.
-- Such an event holds the first words of that message in reply_body. The reply's own row holds none of them where it
-- quotes nothing, so it does not have the keys of that message, and until now its event had the reply's keys alone.
--
-- This replaces the function's body and locks no table. The events from before keep their keys here, because events is the
-- largest table: the step messages_reply_previews of the key fill walks the messages in place of the events and adds what
-- is missing. Somebody has to watch a step that a release adds, so a fill that has begun stands paused after this file,
-- one that has ended too. A fill that has not begun takes the step with the others.
set local lock_timeout = '3s';
update public.key_fill_control set paused = true
where not paused and exists (select from public.key_fills where started_at is not null);
`

const replyPreviewKeysDownHead = `-- Puts back events_row_security_stamp as 20261230165500 made it: the event of a reply written after this has the reply's
-- keys alone. An event keeps the keys that it has, and a pause of the key fill stays.
-- The step goes, because a row of key_fills without its done_at keeps the fill from being done.
set local lock_timeout = '3s';
delete from public.key_fills where table_name = '` + replyPreviewsStep + `';
`

var answeredMessage = rowOf("messages", "t.type like 'message.%' and t.payload ->> 'reply_body' <> '' and "+uuidNamed("id", "t.payload ->> 'in_reply_to'"))

func beforeReplyPreviews(source RowSecurityList) RowSecurityList {
	classes := maps.Clone(source)
	events := classes["events"]
	events.Targets = slices.DeleteFunc(slices.Clone(events.Targets), func(edge RowSecurityParent) bool { return edge.On == answeredMessage.On })
	classes["events"] = events
	return classes
}

// RowSecurityReplyPreviewsSQL replaces the stamp of events by one that gives the event of a reply the keys of the message
// whose first words it holds.
func RowSecurityReplyPreviewsSQL() (string, error) {
	return eventsStampSQL(replyPreviewKeysHead, RowSecurityClasses)
}

// RowSecurityReplyPreviewsDownSQL puts back the stamp of events that stood before.
func RowSecurityReplyPreviewsDownSQL() (string, error) {
	return eventsStampSQL(replyPreviewKeysDownHead, beforeReplyPreviews(RowSecurityClasses))
}

func (l RowSecurityList) replyPreviews() keyFill {
	const guards = `select guard.parties from (values (p.project_key is null and p.owner is not null, p.parties),
		(p.target_owner_required, p.target_parties)) guard(required, parties) where guard.required`
	const kept = guards + ` union all select t.copied_parties where t.copied_owner_required`
	return keyFill{table: "events", over: "messages", progress: replyPreviewsStep, statement: `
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
			and t.copied_project_keys is not null and array_position(t.copied_project_keys, null) is null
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
