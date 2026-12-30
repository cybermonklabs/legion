package main

const continuationCostSynopsis = "-url URL -pg-file FILE -token-file FILE -caller LOGIN -project KEY -log FILE -out DIR " +
	"[-expect-total N] [-quiet-wait 45m] [-node NAME] [-title-word " + continuationTitleWord + "] " +
	"[-limited-token-file FILE -limited-caller LOGIN] [-pg-log-dir DIR | -checkpoint-poll]"

const continuationCostHelp = `-url must name this machine's loopback, since each first page that the run sends writes a
continuation. The database must be disposable: the run changes settings of issues and of the two
continuation tables (issue_continuations and issue_continuation_keys) and puts them back, which a
SIGKILL or a database outage can prevent. job/continuation-run.sh runs the command in a Kubernetes
Job; its --help says how.

The run sends one request at a time as -caller. The User-Agent of each is
loadgen-continuation/<form>, with the form names below. It sends each later page to its link's target
as it is, and reads, prints and logs no continuation token. In a form name, <list> is "issues" for
GET /api/v2/issues, the largest list, and "project" for GET /api/v2/projects/{key}/issues of -project.

-out gets summary.json and report.md as each phase ends, after each wait for a quiet database, after
each reading of the pages of issues and after the wait for its autovacuum. It also gets
table-counters.tsv, pg-stat-wal.tsv and sizes.tsv. The names in parentheses below are fields of
summary.json. The run has seven steps.

1. The preflight, before any timing. It counts by SQL the issues of each project that the caller
   sees, and reads the caller's first page of each list at limit=250. It chooses the values of the
   filters of step 5 from the database (filters) and counts the keys of each filtered group, the
   limited caller's two among them (counted_before_timing). It reads the rows of issue_list_times and
   its size with its index and TOAST, beside the count of issues (issue_list_times), and does so again
   after step 6. It stops unless:
     * each first page's total equals its SQL count and, with -expect-total, the largest list's equals
       that too (178,440 on the seed of the Job, with -project P01);
     * issue_continuation_keys.keys is compressed by lz4 (issue_continuation_keys_compression), since
       another compression would time another write;
     * the limited caller may read fewer issues of the largest list than it may not (limited_caller);
     * unread=true and claim=unclaimed each keep less than the whole list, and q= keeps at least one
       in ten of its list's issues, since a rare word would time a short list;
     * with -expect-total, each filtered group holds more keys than its limit, since its first pages
       would otherwise make no continuation. route_status=no_holder on the project's list alone may
       hold fewer: it holds 233 keys of the seed. Without -expect-total, as on a copy of production's
       data, the run names the short groups (groups_too_small) and goes on.

2. The quiet gate, before the first timed request. The run waits until 30 reads in a row, 1 s apart,
   see no backend of the database active in pg_stat_activity but its own; a read that sees one starts
   the count again. Each later gate takes 5 reads. 30 reads see a loop that issues a statement of a
   few hundred milliseconds every few seconds. After a reset Dispatch's own loops can still be
   catching up on the seed, and a phase timed beside them measures them too: seed-finish waits for
   the outbox, the block-index backfill and the search windows alone, and box-busy reads the whole
   node's /proc/stat, which a Job shares with other pods. The gate reads as the database's owner,
   which sees the state and the statement of each backend of its own role, so Dispatch must connect
   as that role. It keeps the first 80 characters of a statement, cut before its first quote or
   dollar quote, so it reads no literal, and Dispatch sends its values as parameters, which the text
   names $1 and the like.
   The run says that it waits at its first read and then at most once a minute. -quiet-wait bounds all
   its waits together (quiet_wait_bound_s). A database still busy then ends the run with no verdict,
   naming the statements still active. quiet_waits and report.md name each wait: the phase it came
   before, when it started, how long it took, its reads, and the last active statements it saw, with
   when.

3. The timed phases of the largest list, and after its groups below those of the project's list:
     first-<list>       200 first pages with continuation=true
     second-<list>      the 200 second pages that their links name
     walk-<list>        a new continuation, read to its last page
     last-<list>        that last page's link, 200 times
     first-issues-rank  of the largest list alone: 200 first pages with sort=rank, each of which keeps
                        the list in the one board order
   first-, second- and last- each start once the gate passes. A continuation lives 15 minutes, which
   the client refuses to cross, and a phase must start at least 5 minutes before the one that it reads
   expires (200 requests within the read limits take about 200 s at most). Where the database goes
   quiet later than that, the run makes the continuations again outside the judged groups, by 200
   first pages (fresh-first-<list>) or a new walk, and waits again, so no phase times an expired list
   (lists[].renewed).
   Between the gate and the first request of a first- group, the run reads relpages and relallvisible
   of issues in pg_class (issues_visibility, and a line of report.md): how much of the heap an
   index-only scan finds all-visible. On the seed's copy the first phases read the heap as the seed's
   vacuum left it, since Dispatch's boot updates only the issues whose task progress has drifted, and
   the seed holds none.
   It reads pg_stat_wal before the first pages and after them, once the server's backends have flushed
   (11 s): pg-stat-wal.tsv, lists[].wal_bytes_first_pages, and first_page_group_wal for the rank group
   and the dirty groups. After each 50 requests it reads pg_total_relation_size of the two
   continuation tables (sizes.tsv, tables_size_at_peak). One counter counts the requests of both
   callers, the filtered ones among them, from the end of the preflight.
   Autovacuum is on, with the settings that migration 20261221144802 gives issues
   (autovacuum_vacuum_scale_factor 0, autovacuum_vacuum_threshold 100). An autovacuum of issues that
   runs is another backend, which the gate waits for. No manual VACUUM of any table comes before
   step 6.

4. The dirty group of each list, after its other groups: first-<list>-dirty10, 200 first pages on a
   heap a tenth of whose pages are dirtied and not vacuumed, the state that production's writes leave
   between two autovacuums. The run turns autovacuum off on issues alone, sets the event append's
   columns (last_seq, last_event_at, last_event_at_seq and updated_at) to themselves on one row of
   each page whose block number, the first part of the row's ctid, is a multiple of 10, and runs
   analyze on issues. It keeps the pages and the rows updated (issues_visibility), and ends with no
   verdict, naming the shares, unless the update dirtied 9% to 12% of the pages and at least 9% are
   then not all-visible. After the gate it sends the group, and then puts autovacuum back, also where
   the group or a statement of it failed.
   After the project's group it measures one autovacuum of issues from that state. It sets
   log_autovacuum_min_duration to 0 on issues before it puts autovacuum back, reads autovacuum_count
   every 5 s until it rises, for at most 10 minutes, and then resets that setting. issues_autovacuum
   and report.md hold when the autovacuum started (last_autovacuum), how long the wait took, both
   counts and the pages after it; its elapsed time is in its line of the PostgreSQL log. A wait that
   reaches 10 minutes is recorded (timed_out) and fails nothing.

5. The filtered groups: 50 first pages with continuation=true each, after the gate and a reading of
   the pages of issues (filtered_groups[].issues_pages_at_start), at limit=250 unless another is
   named. For each list, with sort=status and with sort=rank, filtered-<list>-<sort>-<filter>:
     open             open=true
     label            label= of the label that most issues hold
     priority         priority= of the level, 0 to 3, that most issues resolve to by the route's totals
     priority-none    priority=none
     priority-every   every level and none, which keeps every issue
     priority-levels  every level without none
     advances         advances= of the priority whose list holds the most issues by the route's totals
     advances-own     the same with own=true
     advances-every   advances=none&advances=any, which keeps every issue
     advances-any     advances=any
     updated, updated50, updated10
                      updated_from of the times that keep nine in ten, one in two and one in ten
                      issues (percentile_disc 0.1, 0.5 and 0.9 of updated_at)
     closed, closed50, closed10
                      closed_from of the first close, which keeps every closed issue, and of the times
                      that keep one in two and one in ten of all issues
     updated-label and so on
                      each of those six with that label=
     updated-to       updated_to of the time that keeps one in two issues
     closed-to        closed_to of the time that keeps one in two closed issues
     route-no-holder  route_status=no_holder
     q                q= of -title-word
     open-asks, unread, claim-takeable, claim-unclaimed, roots
                      the Board's open_asks=true, unread=true, claim=takeable, claim=unclaimed and
                      roots=true
   Then:
     * both lists with no filter, with sort=-status and sort=-rank
       (filtered-<list>-<sort>-desc-unfiltered);
     * ancestor= of the root of the largest subtree, on the largest list and on the list of the root's
       project (filtered-root-project-<sort>-ancestor), with sort=status and sort=rank;
     * on the largest list with sort=status, key= of 250 issues at limit=50, and the filters that a
       list without continuation=true reads by walking the parent chain: route_status=no_holder with
       that priority= and with that advances= at limit=50, pinned=true with each at limit=5, since the
       seed pins 40 issues for its caller, and that ancestor= with each;
     * with a limited caller, that priority= and priority=none on the largest list as that caller
       (filtered-limited-<filter>).
   A first page with no answer in 2 minutes counts against its group, which stops at its second, so a
   form that never answers costs the run 4 minutes. filtered_groups gives each group's caller, limit,
   keys (the largest total that its first pages answered), each total that they answered (totals), the
   keys counted before the timing (keys_before_timing), and its first pages: sent, unanswered, those
   that made a continuation (continuations), and those that made none though the count or their own
   total is above the limit (unlinked).
   After each group of a time window, and of a filter that walks the parent chain, the run sends the
   request once without continuation=true (total-<form>) and keeps its total
   (total_without_continuation). That list reads a window from issues and those filters from the
   parent chain, where a continued list reads issue_list_times and the stored membership.
   Last, for each updated_from and closed_from filter, alone or with the label, whose sort=status group
   on the largest list holds at least half of its issues: filtered-issues-status-<filter>-dirty10, the
   same group with autovacuum off on issues and a tenth of its pages dirtied, as in step 4.

6. What the server's own executions read, outside every timed sample: for each list, one second page
   and one last page of a new continuation (measure-walk-<list>, then measure-second-<list> and
   measure-last-<list>). That walk must read each key of the preflight's total once, in as many pages
   as the timed walk, and reach distinct second and last pages where the list has more than two.
   A page's window is a settled reading, the one request, and a settled reading. A settled reading is
   two reads of pg_stat_user_tables and pg_statio_user_tables 11 s apart that agree, each after
   pg_stat_clear_snapshot(). For the window the run turns autovacuum off on the two continuation
   tables and then puts it back. Each try first runs vacuum (analyze) on both as their owner, outside
   any transaction, so that no vacuum or analyze is pending on them, and opens the window when the
   boundary of the maintenance lease's duty_passes row (suggestion-outcomes/60000000000) moves.
   A window is measured again, at most three times in all, where that boundary moved again, the lease's
   advisory lock was held at a read (pg_locks), the last two readings disagree, n_tup_del of either
   table moved, or a vacuum or an analyze of either ended, since each counts the blocks it read. The
   run ends with no verdict after the third, and where the vacuum itself fails.
   A page's reads of a table are its rows (seq_tup_read plus idx_tup_fetch) and its bytes (the blocks
   hit and read of the heap, its indexes, its TOAST table and the TOAST index, 8,192 bytes each).
   table-counters.tsv holds every reading. Before any window, after the largest list's dirty group, the
   run reads the size of the largest continuation: with its header and every column of its key rows,
   its keys alone, its key rows and its largest key row (largest_continuation).

7. The judge, over the lines of -log, grouped by form. Each percentile is by nearest rank, as
   accesslog's. It fails the run on any of these:
     * one of the nine groups first-, second- and last- of either list, first-issues-rank,
       first-issues-dirty10 and first-project-dirty10 without exactly 200 answers, each of status 200,
       or with p95 over 300 ms or p99 over 1 s of elapsed_ms;
     * one of the five of them that hold first pages where fewer than 200 made a continuation (a 200
       with a rel="next" link), counted before any renewal (continuations_made), since a renewal makes
       the second pages' continuations again;
     * the growth of a list: its last page reads over two key rows more of issue_continuation_keys than
       its second page, or more bytes by over one chunk row (the largest key row, as the whole
       8,192-byte blocks that it fills). The verdict names each page's rows and bytes of both tables;
     * a page of status 200 that does not answer the total known before the timing, or as many issues
       as its place gives, min(limit, total - place). The verdict names the first such page and their
       number (wrong_pages);
     * a filtered group, whatever its list's size, with a first page of another status than 200, more
       than one total or an unlinked first page, or whose access lines do not account for the first
       pages that it sent, naming both counts: one line for each answered page, and one or none for a
       page that the client gave up on, since the server writes a line when its handler ends;
     * a filtered group with an unanswered first page, or one that holds more keys than its limit or
       has an unanswered page and is over that p95 or p99. A group counted at one page or fewer whose
       first pages all answered as few is shown, and not held to the times;
     * a group whose request without continuation=true answered another total, or none;
     * a reading of issue_list_times with other than one row for each issue.
   The judge needs both windows of each list, settled and each with a row read of both tables, which
   every later page reads. Partial, unsettled or unmoved counters are no pass: the run ends with no
   verdict.

The judge also names the checkpoints that ran while a group's requests did (judge.groups[].checkpoints,
and a list under the verdict's table). They judge nothing, so p95 and p99 count every page. -pg-log-dir
takes them from the log's "checkpoint starting" and "checkpoint complete" lines. -checkpoint-poll,
for a database whose log is not on this machine, reads checkpoint_time of pg_control_checkpoint() and
num_done of pg_stat_checkpointer (PostgreSQL 18) every 2 s on a connection of its own, from the run's
start to the judge. Its spans state possible overlap, not exact intervals (checkpoint_poll):
  * pg_control takes a checkpoint's start only once it completes. So each new value is a checkpoint that
    started then and completed between the start of the previous read and the end of this one.
  * Each read takes pg_control, whether the checkpointer sleeps, num_done and pg_control again, and
    repeats the last three while the two values of pg_control differ, so no checkpoint completed while
    the count was read. The counts are compared from the poll's start.
  * The checkpointer counts a checkpoint only after it writes pg_control and recycles WAL, so num_done
    can trail pg_control for several reads. It reports the count before it sleeps in its main loop
    (wait_event CheckpointerMain in pg_stat_activity), so a read that finds it asleep counts every
    checkpoint that it shows. The anchor is the newest checkpoint shown at the last such read whose
    count the shown and marked checkpoints account for. Checkpoints run one at a time, so any later one
    started after the anchor completed.
  * Where num_done rose by more than the new values account for, a checkpoint completed between two
    reads unseen, and the span from the anchor to this read is marked.
  * Only a superuser or a member of pg_read_all_stats sees that wait_event. Any other login's poll never
    settles.
  * At the judge the poll waits until the anchor started after the last group, for at most three
    checkpoint_timeout periods; an idle period alone proves no completion. A poll that ends unsettled
    sets judge.checkpoints_unsettled and marks possible overlap from the anchor on, or from its start
    where no read succeeded.
  * Each connect and read has a deadline, and every exit stops the poll before its connection closes.

The verdict's last line on stdout is "continuation-judge: PASS" or "continuation-judge: FAIL: <why>".
A run that ends without that line gave no verdict, and exits 1 too.
A list that is not whole ends the run at once with a failed verdict, which says what was wrong and names
each group that read wrong pages before it: a walk whose keys or pages are not the list's, a page of a
walk of another status than 200, a page of status 200 that holds no items with a total or an issue with
no key, and a group of which no first page links on. So does a wrong page that no group times: one of a
walk, one that plans or counts a group, and one whose reads are measured, before its counters are read
again. Such a page is held to the issues that its place leaves of its list's total or, where only the
server knows a filter's total, of the total that it answers.

SIGTERM and SIGINT cancel the run and put the autovacuum settings back over new connections with bounded
deadlines, since a cancelled query can close its own. The run ignores SIGPIPE, so the end of its
output's reader does not end it before it has put them back.`
