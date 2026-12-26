create temporary table settlement_reads (
  operation text not null,
  comments bigint not null,
  messages bigint not null,
  budget bigint not null default 100
);

prepare rows_read as
  select sum(pg_stat_get_xact_tuples_returned(counted.relation)) filter (where counted.source = 'public.comments'::regclass) as comments,
         sum(pg_stat_get_xact_tuples_returned(counted.relation)) filter (where counted.source = 'public.messages'::regclass) as messages
    from (select c.oid, c.oid from pg_class c
          union all
          select i.indrelid, i.indexrelid from pg_index i) as counted (source, relation)
   where counted.source in ('public.comments'::regclass, 'public.messages'::regclass);

select issue_key, author, anchor from public.comments where id = :'anchored_comment' \gset

begin;
execute rows_read \gset before_
insert into public.comments (issue_key, author, body)
  values (:'issue_key', :'author', 'A comment the settlement check rolls back.');
set constraints all immediate;
execute rows_read \gset after_
rollback;
insert into settlement_reads values ('comment', :after_comments - :before_comments, :after_messages - :before_messages);

begin;
execute rows_read \gset before_
insert into public.comments (issue_key, author, body, anchor)
  values (:'issue_key', :'author', 'An anchored comment the settlement check rolls back.', :'anchor');
set constraints all immediate;
execute rows_read \gset after_
rollback;
insert into settlement_reads values ('anchored', :after_comments - :before_comments, :after_messages - :before_messages);

begin;
execute rows_read \gset before_
insert into public.comments (issue_key, author, body, reply_to)
  values (:'issue_key', :'author', 'A reply the settlement check rolls back.', :'plain_comment');
set constraints all immediate;
execute rows_read \gset after_
rollback;
insert into settlement_reads values ('reply', :after_comments - :before_comments, :after_messages - :before_messages);

select operation, comments, messages, budget from settlement_reads;

do $$
declare
  exceeded text;
begin
  if not current_setting('track_counts')::boolean then
    raise exception 'track_counts is off, so PostgreSQL counts no row a settlement reads';
  end if;
  select string_agg(format('%s read %s of comments and %s of messages', operation, comments, messages), '; ')
    into exceeded from settlement_reads where greatest(comments, messages) > budget;
  if exceeded is not null then
    raise exception 'a settlement read more rows of one table than its budget: %', exceeded;
  end if;
end $$;
