-- replaces: 20261205141619_merge_window_queues.up.sql sha256:4a767872ffa3de1cbec733bd16479eda4342e46bd2a332acbe6ebf76d9c58209
-- 20261205141619_merge_window_queues.up.sql
--
-- The merge window's merge queues: each repository's merge queue as the reconcile's last read of
-- it found it, which the window's queue cap counts and the tail removal's plan reads.
--   repo       the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   read_at    when that read began.
--   entries    the queue's entries, front first, as a JSON array of objects: number, the pull
--              request the entry names (absent where GitHub named none); head, that pull
--              request's head as the entry names it; position and state, the entry's place and
--              its MergeQueueEntryState as GitHub answered them (QUEUED while GitHub builds no
--              merge group for it); group, the entry's head commit, the merge group GitHub builds
--              for it (absent while it builds none); and against_held, true where a client put
--              the entry in the queue against a held verdict: the check the window posted at head
--              (merge_window_verdicts) was a failure when a read first found the entry there, and
--              the later reads keep that while the entry stays at that head.
-- A repository with no row has had no read of its queue recorded, which the window holds as its
-- queue not read, never as an empty queue, as it holds a row older than the repository's last
-- complete read or than its bound on GitHub's facts.
--
-- No trigger: the queue read writes every read here, and a notify would wake the evaluator for a
-- read that changed nothing. A change of the queue the window's verdicts read notifies through the
-- tables the same read writes (pull_request_window_facts and merge_window_merge_groups).
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one (internal/dispatch/store/README.md,
-- "A migration must leave the release before it able to read and write the schema").
-- replaces: 20261205141619_merge_window_queues.up.sql sha256:9228adefcbc8e72273e96b0231541d820669fd967dff8424a588568ca4f1c725
create table merge_window_queues (
    repo text primary key,
    read_at timestamptz not null,
    entries jsonb not null
);
