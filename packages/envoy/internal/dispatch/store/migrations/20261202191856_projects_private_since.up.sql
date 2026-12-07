-- 20261202191856_projects_private_since.up.sql — the time from which a project's messages are
-- stored in the private form.
--
-- private_since is the time of the first put of a closing or private project's key in the
-- bucket envoy_private_projects, which every later put of the key writes unchanged
-- (access.readProjects). access.StartClosing sets it from statement_timestamp() before that first
-- put, while closing_since, which must follow the put, is still null, and only on a project that
-- is neither closing nor private, so a start of one that is keeps the time it has.
--
-- The trigger projects_private_since keeps the column for every writer of visibility or
-- closing_since: access.SetVisibility, the release before this one, which writes visibility and
-- not this column, and an SQL statement alone. A row inserted or updated into the closing or
-- private state (closing_since set or visibility 'private', access.ClosedToDeveloperBoxesSQL)
-- with no private_since takes statement_timestamp(), a row that stays in that state keeps the one
-- it has, and a row updated out of that state loses it. It fires only for a write of visibility
-- or closing_since, so StartClosing's own write of private_since keeps the value it sets. It
-- names no table and runs as its invoker.
--
-- The column is nullable with no default, so adding it changes only the catalog. The update then
-- writes it on each project that is closing or private, from closing_since where the project is
-- closing and from the update's statement_timestamp() otherwise: a value of a new column, which no
-- reader had. The identifier is the UTC moment this migration was written.
-- The smallest whole second at which one attempt at this lock was granted in at least 90% of the
-- times of each sample of the production database's locks (96.4% and 93.9%); the lock test's
-- heldTableWaits gives the samples and their waits.
set local lock_timeout = '16s';

alter table projects add column private_since timestamptz;

update projects set private_since = coalesce(closing_since, statement_timestamp())
where closing_since is not null or visibility = 'private';

create function public.projects_private_since() returns trigger language plpgsql as $$
begin
	if new.closing_since is not null or new.visibility = 'private' then
		new.private_since := coalesce(new.private_since, statement_timestamp());
	elsif tg_op = 'UPDATE' and (old.closing_since is not null or old.visibility = 'private') then
		new.private_since := null;
	end if;
	return new;
end
$$;

create trigger projects_private_since
	before insert or update of visibility, closing_since on public.projects
	for each row execute function public.projects_private_since();
