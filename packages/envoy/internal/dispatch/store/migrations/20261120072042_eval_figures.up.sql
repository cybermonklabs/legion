-- 20261120072042_eval_figures.up.sql
-- replaces: 20261120072042_eval_figures.up.sql sha256:cb79d9038012e5c053b4ba49ecb4eba2d63fe4f120e69d93bf86a01bf33bb1f8
--
-- The stored figures of the eval list (evals/figures.go): the folds of the ranges the Evals tab
-- offers, kept ahead of the read, so a paint of an offered range reads its figures by key where it
-- would read and fold every day row of its range (eval_days, migration 20261117100006). A stored
-- figure folds day rows. A readings write within its inline limit, and the refresher's writes of
-- its unowned-p0 rows, of its logged zero fill and of a project's day outside a walk of the
-- delivery or Legion rows, fold the days they moved inline, in their own transaction and in each
-- cut those days reach; those walks fold theirs once their batches are written, in a transaction
-- of each project (evals.foldWalked), and mark the cuts of the projects a person's write leaves
-- that fold unfolded (evals.markWalked). A readings write past that limit, a settings rewrite, a
-- move of a default repository, which writes no day row, and a register write that moves a logged
-- eval's fold key mark the cuts they reach instead, and the first paints of the cuts they mark are
-- folded as eval_figure_cuts_stale says, below: a settings rewrite's, a move's and a register
-- write's into the rebuilds' staging tables before the commit that publishes the marks.
-- Each figure is kept for every cut a read folds: the project's own rows (eval_days.repo
-- '', its own and those of the owner keys it reads under the published defaults), which a read
-- that names no repository folds, and each repository's, which a read that names that one
-- repository folds (evals.cutOf): the rows of that repository the project reads, and, of the
-- repository it publishes as its default, its own rows stored under ':default'
-- (legionfacts.DefaultRepo, the Legion rows of an issue whose chain names no repository), which no
-- other cut folds.
--
-- eval_range_figures holds one row per project, cut, range, eval and deploy repository:
--   project_key, eval_id  the eval, of its project, as eval_days holds them.
--   repo        the cut: '' for the fold of the project's own rows, and a repository's name for
--               the fold of the rows a read naming that one repository folds; never ':default',
--               which no read names.
--   deploy_repo the deploy repository of the rows folded, as eval_days.deploy_repo keeps them: ''
--               for an eval no deploy repository moves, and for an eval that reads it, the
--               repository its rows are computed as if it were the deploy repository, one fold of
--               each repository's rows. A read folds the rows of the repository recorded with the
--               stored rows (eval_days_settings.deploy_repo, evals.DeployRepoIn), as a read of the
--               day rows does. It is the key's last column: a read's every other column is one
--               value, and its deploy repository one of a few.
--   days, end_day
--               the range: its length in days and its end day, exclusive, so it holds the days
--               end_day - days to end_day - 1. Every length the Evals tab offers is stored, and
--               each one day longer, the window the live view reads at any moment but a midnight;
--               every end day from the day after the eval's first row through two days after today.
--   fold_key    a fingerprint of what the eval's definition folds by: its source and each series'
--               fold, listing and role. A read of an older range whose eval no longer has that
--               fingerprint folds the day rows instead; a first paint reads the stored rows by
--               their own stored definition (evals.StoredFigures.storedListing) until the flip or
--               refold folds them under the new one.
--   figures     the statistics of each listed series over the range's rows and each series'
--               via-repository count, every statistic as its 64 bits (evals.encodeFigures): a
--               jsonb number would not keep -0, and a column per statistic could not hold a
--               map whose series and statistics are each eval's own.
--   oldest_updated_at
--               the oldest updated_at of the rows folded, which the read's freshness answers.
--   built_by    the build that folded the figures, as eval_days.built_by is the build that built a
--               day row: every build writes the figures of the rows it writes, and a release whose
--               folds differ rewrites, in the batches after its rebuild's flip (evals/rebuild.go,
--               rebuild_apply.go), the figures an older build folded that its folds move, and no
--               other.
-- A range that holds no listed row of the eval in the cut has no row: its fold is the fold of no
-- parts.
--
-- eval_day_figures holds one row per project, cut, day, eval and deploy repository that holds a
-- listed day row of the eval in the cut:
--   figures     the day's figures of each headline series that holds a row that day (the per-day
--               array a read answers), encoded as eval_range_figures' are.
--   fold_key, built_by
--               as eval_range_figures'.
--   rows_stamp  a fingerprint of the listed rows of the cut the figures folded, the project's own
--               and those of the owner keys it reads: each one's series, its updated_at and its
--               via_repository as the project reads it (evals.rowsStamp). Every write that moves a
--               row's value moves its updated_at, and a publishing of the default repositories that
--               moves what the project reads of an owner key moves the rows or their
--               via_repository. A day whose rows no longer match it has moved, and its figures and
--               every range that holds it are folded again.
-- eval_day_figures_eval_day, (project_key, eval_id, day), is the stored figures' read of an eval's
-- stored day rows of every cut over a span of days: the moved-day test (evals.movedFigureDays)
-- and the figures walk's read of the day rows it deletes
-- (evals.buildFigureEnds), one range of it for each eval, where the primary key, whose column
-- after the project is the cut, bounds only the project.
--
-- eval_figures_built holds one row per project whose figures are built: the first whole walk of
-- them, by any build, sets it, and a read of an offered range folds the stored figures from then
-- on, whichever build serves it.
--   through     the last end day the figures are built through, which the figures walk moves on as
--               a new UTC day adds one, and never back.
--   built_by    the build whose walk first built them.
--   updated_at  when through last moved.
--
-- eval_figure_cuts_stale holds one row per cut ('' for the project's own rows, or a repository's
-- name; every deploy repository of it) whose figures need refolding. A move of a default
-- repository, a settings rewrite, a large readings write, a change of a fold key, a rename, a
-- rebuild's flip or a fold of the walks' figures a person's write left can mark a cut. The mark
-- stands until the refresher has folded every range and day of the evals it names
-- (evals.refoldStaleCuts), or applied the staged figures of a flip's mark in their place
-- (staged_rebuild below). A large readings write folds, in its own transaction, the first paint of
-- each cut it marks whose mark names its eval alone, and writes it into the stored figures. A
-- default move, a settings rewrite and a register write that moves a logged eval's fold key fold
-- the first paint of each cut they mark, whose mark names no logged eval but the one a register
-- write holds the lock of, in the transaction that publishes them, and stage it (painted below,
-- evals/precommit.go); the merge after that commit and its drain writes it into the stored figures
-- (evals.mergeStagedPaints). A first paint still owed is folded before the rest of the cut; the
-- boot folds owed first paints before it serves (evals.FoldFirstPaintsAtBoot). The refold folds
-- the rest newest end day first, in batches. No first paint of the cut reads day rows: it reads
-- the stored figures, with the staged rows painted and staged_rebuild name laid over them, which
-- are the state before the mark's write until its first paint is folded, and the write's own from
-- then on. A read of an older window folds the day rows of the evals the mark names until the
-- refold has come down past it (evals.figuresThrough). It reads every other eval's stored figures
-- throughout, and every other cut stays served. A cut whose mark owes its first paint answers
-- through held_through, below, the end day it was last whole through, so a walk of a new UTC day
-- that moves the figures' through on leaves its reads one state until its first paint is folded.
--   generation  1 for the first mark, one more for each move that marks the cut again, which sets
--               ready_through and next_day back to null: the first-paint fold records its
--               ready_through, and the refold's batch that reaches the cut's first end day deletes
--               the row, each only where the generation is the one the batch read, so a move
--               during a refold leaves the cut stale, its first paint owed, until the refold of
--               its generation is done.
--   ready_through
--               the last end day the project's figures were folded through (evals.readFigureScope)
--               when the first-paint fold of this generation folded its first paint, which names
--               the windows ending on the three end days up to it and their compare ranges; null
--               until that fold commits. A UTC day that moves the figures on owes the first
--               paint of the new last end day, which the refresher's next pass folds first.
--   held_through
--               the last end day through which the cut was last whole, which a read of the cut
--               answers through while its mark owes its first paint (evals.figuresThrough): a read
--               of a first paint of that end day reads the stored figures, with the staged rows
--               painted and staged_rebuild name laid over them, and a read of a window ending past
--               it folds the day rows. On UTC day N the live view's window ends on N+1, whose
--               ranges the walk of day N-1 wrote (evals.FigureLead); the walk of day N moves
--               eval_figures_built.through on from N+1 to N+2 and folds the new end day of every
--               cut, and a cut whose mark owes its first paint holds N+1, so every live read of it
--               reads the stored figures from before that walk and folds no day row until the
--               first paint of N+2 is folded. Only a window ending on N+2 folds the day rows, and
--               no live view reads one until the next UTC midnight. That is the one case left: a
--               mark whose first paint stays owed until that midnight meets the live window ending
--               on N+2, whose read folds the day rows and logs a WARN line
--               (evals.ReadStoredFiguresIn). It needs a mark owed for about a day, from the walk
--               just after midnight N to midnight N+1, since every pass of the refresher folds the
--               owed first paints before any other batch: a refresher that runs no pass, or whose
--               passes fail or yield before their first-paint batches, for that long. A write that
--               marks a cut no mark holds sets it to the end day the project's figures are built
--               through (eval_figures_built), where the cut's first paint stood whole
--               (evals.markStaleCuts, store's markRenamedCuts), null where they are built nowhere,
--               which no read then answers until the cut's first paint is folded; one that marks it
--               again leaves it (store.StaleCutMerge); and each fold of the first paint moves it with
--               ready_through, in its own commit (evals.recordFirstPaint, recordStagedPaint). The
--               figures walk, which folds the new last end day of every cut, the marked ones among
--               them, and moves eval_figures_built.through on, writes no mark.
--   marked_at   when the write that made the mark ran (now() of its transaction, the column's
--               default); a write that marks the cut again leaves it (store.StaleCutMerge). The
--               time since then is how long the mark has stood, the longest its first paint can
--               have been owed, which the WARN line of a read past held_through names
--               (evals.ReadStoredFiguresIn).
--   next_day    the newest end day the refold of this generation has not folded, null while it is
--               to begin at the last end day the project's figures are folded through; every end
--               day after it stands folded again from the rows the move left.
--   evals       the ids of the project's evals (as the project reads them, `<project>/<slug>`)
--               to refold in this cut. Marking the cut again adds the new ids and restarts its
--               refold. Null names every eval of the cut and stays null when marked again.
--               The stored figures of other evals of the cut stay served.
--   painted     the staging (an eval_rebuilds row of state `staged`) whose staged figures of the
--               cut (eval_rebuild_range_figures, eval_rebuild_day_figures) hold the first paint the
--               commit that marked it folded, which a read lays over the stored figures where each
--               stored row still stands as it was staged against (held and the was_* columns),
--               until the merge after the commit writes them there and sets it back to null; null
--               for none. Written by the commit of a default move, a settings rewrite and a
--               register write (evals.commitPaints.record), and cleared by evals.mergeStagedPaint
--               and evals.markStagedCuts; read by every read of the stored figures
--               (evals.figuresThrough), the merge (evals.mergeStagedPaints, mergeStagedPaint) and
--               the cleanup of the stagings (evals.cleanRebuilds), which leaves a staging a mark
--               points at.
--   staged_rebuild, staged_first, staged_generation
--               the rebuild whose staged figures of the cut (eval_rebuild_range_figures,
--               eval_rebuild_day_figures) the refold of this mark applies, rather than folding the
--               rows again, the first end day those staged figures hold, which the refold's last
--               batch reaches, and the generation of the mark the flip wrote: set by the first
--               transaction of a rebuild's flip (evals.flipRebuild, markStagedCuts) on every mark it
--               writes, whatever its generation, which also points the mark at no staging of a
--               commit's first paints (painted null), and null until then. A read of the cut lays
--               those staged figures over the stored ones while the mark is the generation the flip
--               wrote or one made again since whose first paint is owed (ready_through null:
--               evals.flipLaid), each where the batch that applies it would write it now. A mark
--               made again since keeps them and folds its rows again, the staged figures unused.
-- Writers of eval_figure_cuts_stale: evals.markStaleCuts (from publishDefaults, rewriteSettings,
-- foldWrittenPaints, markMovedKey, markMovedKeys, markWalked and markStagedCuts),
-- store.markRenamedCuts (each merging standing marks through store.StaleCutMerge),
-- evals.recordStagedPaint, evals.recordFirstPaint, evals.markStagedCuts, evals.mergeStagedPaint,
-- and evals.refoldStaleOnce (moving next_day or deleting cleared marks). Readers:
-- evals.figuresThrough, evals.readCutMark, evals.readCutMarks, evals.leaveToRefolds,
-- evals.owedFirstPaints, evals.refoldStaleCuts, evals.mergeStagedPaints, evals.mergeStagedPaint,
-- evals.cleanRebuilds, and the trigger function eval_rebuild_record_moved.
--
-- Six statement-level triggers, three on each figures table, record the end days a statement wrote
-- or deleted figures of (a range's end day, the day after a day's) for the figures walk of the
-- building rebuild that has folded them (eval_rebuild_reverify, migration 20261117100021), whatever
-- process's statement it was: the flip's pass folds those end days again before the flip. They
-- write nothing while no rebuild is building. A seventh, eval_rebuild_reverify_figures_locked, a
-- row-level trigger on eval_rebuild_reverify, takes the figures lock of the project of each end
-- day of the stored figures a statement queues there, whoever queues it, and writes nothing.
--
-- The stored figures of a release whose folds differ are written after its flip's first
-- transaction, which writes the day rows and marks stale each cut whose figures it staged
-- (staged_rebuild above), by the refold of those marks, in batches (evals/rebuild_apply.go); from
-- that transaction's commit a first paint of such a cut lays the staged figures over the stored
-- ones where the batch that applies each would write it now, and reads no day row.
-- eval_rebuild_moved, below, keeps a batch from writing a staged figure over a write made since,
-- and a read from laying one: three statement-level triggers on eval_days record each day a
-- statement moves while a rebuild builds (`state = 'building'`), or once it flipped while its
-- staged rows remain (`state = 'flipped' and staged`) and a mark still lays or applies its staged
-- figures (`s.staged_rebuild = rebuild.id and (s.generation = s.staged_generation or
-- s.ready_through is null)`), and write nothing otherwise. A row trigger on projects deletes a
-- deleted project's rows of it. Each statement's trigger first probes eval_rebuilds for a rebuild
-- of either state, one `exists` read through each of two partial indexes (eval_rebuilds_building,
-- and eval_rebuilds_staged below), and returns where neither finds one. So while no rebuild builds
-- and no flipped rebuild's staged rows are left, which the cleanup deletes once no mark lays them
-- (evals.cleanRebuilds), a statement of eval_days pays its trigger two index probes, each of an
-- index that holds at most the few rows of rebuilds and stagings whose staged rows the cleanup has
-- not yet deleted, whatever the number of rows eval_rebuilds holds.
--
-- eval_rebuilds.state takes a fourth value, `staged`: the staging of the first paints a publishing
-- commit folded (evals/precommit.go), which no pass walks, verifies, flips or abandons, and which a
-- commit writes only once a fold has rows to stage (evals.commitPaints.stagingFor). Its readers:
-- evals.readRebuild, replaceRebuild, the flip and the six queue triggers below read `building`
-- alone and pass it over; eval_rebuild_record_moved reads `building` and `flipped` alone;
-- evals.cleanRebuilds deletes its rows once no mark points at it (painted), and then its own row,
-- the one row of eval_rebuilds a statement deletes (a rebuild's row stays, staged set false once
-- its staged rows are deleted); the merge and the publishing commit that holds it read it by its
-- id. eval_rebuilds_staged, an index of eval_rebuilds' state over the rows whose staged rows are
-- left (staged), is the read of those rows by eval_rebuild_record_moved's probe and by the
-- cleanup's (evals.rebuildsLeft), each of which would otherwise read every row the table holds.
--
-- eval_rebuild_reverify.family takes a fourth value, `refold`, and the table two columns: eval_id,
-- the eval a row folds again ('' for every eval of the project, which every row of the triggers and
-- of the rebuild's own queue names), and refold, whether a refold record wrote the row, with the
-- check eval_rebuild_reverify_refold_eval that only a refold record's row names an eval; its
-- primary key becomes (rebuild_id, project_key, family, day, eval_id). A default move's commit
-- (evals.recordMovedRefolds) records a project, every eval of it, and a register write that moves
-- a logged eval's fold key (evals.recordDefinitionRefold, under evals.refoldLockNamespace in share
-- mode) that eval alone, while a rebuild builds; evals.queueRefolds queues the record's figures end
-- days from evals.refoldStart's earliest day of its eval or project, each under the record's eval
-- and with refold set (a day a trigger queued already taking refold), in its own transaction, and
-- drops the records; the flip's pass folds them in refold runs, a run of one eval folding that
-- eval alone (evals.verifyQueued); and T0 checks under evals.refoldLockNamespace that no `refold`
-- record stands before committing (evals.refoldsQueued), rolling back if one does.
--
-- Five new tables, all empty, two new columns of eval_rebuild_reverify, each of a constant default,
-- with a check and a primary key of five columns, the eleven triggers with their five functions
-- (eval_rebuild_queue_range_figures, eval_rebuild_queue_day_figures,
-- eval_rebuild_queue_figures_lock, eval_rebuild_record_moved and
-- eval_rebuild_moved_project_deleted), the figures lock's two functions (eval_figures_lock_key
-- and eval_figures_lock), two widened checks (eval_rebuilds.state to `staged` and
-- eval_rebuild_reverify.family to `refold`) and a partial index of eval_rebuilds
-- (eval_rebuilds_staged), each reading its rows once and refusing none of them: nothing existing
-- is rewritten, every row of the queue taking the defaults, which its key of four columns kept
-- unique. The release before this one neither reads nor writes any of the new tables or columns,
-- writes no `staged` row and queues no end day of the stored figures or `refold` record; its
-- writes of eval_days and its deletes of projects fire the new triggers as this release's do,
-- which write eval_rebuild_moved alone, so the two builds roll together (cmd/dispatch/README.md,
-- "Database migrations"); the rows its triggers queue take the new columns' defaults; its cleanup
-- of the rebuilds' staged rows, where it runs one, may delete a `staged` staging's rows before its
-- merge, and a read then reads the stored figures under it, the state before that commit, until
-- the cut's refold, and it sets such a staging's staged false, which leaves its row to stand, one
-- row of each staging that cleanup reaches during the roll, which no probe of eval_rebuilds_staged
-- reads. The foreign keys to projects and the trigger on projects take SHARE ROW EXCLUSIVE on
-- projects for the length of this transaction, which holds a project write and no project read, as
-- 20261117100006's do, the triggers on eval_rebuild_reverify and eval_days take the same lock on
-- those tables, which holds their writes and no read, and the widened checks, the new columns and
-- the new key take ACCESS EXCLUSIVE on eval_rebuilds and eval_rebuild_reverify for this short
-- transaction, which holds their reads and writes, and under which the new index reads the few
-- rows of eval_rebuilds once. The census answers 0, and rolling back past it is an image rollback
-- alone.
create table eval_range_figures (
    project_key text not null references projects (key) on delete cascade,
    repo text not null,
    days integer not null check (days > 0),
    end_day date not null,
    eval_id text not null,
    deploy_repo text not null default '',
    fold_key bigint not null,
    figures bytea not null,
    oldest_updated_at timestamptz not null,
    built_by text not null,
    primary key (project_key, repo, days, end_day, eval_id, deploy_repo),
    constraint eval_range_figures_eval_of_project check (starts_with(eval_id, project_key || '/'))
)
-- fillfactor 80, as eval_days has (20261117100006): a rewrite after a change of the delivery
-- settings (evals.rewriteSettings) updates each row it sends whose fold key, figures or
-- oldest_updated_at moved (the upsert's `is distinct from` leaves the rest), and none of its
-- updates moves a column the primary key holds, so with a fifth of each page left free the update
-- stays on its page (HOT) and writes no index entry. Measured the same way against the default of
-- 100, a first pass over 19,392 rows took 1,541 ms where it took 1,966, 39.5 % of its updates HOT
-- where 0.0 %, rising to 75.8 % by the fourth pass; over 60 passes with no vacuum the table grew
-- 4.9 MiB a pass at 100 and stopped growing by pass 19 at 80, smaller than at 100 with autovacuum
-- at its defaults.
with (fillfactor = 80);

create table eval_day_figures (
    project_key text not null references projects (key) on delete cascade,
    repo text not null,
    day date not null,
    eval_id text not null,
    deploy_repo text not null default '',
    fold_key bigint not null,
    figures bytea not null,
    rows_stamp bigint not null,
    built_by text not null,
    primary key (project_key, repo, day, eval_id, deploy_repo),
    constraint eval_day_figures_eval_of_project check (starts_with(eval_id, project_key || '/'))
)
-- fillfactor 80, for eval_range_figures' reason: no update a rewrite sends, of a row whose fold
-- key, figures or rows_stamp moved, moves a column the primary key or eval_day_figures_eval_day
-- holds. Measured the same way against the default of 100, a first pass over 2,182 rows took
-- 131 ms where it took 278, 99.5 % of its updates HOT where 0.0 %; over 60 passes with no vacuum
-- the table grew 0.55 MiB a pass at 100 and not at all at 80, smaller than at 100 with autovacuum
-- at its defaults.
with (fillfactor = 80);
create index eval_day_figures_eval_day on eval_day_figures (project_key, eval_id, day);

create table eval_figures_built (
    project_key text primary key references projects (key) on delete cascade,
    through date not null,
    built_by text not null,
    updated_at timestamptz not null default now()
);

create table eval_figure_cuts_stale (
    project_key text not null references projects (key) on delete cascade,
    repo text not null,
    generation bigint not null check (generation > 0),
    ready_through date,
    held_through date,
    marked_at timestamptz not null default now(),
    next_day date,
    evals text[],
    painted bigint,
    staged_rebuild bigint,
    staged_first date,
    staged_generation bigint,
    primary key (project_key, repo)
);

-- eval_rebuilds.state takes `staged` too (above).
alter table eval_rebuilds drop constraint eval_rebuilds_state_check,
    add constraint eval_rebuilds_state_check check (state in ('building', 'flipped', 'abandoned', 'staged'));

-- eval_rebuilds_staged is the rows of eval_rebuilds whose staged rows are left (above): a rebuild
-- building, a flipped or abandoned one and a staging until the cleanup deletes their staged rows.
-- A rebuild's row stays after that, staged false, so the table holds one row of every rebuild
-- there has been, and a read of the rows whose staged rows are left reads this index rather than
-- the table: eval_rebuild_record_moved's probe of a flipped rebuild, and the cleanup's read of what
-- it deletes (evals.rebuildsLeft).
create index eval_rebuilds_staged on eval_rebuilds (state) where staged;

-- eval_rebuild_reverify takes a fourth family, `refold`: a write that moves what a project's cuts
-- read (a default move's page commit) or a logged eval's fold key (a register write) while a
-- rebuild is building records the project, and the eval of a register write
-- (evals.recordMovedRefolds, recordDefinitionRefold), and a short transaction of the refresher's
-- own queues the figures end days of the project or the eval from it (evals.queueRefolds): after
-- the move's commit, at each pass's start and in the flip's pass. The flip's first transaction
-- refuses to flip while one stands. No trigger takes a lock for it.
alter table eval_rebuild_reverify drop constraint eval_rebuild_reverify_family_check,
    add constraint eval_rebuild_reverify_family_check check (family in ('delivery', 'legion', 'figures', 'refold'));

-- eval_rebuild_reverify takes the eval a row folds again, '' for every eval of the project, and
-- whether a refold record wrote it (above): a register write's record, and each end day of the
-- figures its queue queues, names its eval, refold set, so the flip's pass folds that eval alone in
-- refold runs; a default move's names every eval, refold set, and so does each end day its
-- queue queues, an end day a trigger queued already among them; a trigger's row names every eval,
-- refold unset. The key takes the eval, so a day queued for every eval and for one eval, or for two
-- evals, is a row of each.
alter table eval_rebuild_reverify
    add column eval_id text not null default '',
    add column refold boolean not null default false,
    add constraint eval_rebuild_reverify_refold_eval check (refold or eval_id = ''),
    drop constraint eval_rebuild_reverify_pkey,
    add primary key (rebuild_id, project_key, family, day, eval_id);

-- eval_rebuild_queue_range_figures and eval_rebuild_queue_day_figures record, for each project a
-- statement wrote or deleted figures of (touched), each end day they fold: a range's end day, and
-- the day after a day's.
create function eval_rebuild_queue_range_figures() returns trigger language plpgsql as $$
begin
  if not exists (select 1 from eval_rebuilds where state = 'building') then
    return null;
  end if;
  insert into eval_rebuild_reverify (rebuild_id, project_key, family, day)
  select distinct walk.rebuild_id, touched.project_key, 'figures', touched.end_day
  from touched
  join eval_rebuilds rebuild on rebuild.state = 'building'
  join eval_rebuild_walks walk on walk.rebuild_id = rebuild.id and walk.family = 'figures' and walk.project_key = touched.project_key
  where walk.next_day > touched.end_day
  on conflict do nothing;
  return null;
end $$;

create function eval_rebuild_queue_day_figures() returns trigger language plpgsql as $$
begin
  if not exists (select 1 from eval_rebuilds where state = 'building') then
    return null;
  end if;
  insert into eval_rebuild_reverify (rebuild_id, project_key, family, day)
  select distinct walk.rebuild_id, touched.project_key, 'figures', touched.day + 1
  from touched
  join eval_rebuilds rebuild on rebuild.state = 'building'
  join eval_rebuild_walks walk on walk.rebuild_id = rebuild.id and walk.family = 'figures' and walk.project_key = touched.project_key
  where walk.next_day > touched.day + 1
  on conflict do nothing;
  return null;
end $$;

create trigger eval_range_figures_rebuild_inserted after insert on eval_range_figures
  referencing new table as touched for each statement execute function eval_rebuild_queue_range_figures();
create trigger eval_range_figures_rebuild_updated after update on eval_range_figures
  referencing new table as touched for each statement execute function eval_rebuild_queue_range_figures();
create trigger eval_range_figures_rebuild_deleted after delete on eval_range_figures
  referencing old table as touched for each statement execute function eval_rebuild_queue_range_figures();
create trigger eval_day_figures_rebuild_inserted after insert on eval_day_figures
  referencing new table as touched for each statement execute function eval_rebuild_queue_day_figures();
create trigger eval_day_figures_rebuild_updated after update on eval_day_figures
  referencing new table as touched for each statement execute function eval_rebuild_queue_day_figures();
create trigger eval_day_figures_rebuild_deleted after delete on eval_day_figures
  referencing old table as touched for each statement execute function eval_rebuild_queue_day_figures();

-- eval_figures_lock_key is the two keys of project's figures lock (eval_figures_lock), the one
-- place they are spelled: the first the namespace of every figures lock, "FIGS" (0x46494753), and
-- the second the project's hashtext. It is the two-key form, which Postgres keeps apart from the
-- single-key locks (evals' lockEvals among them), and no other family of the module's two-key
-- locks takes its first key: each of those takes a namespace of its own, four ASCII bytes (the
-- list at store.OwnerLockNamespace), the delivery changes' 6900 or the Legion observations' 6901,
-- or the hashtext of a name, none of them this value. A test that reads the lock out of pg_locks
-- reads its keys here.
create function eval_figures_lock_key(project text, out namespace integer, out project_hash integer)
language sql immutable parallel safe as $$
  select x'46494753'::integer, hashtext(project)
$$;

-- eval_figures_lock takes, in the calling transaction, project's figures lock, which it holds to
-- its end: the lock every writer of the project's stored figures takes before its first stored row
-- of them (evals' lockProjectFigures), each batch of a rebuild's staged figures among them (evals'
-- applyStagedFigures), and eval_rebuild_queue_figures_lock takes below.
create function eval_figures_lock(project text) returns void language sql as $$
  select pg_advisory_xact_lock(lock_keys.namespace, lock_keys.project_hash)
  from eval_figures_lock_key(project) lock_keys
$$;

-- eval_rebuild_queue_figures_lock takes, before each end day of the stored figures a statement
-- queues for the rebuild (eval_rebuild_reverify, family `figures`), the figures lock of the end
-- day's project (eval_figures_lock), which its transaction holds to its end. The queue's two
-- functions above (eval_rebuild_queue_range_figures, eval_rebuild_queue_day_figures) and the
-- rebuild's own queue of the days it builds again (evals' queueFigureEnds), which writes no stored
-- figure, queue the same end days of a project, which name no eval, each in an order of its own
-- and over several statements, and an insert of an end day another open transaction queued waits
-- for that transaction. Under the lock one open transaction at a time holds queued end days of a
-- project, and any other waits for it before it queues its first, holding none, so no two wait for
-- each other's end days.
create function eval_rebuild_queue_figures_lock() returns trigger language plpgsql as $$
begin
  perform eval_figures_lock(new.project_key);
  return new;
end $$;

create trigger eval_rebuild_reverify_figures_locked before insert on eval_rebuild_reverify
  for each row when (new.family = 'figures') execute function eval_rebuild_queue_figures_lock();

-- eval_rebuild_moved holds each eval and day of a key a statement moved the day rows of (eval_days:
-- an insert, an update or a delete) while a rebuild was building, or once it flipped, while a mark
-- of its flip still lays or applies its staged figures (eval_figure_cuts_stale.staged_rebuild
-- where `s.generation = s.staged_generation or s.ready_through is null`): the key's own
-- project_key and eval_id, as eval_days holds them, a project's key or an owner key that names no
-- project, so it references no project. A batch of the apply leaves
-- each staged figure that folds a day it holds, the day's own figure and every range holding the
-- day (evals' stagedRangeApplies, stagedDayApplies), each looked up by its primary key, and the
-- figures' read of the change log folds those days from the rows that stand rather than leave them
-- to the apply (evals' leaveToRefolds). The table names no cut, so a batch leaves such a figure in
-- every cut of the eval; one that left one folds its span from the rows instead (evals'
-- stagedSkipped, refoldStaleBatch). Each statement records what it moved as it runs, whichever
-- build's process runs it, so a write is recorded whether it commits before the flip's first
-- transaction or after it: before, it sees the rebuild building; after, it sees the flip's marks.
-- The flip moves its rebuild off building first and writes its day rows before its marks, so none
-- of its own writes is recorded for its rebuild. The rebuild's cleanup deletes its rows with its
-- other staged rows (evals' cleanRebuilds), and a project's delete the project's own
-- (eval_rebuild_moved_project_deleted).
create table eval_rebuild_moved (
    rebuild_id bigint not null,
    project_key text not null,
    eval_id text not null,
    day date not null,
    primary key (rebuild_id, project_key, eval_id, day)
);

-- eval_rebuild_record_moved first probes for a rebuild it records under, one `exists` for each
-- state, each read through a partial index of its own: a rebuild building
-- (eval_rebuilds_building), and a flipped one whose staged rows are left (eval_rebuilds_staged).
-- So the probe a statement of eval_days pays does not grow as the table gains a row of every
-- rebuild there has been.
create function eval_rebuild_record_moved() returns trigger language plpgsql as $$
begin
  if not exists (select 1 from eval_rebuilds where state = 'building')
    and not exists (select 1 from eval_rebuilds where state = 'flipped' and staged) then
    return null;
  end if;
  insert into eval_rebuild_moved (rebuild_id, project_key, eval_id, day)
  select distinct rebuild.id, touched.project_key, touched.eval_id, touched.day
  from touched
  cross join eval_rebuilds rebuild
  where rebuild.state = 'building'
    or rebuild.state = 'flipped' and rebuild.staged
      and exists (select 1 from eval_figure_cuts_stale s where s.staged_rebuild = rebuild.id and (s.generation = s.staged_generation or s.ready_through is null))
  order by 1, 2, 3, 4
  on conflict do nothing;
  return null;
end $$;

create trigger eval_days_moved_inserted after insert on eval_days
  referencing new table as touched for each statement execute function eval_rebuild_record_moved();
create trigger eval_days_moved_updated after update on eval_days
  referencing new table as touched for each statement execute function eval_rebuild_record_moved();
create trigger eval_days_moved_deleted after delete on eval_days
  referencing old table as touched for each statement execute function eval_rebuild_record_moved();

-- eval_rebuild_moved_project_deleted deletes a deleted project's rows of eval_rebuild_moved, which
-- references no project, a range of its primary key under each rebuild: each of its rows is of a
-- rebuild eval_rebuilds holds, since eval_rebuild_record_moved writes only the ids of the rebuilds
-- building or flipped that table holds, and the one statement that deletes a row of it, the
-- cleanup's (evals.cleanRebuilds), deletes a staging's alone (state `staged`), which that trigger
-- never records. Postgres fires the triggers of one event in the order of their names, so it runs
-- after eval_days_project_deleted (migration 20261117100006), whose delete of the project's day
-- rows a building rebuild records there. An owner key's rows stay, as its day rows do, until the
-- rebuild's cleanup.
create function eval_rebuild_moved_project_deleted() returns trigger language plpgsql as $$
begin
  delete from eval_rebuild_moved m using eval_rebuilds b where m.rebuild_id = b.id and m.project_key = old.key;
  return null;
end $$;

create trigger eval_rebuild_moved_project_deleted after delete on projects
  for each row execute function eval_rebuild_moved_project_deleted();
