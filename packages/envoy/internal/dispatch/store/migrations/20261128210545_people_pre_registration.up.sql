-- A person can be registered before their first sign-in. Sign-in inserts still default to now().
alter table people alter column signed_in_at drop not null;
