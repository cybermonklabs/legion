-- 20261206171403_rule_project_arrivals.up.sql — an earlier build's arrival, and this build's last
-- graceful stop, turn R1's copied projects off (INFRA-7591, migration (0d) of plan section 10;
-- plan P13, section 6 "Arrivals").
--
-- R1's copies act only while no build without this change serves. The fill turns them on once the
-- registry holds no live row of an earlier build (store.EarlierRuleProjectWriter), but an earlier
-- build can boot after that read, and a revert runs one alone. So, as migration
-- 20261115200014_owner_lock_legacy_gate does for the owner lock:
--
--   - dashboard_builds_rule_project_arrival and server_processes_rule_project_arrival, BEFORE
--     INSERT row triggers for a row at rule_project_writer 0, the column's default, which only a
--     build before this change writes (this build's dashboard.Publish and processes.admit name
--     processes.RuleProjectWriter, 1). An earlier build publishes its dashboard before its first
--     write, and registers before it serves; each is an `insert … on conflict … do update`, which
--     fires BEFORE INSERT whether or not the row exists, and so is every return of a lapsed
--     registration (its heartbeat's admit). Each takes the gate, a transaction advisory lock of
--     this change's own two keys (store.RuleProjectGateNamespace, "RPRJ", and
--     store.RuleProjectGateKey, 0), exclusively, so it waits for every transaction of this build
--     that holds the gate shared (each trigger of this change, graphstore's repair and the ordered
--     refs statements try it, dispatch_rule_project_writing), and its own transaction holds it
--     until it commits. Then it stamps the mark (seen_at, generation + 1, writing false,
--     arrived_commit, the row's commit) and turns reading off. The publish's wait is bounded by the
--     earlier build's publish deadline (60 seconds, after which its boot ends); the
--     registration's, which holds the registry's lock that every heartbeat takes, at 5 seconds
--     (lock_timeout, restored as the function returns), after which the insert fails with 55P03
--     and the earlier build's boot ends, or its lapsed row's heartbeat tries again at its next
--     beat, as the owner lock's registration trigger does.
--   - server_processes_rule_project_last_stop, an AFTER DELETE row trigger for a row at
--     rule_project_writer 1: a graceful stop deregisters each process
--     (processes.Registration.Deregister), and a sweep of stale rows deletes what an ungraceful
--     stop left. It takes a key of its own (store.RuleProjectGateNamespace,
--     store.RuleProjectDeregisterKey, 1), which orders two deregistrations, then counts the rows at
--     1 that heartbeated within processes.LiveWindow (15 seconds, the window in which the registry
--     reads a process as live, spelled again here), and only where none is left takes the gate
--     exclusively, raises generation, clears writing and turns reading off. So the route of a
--     revert, the app stopped and then the earlier build started, starts the earlier build with the
--     copies off; a roll between two builds of this change registers its new process at 1 before
--     an old one stops, and changes nothing. Under READ COMMITTED the count, a statement after the
--     key's wait, sees every delete that committed before it, so of two processes that deregister
--     at once the second turns the copies off.
--
-- Every path that writes the switch takes the gate before the mark's row, and the mark's row before
-- the reading row: the arrivals, the last deregistration and the fill's start and end, so no two
-- take them in opposite orders. The functions run as their owner (security definer, search_path
-- pinned), since the mark and the reading row are the owner's alone (class OW); every name they use
-- is written with its schema.
--
-- The release before names its columns in every insert on both tables and never deletes a row at
-- 1, so its writes run these triggers only as the arrivals they are. Rolled back to that release,
-- the triggers stay: its publishes and registrations take the gate and turn the copies off, which
-- is the state its own writes need, and no transaction of that release holds the gate.
--
-- Locks: each CREATE TRIGGER takes its table SHARE ROW EXCLUSIVE until commit; no row is read,
-- rewritten or refused. A server_processes delete holds that table before its last_live trigger
-- writes dashboard_builds (20261130115613), opposite to the trigger creation order below. As in
-- 20261109022248, 500 ms is shorter than the default deadlock_timeout: the migration loses that
-- race with retryable 55P03 before either side can meet 40P01. The runner's first locks keep their
-- separate 2 s bound, and rule_project_registration keeps its own 5 s runtime bound below.
set local lock_timeout = '500ms';

create function public.rule_project_arrival() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public
as $$
begin
	perform pg_catalog.pg_advisory_xact_lock(1380995658, 0);
	update public.rule_project_earlier_mark
		set seen_at = greatest(seen_at, pg_catalog.now()), generation = generation + 1, writing = false, arrived_commit = new.commit
		where singleton;
	update public.rule_project_reading set reading = false where singleton;
	return new;
end $$;

create function public.rule_project_registration() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public
set lock_timeout = '5s'
as $$
begin
	perform pg_catalog.pg_advisory_xact_lock(1380995658, 0);
	update public.rule_project_earlier_mark
		set seen_at = greatest(seen_at, pg_catalog.now()), generation = generation + 1, writing = false, arrived_commit = new.commit
		where singleton;
	update public.rule_project_reading set reading = false where singleton;
	return new;
end $$;

create function public.rule_project_last_deregistration() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public
as $$
begin
	perform pg_catalog.pg_advisory_xact_lock(1380995658, 1);
	if exists (
		select from public.server_processes live
		where live.rule_project_writer = 1 and live.heartbeat_at > pg_catalog.now() - interval '15 seconds'
	) then
		return null;
	end if;
	perform pg_catalog.pg_advisory_xact_lock(1380995658, 0);
	update public.rule_project_earlier_mark set generation = generation + 1, writing = false where singleton;
	update public.rule_project_reading set reading = false where singleton;
	return null;
end $$;

create trigger dashboard_builds_rule_project_arrival before insert on public.dashboard_builds
	for each row when (new.rule_project_writer = 0) execute function public.rule_project_arrival();

create trigger server_processes_rule_project_arrival before insert on public.server_processes
	for each row when (new.rule_project_writer = 0) execute function public.rule_project_registration();

create trigger server_processes_rule_project_last_stop after delete on public.server_processes
	for each row when (old.rule_project_writer = 1) execute function public.rule_project_last_deregistration();
