-- The native removal step's protocol of each registered server process and its configured value of
-- the step, and the refusal of a registration below that protocol once the step's turn-on record
-- (native_removal_latch, migration 20261221091602) exists.
--
-- native_removal_protocol 1 is a build that reads the turn-on record before every follow removal
-- (processes.NativeRemovalProtocol, which its registration writes). 0, the default, is a row of a
-- build before it: the release before this one names its columns in every insert on
-- server_processes, so it writes none of this one and its rows read 0, and a constant default
-- rewrites no row. Such a build removes a follow from the listener alone, so once the record
-- exists it may not register: server_processes_native_removal_floor refuses its insert, a fresh
-- registration and the return of its lapsed row alike, since an `insert ... on conflict ... do
-- update` fires BEFORE INSERT whether or not the row exists. A refused first registration ends the
-- process before it serves. A heartbeat of a live row is an update, which fires no insert trigger,
-- so the record's write reads such a row while it lives (api's Latch.TurnOn). With no record the
-- trigger refuses nothing, so no down migration ships.
--
-- The column is on server_processes, not in a registration table of its own as the repository
-- prefers for a process's facts (20261217112819), because the trigger's WHEN clause must read the
-- protocol from the inserted row itself.
--
-- native_removal_setting is the process's DISPATCH_NATIVE_REMOVAL_STEP, on or off, which a build
-- from this one on writes in every registration and heartbeat (processes.Instance.NativeRemovalStep).
-- It stands beside heartbeat_at, which the turn-off command and the turn-on record's trigger read
-- with it, so each heartbeat writes both in one statement. It is nullable with no default, so the
-- ALTER rewrites no row: a null is the row of a build from before the value report, which the
-- turn-off command (api.TurnOffNativeRemoval) and the turn-on record's trigger count as not off.
--
-- The trigger and the record's write serialize on the step's gate, a transaction advisory lock of
-- its own: two keys, 0x4E524D47 "NRMG" and 0 (store.NativeRemovalGateNamespace and
-- store.NativeRemovalGateKey), spelled here as 1314016583 and 0. The trigger takes the gate
-- exclusively, with lock_timeout at 5 seconds, restored as the function returns: a registration
-- holds the registry's lock (processes.registryLock), which every heartbeat takes within its 2
-- second bound, so a longer wait would stop every heartbeat of the fleet toward the 15 second live
-- window. Then, in a statement of its own, it reads the record: under READ COMMITTED that statement
-- sees a record that a write committed while the registration waited for the gate. Where the record
-- exists it refuses the insert with check_violation, and otherwise admits it. The write takes the
-- registry's lock and then the gate, the order of a registration, reads the live rows below the
-- protocol in a statement of its own, and inserts the record only where it finds none.
--
-- Every name is written with its schema, and every function it calls with pg_catalog: the function
-- runs under the caller's search_path, and a login that can create objects in schema public must not
-- be able to put a name of its own ahead of these.
--
-- Locks, in their order: the ALTER takes server_processes ACCESS EXCLUSIVE for its catalog write and
-- holds it until the migration commits, so every read of the registry, every registration, heartbeat
-- and deregistration waits for that commit, within the runner's lock_timeout; the CREATE TRIGGER then
-- needs SHARE ROW EXCLUSIVE on the same table, which the ALTER's lock already covers, so it asks for
-- no stronger lock on a table it holds. It locks no other table.
alter table public.server_processes
  -- A protocol number counts the step's protocols, a handful at most, and is of owner_lock_protocol's
  -- and legion_state_intake's type, the columns it stands beside.
  -- squawk-ignore prefer-bigint-over-int
  add column native_removal_protocol integer not null default 0,
  add column native_removal_setting text check (native_removal_setting in ('on', 'off'));

create function public.native_removal_registration() returns trigger language plpgsql
set lock_timeout = '5s' as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(1314016583, 0);
  if exists (select from public.native_removal_latch) then
    raise exception using
      errcode = 'check_violation',
      message = pg_catalog.format('%s refuses a registration at native removal protocol %s: the native removal step''s turn-on record (native_removal_latch) exists, and only a build at the step''s protocol registers beside it',
        tg_table_name, new.native_removal_protocol);
  end if;
  return new;
end $$;

create trigger server_processes_native_removal_floor before insert on public.server_processes
  for each row when (new.native_removal_protocol < 1) execute function public.native_removal_registration();
