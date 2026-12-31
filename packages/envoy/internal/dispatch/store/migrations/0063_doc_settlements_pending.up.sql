-- replaces: 0063_doc_settlements_pending.up.sql sha256:bb7012ba2a465a2d6c58cb168d39788c5fe9dbdf30612696c78158060f9216fa
-- replaces: 0063_doc_settlements_pending.up.sql sha256:bfc14ef1fc79d41c01e5ebd3f075627558426bfdcb22c747340339228aebb235
-- replaces: 0063_doc_settlements_pending.up.sql sha256:dd60e9f713664536382add380e6bcb42c200f312fea31d1f2dbb0698f2f21e62
create table doc_settlements_pending (
  artifact_id uuid primary key references artifacts(id) on delete cascade,
  marked_at timestamptz not null default now()
);

create index doc_settlements_pending_marked_at on doc_settlements_pending (marked_at);
