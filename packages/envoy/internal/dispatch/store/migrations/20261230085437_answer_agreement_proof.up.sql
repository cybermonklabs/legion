-- The proof records the exact maker the credential proved. Rows written before this migration
-- have no proof. An older writer can change the maker during a rollout, so clear a proof that
-- no longer names that maker. Adding the nullable column needs no table rewrite.
alter table public.answer_agreements add column proved_maker text[];

create function public.answer_agreement_keep_proved_maker() returns trigger
  language plpgsql as $$
begin
  if new.proved_maker is distinct from array[new.token_id, new.session] then
    new.proved_maker := null;
  end if;
  return new;
end
$$;

create trigger answer_agreement_keep_proved_maker
  before update of token_id, session, proved_maker on public.answer_agreements
  for each row execute function public.answer_agreement_keep_proved_maker();

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (proved_maker) on public.answer_agreements to dispatch_reader;
  end if;
end
$$;
