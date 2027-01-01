-- 20270101135900_agreements_wait_for_key_fill.up.sql: a begun key fill ends the steps that write agreements first.
--
-- 20270101151500_agreements refuses beside a begun key fill, until the servers of the release before have ended five of its
-- steps. The files of the direct posts stand between the two, and they put a trigger on comments that those servers do not
-- know. Their fill then stops itself at artifact_versions, the first of the five, because its keys reach comments. So the
-- refusal comes here too, ahead of the direct posts, where those servers can still do what it asks for.
-- 20270101151500_agreements asks again, because a fill can begin between the two files, and it says why these five.
do $$ declare steps_open text; begin
  if exists (select from key_fills where started_at is not null and done_at is distinct from started_at) then
    select string_agg(step, ', ' order by step) into steps_open
    from unnest(array['artifact_versions', 'artifacts', 'asks', 'answer_agreements', 'decision_keeps']) step
    where not exists (select from key_fills where table_name = step and done_at is not null);
    if steps_open is not null then
      raise 'a key fill has begun, and these of its steps have not ended: %. They write into the tables that agreements takes the place of. Let the servers of the release before end them, and then run migrate again', steps_open;
    end if;
  end if;
end $$;
