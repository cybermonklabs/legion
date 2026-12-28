-- 20261229100002_drop_pull_request_texts.up.sql
--
-- Drops pull_request_texts, which held a pull request's title, body and commit messages. The
-- release before this one neither reads nor writes it, and nothing holds a copy of its words, so a
-- row in it stops the drop. Its foreign key names pull_request_heads, whose readers wait until the
-- commit; no drop of the table or of the key can do without that lock. It takes both locks at once and
-- waits for neither: where a table is held, the runner starts it again. attribution_reading() goes too:
-- it reads the definition of the table's trigger function, which was its only caller.
set local lock_timeout = '500ms';

lock table public.pull_request_heads, public.pull_request_texts in access exclusive mode nowait;

do $$
begin
    if exists (select from public.pull_request_texts) then
        raise exception 'pull_request_texts holds rows, and no other table holds their words, so it was not dropped'
            using errcode = 'object_not_in_prerequisite_state',
                hint = 'Decide what becomes of these rows, then start this release again.';
    end if;
end
$$;

drop table public.pull_request_texts;
drop function public.pull_request_texts_keys();
drop function public.attribution_reading();
