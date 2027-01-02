set local lock_timeout = '3s';

alter table legion_event_cursors
    add column discovered_at timestamptz,
    add column replay_position jsonb,
    add column replay_floor jsonb;
grant select (discovered_at, replay_position, replay_floor) on legion_event_cursors to dispatch_reader;
