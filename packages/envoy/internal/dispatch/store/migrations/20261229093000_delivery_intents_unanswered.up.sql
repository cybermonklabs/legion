-- What keeps the wait for a missing answer out of an intent's 24 hours (model.DeliveryIntent.RetryAge).
--
-- unanswered_since is when the listener's present wait began, and null while there is none. retry_from is what the 24 hours
-- count from once a wait has ended, and null where they count from created_at. undecided is true while the answer is missing
-- for this post alone, so that the posts behind it go on.
--
-- The release before names none of the columns, and counts every row from created_at. An image rollback leaves them in place.
set local lock_timeout = '3s';

alter table public.delivery_intents
  add column unanswered_since timestamptz, add column retry_from timestamptz, add column undecided boolean;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (unanswered_since, retry_from, undecided) on public.delivery_intents to dispatch_reader;
  end if;
end
$$;
