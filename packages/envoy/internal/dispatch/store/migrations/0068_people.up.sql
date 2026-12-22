-- 0068_people.up.sql
-- replaces: 0068_people.up.sql sha256:368294fc5b2ece5e231cc30cd63ed58620ea855e3c4341fd2e86f156f8775234
-- People sign in to Dispatch under the sign-in rule boot chooses (identity.SignInRule): as members
-- of a Cognito sign-in pool's group, or with Google as people of a Google Workspace domain. At this
-- migration's release they signed in with Google Workspace through the shared sign-in pool. Either
-- way they are named by lowercase email.
--
-- `people` is everyone who has signed in: the options the assignee picker offers and the names a
-- request may name as an issue's assignee (api.allowedLogin); the default assignee of a create that
-- names nobody is not checked against it (api.defaultAssignee). For a person who signed in under
-- either rule it also holds the refresh token that sign-in issued, which Dispatch renews their
-- membership with, and when it last confirmed that membership; a person recorded any other way,
-- such as by a header identity, holds neither.
--
-- `users` held each GitHub login's GitHub OAuth token pair, for the GitHub proxy that acted as the
-- signed-in person. The proxy reads GitHub as the App now, and no sign-in stores a GitHub token,
-- so the table and its rows are dropped.
-- replaces: 0068_people.up.sql sha256:ed7daa5c57457951af0e34b4e3c34a779a387000b132b340df8597b62b16aa2d
-- replaces: 0068_people.up.sql sha256:788de8cfae7fe6eba5e48177019e45bd96830a3927e18e68a792e95d0155fcf0
-- replaces: 0068_people.up.sql sha256:cee3a48b0898e454821cb9e59134656b121c770ed338c6c329e48ff79f93e244
--
-- The migration takes `ACCESS EXCLUSIVE` on `users` for the drop; `people` is new.
--
-- No migration retires the refresh tokens that `0068`'s release stored in plain text: every boot
-- does (`peoplestore.PgPeopleStore.RetirePlainRefreshTokens`), since a task of that release could
-- write one during the roll, or after a rollback, once every migration had run, and a token written
-- after a boot waits for the next one. So once the last task of the earlier release is gone, the
-- deployer restarts Dispatch once and checks three things: that boot logged `failed=0`; no `a
-- sign-in replaced a refresh token the pool did not revoke` line has appeared since the roll began
-- (each one names a person to sign out at the pool); and the following query answers `0`:
--
--     select count(*) from people
--     where refresh_token is not null and refresh_token not like 'v1:%';
--
-- A boot line with `failed=<n>` above zero logs the affected person's email, not the token, in an
-- ERROR line for each failed revocation; the next boot tries again, and signing that person out at
-- the pool ends it at once. A non-zero count with no such line can mean a task of the earlier
-- release wrote a token after the last boot; another restart tries to retire it.
--
-- The boot revokes only the plain-text tokens still in `people`. Under `0068`'s release a sign-in
-- that replaced a person's token, or a logout that cleared it, removed it without revoking it, and
-- it stays valid at the pool until it expires in any backup that holds it. So if any database
-- backup was taken between `0068`'s deploy and the post-roll restart, either delete those backups
-- or sign out at the pool everyone whose `people.signed_in_at` is after `0068`'s deploy.
create table people (
  email text primary key check (email <> '' and email = lower(email)),
  signed_in_at timestamptz not null default now(),
  refresh_token text,
  confirmed_at timestamptz,
  check ((refresh_token is null) = (confirmed_at is null))
);

drop table users;
