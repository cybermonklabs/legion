-- The merge bot's merge journal. The bot lands a tested group itself, with no merge queue, one unit
-- at a time: a pull request, or a GitHub stack's unit, whose layers one merge call lands. A row is
-- one unit, written before the bot posts merge-bot success on the unit's heads, so another process
-- can set merge-bot back to failure on a head that did not merge, and settle a merge whose answer
-- was lost without merging twice.
--
-- action is the last step the row records: merge (written, nothing posted yet), success_posted
-- (merge-bot success went out on every layer's head, right before the merge call), failure_posted
-- (merge-bot failure went out on every layer's head that did not merge), found_done (the bot found
-- the unit merged as its own merge would be, with no answer of its own call), or drained (a row of
-- no staging and no layer: drain read no standing success of the bot's). A confirmed merge
-- (confirmed_at) is success_posted or found_done.
-- main_before is the commit main stood at when the bot read it before its post, and posted_at when
-- the success went out. layers holds each layer bottom first, one for a pull request, each
-- {"number", "head", "commit"} and, once it merged, "landed_at": the tested head, the squash commit
-- its merge made ('' until it merged), and when it landed. The first layer's commit has main_before
-- as its parent, each later layer's the layer below's. refused_reason holds the words of the
-- unit's refusal, whose kinds mergebot.RefusalKinds lists; stack_request the merge-async request
-- of a stack's unit.
--
-- Rollout: a new table that no released build reads or writes; production keeps the bot off or in
-- print mode until the owner's cutover, and only land and drain write it.
-- replaces: 20261218172426_merge_bot_merges.up.sql sha256:b7708dc1b434173bb175738be345b6f4e226b50ae2045416b4eddb2c76d12925
create table merge_bot_merges (
    id bigint generated always as identity primary key,
    repo text not null,
    staging uuid,
    action text not null check (action in ('merge', 'success_posted', 'failure_posted', 'found_done', 'drained')),
    main_before text not null default '',
    intended_at timestamptz not null default clock_timestamp(),
    posted_at timestamptz,
    confirmed_at timestamptz,
    refused_reason text not null default '',
    stack_request text not null default '',
    layers jsonb not null default '[]',
    foreign key (repo, staging) references merge_bot_stagings (repo, id)
);

create index merge_bot_merges_staging on merge_bot_merges (repo, staging, id);
-- Drain reads the repository's latest row.
create index merge_bot_merges_latest on merge_bot_merges (repo, id);

-- A staging holds a unit once, so its lowest layer names it: at most one row of a unit is open, and
-- at most one is confirmed.
create unique index merge_bot_merges_open on merge_bot_merges (repo, staging, ((layers -> 0 ->> 'number')::integer))
    where action in ('merge', 'success_posted') and confirmed_at is null;
create unique index merge_bot_merges_confirmed on merge_bot_merges (repo, staging, ((layers -> 0 ->> 'number')::integer))
    where confirmed_at is not null;
