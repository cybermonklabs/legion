-- replaces: 20261119050003_word_questions.up.sql sha256:4c9c7305336cba112cfcf7c86672a97b5295ee20d2e05e843fe9298ddf0f33b3
-- 20261119050003_word_questions.up.sql — the records of the words people ask agents about.
--
-- word_questions holds records of words people asked about, and
-- word_records_cursor holds a single-row event cursor. At this head, Dispatch writes only
-- Define-use rows (`source = 'define'`, `state = 'done'`, recorded by store.RecordDefineUse);
-- nothing at this head classifies event rows or advances word_records_cursor. Rewrite and Define
-- read a person's recorded words through store.ReaderWords.
--
-- A row holds no text: event_id names the event a row of source 'event' came from (null for
-- Define-use rows), and answers names the agent text it answers ("ask:<id>", "comment:<id>",
-- "message:<id>", "version:<document id>:<number>"), null where none is recorded. text_key makes
-- each record unique: "define:<definition id>" for a Define use (and "event:<id>" or
-- "broadcast:<id>" for event-sourced rows).
--
-- person is the login of the person who asked about the words, null where none is known. project
-- is the project of the text's issue or document, null for a text on neither. day is the UTC day
-- of written_at.
--
-- state tracks whether a row is pending, done or failed (with attempts, next_attempt_at and
-- last_error for retryable event classification). A done row holds its verdict, model (for a
-- Define use, the model the provider says served its define call, else the configured deployment
-- that call names; null where neither is known), and words (the words the person asked about).
-- about_words is true when verdict is one of the three about words ('asks_word_meaning',
-- 'cannot_understand', 'jargon_complaint'), which store.ReaderWords reads.
--
-- word_records_cursor is a singleton table (singleton = true, event_id starting null) reserved
-- for tracking the highest events.id read by an event-classification pass. Nothing at this head
-- moves it.
--
-- Two new tables no earlier release names: nothing existing is read or rewritten, no foreign key
-- reaches another table (an event a test database truncates must not be held by a record), and
-- the release before this one neither reads nor writes them, so this rolls
-- (internal/dispatch/store/README.md, "A migration must leave the release before it able to read
-- and write the schema"). Its identifier is a UTC timestamp;
-- replaces: 20261119050003_word_questions.up.sql sha256:aaa3b53831609093f79e4e73762630880fb31a3cbef3b933531369eadfdec9e5
-- replaces: 20261119050003_word_questions.up.sql sha256:0ff155a7d68eaa754be3d007c61563c0b32dcb277bd670921904492033cc03b1
-- `migrationid` requires such a timestamp, not an order: migrations main took since sort after it,
-- and the runner applies every version
-- schema_migrations does not record, so a database that ran those first applies this one at its
-- next boot with DISPATCH_MIGRATE_STEP off, or its next `envoy-dispatch migrate` with it on
-- (internal/dispatch/store/migrate_out_of_order_test.go).
create table word_questions (
  id bigint generated always as identity primary key,
  source text not null check (source in ('event', 'define')),
  text_key text not null unique,
  event_id bigint,
  person text,
  project text,
  written_at timestamptz not null,
  day date not null,
  kind text,
  answers text,
  verdict text check (verdict in (
    'asks_word_meaning', 'cannot_understand', 'jargon_complaint', 'asks_agent_question', 'none'
  )),
  about_words boolean generated always as (
    coalesce(verdict in ('asks_word_meaning', 'cannot_understand', 'jargon_complaint'), false)
  ) stored,
  words text[] not null default '{}',
  model text,
  state text not null default 'pending' check (state in ('pending', 'done', 'failed')),
  attempts int not null default 0,
  next_attempt_at timestamptz not null default now(),
  last_error text,
  created_at timestamptz not null default now(),
  constraint word_questions_event check ((source = 'event') = (event_id is not null)),
  constraint word_questions_verdict check ((state = 'done') = (verdict is not null))
);

-- word_questions_due indexes pending/failed rows by next_attempt_at; word_questions_day indexes
-- rows by UTC day; word_questions_person serves one person's done rows, newest first.
create index word_questions_due on word_questions (next_attempt_at, id) where state <> 'done';
create index word_questions_day on word_questions (day);
create index word_questions_person on word_questions (person, written_at desc) where state = 'done';

create table word_records_cursor (
  singleton boolean primary key default true check (singleton),
  event_id bigint
);
insert into word_records_cursor default values;
