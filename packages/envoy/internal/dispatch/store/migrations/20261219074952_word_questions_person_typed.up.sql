-- person_typed records that a word question's person came from the client's person-typed mark
-- (a session's write a person typed), not from a person's own credential, so the counts can report
-- those texts apart. The previous release's inserts name no such column and get false. During a
-- roll, processes of that release still record a typed session's text without the mark.
alter table word_questions add column person_typed boolean not null default false;
