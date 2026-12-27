-- An operator's read-only audit over a window the operator chooses, run as the server's role,
-- whose sessions start at the role's default statement_timeout. No measurement of its statements
-- exists, so its transaction runs with no bound, as it did before that default. The set local
-- holds for the one transaction both forms run (the subcommand's, and psql's
-- --single-transaction), and writes nothing to the output: the subcommand writes nothing for it,
-- and psql -q prints no SET tag.
set local statement_timeout = 0;

with window_comments as (
    select c.id, c.author, c.anchor, c.reply_to, c.ask_id, c.created_at,
           coalesce(c.issue_key, ar.issue_key) as owner_issue,
           ar.project_key as artifact_project,
           ar.slug as artifact_slug
    from comments c
    left join artifacts ar on ar.id = c.artifact_id
    where c.author ->> 'kind' = 'user'
      and c.created_at >= :'from'::timestamptz
      and c.created_at < :'to'::timestamptz
),
created_events as (
    select distinct on (e.payload ->> 'id')
           e.payload ->> 'id' as comment_id, e.id, e.seq, e.issue_key, e.artifact_id, e.project_key,
           e.created_at, e.published_at, e.published_destinations
    from events e
    where e.type = 'comment.created'
      and e.payload ->> 'id' in (select id::text from window_comments)
    order by e.payload ->> 'id', e.id
),
base as (
    select wc.*,
           ce.id as event_id,
           ce.published_at,
           coalesce(ce.published_destinations, '{}'::text[]) as destinations,
           coalesce(ce.published_at, ce.created_at, wc.created_at) as as_of,
           -- A reply that reopens its resolved root appends comment.reopened just before its own
           -- comment.created, in the same transaction: the same owner, the same created_at (now(),
           -- the transaction's start) and the sequence number before it.
           coalesce(wc.reply_to is not null and exists (
               select 1
               from events r
               where r.type = 'comment.reopened'
                 and r.seq = ce.seq - 1
                 and r.created_at = ce.created_at
                 and r.payload ->> 'id' = wc.reply_to::text
                 and (r.issue_key = ce.issue_key or r.artifact_id = ce.artifact_id or r.project_key = ce.project_key)
           ), false) as reopened
    from window_comments wc
    left join created_events ce on ce.comment_id = wc.id::text
),
-- The issue's route and claim as at as_of: each from the latest issue event at or before it whose
-- payload carries the key (issue.created and issue.updated carry both, issue.claimed and
-- issue.released only the claim), and from the issues row only when no such event exists.
state as (
    select b.*,
           i.key is not null as has_issue,
           case when route_event.seq is not null then route_event.route else i.route end as route_value,
           case when claim_event.seq is not null then claim_event.claim -> 'actor' else i.claimed_by end as claim_actor,
           coalesce(route_event.seq::text, 'issues-row') as route_from,
           coalesce(claim_event.seq::text, 'issues-row') as claim_from
    from base b
    left join issues i on i.key = b.owner_issue
    left join lateral (
        select e.seq, e.payload ->> 'route' as route
        from events e
        where e.issue_key = i.key
          and e.type like 'issue.%'
          and e.payload -> 'route' is not null
          and e.created_at <= b.as_of
        order by e.seq desc
        limit 1
    ) route_event on true
    left join lateral (
        select e.seq, e.payload -> 'claim' as claim
        from events e
        where e.issue_key = i.key
          and e.type like 'issue.%'
          and e.payload -> 'claim' is not null
          and e.created_at <= b.as_of
        order by e.seq desc
        limit 1
    ) claim_event on true
),
-- Every change to who follows an ask, read from the records that make one: the asker follows
-- from the ask's creation, a session follows from each reply it posts on the ask (both through
-- asks.PlanFollowAuthor, which appends no event), and ask.follower_added / ask.follower_removed
-- add and remove one.
follower_events as materialized (
    select f.payload ->> 'ask_id' as ask_id, f.payload ->> 'session_id' as session_id,
           f.created_at as at, f.id as event_id, f.type = 'ask.follower_added' as joined
    from events f
    where f.type in ('ask.follower_added', 'ask.follower_removed')
),
follower_changes as (
    select b.id as comment_id, x.session_id, x.at, x.event_id, x.joined
    from base b
    cross join lateral (
        select a.author ->> 'id' as session_id, a.created_at as at, 0::bigint as event_id, true as joined
        from asks a
        where a.id = b.ask_id and a.author ->> 'kind' = 'session'
        union all
        select r.author ->> 'id', r.created_at, 0::bigint, true
        from comments r
        where r.ask_id = b.ask_id and r.author ->> 'kind' = 'session'
        union all
        select f.session_id, f.at, f.event_id, f.joined
        from follower_events f
        where f.ask_id = b.ask_id::text
    ) x
    where b.ask_id is not null
      and x.at <= b.as_of
      and coalesce(x.session_id, '') <> ''
),
followers as (
    select distinct on (comment_id, session_id) comment_id, session_id, joined
    from follower_changes
    order by comment_id, session_id, at desc, event_id desc
),
owed as (
    select s.id as comment_id, s.route_value as target, 'route' as reason
    from state s
    where s.route_value ~ '^role:[a-z0-9-]+$' or s.route_value ~ '^session:[A-Za-z0-9_-]+$'
    union all
    select s.id, 'session:' || (s.claim_actor ->> 'id'), 'claimant'
    from state s
    where coalesce(s.route_value, '') = ''
      and s.claim_actor ->> 'kind' = 'session'
      and coalesce(s.claim_actor ->> 'id', '') <> ''
    union all
    select b.id, 'session:' || (a.author ->> 'id'), 'asker'
    from base b
    join asks a on a.id = b.ask_id
    where a.author ->> 'kind' = 'session' and coalesce(a.author ->> 'id', '') <> ''
    union all
    select f.comment_id, 'session:' || f.session_id, 'follower'
    from followers f
    where f.joined
    union all
    select b.id, m.target, 'mention'
    from base b
    join comment_mentions m on m.comment_id = b.id
    where m.target ~ '^(session|role):.+$'
),
destinations as (
    select b.id as comment_id, d.subject, regexp_replace(d.subject, '^notifications\.role\.', '') as name
    from base b
    cross join lateral unnest(b.destinations) as d(subject)
),
-- The target each destination of the comment's event names, read as Dispatch reads a name it
-- recorded (internal/dispatch/subjectnames). A session's agent subject in the old form, or under a
-- project key, _ or *, names the session, its last token; Dispatch's form of a session's copy names
-- the session its grammar gives. A role topic names the key of the claim
-- the listener reads it by: one token is the role; two tokens whose first is _ or a project key
-- are the bare role when the first is _ or the role is a Legion role whose token is a project's
-- (legion-<token>-...), and <project>.<role> otherwise; any other shape is the name after the
-- prefix. A name holding a wildcard, and an agent subject of any other shape, names nothing.
readings as (
    select d.comment_id,
           case
               when d.subject ~ '^notifications\.agent\.(([A-Z][A-Z0-9]{1,9}|_|\*)\.)?[^.]+$'
                    and split_part(d.subject, '.', -1) not in ('*', '>')
                   then 'session:' || split_part(d.subject, '.', -1)
               when d.subject ~ '^notifications\.role\.' and d.name <> '' and d.name !~ '[*>]'
                   then 'role:' || case
                       when d.name ~ '^(_|[A-Z][A-Z0-9]{1,9})\.[^.]+$'
                            and (split_part(d.name, '.', 1) = '_'
                                 or (split_part(d.name, '.', 2) ~ '^legion-[a-z0-9]+-.'
                                     and upper(split_part(split_part(d.name, '.', 2), '-', 2)) ~ '^[A-Z][A-Z0-9]{1,9}$'))
                           then split_part(d.name, '.', 2)
                       else d.name
                   end
               else 'session:' || (case when octet_length(substring(d.subject from '^notifications\.dispatch\.agent\.(?:_|[A-Z][A-Z0-9]{1,9})\.([-/_=A-Za-z0-9]+)$')) <= 1905 then substring(d.subject from '^notifications\.dispatch\.agent\.(?:_|[A-Z][A-Z0-9]{1,9})\.([-/_=A-Za-z0-9]+)$') end)
           end as target
    from destinations d
),
addressed as (
    select distinct comment_id, target from readings where target is not null
),
targets as (
    select o.comment_id, o.target, string_agg(distinct o.reason, ';' order by o.reason) as owed_reasons
    from owed o
    group by o.comment_id, o.target
    union all
    select a.comment_id, a.target, 'addressed-only'
    from addressed a
    where not exists (
        select 1 from owed o where o.comment_id = a.comment_id and o.target = a.target
    )
)
select s.id::text as comment_id,
       coalesce(s.event_id::text, '') as event_id,
       coalesce(s.owner_issue, coalesce(s.artifact_project, '') || '/' || s.artifact_slug, '') as owner,
       to_char(s.created_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') as created_at,
       coalesce(to_char(s.published_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'), '') as published_at,
       coalesce(s.author ->> 'id', '') as author,
       case
           when s.ask_id is not null then 'ask_thread'
           when s.reply_to is not null then 'reply'
           when s.anchor is not null then 'anchored'
           else 'conversation'
       end as shape,
       case when s.reopened then 'true' else 'false' end as reopened,
       coalesce(t.target, '') as target,
       coalesce(t.owed_reasons, '') as owed_reasons,
       case
           when exists (select 1 from addressed a where a.comment_id = s.id and a.target = t.target) then 'true'
           else 'false'
       end as addressed,
       coalesce(m.resolved_session_id, attempts.named_session_id, '') as mention_session_id,
       coalesce(attempts.envelope_ids, '') as mention_envelope_ids,
       coalesce(attempts.btw_reply_id, '') as mention_btw_reply_id,
       coalesce(attempts.modes, '') as mention_modes,
       coalesce(attempts.state, '') as mention_state,
       coalesce(attempts.error, '') as mention_error,
       coalesce(s.route_value, '') as route_used,
       case
           when s.claim_actor ->> 'kind' is not null
               then (s.claim_actor ->> 'kind') || ':' || coalesce(s.claim_actor ->> 'id', '')
           else ''
       end as claim_used,
       case
           when not s.has_issue then ''
           when s.route_from = s.claim_from then s.route_from
           else s.route_from || ';claim=' || s.claim_from
       end as route_source,
       -- Last, so a reader of the earlier columns by place reads them where they were.
       coalesce(attempts.session_id, '') as mention_attempt_session_id
from state s
left join targets t on t.comment_id = s.id
-- The mention whose target is this pair's target, and every delivery attempt of it. Envelope ids
-- and modes are both listed by attempt, one element per attempt, so the nth envelope id (empty
-- for an attempt the listener minted none for) belongs to the nth mode. The state, error and
-- session are the newest attempt's: an attempt Dispatch published for a role's first holder names
-- no session, whatever the mention resolved to. named_session_id is the newest attempt that names
-- a session: a role mention's resolved_session_id is null, since the write resolves no holder and
-- the relay names the holder on the attempt it sends (dispatch://INFRA-7343).
left join comment_mentions m on m.comment_id = s.id and m.target = t.target
left join lateral (
    select string_agg(coalesce(cd.envelope_id, ''), ',' order by cd.attempt) as envelope_ids,
           string_agg(cd.delivery, ',' order by cd.attempt) as modes,
           (array_agg(cd.reply_id::text order by cd.attempt desc)
               filter (where cd.delivery = 'btw' and cd.reply_id is not null))[1] as btw_reply_id,
           (array_agg(cd.state order by cd.attempt desc))[1] as state,
           (array_agg(coalesce(cd.error, cd.resolve_error) order by cd.attempt desc))[1] as error,
           (array_agg(cd.session_id order by cd.attempt desc))[1] as session_id,
           (array_agg(cd.session_id order by cd.attempt desc)
               filter (where cd.session_id is not null and cd.session_id <> ''))[1] as named_session_id
    from comment_deliveries cd
    where cd.comment_id = s.id and cd.target = m.target
) attempts on true
order by s.created_at, s.id, coalesce(t.target, '') collate "C";
