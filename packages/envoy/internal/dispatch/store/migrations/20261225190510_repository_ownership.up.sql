-- Repository ownership retains repo_projects' existing schema and adds ownership inference metadata and a committed-batch rekey queue.
alter table repo_projects add column inferred_owner boolean not null default false;

create table repository_owner_clears (
  repo text primary key
);

create table repository_rekeys (
  repo text primary key,
  token uuid not null default gen_random_uuid()
);

create function repository_project_repositories(p_project text) returns table (repo text)
language sql stable security definer set search_path = pg_catalog, public as $$
  with repositories as (
    select p.default_repo as repo from public.projects p where p.key = p_project
    union select i.repo from public.issues i where i.project_key = p_project
    union select h.repo from public.pull_request_heads h join public.issues i on i.key = h.issue_key
      where i.project_key = p_project and h.read_via is null
    union select d.repo from public.delivery_pull_requests d join public.issues i on i.key = d.issue_key
      where i.project_key = p_project
    union select link.part[1] || '/' || link.part[2]
      from public.issue_external_links l join public.issues i on i.key = l.issue_key
      cross join lateral (select regexp_match(l.url,
        '^[hH][tT][tT][pP][sS]://[gG][iI][tT][hH][uU][bB]\.[cC][oO][mM]/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$') as part) link
      where i.project_key = p_project and link.part is not null and link.part[2] not in ('.', '..')
    union select s.repo from public.spec_sources s where s.project_key = p_project
    union select s.repo from public.architecture_sources s where s.project_key = p_project
  ) select distinct lower(repo) from repositories where repo is not null and repo <> ''
$$;
revoke all on function repository_project_repositories(text) from public;

create function repository_infer_owner(p_repo text, p_private text default null, p_clear_suppression boolean default false) returns void
language plpgsql security definer set search_path = pg_catalog, public as $$
declare
  v_owner text;
  v_private integer;
  v_total integer;
  v_existing text;
  v_inferred boolean;
begin
  if p_repo is null or p_repo = '' then return; end if;
  p_repo := lower(p_repo);
  perform pg_advisory_xact_lock(hashtextextended('repository-owner:' || p_repo, 0));
  if not p_clear_suppression and exists (select from public.repository_owner_clears where repo = p_repo) then
    return;
  end if;
  select r.project, r.inferred_owner into v_existing, v_inferred from public.repo_projects r where r.repo = p_repo for update;
  if found and (not v_inferred or exists (select from public.projects p where p.key = v_existing and p.visibility = 'private')) then
    return;
  end if;
  select count(*), count(*) filter (where visibility = 'private' or key = p_private),
    case when count(*) = 1 then min(key) else min(key) filter (where visibility = 'private' or key = p_private) end
    into v_total, v_private, v_owner from public.projects where lower(default_repo) = p_repo;
  if v_total <> 1 and v_private <> 1 then v_owner := null; end if;
  if v_owner is null then
    delete from public.repo_projects where repo = p_repo and inferred_owner;
  else
    delete from public.repository_owner_clears where repo = p_repo;
    insert into public.repo_projects (repo, project, created_by, inferred_owner)
      values (p_repo, v_owner, '{"kind":"system","id":"repository-default"}', true)
      on conflict (repo) do update set project = excluded.project, is_default = false
        where repo_projects.inferred_owner and repo_projects.project is distinct from excluded.project;
  end if;
end $$;
revoke all on function repository_infer_owner(text, text, boolean) from public;

create function repository_owner_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
declare v_private boolean;
begin
  if tg_op <> 'INSERT' then
    perform pg_advisory_xact_lock_shared(hashtextextended('repository-privacy:' || old.project, 0));
    select visibility = 'private' into v_private from public.projects where key = old.project;
    if v_private and (tg_op = 'DELETE' or new.project is distinct from old.project or lower(new.repo) is distinct from lower(old.repo)) then
      raise exception 'a private project keeps its repository owner' using errcode = '23514', constraint = 'repository_owner_private';
    end if;
  end if;
  if tg_op = 'DELETE' then return old; end if;
  perform pg_advisory_xact_lock_shared(hashtextextended('repository-privacy:' || new.project, 0));
  new.repo := lower(new.repo);
  return new;
end $$;
revoke all on function repository_owner_guard() from public;
create trigger repository_owner_guard before insert or update or delete on repo_projects for each row execute function repository_owner_guard();

create function repository_owner_owes_keys() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  if tg_op <> 'INSERT' and (tg_op = 'DELETE' or old.repo is distinct from new.repo or old.project is distinct from new.project) then
    insert into public.repository_rekeys (repo) values (lower(old.repo)) on conflict (repo) do update set token = gen_random_uuid();
  end if;
  if tg_op <> 'DELETE' and (tg_op = 'INSERT' or old.repo is distinct from new.repo or old.project is distinct from new.project) then
    insert into public.repository_rekeys (repo) values (lower(new.repo)) on conflict (repo) do update set token = gen_random_uuid();
  end if;
  perform pg_notify('dispatch_repository_rekeys', '');
  return null;
end $$;
revoke all on function repository_owner_owes_keys() from public;
create trigger repository_owner_owes_keys after insert or update or delete on repo_projects for each row execute function repository_owner_owes_keys();

create function repository_defaults_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  if tg_op <> 'INSERT' and old.default_repo is distinct from new.default_repo then
    perform public.repository_infer_owner(old.default_repo, null, true);
  end if;
  perform public.repository_infer_owner(new.default_repo, null, true);
  return null;
end $$;
revoke all on function repository_defaults_changed() from public;
create trigger repository_defaults_inserted after insert on projects
for each row when (new.default_repo is not null)
execute function repository_defaults_changed();
create trigger repository_defaults_updated after update of default_repo, visibility on projects
for each row when (old.default_repo is distinct from new.default_repo or old.visibility is distinct from new.visibility)
execute function repository_defaults_changed();

create function repository_privacy_ready() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  perform pg_advisory_xact_lock(hashtextextended('repository-privacy:' || new.key, 0));
  if exists (
    select from public.repository_rekeys pending
    join public.repo_projects owner on owner.repo = pending.repo
    where owner.project = new.key
  ) then
    raise exception 'repository key propagation is incomplete' using errcode = '23514', constraint = 'repository_privacy_ready';
  end if;
  return null;
end $$;
revoke all on function repository_privacy_ready() from public;
create constraint trigger repository_privacy_ready after update of visibility on projects
deferrable initially deferred for each row
when (new.visibility = 'private' and old.visibility <> 'private')
execute function repository_privacy_ready();
