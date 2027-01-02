with fill as (
  select
    exists (select from public.key_fills where table_name = 'messages' and started_at is not null) as began,
    (select count(*) from public.key_fills
     where table_name in ('comments', 'comment_deliveries_error_author', 'comment_deliveries') and done_at is not null) = 3 as ended,
    exists (select from public.key_fill_control where paused or watched_until < now()) as waits
)
select refusal.state, refusal.ends_first
from fill, lateral (values
  (1, 'the copy of the messages into comments has not ended', 'the release directly before this one',
   not coalesce((select done from public.moved_posts_copy), false) or exists (select from public.comment_block_texts_owed)),
  (2, 'the pass over what the messages say of their writers has not ended', 'the release directly before this one',
   not exists (select from public.release_pass_receipts where pass = 'moved-post-writers-copy' and completed_at >
     coalesce((select applied_at from public.schema_migrations where version = 20261230200110), '-infinity'))),
  (3, 'the key fill stands between the messages and their comments',
   case when fill.waits then 'the key fill, which waits until somebody starts it' else 'the key fill' end,
   fill.began and not fill.ended)
) refusal (place, state, ends_first, holds)
where refusal.holds and exists (select from public.messages)
order by refusal.place;
