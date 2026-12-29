-- Store the claiming token's mark owner without an ACCESS EXCLUSIVE lock on issues.
-- The holder and timestamp let a reader identify claims rewritten by an older build.
create table public.issue_claim_mark_owners (
  key text primary key references public.issues (key) on delete cascade,
  claimed_by jsonb not null,
  claimed_at timestamptz not null,
  mark_owner text
);

comment on column public.issue_claim_mark_owners.mark_owner is
  'The owner named by the claiming token, empty text for authority with no owner, or NULL when the credential proves no session or provides no readable authority.';

do $$
begin
  if exists (select from pg_roles where rolname = 'dispatch_reader') then
    grant select (key, claimed_by, claimed_at, mark_owner) on public.issue_claim_mark_owners to dispatch_reader;
  end if;
end $$;
