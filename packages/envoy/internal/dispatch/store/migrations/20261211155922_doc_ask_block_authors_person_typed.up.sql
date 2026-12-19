-- person_typed records that a person typed an ask block's write in a session, so a
-- settlement on another process preserves the mark in its ask events.
-- The previous release's three-column inserts default to false. During a roll,
-- processes of that release still settle documents without the person-typed bit.
alter table doc_ask_block_authors add column person_typed boolean not null default false;
