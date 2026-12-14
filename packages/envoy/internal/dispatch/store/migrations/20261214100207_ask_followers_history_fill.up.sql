-- 20261214100207_ask_followers_history_fill.up.sql
--
-- Fills 20261214100007's ask_followers_history with the row of each event stored before
-- 20261214100107's trigger, by that trigger's selection rule and with its columns, which are the
-- ask_followers shadow's (dispatch://INFRA-7377, R4). `on conflict (event_id) do nothing` keeps each
-- row the trigger has written since its migration committed. The statement only reads events, so
-- it locks no table but the history (pgmigrate.TouchedTables), and it runs under the runner's
-- five-minute statement bound (pgmigrate.MigrationStatementTimeout).
insert into public.ask_followers_history (event_id, event_seq, created_at, kind, item_id, author_kind, author_id, ask_id, session_id)
select e.id, e.seq, e.created_at, e.type,
       case when e.type not in ('ask.follower_added', 'ask.follower_removed') then e.payload->>'id' end,
       case when e.type not in ('ask.follower_added', 'ask.follower_removed') then e.payload->'author'->>'kind' end,
       case when e.type not in ('ask.follower_added', 'ask.follower_removed') then e.payload->'author'->>'id' end,
       case when e.type in ('ask.follower_added', 'ask.follower_removed') then e.payload->>'ask_id' end,
       case when e.type in ('ask.follower_added', 'ask.follower_removed') then e.payload->>'session_id' end
from public.events e
where e.type in ('ask.opened', 'ask.follower_added', 'ask.follower_removed', 'comment.created', 'comment.answered')
  and (e.payload->>'id' is not null or e.payload->>'ask_id' is not null) is true
on conflict (event_id) do nothing;
