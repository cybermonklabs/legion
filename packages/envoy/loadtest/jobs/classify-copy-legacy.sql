do $$ begin
  if to_regclass('loadtest.replay_ids') is not null and to_regclass('public.loadtest_replay_ids') is null then
    alter table loadtest.replay_ids rename to loadtest_replay_ids;
    alter table loadtest.loadtest_replay_ids set schema public;
  end if;
  if to_regclass('loadtest.replay_anchors') is not null and to_regclass('public.loadtest_replay_anchors') is null then
    alter table loadtest.replay_anchors rename to loadtest_replay_anchors;
    alter table loadtest.loadtest_replay_anchors set schema public;
  end if;
  if to_regnamespace('loadtest') is not null
    and not exists (select from pg_catalog.pg_class where relnamespace = to_regnamespace('loadtest')) then
    drop schema loadtest;
  end if;
end $$
