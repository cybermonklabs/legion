-- 20270102040501_artifact_version_sections.up.sql: the search words of 20 old versions of a document, each word once.
--
-- Two neighbouring versions of a document share nearly all their words, and artifact_versions.search holds them whole for
-- each. A section holds the words of the versions section to section + 19. It is written once, when all of them have come
-- together, and never changed. The versions' places are cut into pieces in their order, and equal pieces of neighbouring
-- versions are stored once (versions.Fold).
--
-- Only documents of a project have sections. There each version has the keys of its document, as a section has. In a
-- session's own document each version has the keys of its writer's project, which one section could not hold.
--
--   word      the first word of the row, and the empty string in the section's first row. Words are in the byte order, and a
--             word stands in the last row whose word is not after it.
--   ends      the word of the next row, and null in the last one. So a read sees that a row is missing: it finds no row for a
--             word, or one that ends before it.
--   words     the words of the row, and for each the two fields below.
--   spans     the first version that holds the word << 7 | the last one, both counted from section.
--   starts    how many of the row's places stand before those of the word.
--   places    piece << 16 | weight << 14 | the place, counted from 1 at the piece's first place. A version adds where the
--             piece starts in it (artifact_version_forms.word_starts).
--
-- artifact_version_folds is how far the folding has come with a document: it is done with the versions up to folded_to, it
-- could not fold the sections that failed names, a worker has the document until claimed_until, and looked_at puts the
-- documents in turn. Only a worker reads or writes it, so it is closed to requests.
--
-- Locks: the two foreign keys take SHARE ROW EXCLUSIVE on artifacts. The file waits at most 500 ms for it, and the runner
-- tries again. They delete both with the document, also where a server of a release that knows neither table deletes it.
-- Recording the key fill takes ROW EXCLUSIVE on key_fills.
set local lock_timeout = '500ms';
lock table public.artifacts in share row exclusive mode;

create table public.artifact_version_sections (
  artifact_id uuid not null references public.artifacts (id) on delete cascade,
  -- It is the number of a document's version, which is an integer.
  -- squawk-ignore prefer-bigint-over-int
  section integer not null,
  word text collate "C" not null,
  ends text collate "C",
  words text[] collate "C" not null,
  -- squawk-ignore prefer-bigint-over-smallint
  spans smallint[] not null,
  -- squawk-ignore prefer-bigint-over-smallint
  starts smallint[] not null,
  -- squawk-ignore prefer-bigint-over-int
  places integer[] not null,
  primary key (artifact_id, section, word)
);

create table public.artifact_version_folds (
  artifact_id uuid primary key references public.artifacts (id) on delete cascade,
  -- squawk-ignore prefer-bigint-over-int
  folded_to integer not null default 0,
  -- squawk-ignore prefer-bigint-over-int
  failed integer[] not null default '{}',
  claimed_until timestamptz,
  looked_at timestamptz
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (artifact_id, section, word, ends, words, spans, starts, places) on public.artifact_version_sections to dispatch_reader;
    grant select (artifact_id, folded_to, failed, claimed_until, looked_at) on public.artifact_version_folds to dispatch_reader;
  end if;
end
$$;

alter table only "public"."artifact_version_folds" enable row level security;
create policy dispatch_row_security on "public"."artifact_version_folds" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."artifact_version_folds" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."artifact_version_folds" from dispatch_app;

-- The stored project or owner of a section comes from its document.
alter table "public"."artifact_version_sections" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key", "owner", "parties") on "public"."artifact_version_sections" to dispatch_reader;
  end if;
end
$$;
create or replace function public.artifact_version_sections_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.artifact_version_sections%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.artifact_id is distinct from old.artifact_id); copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  select true, true, (p.subject_project)::text, (p.owner)::text, (p.parties)::text[] into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from public.artifacts p where (p.id = t.artifact_id);
  if not found then source_0_present := false; source_fact_0_present := false; end if;
end if;
end if;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.artifact_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.artifact_version_sections_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.artifact_version_sections for each row execute function public.artifact_version_sections_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.artifact_version_sections for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.artifact_version_sections_row_security_stamp();
alter table only "public"."artifact_version_sections" enable row level security;
create policy dispatch_row_security on "public"."artifact_version_sections" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."artifact_version_sections" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."artifact_version_sections" to dispatch_open using (true) with check (true);

-- Every row is stamped from the first insert, so there is no earlier row for the key fill.
insert into public.key_fills (table_name, started_at, done_at) values ('artifact_version_sections', now(), now());
