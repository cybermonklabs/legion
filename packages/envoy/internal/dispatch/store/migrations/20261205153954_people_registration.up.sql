-- 20261205153954_people_registration.up.sql — an admin's registration of a person, and which rule
-- admitted each person's last sign-in.
--
--   - people.registered_at is when an admin registered the person (access.SetMemberKind, which
--     PUT /api/v1|v2/members/{email} and `envoy-dispatch member-kind` call), null where no
--     registration stands. A registration invites the person to sign in from outside the
--     Workspace (access.Invited) until the admin's removal clears it
--     (access.RemoveRegistration). No sign-in writes it.
--   - people.invited_sign_in is whether an invitation admitted the row's last sign-in: true for
--     one (store.PgPeopleStore.SignInSubjectIn, which access.Invitations.SignIn calls), false for
--     a sign-in the Workspace's hd or the Cognito group admitted. The hourly check of a sign-in
--     judges it by the rule it records.
--
-- A row no sign-in has stamped (signed_in_at null) is one an admin wrote before the person's first
-- sign-in, so it takes registered_at now(). A signed-in row takes none: nothing tells an admin's
-- write of it from a sign-in, and before this release only the Workspace's hd admitted a sign-in,
-- which needs no registration. Every row takes invited_sign_in false: before this release no
-- invitation admitted a sign-in.
--
-- Expand only. registered_at is nullable with no default and invited_sign_in takes a constant
-- default, so adding them changes only the catalog and rewrites no row, and the release before
-- this one, which names its own columns in every statement, reads and writes people as it did. The
-- update then writes the new column of each row no sign-in stamped: people holds one row per
-- person, far below the census's size limit (pgmigrate.CensusTableLimit), and it is read and
-- written here under the ACCESS EXCLUSIVE lock the alter takes. The identifier is the UTC moment
-- this migration was written.
alter table people
  add column registered_at timestamptz,
  add column invited_sign_in boolean not null default false;

update people set registered_at = now() where signed_in_at is null;
