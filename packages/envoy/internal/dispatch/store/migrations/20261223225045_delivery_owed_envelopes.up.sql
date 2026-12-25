-- Retain a merge or deploy envelope whose timeline facts intake could not store.
-- The payload is text, not jsonb: jsonb refuses the \u0000 escape that a pull request's text can
-- carry. kind and action are the payload's own, so the replay's choice of rows reads no payload.
-- received_at is when the listener received the envelope, which orders a misdated event the same
-- way on every replay.
create table delivery_owed_envelopes (
  delivery_guid text primary key check (delivery_guid <> ''),
  subject text not null,
  payload text not null,
  kind text not null,
  action text not null,
  owed_since timestamptz not null default now(),
  next_attempt_at timestamptz not null default now(),
  attempts bigint not null default 0,
  received_at timestamptz not null default now(),
  last_error text
);

-- The newly created table is empty and cannot yet be read by a server.
-- squawk-ignore require-concurrent-index-creation
create index delivery_owed_envelopes_oldest on delivery_owed_envelopes (owed_since, delivery_guid);
-- squawk-ignore require-concurrent-index-creation
create index delivery_owed_envelopes_due on delivery_owed_envelopes (next_attempt_at, owed_since, delivery_guid);
