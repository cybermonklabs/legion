-- 20270101050852_people_registration.up.sql: two columns of people for invited Google sign-in
-- (INFRA-7943).
--
-- registered_at is when an admin registered the person (PUT /api/v2/members/{email}, through
-- access.SetMemberKind), null where no registration stands; PATCH /api/v2/people/{email} with a null
-- member_kind (access.RemoveRegistration) clears it. A standing registration invites its email
-- (access.InvitedSQL).
-- The migration registers no row: no release before this one recorded a registration.
--
-- invited_sign_in is whether the person's last Google sign-in was admitted by an invitation rather
-- than by the Workspace's hd, so the hourly check confirms that invitation with the refreshed
-- sign-in. A row no Google sign-in wrote holds false.
--
-- people holds a row for each person who signed in, a few hundred. A nullable column, and a column
-- with a constant default, are catalog changes that rewrite no row.
alter table people
  add column registered_at timestamptz,
  add column invited_sign_in boolean not null default false;

-- The read role reads only what a migration grants it by name.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (registered_at, invited_sign_in) on public.people to dispatch_reader;
  end if;
end
$$;
