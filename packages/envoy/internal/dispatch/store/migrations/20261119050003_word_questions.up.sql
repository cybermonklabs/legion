-- replaces: 20261119050003_word_questions.up.sql sha256:4c9c7305336cba112cfcf7c86672a97b5295ee20d2e05e843fe9298ddf0f33b3
-- replaces: 20261119050003_word_questions.up.sql sha256:aaa3b53831609093f79e4e73762630880fb31a3cbef3b933531369eadfdec9e5
-- replaces: 20261119050003_word_questions.up.sql sha256:0ff155a7d68eaa754be3d007c61563c0b32dcb277bd670921904492033cc03b1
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
