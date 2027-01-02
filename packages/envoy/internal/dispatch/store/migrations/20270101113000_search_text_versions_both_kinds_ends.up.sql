-- 20270101113000_search_text_versions_both_kinds_ends.up.sql
--
-- 20270101105524 ends the versions of a message and of the comment with its id as one item's at each insert. This one ends
-- them where rows of both kinds are stored already, so that a search at a past time finds none of them after a later one
-- replaced it. Only a release that writes comments for former messages makes such rows. Without one, this reads the ids of
-- the comments' versions and writes nothing.
--
-- It is a migration of its own because 20270101105524 keeps every insert out until its commit, and this one may take
-- longer. It locks the rows that it writes and no table. An insert at the same time, of the release before too, ends its id
-- by the new functions. An end computed from fewer versions is only ever too late, and search_text_versions_end_kept keeps
-- the earlier of two ends, so it makes no difference which of the two writes last.
--
-- It waits for a row for a quarter of deadlock_timeout, as the inserts do, so its own wait ends before PostgreSQL looks
-- for a deadlock in it. The runner then tries the whole file again.
do $$
declare
  item text;
begin
  perform set_config('lock_timeout',
    (greatest(1, floor(extract(epoch from current_setting('deadlock_timeout')::interval) * 250))::bigint)::text, true);
  for item in
    select distinct c.id from public.search_text_versions c
     where c.kind = 'comment'
       and exists (select from public.search_text_versions m where m.kind = 'message' and m.id = c.id)
  loop
    update public.search_text_versions v set ended_at = e.right_end
      from (select s.kind, s.event_seq, s.started_at,
                   coalesce(min(s.started_at) over (order by s.event_seq desc groups between unbounded preceding and 1 preceding),
                            'infinity') as right_end
              from public.search_text_versions s
             where s.id = item and s.kind in ('comment', 'message')) e
     where v.id = item and v.kind = e.kind and v.event_seq = e.event_seq and v.started_at = e.started_at
       and v.ended_at > e.right_end;
  end loop;
end
$$;
