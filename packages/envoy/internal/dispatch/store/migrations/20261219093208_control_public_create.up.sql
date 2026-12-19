-- 20261219093208_control_public_create.up.sql — a control, never merged. With 1a's revoke
-- (20261219093207) removed, CREATE on schema public goes to PUBLIC, as Postgres 16 and earlier gave
-- it by default, so store.TestTheRequestRolesCreateNothingInPublic must name both dispatch_app and
-- dispatch_row_limited.
grant create on schema public to public;
