-- replaces: 20261203165022_question_revisions_comments_triggers.up.sql sha256:32351e3e979f8568903558b2d88aee067794826dd5e75fb5dc346d09364953f1
-- 20261203165022_question_revisions_comments_triggers.up.sql — the question map's two revision
-- triggers on `comments`, which run comments_question_revisions() (20261203165018) and move the
-- owner each side of a change of a comment's reply chain names, and the owner of a comment
-- removed.
--
-- Shared revision rules, split rationale and supported schema histories:
-- 20261203165018_question_map_revisions.up.sql.
--
-- Locks and pre-deploy census: every statement here is a `set` or a `create or replace trigger`,
-- so the pre-deploy census exempts this migration from `pgmigrate.CensusTableLimit`
-- (catalog-only: no row of any existing table is read or rewritten). `create or replace trigger`
-- takes SHARE ROW EXCLUSIVE on `comments` alone (waits for writers only, never for readers), under
-- a 500ms `lock_timeout`. While its lock request waits for a writer already in flight, every later
-- writer of `comments` queues behind it. The bound keeps that queue to half a second, and the
-- runner then applies the migration again. A database that ran e46dcf5c's text of 20261203165018
-- already holds these triggers, and `create or replace trigger` replaces each with the same
-- definition, so it boots.
--
-- Its census is select 0: it refuses and rewrites no stored row.

set local lock_timeout = '500ms';

create or replace trigger comments_question_revisions_changed after update on comments
  for each row when (old.reply_to is distinct from new.reply_to or old.ask_id is distinct from new.ask_id
    or old.artifact_id is distinct from new.artifact_id or (old.anchor ->> 'artifact_id') is distinct from (new.anchor ->> 'artifact_id')
    or old.issue_key is distinct from new.issue_key)
  execute function comments_question_revisions();
create or replace trigger comments_question_revisions_deleted after delete on comments
  for each row execute function comments_question_revisions();
