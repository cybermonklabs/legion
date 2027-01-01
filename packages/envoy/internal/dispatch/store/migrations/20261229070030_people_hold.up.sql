-- What Dispatch records about a person whom Google no longer confirms, about a sign-out, and about
-- the membership pass's attempts (PgPeopleStore):
--   held_since            set by an end of a sign-in that holds the person (EndSubject's EndHold)
--                         and by another Google account's sign-in while the address's earlier
--                         access lasts. The row is held while it is later than signed_in_at, so a
--                         later sign-in, of either build, releases it.
--   held_earlier_sub      the Google account whose access another account's sign-in holds the
--                         address for; null for every other hold.
--   hosted_domain         the `hd` claim of the last sign-in or confirmation; null for none.
--   signed_out_at         a sign-out that kept the refresh token for membership checks; the row is
--                         signed out while it is later than signed_in_at.
--   confirm_tried_at      the membership pass's last refresh attempt.
--   outliving_checked_at  the membership pass's last check of a signed-out row.
-- Six nullable timestamptz and text columns with no default and no constraint are a catalog change
-- that rewrites no row, under people's ACCESS EXCLUSIVE lock for that write alone. The release
-- before names its columns of people and reads none of these, and its sign-in writes signed_in_at,
-- which ends a hold or a sign-out recorded here. An image rollback leaves these additive columns in
-- place; no down migration is needed.
-- dispatch_reader reads the six columns, since none holds a credential. Where the read role's
-- cutover (20261224052013) runs after this migration, it ends this grant, and 20261229070031
-- grants the columns again.
alter table people
  add column held_since timestamptz,
  add column held_earlier_sub text,
  add column hosted_domain text,
  add column signed_out_at timestamptz,
  add column confirm_tried_at timestamptz,
  add column outliving_checked_at timestamptz;
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (confirm_tried_at, held_earlier_sub, held_since, hosted_domain, outliving_checked_at,
    signed_out_at) on public.people to dispatch_reader;
end
$$;
