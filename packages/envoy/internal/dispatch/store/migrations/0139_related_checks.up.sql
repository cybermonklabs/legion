-- 0139_related_checks.up.sql
-- replaces: 0139_related_checks.up.sql sha256:553125f4eb1774e4cccc4be19b60f40dca57bb6f6894b41959b3d3a79854e2d8
-- replaces: 0139_related_checks.up.sql sha256:a0215f377943bcf6511de50b09b4bf0759f8fd3d0947c3c961540ca1fa455ba1
-- The related-item check that runs on every issue create, ask and new ask block
-- searches by meaning first and by the project's rarest words, and says what it did. These tables
-- record each check, so how often it completed, how long it took and why it was not made can be
-- counted, and hold the word statistics it picks its keywords from.
--
-- One row per check of an issue, an ask or a ask block added by a document edit, written by
-- the check itself (api's related check) under its own short context once it has answered, so a
-- check that ran out of time is recorded too. The no-write related route checks without recording.
--
-- `related_checks` records the project's check source and actor, outcome (`found`, `none` or
-- `not_made`), search type (`meaning_and_keywords` or `keywords_only`, null when not made), the
-- reason it did not run or used keywords alone, the chosen lexemes, keyword, meaning and total
-- milliseconds, and the number of results. `timeout` means the check ran out of its own allowance.
-- `cancelled` means its enclosing request ended first: for example, the client left a write without
-- an `Idempotency-Key`, or the keyed run reached its ten-minute bound.
--
-- `search_term_stats` counts a project's searchable items containing each lexeme, and
-- `search_term_totals` records the number of searchable items and when they were counted. The
-- release that added these tables rebuilt a project's statistics at boot and every ten minutes.
-- `20261101182508_search_term_queue` through `20261101182522_search_term_queue_triggers` let later
-- passes apply queued changes, rebuilding in full when no usable snapshot exists. The check reads
-- the statistics; when no totals row exists it can start a refresh (`api.ensureSearchTermStats`).
--
-- Each row references its project with `on delete cascade`; a check also cascades from its issue,
-- document or ask. The tables are new, so the migration refuses and rewrites no row and its census
-- answers `0`. Its foreign keys take the referenced tables' locks for milliseconds, as `0070`'s
-- did.
--
-- Migration `0139_related_checks` adds three tables for the related-item check, which this release
-- makes search by meaning first and by the project's rarest words.
-- `related_checks` holds one row per check of an issue, an ask or an ask block a document edit
-- adds, written by the check itself once it has answered (a check that ran out of time, or whose
-- request ended first, included;
-- the no-write related route records nothing):
-- its project and source, the actor, the outcome (`found`, `none` or `not_made`), how it searched
-- (`meaning_and_keywords` or `keywords_only`, none when not made), the reason it was not made
-- (`timeout` for the check's own allowance running out, apart from `cancelled` for the request
-- that ran it ending first:
-- its client leaving for a write sent without an `Idempotency-Key`, the keyed run's own 10-minute
-- bound for a keyed one) or searched by keywords alone, the lexemes it searched for, its keyword,
-- meaning and total milliseconds and how many items it listed.
-- `search_term_stats` (how many of a project's searchable items hold each lexeme) and
-- `search_term_totals` (how many searchable items the project has, and when they were counted) are
-- the statistics the check picks its keywords from;
-- the term-statistics refresh, added with it, rebuilt a project's rows whole at boot and every 10
-- minutes, where `20261101182508`-`20261101182522` have it apply what changed, and the check only
-- reads them.
-- Every row names its project with `on
-- delete cascade`, and a check's row also cascades from its issue, document or ask.
-- The tables are new, so the migration rewrites and refuses no row and its census answers `0`;
-- its foreign keys take the referenced tables' locks for milliseconds, as `0070`'s did.

create table related_checks (
  id uuid primary key default gen_random_uuid(),
  created_at timestamptz not null default now(),
  project_key text not null references projects(key) on delete cascade,
  source_kind text not null check (source_kind in ('issue', 'ask', 'decision_block')),
  -- Where the source lives: its issue, or for an ask or a decision block on an unlinked project
  -- document, that document.
  source_issue_key text references issues(key) on delete cascade,
  source_artifact_id uuid references artifacts(id) on delete cascade,
  check (num_nonnulls(source_issue_key, source_artifact_id) = 1),
  source_ask_id uuid references asks(id) on delete cascade,
  check ((source_kind = 'ask') = (source_ask_id is not null)),
  -- The decision block's id within its document.
  source_block_id text,
  check ((source_kind = 'decision_block') = (source_block_id is not null)),
  actor_kind text not null,
  actor_id text not null,
  -- found: it listed at least one related item; none: it searched and found nothing; not_made: it
  -- did not search to the end, and reason says why.
  outcome text not null check (outcome in ('found', 'none', 'not_made')),
  -- How the check searched: by meaning and by keywords, or by keywords alone. A check not made
  -- did neither to the end, so it has no search.
  search text check (search in ('meaning_and_keywords', 'keywords_only')),
  check ((outcome = 'not_made') = (search is null)),
  -- Why a check was not made (blank_text, timeout, cancelled, search_failed, too_many_blocks,
  -- already_exists, project_unresolved), or why a check that was made searched by keywords alone
  -- (no_embedder, meaning_timeout, embed_failed, meaning_failed, keywords_only_requested). Null
  -- for a check that searched by meaning and keywords. timeout is the check's own allowance
  -- running out; cancelled is the context of the request that ran it ending first: for a write
  -- sent without a key its client leaving, for a keyed write, which no client's leaving ends, the
  -- keyed run's own 10-minute bound.
  reason text check (reason in (
    'blank_text', 'timeout', 'cancelled', 'search_failed', 'too_many_blocks', 'already_exists',
    'project_unresolved', 'no_embedder', 'meaning_timeout', 'embed_failed', 'meaning_failed',
    'keywords_only_requested'
  )),
  -- The lexemes the keyword search used, in the order it chose them.
  terms text[] not null default '{}',
  -- Milliseconds: the keyword search's own time with its term selection, the meaning search's
  -- (embedding and query) when it ran, and the whole check's.
  keyword_ms integer,
  meaning_ms integer,
  total_ms integer not null,
  related_count integer not null default 0
);

-- The records route reads one project's checks over a span of time.
create index related_checks_project_created on related_checks (project_key, created_at);

-- How many of a project's searchable items hold each lexeme (the check's df), and how many
-- searchable items the project has (its N), as of refreshed_at. The term-statistics refresh
-- (api's related terms, under the search-term-stats lease, at boot and every 10 minutes) rebuilds a
-- project's rows whole; the check only reads them. A lexeme written since the last refresh has no
-- row, and the check probes it live.
create table search_term_stats (
  project_key text not null references projects(key) on delete cascade,
  lexeme text not null,
  ndoc integer not null,
  primary key (project_key, lexeme)
);

create table search_term_totals (
  project_key text primary key references projects(key) on delete cascade,
  items integer not null,
  refreshed_at timestamptz not null
);
