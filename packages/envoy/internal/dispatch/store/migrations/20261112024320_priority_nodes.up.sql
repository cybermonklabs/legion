-- replaces: 20261112024320_priority_nodes.up.sql sha256:fe6022681f006c560e751e8bfc1f801bcfde252428a23b3b79fb271d626cb56e
-- replaces: 20261112024320_priority_nodes.up.sql sha256:3fbd4274849d409e719a8704c02f090e34b97629c631222eec0dd3ca339f90e3
-- replaces: 20261112024320_priority_nodes.up.sql sha256:9789290cd3c80d6539731fb5800eae5ce36888c38f750d6d867d89812d59c1a2
create table priority_nodes (
  kind text not null,
  id text not null,
  supertag text not null,
  visibility text not null,
  state text not null,
  attributes jsonb not null default '{}',
  made_at timestamptz not null,
  made_by jsonb not null,
  source_event bigint not null,
  primary key (kind, id)
);

create table priority_tuples (
  seq bigserial primary key,
  from_kind text not null,
  from_id text not null,
  kind text not null,
  to_kind text not null,
  to_id text not null,
  at timestamptz not null,
  who jsonb not null,
  source_event bigint not null,
  asserted boolean not null default true
);

-- The read indexes, the store's own three. `priority_tuples_current` is the current relations out
-- of a node, whose column order is the one that read's `distinct on` walks. `priority_tuples_values`
-- is the current value of an attribute. `priority_tuples_inbound` is `priority_tuples_current` with
-- the ends swapped, and is what answers "every issue that advances this priority".
create index priority_tuples_current on priority_tuples (from_kind, from_id, kind, to_kind, to_id, seq desc)
  where to_kind <> 'value';
create index priority_tuples_values on priority_tuples (from_kind, from_id, kind, seq desc)
  where to_kind = 'value';
create index priority_tuples_inbound on priority_tuples (to_kind, to_id, kind, from_kind, from_id, seq desc)
  where to_kind <> 'value';
