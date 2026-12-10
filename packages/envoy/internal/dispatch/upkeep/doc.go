// Package upkeep applies committed search marks and prepares the search state for a new fleet.
//
// `internal/dispatch/upkeep` enqueues changed issue text and applies coverage changes after the
// writer commits.
// The mark triggers record work in `search_upkeep_marks` in the writer's transaction and notify
// `dispatch_upkeep`, which Postgres delivers at commit.
// An `issue_text` mark records the title and primary document version the write left;
// `issue_item` asks for a new issue coverage class after a change to its vector or queue row.
// `count` and `window` marks carry signed changes from statement transition tables.
// The worker and coverage read use only these four sources (`OwnSources`); neither reads nor
// removes `keyword` marks.
//
// After admission, one process takes the renewable `search-upkeep` hold on the lease pool
// (`duty.TryHold`, 15 s TTL, 5 s renewal, 2 s margin).
// It wakes on `dispatch_upkeep` and checks once a second even without notifications.
// With the gate on it selects up to 500 visible committed marks to start a batch, in id order
// through the source index.
// It locks the affected issue owners and slots, then rereads each issue's marks so a write that
// committed before the lock is included and a later write waits.
// Every writer uses `search_upkeep_slot` to choose its slot; a transaction that already updated a
// slot under its own transaction ID holds it until commit and does not update it again.
// It uses the recorded title and version markdown to reconstruct each text, preferring the copy
// in `search_upkeep_mark_texts` if a later write replaced or removed the version.
// The version trigger takes the owning issues' slots without locking the artifact row.
// If a primary artifact moved while the trigger waited, it also takes the destination's slot
// before recording the version change.
// The worker records each changed hash in `search_upkeep_enqueues` under the original write's
// transaction id, queues the new text or reuses an already stored matching vector, and notifies
// `dispatch_embeddings` if it queued any text.
// A later mark for the same issue can replace the queued text before the batch commits; each owed
// change still has its own enqueue record.
// The decision for an issue is the pure `PlanIssueQueue`, over the marks, start state and current
// text that `ReadIssueTextStates` reads; the load test's pending count at the head calls both
// without texts or locks, so it counts what the worker would leave queued.
// The worker recomputes affected issue classes, adds the signed changes to the base counts, and
// deletes the applied marks in the same transaction.
// It also deletes any `issue_item` marks its own queue writes left for those issues, since their
// classes already include the writes.
// It checks the activation and its hold before commit, so losing either cannot publish a batch
// from a former holder.
// A batch that found no marks and deleted no expired records or orphaned markdown rolls back
// without taking the final hold lock.
//
// The fleet gate uses `server_process_search_upkeep` and the single `search_upkeep_state` row.
// A process of this release writes its row of `server_process_search_upkeep` in the statement
// that registers it in `server_processes`; the previous release writes none, and a live process
// with no row counts as one of the previous release (`processes.Process.SearchUpkeep`).
// With the kept triggers installed, the trigger `server_processes_search_upkeep_off` fires after
// each insert into `server_processes`, once its statement has run, and a registration that left
// no row clears activation and disables marking in the same transaction.
// The worker also checks for earlier processes already live when the migration ran, and discards
// its own leftover marks while marking is off without applying them.
// The embedder stops taking new work and the coverage routes use the kept counts while the gate
// is off.
//
// Activation can start once no older process is live and `older_seen_at` is absent or at least
// 150 s old.
// The holder enables marking, then waits for the virtual transactions of client backends it finds
// open in the Dispatch database, including transactions that read at REPEATABLE READ without yet
// taking a write transaction ID, and logs how many as it starts and how long once they end.
// No other backend writes a source row, so an autovacuum worker does not delay activation, and
// neither do other databases on the same PostgreSQL server.
// With the kept triggers installed it reconciles the queue against the old pending and dead rows
// without replacing issue text that has an outstanding text mark.
// It reads the old pending rows first, in batches through `embeddings_pending` in
// (next_attempt_at, kind, id) order, since the planner cannot estimate how many rows are pending
// and plans a read of them in (kind, id) order as a walk of the primary key, which reads to the
// table's end where few are; then it reads the dead rows and the queue rows in (kind, id) order.
// A write that moves a row behind the first read's cursor came after marking began, and its mark
// or its queue write carries the row.
// It skips that reconciliation on the contract schema and keeps the existing queue rows.
// It fills the stored-window age index if needed, then sets the base counts and issue state from
// a single snapshot, removes numeric marks included in that snapshot and records `activated_at`
// in the same transaction.
// Issue marks remain for the worker, and numeric marks from later writes remain outside that
// snapshot.
// A new older registration while the kept triggers stand can stop activation; the next attempt
// starts again with marking.
// Without the kept triggers, an older registration is unsupported and logged, not a reason to
// switch to an absent old read path.
//
// This release expands the schema: the previous release's enqueue and coverage triggers keep
// doing their work, and the new worker keeps separate state.
// The next release's contract step drops the old triggers, functions, coverage tables and
// embedding queue fields after the previous release is gone.
// `internal/dispatch/store/kepttriggers/drop.sql` is the exact drop list used by tests and
// replay; it is not run at boot.
// The new mark and truncate triggers, keyword and block-index triggers,
// `embeddings.pending_since` and `server_process_search_upkeep`, which the fleet gate still
// reads, stay.
package upkeep
