-- 20261205153954 adds people.registered_at, nullable with no default, and people.invited_sign_in,
-- not null with the constant default false, which rewrite and refuse no row, then writes
-- registered_at on each row no sign-in stamped. The rows it writes take a value of its own new
-- column, which no reader had, so it changes no value any reader had before it and the census
-- counts nothing. It cannot name registered_at, which does not exist when the census is taken.
select 0;
