-- A person can be registered before their first sign-in. Sign-in inserts still default to now().
-- No reader on main reads signed_in_at; this change's readers filter on signed_in_at is not null.
-- squawk-ignore ban-drop-not-null
alter table people alter column signed_in_at drop not null;
