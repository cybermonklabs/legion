-- The corpus of production's shape that the priorities read is measured and compared over.
-- seedPrioritiesReadCorpus (priority_read_corpus_test.go) runs it on one connection, after it has
-- written the projects and the first issue of each, and holds what it wrote to its counts.
--
-- Its counts are production's as two reads of it answered them: the counts the read's plans showed
-- where those plans show them, and an earlier read's shares, scaled to those counts, where they
-- do not; each count below says which. This shape is held exactly; what this file could not reach
-- is named at the end of this comment. Each
-- row has the shape its writer stores: prioritystore's Create and Advance for the priorities and
-- the advances tuples, events.Broker's append for the events of the issues, and the ask writer's
-- row for the open asks. No value is random: what is drawn is drawn by the md5 of a fixed text.
-- Every moment of an issue, a priority and an advances tuple is a fixed time before the moment
-- the corpus is written, so a close in the last 7 days reads as one whenever the run is.
--
-- The caller sets the projects and may set a multiplier before this file runs:
--   priorities_read_corpus.projects  the keys of the 23 projects that hold issues, the largest
--                                    first, comma-separated.
--   priorities_read_corpus.multiple  copies of the issues (default 1), each with its own numbers,
--                                    parents, relations, events and asks under the same priorities.
--   priorities_read_corpus.full_history  whether to write each issue's full event history.
--     Ordinary tests use at most four consecutive events, ending at the same timestamp as the
--     full history. Issue/priority membership and the issue table's width do not change.
-- Each stands with its first issue, <key>-1: open, in triage, under no priority, with the one
-- event of its creation and its newest-event pair unwritten, which is the one thing
-- 20261125144002's fill then writes (fillNewestEventPairs). Issue number n + 1 of a project is
-- the corpus's nth issue in it. Two more projects hold no issue at all, as production's do; the
-- caller writes those too.
--
-- The issues take production's shape:
--
--   * 17,646 issues over 23 projects that hold one, in the earlier read's spread
--     scaled to that count: 7,621 in the largest, then 2,954, 2,335, 2,141, 1,170, 1,105, 96, 49,
--     38, 22, 22, 21, 16, 12, 11, 8, 7, 6, 4, 4, 2, 1 and 1. The largest holds 43% of them, as
--     production's does, which is what the generic plan's estimate for member_issue runs through
--     (`project_key = any($2)`).
--   * 14 live priorities and 6 gone ones. 899 issues state an `advances` relation of their own,
--     one live priority each, 899 relations: those are the walk's seeds. The walk
--     down the parent links from them is 10 levels deep (11 steps) and holds 899, 4,943, 4,557,
--     2,380, 586, 159, 53, 30, 30, 18 and 2 rows by depth, 13,657 in all, which are 12,273
--     (issue, priority) pairs over 11,225 issues: the walk, the pairs and the member issues the
--     read's plans show.
--   * The priorities are uneven, as production's are, the largest 2,977 members.
--     Members (distinct issues, seeds included), seeds and deepest level: 2,977 (115, 10),
--     2,650 (348, 5), 1,860 (77, 6), 1,290 (103, 3), 790 (36, 3), 662 (17, 5), 560 (24, 4),
--     480 (98, 2), 380 (40, 2), 280 (20, 4), 240 (10, 4), 60 (4, 3), 40 (6, 2), 4 (1, 1).
--   * The tree below each priority is its own: corpus_levels holds the rows at each depth of the
--     14 generation trees, whose depth-0 rows are seeds with no parent, and corpus_blocks the 21
--     blocks of issues that hang under a level of another priority's tree or their own. A block
--     states its own priority on its seed: where that priority is not its host's, the block's
--     issues advance two (the 1,048 issues that make the 12,273 pairs out of 11,225 issues), and
--     where it is the host's, they advance one and the seed restates what the issues above it
--     carry. Each level's rows hang under the first ceil(rows / 5) issues of the level above, so
--     an issue that has children has about five, as production's have about six.
--   * Of the 17,646 issues, 13,585 have a parent (77.0%). The 10,845 member
--     issues below a seed are 2,528 parents' children; the other 2,740 hang under 6 issues that
--     advance no priority, 1,397 under the widest of them, which was production's widest parent
--     at the earlier read.
--   * Issues by status are the earlier read's shares scaled to 17,646, with the open issues in
--     flight at production's 1,756: done 12,897, in_progress 1,287, backlog 1,167, todo 989,
--     triage 491, icebox 346, needs_review 265, testing 155, retro 49.
--   * Each issue's row is written twice: once as it stands but for its search vector and its
--     newest-event pair, and once with both, as this release's append writes the pair
--     (20261125143901) and as 20261105145242's re-index writes the vector. The second write
--     leaves the first row version dead, as a deployment's updates do, which gives the table pages
--     near production's for its rows (3,512 heap pages for 17,646 rows there; the end of this
--     comment says what it reaches).
--   * search carries production's bytes: 13,283 of the issues hold a vector of about 6.5 KB, 20
--     hold one of about 156 KB and the rest one of a few hundred bytes, which is 13,303 rows out
--     of line, the earlier read's share of 11,913 of 15,802 at an average of 6,317 bytes and
--     162,532 at most. The bulk of each vector is a spec's half (weight C) as issue_search_vector
--     joins it to the key and the title the row's trigger wrote (weight A); it is built as a
--     vector of its own rather than parsed from a text of 240 MB, from lexemes drawn by md5,
--     which no two of one vector share, so nothing of it compresses and the toaster stores it as
--     production stores a spec's.
--   * created_by, claimed_by, title, rank and title_lexemes carry production's widths (271, 286,
--     118, 45 and 172 bytes by pg_stats; here 275, 292, 106, 41 and 135), which with the search
--     pointer make the heap row.
--   * The open pairs of an issue and a priority by status are the earlier read's answer scaled
--     to these counts: in_progress 1,388, todo 952, backlog 811, triage 297, icebox 282,
--     needs_review 278, testing 152 and retro 57 (4,217). 590 of them are claimed by a session,
--     77 open asks stand on them, one each, as 77 stood on member issues in production, and 2,040
--     pairs closed in the last 7 days. 214 open issues in flight advance no priority (the first
--     fault), 255 of the relations' own issues stand open in backlog or icebox, and 225 of those
--     state a priority no issue above them carries (the second fault): all three as the read's
--     plans show them.
--   * Each issue has its events, seq 1 to its count, created_at rising with seq, and its row's
--     last_seq at the newest. The counts are drawn from production's events per issue at the
--     median, 15; the rest of that spread is cut to what a build can write in the time it has
--     (production's p90 194, p99 1,356, most 17,360, mean 94; here 120, 300, 499 and 44, which is
--     783,292 events).
--   * The relations: 1,558 priority_tuples rows. 1,279 are `advances` (1,094
--     asserted, 185 retracted): 899 asserted on the seeds, 31 seeds that also assert and retract
--     a second live priority (961 tuples of the live priorities over 930 pairs),
--     and 164 relations on gone priorities, 154 of them retracted. The other 279 are the
--     priorities' own attributes, written as prioritystore's Create and the writes after it store
--     them: description 109, owner 45, rank 42, title 37, state 26 and visibility 20. Those values
--     are what give to_id its 215 distinct values, which is what sizes members_seed under the
--     generic plan (production at the earlier read: 238).
--
-- What this file does not reach, and why (read back from the corpus it writes):
--   * events per issue above the median (above), which build time bounds.
--   * 2,534 distinct parents, 2,528 of them in the tree, against the earlier read's 1,897, since
--     the tree's depth and width are held first and the rows at a level are spread five to a
--     parent.
--   * 3,807 heap pages for the issues against production's 3,512 for as many rows, and 13,677
--     TOAST pages: the rows keep the width the earlier read gave them (pg_column_size 5,864 a row
--     here against that read's 7,133), and production's table holds its rows more densely now.
--   * priority_tuples in a few dozen pages against production's 116, and priority_nodes in 1
--     against 13: the rows are production's rows, but its values are wider. Both tables are read
--     by an index here, and the read's statements take the same plan over them.
--   * route and repo are null on every issue, where production holds them on some (pg_stats
--     avg_width 38 and 27).

create temp table corpus_counts as
select now() as written_at, 14 as priorities, 6 as gone,
       590 as claimed, 77 as asks, 2040 as closed_recently, 1640 as closed_recently_unadvanced,
       164 as on_gone, 154 as gone_retracted,
       coalesce(nullif(current_setting('priorities_read_corpus.multiple', true), '')::int, 1) as multiple;

-- The projects, in the order the caller wrote them, with the issues production holds in each.
-- Each project's first issue is the caller's, so this file writes one fewer, and `start` is where
-- its issues begin in the one order every issue is placed in.
create temp table corpus_projects as
select p.key, p.place,
       c.issues - 1 as written,
       sum(c.issues - 1) over (order by p.place) - (c.issues - 1) as start
from unnest(string_to_array(current_setting('priorities_read_corpus.projects'), ',')) with ordinality as p(key, place)
join unnest(array[7621, 2954, 2335, 2141, 1170, 1105, 96, 49, 38, 22, 22, 21, 16, 12, 11, 8, 7, 6, 4, 4, 2, 1, 1])
     with ordinality as c(issues, place) on c.place = p.place;

-- Each live priority's generation tree: the rows at depth 0, 1, 2 ... below it. The depth-0 rows
-- state the priority and have no parent; every other row hangs under one of the level above.
create temp table corpus_levels as
select t.priority, g.depth - 1 as depth, g.nodes
from (values
  (1, array[85,866,825,431,30,48,32,30,30,18,2]),
  (2, array[108,684,351,177,24,41]),
  (3, array[45,372,389,319,103,39,21]),
  (4, array[53,431,383,205]),
  (5, array[12,241,251,118]),
  (6, array[4,195,189,66,60,31]),
  (7, array[8,184,197,61,30]),
  (8, array[32,127,170]),
  (9, array[14,85,91]),
  (10, array[10,87,81,21,21]),
  (11, array[4,72,84,14,18]),
  (12, array[2,18,19,3]),
  (13, array[3,10,18]),
  (14, array[]::int[])
) as t(priority, levels)
cross join lateral unnest(t.levels) with ordinality as g(nodes, depth);

-- The blocks: `copies` issues that state `priority` and hang under `level - 1` of the tree of
-- `host`, each with the issues below it that `shape` names, row counts by depth from the block's
-- own seed. A block whose priority is its host's adds members to one priority; a block whose
-- priority is another's adds members to both.
create temp table corpus_blocks as
select * from (values
  (1, 1, 1, 2, array[1,2,1], 18),
  (2, 1, 1, 2, array[1,3,2], 12),
  (3, 2, 2, 1, array[1,2], 100),
  (4, 2, 2, 2, array[1,2], 80),
  (5, 2, 2, 2, array[1,3,2], 60),
  (6, 4, 4, 1, array[1,3,2], 30),
  (7, 4, 4, 1, array[1], 20),
  (8, 8, 8, 1, array[1,2], 30),
  (9, 8, 8, 1, array[1], 20),
  (10, 9, 9, 1, array[1,2], 10),
  (11, 3, 1, 1, array[1,4,4,2], 32),
  (12, 7, 1, 1, array[1,3,1], 16),
  (13, 14, 1, 1, array[1,3], 1),
  (14, 6, 2, 1, array[1,3,3,2], 13),
  (15, 5, 2, 2, array[1,4,2], 24),
  (16, 11, 2, 1, array[1,4,3], 6),
  (17, 9, 3, 1, array[1,5,4], 16),
  (18, 8, 2, 2, array[1,1], 16),
  (19, 10, 3, 1, array[1,3,2], 10),
  (20, 12, 4, 1, array[1,5,3], 2),
  (21, 13, 8, 1, array[1,2], 3)
) as b(place, priority, host, level, shape, copies);

-- The generation trees' issues, numbered in one order so a child can name its parent's number.
create temp table corpus_gen as
select l.priority, l.depth, i.i, l.nodes,
       row_number() over (order by l.priority, l.depth, i.i) as id
from corpus_levels l
cross join lateral generate_series(0, l.nodes - 1) as i(i);

create index corpus_gen_at on corpus_gen (priority, depth, i);

-- Where each block's seed hangs: the seeds of one (host, level) in block order, five to each
-- issue of the level above, from its first.
create temp table corpus_seeds as
select s.place, s.priority, s.host, s.shape, s.copy, up.id as parent
from (
  select b.place, b.priority, b.host, b.level, b.shape, c.copy,
         row_number() over (partition by b.host, b.level order by b.place, c.copy) - 1 as h
  from corpus_blocks b
  cross join lateral generate_series(0, b.copies - 1) as c(copy)
) s
join corpus_levels hl on hl.priority = s.host and hl.depth = s.level - 1
join corpus_gen up on up.priority = s.host and up.depth = s.level - 1
                  and up.i = least(s.h / 5, hl.nodes - 1);

-- The blocks' issues, numbered after the generation trees' in one order, so a child can name its
-- parent's number as the generation trees' children do.
create temp table corpus_block_nodes as
select s.place, s.copy, s.priority, s.host, s.shape, s.parent as host_parent,
       j.j - 1 as j, i.i,
       row_number() over (order by s.place, s.copy, j.j, i.i) + (select max(id) from corpus_gen) as id
from corpus_seeds s
cross join lateral unnest(s.shape) with ordinality as j(width, j)
cross join lateral generate_series(0, j.width - 1) as i(i);

create index corpus_block_nodes_at on corpus_block_nodes (place, copy, j, i);

-- Every issue that advances a priority: its number, its parent's, the priority it states (a seed)
-- or none, and what it stands for in the corpus:
--   stated         a seed with no parent, the depth-0 row of a generation tree;
--   crossed        a block's seed whose priority is not its host's, so it advances two;
--   below_crossed  an issue below one of those, which advances two;
--   restated       a block's seed whose priority is its host's, which states the priority an
--                  issue above it carries;
--   inherited      every other member issue, which advances the one it inherits.
create temp table corpus_tree as
select g.id, up.id as parent, case when g.depth = 0 then g.priority end as stated,
       case when g.depth = 0 then 'stated' else 'inherited' end as part
from corpus_gen g
left join corpus_levels prev on prev.priority = g.priority and prev.depth = g.depth - 1
left join corpus_gen up on up.priority = g.priority and up.depth = g.depth - 1
                       and up.i = g.i % least(prev.nodes, greatest(1, ceil(g.nodes / 5.0)::int))
union all
select n.id, case when n.j = 0 then n.host_parent else up.id end,
       case when n.j = 0 then n.priority end,
       case when n.priority = n.host and n.j = 0 then 'restated'
            when n.priority = n.host then 'inherited'
            when n.j = 0 then 'crossed' else 'below_crossed' end
from corpus_block_nodes n
left join corpus_block_nodes up on up.place = n.place and up.copy = n.copy and up.j = n.j - 1
                               and up.i = n.i * n.shape[n.j] / n.shape[n.j + 1];

-- How many issues of each part stand in each status. The pairs of an issue and a priority by
-- status are the read's answer, and `crossed` and `below_crossed` carry two pairs each, so the
-- five parts' counts are what make that answer; `unadvanced` is the count by status less the
-- members, and its issues in flight are the first fault. The seeds in backlog or icebox are the
-- `stated`, `crossed` and `restated` ones there, and the first two of those are the second fault.
create temp table corpus_shares (part text, turn int, status text, n int);
insert into corpus_shares values
  ('stated', 1, 'in_progress', 52), ('stated', 2, 'testing', 5), ('stated', 3, 'needs_review', 7),
  ('stated', 4, 'retro', 2), ('stated', 5, 'todo', 30), ('stated', 6, 'triage', 15),
  ('stated', 7, 'icebox', 60), ('stated', 8, 'backlog', 121), ('stated', 9, 'done', 88),
  ('crossed', 1, 'in_progress', 32), ('crossed', 2, 'todo', 16), ('crossed', 3, 'icebox', 13),
  ('crossed', 4, 'backlog', 31), ('crossed', 5, 'done', 47),
  ('restated', 1, 'in_progress', 40), ('restated', 2, 'testing', 5), ('restated', 3, 'needs_review', 6),
  ('restated', 4, 'retro', 1), ('restated', 5, 'todo', 30), ('restated', 6, 'triage', 9),
  ('restated', 7, 'icebox', 10), ('restated', 8, 'backlog', 20), ('restated', 9, 'done', 259),
  ('below_crossed', 1, 'in_progress', 224), ('below_crossed', 2, 'testing', 10),
  ('below_crossed', 3, 'needs_review', 53), ('below_crossed', 4, 'retro', 14),
  ('below_crossed', 5, 'todo', 64), ('below_crossed', 6, 'triage', 32),
  ('below_crossed', 7, 'icebox', 13), ('below_crossed', 8, 'backlog', 45),
  ('below_crossed', 9, 'done', 454),
  ('inherited', 1, 'in_progress', 784), ('inherited', 2, 'testing', 122),
  ('inherited', 3, 'needs_review', 159), ('inherited', 4, 'retro', 26),
  ('inherited', 5, 'todo', 732), ('inherited', 6, 'triage', 209),
  ('inherited', 7, 'icebox', 160), ('inherited', 8, 'backlog', 518),
  ('inherited', 9, 'done', 6707),
  ('unadvanced', 1, 'in_progress', 155), ('unadvanced', 2, 'testing', 13),
  ('unadvanced', 3, 'needs_review', 40), ('unadvanced', 4, 'retro', 6),
  ('unadvanced', 5, 'todo', 117), ('unadvanced', 6, 'triage', 203),
  ('unadvanced', 7, 'icebox', 90), ('unadvanced', 8, 'backlog', 432),
  ('unadvanced', 9, 'done', 5342);

-- Every issue this file writes: the member issues above, and the issues that advance no priority
-- after them. Each takes its status by its place in the md5 order of its part, so each part's
-- counts are exactly the ones above.
create temp table corpus_roles as
with written as (
  select t.id, t.parent, t.stated, t.part from corpus_tree t
  union all
  select (select max(id) from corpus_tree) + n, null, null, 'unadvanced'
  from generate_series(1, (select sum(n) from corpus_shares where part = 'unadvanced')) n
), placed as (
  select w.*, row_number() over (partition by w.part order by md5('priorities-read-corpus status/' || w.id)) as place
  from written w
)
select p.id, p.parent, p.part,
       (select drawn.status
        from (select s.status, sum(s.n) over (order by s.turn) as reach
              from corpus_shares s where s.part = p.part) drawn
        where p.place <= drawn.reach
        order by drawn.reach
        limit 1) as status,
       p.place
from placed p;

-- The issues that advance no priority but stand below one that does not either: six wide
-- parents and the issues under them, both drawn in the md5 order of that part. The widest holds
-- 1,397 children, as production's widest parent did when it was read.
create temp table corpus_broods as
select e.place, e.children, sum(e.children) over (order by e.place) - e.children as before
from (values (1, 1397), (2, 553), (3, 241), (4, 208), (5, 168), (6, 173)) as e(place, children);

create temp table corpus_unadvanced_parent as
with placed as (
  select r.id, row_number() over (order by md5('priorities-read-corpus brood/' || r.id)) as place
  from corpus_roles r where r.part = 'unadvanced'
), broods as (
  select p.id, p.place from placed p where p.place <= (select count(*) from corpus_broods)
)
select child.id, b.id as parent
from placed child
join corpus_broods e on child.place - (select count(*) from corpus_broods) > e.before
                    and child.place - (select count(*) from corpus_broods) <= e.before + e.children
join broods b on b.place = e.place;

-- Every issue, with its project and number, and so its key: the issues are placed in the md5
-- order of their numbers and the projects take them in the order the caller wrote them, so each
-- project holds production's count and nothing of the tree decides which project an issue is in.
create temp table corpus_placed as
with placed as (
  select r.id, row_number() over (order by md5('priorities-read-corpus project/' || r.id)) - 1 as place
  from corpus_roles r
)
select p.id, pr.key as project, p.place - pr.start + 2 as number,
       pr.key || '-' || (p.place - pr.start + 2) as key
from placed p
join corpus_projects pr on p.place >= pr.start and p.place < pr.start + pr.written;

create index corpus_placed_id on corpus_placed (id);

-- Every issue before its row is written: its key, its parent's, its life, the count of its
-- events, whether it is claimed or asked, and how wide its search vector is. Each issue takes its
-- place in a draw by the md5 of its key, and an issue in backlog or icebox the seq of its move
-- there by the next eight hex digits of that md5, from 2 to its count. A finished issue lives 9
-- hours, and the ones drawn to have closed in the last 7 days closed from 1 hour to 6 days 1 hour
-- before the corpus is written, the others from 8 to 60 days before; an open issue was made from
-- 1 to 60 days before and last changed 2 hours later. The claims and the asks are drawn among the
-- open issues of the `inherited` part, which advance one priority each, so the read's counts of
-- them are the counts drawn here.
create temp table corpus_issues as
with drawn as (
  select r.id, r.part, r.status, r.place, p.project, p.number, p.key,
         coalesce(up.key, bp.key) as parent_key,
         ('x' || substr(md5('priorities-read-corpus moment/' || p.key), 1, 8))::bit(32)::bigint / 4294967296.0 as moment_place,
         row_number() over (partition by r.part, r.status = 'done' order by md5('priorities-read-corpus closed/' || p.key)) as closed_place,
         row_number() over (partition by r.part = 'inherited' and r.status = 'in_progress' order by md5('priorities-read-corpus claim/' || p.key)) as claim_place,
         row_number() over (partition by r.part = 'inherited' and r.status = 'todo' order by md5('priorities-read-corpus ask/' || p.key)) as ask_place,
         row_number() over (order by md5('priorities-read-corpus vector/' || p.key)) as vector_place,
         (row_number() over (order by md5('priorities-read-corpus events/' || p.key)) - 0.5)::float8
           / count(*) over () as events_place,
         ('x' || substr(md5('priorities-read-corpus events/' || p.key), 9, 8))::bit(32)::bigint / 4294967296.0 as move_place
  from corpus_roles r
  join corpus_placed p on p.id = r.id
  left join corpus_placed up on up.id = r.parent
  left join corpus_unadvanced_parent b on b.id = r.id
  left join corpus_placed bp on bp.id = b.parent
), lived as (
  select d.*,
         case when d.status <> 'done' then null
              when (d.part = 'inherited' and d.closed_place <= c.closed_recently)
                or (d.part = 'unadvanced' and d.closed_place <= c.closed_recently_unadvanced)
              then c.written_at - interval '1 hour' - d.moment_place * interval '6 days'
              else c.written_at - interval '8 days' - d.moment_place * interval '52 days' end as closed_at,
         c.written_at - interval '1 day' - d.moment_place * interval '59 days' as opened_at,
         d.part = 'inherited' and d.status = 'in_progress' and d.claim_place <= c.claimed as claimed,
         d.part = 'inherited' and d.status = 'todo' and d.ask_place <= c.asks as asked,
         case when d.vector_place <= 20 then 'huge' when d.vector_place <= 13303 then 'big' else 'small' end as vector
  from drawn d
  cross join corpus_counts c
)
select l.id, l.part, l.project, l.number, l.key, l.parent_key, l.status, l.claimed, l.asked, l.vector,
       'Work item ' || l.number || ' of ' || l.project || ': the step that moves it reads the plan it names, '
         || case when l.status = 'done' then 'ran the checks and kept the output' else 'runs the checks and keeps the output' end as title,
       coalesce(l.closed_at - interval '9 hours', l.opened_at) as created_at,
       coalesce(l.closed_at, l.opened_at + interval '2 hours') as updated_at,
       l.closed_at,
       drawn.events,
       case when l.status in ('backlog', 'icebox') then 2 + floor(l.move_place * (drawn.events - 1))::int end as moved_at,
       l.key as base_key, 0 as copy
from lived l
-- The quantile at the place: log-linear through 1 at 0, production's p50 of 15, and 120 at 0.9,
-- 300 at 0.99 and 500 at the top, which are production's p90, p99 and most cut to what the build
-- has time to write. Every issue's first event creates it, and every status but todo is reached
-- by a move, so no issue has fewer than two.
cross join lateral (
  select least(greatest(2, round(case
    when l.events_place < 0.5 then power(15, l.events_place / 0.5)
    when l.events_place < 0.9 then 15 * power(120 / 15.0, (l.events_place - 0.5) / 0.4)
    when l.events_place < 0.99 then 120 * power(300 / 120.0, (l.events_place - 0.9) / 0.09)
    else 300 * power(500 / 300.0, (l.events_place - 0.99) / 0.01) end)::int),
    case when current_setting('priorities_read_corpus.full_history')::boolean then 500 else 4 end) as events
) drawn;

-- Each copy occupies the next block of numbers in its project. A parent gets the offset
-- of its own project, even when its child is in another one.
insert into corpus_issues
select i.id, i.part, i.project, offset_issue.number, i.project || '-' || offset_issue.number,
       parent.project || '-' || (parent.number + copies.n * (parent_project.written + 1)),
       i.status, i.claimed, i.asked, i.vector, i.title, i.created_at, i.updated_at, i.closed_at, i.events,
       i.moved_at, i.base_key, copies.n
from corpus_issues i
join corpus_projects project on project.key = i.project
left join corpus_issues parent on parent.key = i.parent_key
left join corpus_projects parent_project on parent_project.key = parent.project
cross join corpus_counts c
cross join lateral generate_series(1, c.multiple - 1) copies(n)
cross join lateral (select i.number + copies.n * (project.written + 1) as number) offset_issue;

-- Copy the issues the caller wrote too, once the parent key is deferred below: an insert of issues
-- queues the deferred triggers' events, and Postgres refuses that ALTER TABLE while any is pending.
-- Their one creation event follows the other issues' events. At multiple 1 both inserts have no
-- rows, leaving the original first issues for the event-pair fill.
create temp table corpus_first_issue_copies as
select p.key as project, p.key || '-1' as source_key, 1 + copies.n * (p.written + 1) as number,
       p.key || '-' || (1 + copies.n * (p.written + 1)) as key
from corpus_projects p
cross join corpus_counts c
cross join lateral generate_series(1, c.multiple - 1) copies(n);

create index corpus_issues_key on corpus_issues (key);

-- The issues, made by alice through an agent token as every seeded row is (seededWriter's actor
-- widened to production's, pg_stats avg_width 271). Each row's board key is its number and the
-- md5 of it, which is production's width for a rank, and its last_seq is the seq of its newest
-- event, below; a claimed issue is held by a session since its last change. The search vector and
-- the newest-event pair are left for the second write of each row, at the end of this file.
create temp view corpus_issue_rows as
select i.key, i.project, i.number, i.title, i.status,
       '{"kind":"user","id":"alice","act":{"session":"session-0f2a4c6e8b1d3f57","token_id":"agent-token-4c6e8b1d","scopes":["issues:write","comments:write"]},"origin":{"host":"work-host-07","cwd":"/work/legion/packages"},"proven":true}'::jsonb as created_by,
       lpad(i.number::text, 8, '0') || '/' || md5('priorities-read-corpus rank/' || i.key) as rank,
       i.parent_key, i.created_at, i.updated_at, i.closed_at, i.events,
       case when i.claimed then ('{"kind":"session","id":"session-0123456789abcdef","owner":"alice","proven":true,'
         || '"origin":{"host":"work-host-07","cwd":"/work/legion/packages/envoy","session_title":"the step that holds this issue now"},'
         || '"service":"system:serviceaccount:legion-work:legion-runner"}')::jsonb end as claimed_by,
       case when i.claimed then i.updated_at end as claimed_at
from corpus_issues i;

-- They are written in that one order, the first 1,000 and then the rest, with embeddings analyzed
-- between the two writes. Each issue a write adds enqueues its embedding, and the triggers that
-- runs read embeddings back (search_coverage_issue_refresh, meaning_vectors_queue_owner_if_source)
-- under the plan made while the table held only the caller's 23 rows: a scan of every row, so one
-- write of every issue costs the square of its issues, some 35 s of the corpus's build. Analyzed
-- once it holds rows, the table is read through its key, as writeListCorpus reads it for the same
-- reason. An issue's parent can stand anywhere in the order, so the first write would refuse a
-- parent the second writes: the parent's foreign key is deferred to the end of this file, which
-- checks every row then and makes the key immediate again. The rows and their order are those of
-- one write of them all, and so is every trigger's write but the three below.
alter table issues alter constraint issues_parent_key_fkey deferrable initially deferred;

-- The three per-row triggers that keep priority_members and issue_resolved are off while this file
-- writes issues and priority_tuples, as seedSpeedCorpus's are while it copies its rows. Deferred to
-- the end of this file, they would run once for each row written: priority_members' recompute of
-- each issue with a parent and its subtree (13,585 calls), issue_resolved's of each issue (17,623),
-- and priority_members' recompute of each `advances` relation's issue and its subtree (1,279), 20
-- to 26 s of the build at 7b04cd31 (pg_stat_statements, two hosted runs). The end of this file
-- turns them on again and makes the same recomputes in the same order, 20 issues a call instead
-- of one. Every other trigger runs as before, the parent's key and the twins that mark the lock
-- exclusive among them.
-- The writes of each issue's embedding and of its search coverage stand down too while the issues
-- are written, and the block after the last write makes them: issues_embeddings_enqueue writes one
-- embeddings row a call, so the embeddings table's statement triggers ran once for each of 17,646
-- rows. The block writes the rows in one statement, in the order the issues were written, and
-- refreshes each issue's search coverage in that order, as the embeddings statement trigger did for
-- each row (search_coverage_issues_rows' second refresh of the same issue changed nothing). None of
-- these tables is read by the priorities read's plans, and nothing in them writes issues.
-- With priorities_read_corpus.write_path = 'triggers' every trigger runs per row as it does in
-- production: the corpus's layout check builds the corpus both ways and compares them.
do $$
begin
  if current_setting('priorities_read_corpus.write_path', true) is distinct from 'triggers' then
    alter table issues disable trigger issues_priority_members_insert,
                       disable trigger issues_issue_resolved_insert,
                       disable trigger issues_embeddings_enqueue,
                       disable trigger search_coverage_issues_rows;
    alter table priority_tuples disable trigger priority_tuples_priority_members;
  end if;
end $$;

insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at, last_seq)
select copy.key, copy.project, copy.number, i.title, i.status, i.created_by,
       lpad(copy.number::text, 8, '0') || '/' || md5('priorities-read-corpus rank/' || copy.key),
       i.created_at, i.updated_at, i.last_seq
from corpus_first_issue_copies copy join issues i on i.key = copy.source_key;

insert into issues (key, project_key, number, title, status, created_by, rank, parent_key, created_at, updated_at,
                    closed_at, last_seq, claimed_by, claimed_at)
select key, project, number, title, status, created_by, rank, parent_key, created_at, updated_at, closed_at, events,
       claimed_by, claimed_at
from corpus_issue_rows
order by project, number
limit 1000;

analyze embeddings;

insert into issues (key, project_key, number, title, status, created_by, rank, parent_key, created_at, updated_at,
                    closed_at, last_seq, claimed_by, claimed_at)
select key, project, number, title, status, created_by, rank, parent_key, created_at, updated_at, closed_at, events,
       claimed_by, claimed_at
from corpus_issue_rows
order by project, number
offset 1000;

-- The embeddings and search coverage of the issues written above (embeddings_enqueue_issue,
-- embeddings_enqueue, search_coverage_count_embeddings), when the triggers stood down.
do $$
declare
  written int;
  issue_key text;
begin
  if current_setting('priorities_read_corpus.write_path', true) is distinct from 'triggers' then
    alter table embeddings disable trigger search_coverage_embeddings_insert;
    insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
    select 'issue', w.key, t.text, encode(sha256(convert_to(t.text, 'UTF8')), 'hex'), embeddings_owner_project_key('issue', w.key)
    from (select key, row_number() over (order by copy desc, project, number) as place
          from (select key, project, number, true as copy from corpus_first_issue_copies
                union all
                select key, project, number, false from corpus_issues) written) w
    join issues i on i.key = w.key
    cross join lateral (select issue_embedding_text(i.title, issue_embedding_spec(i.key)) as text) t
    order by w.place
    on conflict (kind, id) do update
      set text_snapshot = excluded.text_snapshot,
          content_hash = excluded.content_hash,
          project_key = excluded.project_key,
          attempt_count = 0,
          confirmed_failures = 0,
          next_attempt_at = now(),
          dead = false,
          dead_model = null,
          pending_since = now()
      where embeddings.content_hash is distinct from excluded.content_hash;
    get diagnostics written = row_count;
    if written > 0 then
      perform pg_notify('dispatch_embeddings', '');
    end if;
    alter table embeddings enable trigger search_coverage_embeddings_insert;
    analyze embeddings;
    for issue_key in
      select key
      from (select key, row_number() over (order by copy desc, project, number) as place
            from (select key, project, number, true as copy from corpus_first_issue_copies
                  union all
                  select key, project, number, false from corpus_issues) written) issue
      order by place
    loop
      perform search_coverage_issue_refresh(issue_key);
    end loop;
  end if;
end $$;

update projects p set next_number = (select max(number) + 1 from issues i where i.project_key = p.key)
where p.key = any (string_to_array(current_setting('priorities_read_corpus.projects'), ','));

-- The priorities (prioritystore.Create): a node row whose attributes are what the person wrote,
-- made by that person with no event before any issue. The 14 live ones are what the read answers;
-- the 6 gone ones are priorities the deployment has retired, which the read reads past and whose
-- relations still stand in the tuples.
insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
select 'priority', 'priority-' || lpad(p::text, 2, '0'), 'priority', 'project',
       case when p <= c.priorities then 'live' else 'gone' end,
       jsonb_build_object(
         'title', 'Priority ' || p || ': ship what the people on the work board need first',
         'description', 'Work that moves priority ' || p || ' forward, written by its owner as one paragraph of why it matters now.',
         'owner', 'owner' || (p % 7),
         'rank', 'a' || lpad(p::text, 4, '0')),
       c.written_at - interval '61 days' + p * interval '1 hour',
       '{"kind": "user", "id": "alice"}'::jsonb, 0
from corpus_counts c cross join lateral generate_series(1, c.priorities + c.gone) p;

-- The tuples of the priorities' own attributes, as Create states them and as every write after it
-- adds one: production holds 109 descriptions, 45 owners, 42 ranks, 37 titles, 26 states (one for
-- each priority and one more for each that has gone) and 20 visibilities over its 20 priorities,
-- the most-written priority holding 27 of them. Each write states the value it wrote, so a
-- description, a rank and a title is a value of its own, and the write below this one puts the
-- newest of each on the node, which is where prioritystore keeps it. Each description cites two
-- issues of the corpus, one by its address and one by its bare key, as 13 of production's 14 live
-- descriptions cite `dispatch://` references, so a read that resolves them (readPriorityReferences)
-- pays for them here.
insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select 'priority', n.id, stated.kind, 'value', stated.value,
       n.made_at + stated.turn * interval '3 days', n.made_by, 0, true
from priority_nodes n
cross join lateral (
  select 1 as turn, 'visibility' as kind, 'project' as value
  union all select 2, 'state', 'live'
  union all select 2 + writes.turn, 'description',
    'Work that moves priority ' || substr(n.id, 10) || ' forward, as its owner wrote it on turn ' || writes.turn
    || ': the work it holds (dispatch://PRDA-' || substr(n.id, 10)::int || ', and PRDB-' || substr(n.id, 10)::int
    || ' under it), what it leaves out, and why it matters now rather than after the work beside it.'
  from unnest(array[14,12,11,10,9,8,7,6,5,5,4,4,3,3,2,2,1,1,1,1]) with ordinality as d(n, place)
  cross join lateral generate_series(1, d.n) writes(turn)
  where d.place = substr(n.id, 10)::int
  union all select 20 + writes.turn, 'owner', 'owner' || (writes.turn % 7)
  from unnest(array[4,4,4,3,3,3,3,2,2,2,2,2,2,2,1,1,1,1,1,2]) with ordinality as o(n, place)
  cross join lateral generate_series(1, o.n) writes(turn)
  where o.place = substr(n.id, 10)::int
  union all select 30 + writes.turn, 'rank', 'a' || lpad(substr(n.id, 10), 4, '0') || '/' || writes.turn
  from unnest(array[4,4,3,3,3,3,2,2,2,2,2,2,2,2,1,1,1,1,1,1]) with ordinality as r(n, place)
  cross join lateral generate_series(1, r.n) writes(turn)
  where r.place = substr(n.id, 10)::int
  union all select 40 + writes.turn, 'title',
    'Priority ' || substr(n.id, 10) || ', named on turn ' || writes.turn || ': ship what the people on the work board need first'
  from unnest(array[3,3,3,2,2,2,2,2,2,2,2,2,2,1,1,1,1,1,1,2]) with ordinality as t(n, place)
  cross join lateral generate_series(1, t.n) writes(turn)
  where t.place = substr(n.id, 10)::int
  union all select 50, 'state', 'gone' from corpus_counts c where substr(n.id, 10)::int > c.priorities
) as stated(turn, kind, value)
order by n.id, stated.turn;

-- The node row is the projection of its own tuples (prioritystore's Create and the writes after
-- it move both in one transaction), so each priority's attributes are the newest value its tuples
-- state. It is a second write of each of the twenty rows, as a deployment's own writes are.
update priority_nodes n
set attributes = written.attributes
from (
  select newest.from_id, jsonb_object_agg(newest.kind, newest.to_id) as attributes
  from (
    select distinct on (t.from_id, t.kind) t.from_id, t.kind, t.to_id
    from priority_tuples t
    where t.from_kind = 'priority' and t.to_kind = 'value'
      and t.kind in ('title', 'description', 'owner', 'rank')
    order by t.from_id, t.kind, t.seq desc
  ) newest
  group by newest.from_id
) written
where n.kind = 'priority' and n.id = written.from_id;

-- Which issue states which relation, and in which order: the 874 seeds in the md5 order of their
-- keys. The order decides which of them carry a second relation and which carry one on a priority
-- that has gone, so that those counts are production's and no draw is random.
create temp table corpus_relations as
select i.key, t.stated as priority, i.created_at,
       row_number() over (partition by i.copy order by md5('priorities-read-corpus relation/' || i.base_key)) as own
from corpus_issues i
join corpus_tree t on t.id = i.id
where t.stated is not null;

-- The advances tuples (prioritystore.Advance): stated on the issue, its far end the priority, 10
-- minutes into the issue's life. A relation whose place is a multiple of 29 is a second live
-- priority the issue asserted and then retracted, as production holds 31 of; the first 164 places
-- also carry a relation on a priority that has since gone, 154 of them retracted after it was
-- stated.
insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select 'issue', r.key, 'advances', 'priority', 'priority-' || lpad(stated.priority::text, 2, '0'),
       r.created_at + stated.after, '{"kind": "user", "id": "alice"}'::jsonb, 0, stated.asserted
from corpus_relations r
cross join corpus_counts c
cross join lateral (values
  (1, interval '4 minutes', r.priority % c.priorities + 1, true, r.own % 29 = 0),
  (2, interval '7 minutes', r.priority % c.priorities + 1, false, r.own % 29 = 0),
  (3, interval '10 minutes', r.priority, true, true),
  (4, interval '14 minutes', c.priorities + r.own % c.gone + 1, true, r.own <= c.on_gone),
  (5, interval '17 minutes', c.priorities + r.own % c.gone + 1, false, r.own <= c.gone_retracted)
) as stated(turn, after, priority, asserted, written)
where stated.written
order by r.created_at + stated.after, r.key, stated.turn;

-- What an issue's events say of it beside its row (api's newIssueEventPayload): its ancestors,
-- parent first, and the priorities it advances, its own and those it inherits, in id order, with
-- the greatest seq of its own advances tuples. Every event of an issue says what its row and the
-- tuples above hold now.
create temp table corpus_issue_terms as
with recursive own as (
  select newest.from_id as key,
         coalesce(array_agg(newest.to_id order by newest.to_id) filter (where newest.asserted and live.id is not null), '{}') as ids,
         max(newest.seq) as revision
  from (
    select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.asserted, t.seq
    from priority_tuples t
    where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
    order by t.from_id, t.to_id, t.seq desc
  ) newest
  left join priority_nodes live on live.kind = 'priority' and live.id = newest.to_id and live.state = 'live'
  group by newest.from_id
), chain as (
  select i.key, i.parent_key as above, 1 as depth from corpus_issues i where i.parent_key is not null
  union all
  select c.key, up.parent_key, c.depth + 1
  from chain c join corpus_issues up on up.key = c.above
  where up.parent_key is not null
), entries as (
  select own.key, stated.id, false as inherited from own cross join unnest(own.ids) stated(id)
  union
  select c.key, stated.id, true
  from chain c join own up on up.key = c.above cross join unnest(up.ids) stated(id)
  where not exists (select 1 from own mine where mine.key = c.key and stated.id = any (mine.ids))
)
select i.key, coalesce(ancestry.keys, '[]') as ancestors, coalesce(advanced.entries, '[]') as advances,
       coalesce(own.revision, 0) as revision
from corpus_issues i
left join own on own.key = i.key
left join (select key, jsonb_agg(above order by depth) as keys from chain group by key) ancestry on ancestry.key = i.key
left join (select key, jsonb_agg(jsonb_build_object('id', id, 'inherited', inherited) order by id collate "C") as entries
           from entries group by key) advanced on advanced.key = i.key;

create index corpus_issue_terms_key on corpus_issue_terms (key);

-- The events of each issue, as events.Broker's append writes them: seq 1 to the issue's count,
-- each at its share of the issue's life from created_at to updated_at, all of them in the order of
-- their moments across the issues. Seq 1 is the issue.created, written by the issue's creator in
-- todo. An issue in backlog or icebox has the issue.updated that moved it there at the seq drawn
-- for it, which the backlog move read (api's backlogMoveLateral) walks back to from the newest. A
-- finished issue has the issue.updated that moved it to in_progress at seq 2 and its issue.closed
-- last, and an issue in any other status but todo the issue.updated that moved it there at seq 2.
-- Of the other seqs every third is a comment.created and the rest an issue.updated of one field;
-- one in four is a person's, the issue's creator's, and the rest a session's. The payloads are
-- api's IssueEventPayload, last_seq the event's own seq, and CommentEventPayload. notify is what
-- events.Broker.Notify answers, true for a person's write. Each event is published to its issue's
-- topic a second after it is written, so the outbox owes it nothing.
--
-- What every issue.created, issue.updated and issue.closed event of an issue says of it is the
-- same in all of them but for five fields (status, updated_at, closed_at, last_seq and changed),
-- so that payload is built once for each issue, here, and each event adds its five to it. The
-- events are put in their order with only what each event itself holds, and each payload is
-- built after that, so the sort orders 170 MB rather than the 1.1 GB of 783,269 built rows, and
-- the payloads are the ones a build of each in full answers.
create temp table corpus_event_issues as
select i.key,
       jsonb_build_object(
         'key', i.key, 'project', i.project, 'number', stored.number, 'title', stored.title,
         'priority', stored.priority, 'rank', stored.rank, 'labels', to_jsonb(stored.labels), 'parent', stored.parent_key,
         'needs', '[]'::jsonb, 'duplicate_of', null, 'filed_from', null, 'advances', terms.advances,
         'advances_revision', terms.revision, 'assignee', stored.assignee,
         'claim', case when stored.claimed_by is not null then jsonb_build_object('actor', stored.claimed_by,
                    'at', to_char(stored.claimed_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')) end,
         'components', '{"mode": "inherit", "ids": [], "unknown": [], "reason": null, "inherited_from": null}'::jsonb,
         'external_links', '[]'::jsonb, 'route', null, 'repo', null, 'resolved_repo', null,
         'created_by', stored.created_by,
         'created_at', to_char(stored.created_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
         'primary_artifact_id', '', 'verification_artifact_id', '', 'plan_artifact_id', '',
         'ancestors', terms.ancestors) as payload,
       to_char(stored.closed_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') as closed_at
from corpus_issues i
join issues stored on stored.key = i.key
join corpus_issue_terms terms on terms.key = i.key;

create index corpus_event_issues_key on corpus_event_issues (key);

insert into events (issue_key, seq, type, actor, payload, notify, published_at, published_destinations, created_at)
select e.key, e.k, e.type, e.actor,
       case when e.type = 'comment.created' then jsonb_build_object(
         'id', md5('comment.created/' || e.key || '/' || e.k)::uuid::text, 'issue_key', e.key, 'artifact_id', null,
         'author', e.actor,
         'body', 'Comment ' || e.k || ' on ' || e.key || '. The step finished and its report is attached. It read the plan, '
           'ran the checks the plan names and kept the output of each beside its command. Two checks passed at once; the '
           'third failed on a fixture older than the change and passed once the fixture was rewritten to the shape the '
           'writer stores today. Nothing outside the files in scope moved. The next step can start from the head this '
           'comment names, and the reviewer can read the diff, the checks and their output without asking for more.',
         'anchor', null, 'reply_to', null, 'answers', null, 'ask_id', null, 'turn', null, 'resolved', false,
         'resolved_by', null, 'resolved_at', null, 'edited_at', null, 'suggestion', null, 'created_at', e.stamp,
         'mentions', '[]'::jsonb, 'deliveries', '[]'::jsonb, 'reply_block', null, 'artifact_name', '',
         'suppress_route', false, 'thread_logins', '[]'::jsonb)
       else (select p.payload from corpus_event_issues p where p.key = e.key)
         || jsonb_build_object('status', e.status, 'updated_at', e.stamp, 'closed_at', e.closed_at, 'last_seq', e.k,
                               'changed', e.changed)
         || case when e.k > 1 and e.changed ? 'status' then '{"thread_logins": []}'::jsonb else '{}'::jsonb end
       end,
       e.actor->>'kind' = 'user', e.at + interval '1 second',
       array['notifications.dispatch.issue.' || e.key || '.' || e.type], e.at
from (
  select i.key, k, moment.at, step.type, step.actor, step.status, step.changed, step.stamp,
         case when step.type = 'issue.closed' then p.closed_at end as closed_at
  from corpus_issues i
  join issues stored on stored.key = i.key
  join corpus_event_issues p on p.key = i.key
  cross join lateral generate_series(1, i.events) k
  cross join lateral (
    select case
             when k = 1 then 'created'
             when i.status = 'done' and k = i.events then 'closed'
             when k = i.moved_at or (i.status not in ('todo', 'backlog', 'icebox') and k = 2) then 'moved'
             when k % 3 = 0 then 'comment'
             else 'edited'
           end as kind,
           i.created_at + (i.updated_at - i.created_at) * ((k - 1)::float8 / greatest(i.events - 1, 1)) as at
  ) moment
  cross join lateral (
    select case moment.kind when 'created' then 'issue.created' when 'closed' then 'issue.closed'
                            when 'comment' then 'comment.created' else 'issue.updated' end as type,
           case when k = 1 or k % 4 = 0 then stored.created_by
                else '{"kind": "session", "id": "session-0123456789abcdef"}'::jsonb end as actor,
           case
             when k = 1 then 'todo'
             when i.moved_at is not null and k < i.moved_at then 'todo'
             when i.status = 'done' and k < i.events then 'in_progress'
             else i.status
           end as status,
           case moment.kind
             when 'created' then case when stored.parent_key is null then '["title", "status", "rank", "components"]'::jsonb
                                      else '["title", "status", "rank", "parent", "components"]'::jsonb end
             when 'closed' then '["status", "closed_at"]'::jsonb
             when 'moved' then '["status"]'::jsonb
             when 'edited' then jsonb_build_array((array['title', 'rank', 'labels', 'priority'])[k % 4 + 1])
           end as changed,
           to_char(moment.at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') as stamp
  ) step
  order by moment.at, i.key, k
) e
order by e.at, e.key, e.k;

-- The copied first issues' creation events come after every other event: the statement trigger
-- events_issue_last_event_insert keeps the plan of its first run in this session, and one made for
-- these few rows (none at multiple 1) runs the write above several times slower.
insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at, published_destinations)
select copy.key, e.seq, e.type, e.actor, e.payload || jsonb_build_object('key', copy.key, 'number', copy.number),
       e.notify, e.published_at, e.created_at, array['notifications.dispatch.issue.' || copy.key || '.' || e.type]
from corpus_first_issue_copies copy join events e on e.issue_key = copy.source_key and e.seq = 1;

-- The open asks, one on each issue drawn for one (the ask writer's row: its author the issue's
-- creator, open, a question with no options), asked at the issue's last change.
insert into asks (issue_key, author, question, created_at)
select i.key, stored.created_by,
       'Which of the two shapes the plan names should the next step of ' || i.key || ' take: the one that keeps the reads '
         'where they are, or the one that moves them beside the writes?',
       i.updated_at
from corpus_issues i
join issues stored on stored.key = i.key
where i.asked
order by i.updated_at, i.key;

-- The spec half of each issue's search vector, one for each width the corpus writes. Production's
-- vector carries the issue's primary document (20261105145242's issue_search_vector), which is
-- what makes it kilobytes wide; here each width is a vector of its own, built from lexemes drawn
-- by md5 so that no two lexemes of one vector share a prefix and nothing of it compresses, with
-- the positions that give the table production's bytes: about 6.5 KB for the vector 11,871
-- issues hold, 156 KB for the 20 widest, and a few hundred bytes for the rest, which stay in
-- the row.
create temp table corpus_vectors as
select v.class, (
  select string_agg(substr(md5('priorities-read-corpus lexeme/' || n), 1, 10) || ':' ||
                    (select string_agg((n + (j - 1) * v.lexemes)::text, ',')
                     from generate_series(1, v.positions) j), ' ')
  from generate_series(1, v.lexemes) n
)::tsvector as spec
from (values ('small', 6, 5), ('big', 48, 58), ('huge', 7800, 2)) as v(class, lexemes, positions);

-- The second write of every issue this file wrote: its search vector, the key and the title at
-- weight A as the row's trigger wrote them (0057, 20261105145242) joined to the spec's half at
-- weight C, and its newest-event pair, the created_at and the seq of its event of last_seq, as
-- this release's append writes them (20261125143901, events/broker.go's QueueAppendWithLogins).
-- It leaves the first version of each row dead, which is what gives issues production's pages for
-- its rows, and it leaves 20261125144002's fill the caller's own issues alone to write.
update issues i
set search = i.search || setweight(v.spec, 'C'),
    last_event_at = e.created_at,
    last_event_at_seq = e.seq
from corpus_issues c
join corpus_vectors v on v.class = c.vector
join events e on e.issue_key = c.key and e.seq = c.events
where i.key = c.key;

-- The deferred triggers still on run here, in the order they would at commit: among them
-- issue_sessions', task_progress's, priority_members' newest-event pair, which finds no row of an
-- issue this file wrote, and the check of every issue's parent, deferred above. Once none is left
-- to run, the parent's key is made immediate again, as its migration made it, and the three
-- triggers turned off above are turned on again: Postgres refuses either ALTER TABLE while an event
-- of a deferred trigger is pending. Then the block below makes the recomputes the three would have
-- made, in the order their events were queued: issue_resolved's of each issue this file wrote, in
-- the order it wrote them; priority_members' of each of those with a parent and its subtree; and
-- priority_members' of each `advances` relation's issue and its subtree under the relation's
-- priority, in seq order. Each call takes 20 issues, or the relations on one priority among 20
-- relations in seq order, where a trigger takes one. So each row of priority_members is written as
-- many times as the triggers write it, and each version goes to places as scattered through the
-- table's indexes. That keeps the corpus's pages within a few of those the triggers leave. Over
-- this file and the migrations of 2692a7b3, after the vacuum (pgstattuple and pgstatindex, local):
-- issues, events, asks, priority_nodes, priority_tuples, graph_nodes and embeddings hold the same
-- heap, TOAST and index leaf pages and dead tuples either way; priority_members holds 790 heap
-- pages against the triggers' 791, and the leaf pages of its indexes are 245 against 238
-- (priority_members_closed), 141 against 139 (_pkey), 760 against 762 (_order), 135 against 136
-- (_newest) and 101 against 102 (_issue); issue_resolved_pkey's are 106 against 107. A second
-- build with the triggers on matches the first in every one of these. One recompute of each
-- table over every issue instead writes each row once, in key order, and leaves priority_members
-- about three times as tightly packed (40 leaf pages of priority_members_open against the
-- triggers' 115, and 250 heap pages against 791), so the read would read up to a quarter fewer
-- buffers than over the corpus the triggers build. Every recompute reads the rows as
-- they stand now, so it writes the rows of priority_members and issue_resolved that the three would
-- have written. The block runs in this file's transaction, so a failure leaves no template with a
-- trigger off.
set constraints all immediate;
alter table issues alter constraint issues_parent_key_fkey not deferrable;
do $$
begin
  if current_setting('priorities_read_corpus.write_path', true) is distinct from 'triggers' then
    alter table issues enable trigger issues_priority_members_insert,
                       enable trigger issues_issue_resolved_insert,
                       enable trigger issues_embeddings_enqueue,
                       enable trigger search_coverage_issues_rows;
    alter table priority_tuples enable trigger priority_tuples_priority_members;
  end if;
end $$;
do $$
declare
  keys text[];
  priority text;
begin
  if not (current_setting('priorities_read_corpus.write_path', true) is distinct from 'triggers') then
    return;
  end if;
  for keys in
    select array_agg(key order by place)
    from (select key, row_number() over (order by copy desc, project, number) as place
          from (select key, project, number, true as copy from corpus_first_issue_copies
                union all
                select key, project, number, false from corpus_issues) written) issue
    group by (place - 1) / 20
    order by (place - 1) / 20
  loop
    perform issue_resolved_recompute(keys, false);
  end loop;
  for keys in
    select array_agg(key order by place)
    from (select key, row_number() over (order by project, number) as place
          from corpus_issues
          where parent_key is not null) issue
    group by (place - 1) / 20
    order by (place - 1) / 20
  loop
    perform priority_members_recompute(keys, null, true);
  end loop;
  for priority, keys in
    select to_id, array_agg(from_id order by seq)
    from (select from_id, to_id, seq, (row_number() over (order by seq) - 1) / 20 as batch
          from priority_tuples
          where from_kind = 'issue' and kind = 'advances' and to_kind = 'priority') relation
    group by batch, to_id
    order by batch, min(seq)
  loop
    perform priority_members_recompute(keys, priority, true);
  end loop;
end $$;

do $$
begin
  if exists (select from pg_trigger
             where tgrelid in ('issues'::regclass, 'priority_tuples'::regclass, 'embeddings'::regclass) and tgenabled = 'D') then
    raise exception 'a trigger of issues, priority_tuples or embeddings is still disabled after the corpus write';
  end if;
  if exists (select from issues i where not exists (select from issue_resolved r where r.issue_key = i.key)) then
    raise exception 'an issue has no issue_resolved row after the corpus write';
  end if;
  if exists (select from issues i where not exists (select from embeddings e where e.kind = 'issue' and e.id = i.key)) then
    raise exception 'an issue has no embedding after the corpus write';
  end if;
end $$;

drop view corpus_issue_rows;

drop table corpus_counts, corpus_projects, corpus_levels, corpus_blocks, corpus_gen, corpus_seeds,
  corpus_block_nodes, corpus_tree, corpus_shares, corpus_roles, corpus_broods,
  corpus_unadvanced_parent, corpus_placed, corpus_issues, corpus_first_issue_copies, corpus_relations, corpus_issue_terms,
  corpus_vectors, corpus_event_issues;
