// Package cievents is Dispatch's CI record, written only from CI-lane messages: the GitHub
// deliveries the listener publishes on the lane,
// and the repair and backfill answers Dispatch publishes there. The CI-lane intake
// (internal/dispatch/delivery) applies each message with the handlers of its kind (handlers.go)
// inside one transaction a batch; this package holds those handlers and the reader of the record.
//
//   - runs.go is the check_run handler (CheckRunHandler, effect ci_check_run): one ci_check_runs row
//     a check run, keyed by GitHub's check-run id, ordered by cievidence.CompareRun, so the record
//     holds the source's order of a run's states, never the order they arrived in. A repair answer is
//     ordered as a read answer with its boundary, the stream's (epoch, sequence) when the read began.
//   - suites.go is the check_suite handler (CheckSuiteHandler, effect ci_check_suite): one
//     ci_check_suites row a suite, ordered by GitHub's updated_at, then status rank (suite_order.go),
//     with the newest workflow-run attempt the record held when it stored the suite completed.
//   - workflow_runs.go is the workflow_run handler (WorkflowRunHandler, effect ci_workflow_run): one
//     ci_workflow_runs row an attempt, keyed by the run's id and its run_attempt, the first start
//     kept and the newest 100 attempts of a run.
//   - jobs.go is the workflow_job handler (WorkflowJobHandler, effect ci_workflow_job): one
//     ci_workflow_jobs row a job, its latest state, never deleted.
//   - head_locks.go locks the pull requests at the commits of the CI rows a transaction writes, and the
//     merge groups and the stagings of those commits, before the first of those rows. A write of one of
//     them locks it, then the CI rows of its commits, and a CI row's stamp locks those of its commit
//     (store.RowSecurityClasses, the targets of ci_check_runs), so the locks taken here are that
//     stamp's: current and former heads, heads read through a fork, retained heads, merge groups and
//     stagings. Each alternative of the stamp's predicate is a union arm of
//     its own, because no index serves them as one predicate and each commit would then read every pull
//     request of its repository. A stored row keeps its repository and takes a message's commit where it
//     holds none, so every repository of an object is paired with every commit of it. A head that
//     reaches a commit after the locks are taken can still deadlock with the transaction, which then
//     rolls back whole and is delivered or replayed again.
//   - record.go reads a head's record (Read): its runs, suites and the attempt each run is placed in,
//     whether the record knows the head, and the gaps that keep a name from reading as passed
//     (Head.Missing, Head.Touched), among them a suite short of its newest attempt's runs (Suite.Short).
//     ReadHeads reads many heads with the same statements, each looking up one head at a time: their
//     `offset 0` keeps the planner from reading a whole table once many heads are asked. laneGapRules
//     tests the state, the event and the age outside its search by commit, since a partial index holds
//     the rows that pass them, and the planner would otherwise read all of those rows for each head.
//   - record_evidence.go reads the part of a head's record that a review waits for (ReadEvidence), in one
//     statement, for a transaction in which the statements of ReadHeads would each have their own snapshot.
//   - repair.go runs the bounded repair in the delivery reconcile pass (RepairStep.Run).
//     It reads an object only when the record proves it incomplete (ci_repair_needs) or its
//     unapplied copy is known lost, and publishes the answer for the intake to apply.
//     repair_needs.go chooses the objects that the record owes, repair_needs_read.go reads them,
//     repair_looks.go chooses the commits whose needs a pass reads and keeps each look,
//     repair_gave_up.go reports those that the repair gave up on, and repair_gap_reads.go starts and
//     ends the reads after a recorded gap. repair_loss.go and repair_receipts.go recover lost copies,
//     repair_groups.go the commit statuses together, and repair_lists.go the other objects by GitHub's
//     lists. repair_outbox.go keeps each answer until it is published. repair_readers.go holds the
//     reader of each object kind (Readers). repair_budget.go decides which read goes next and how many
//     fit, repair_limits.go holds each installation's requests and pace, and repair_installations.go
//     finds the installation of each repository and reports what is owed. repair_turns.go is an
//     installation's one loop of reads, and repair_passes.go holds the limits across passes.
//     repair_stream.go stops the reads before the stream of the answers is full.
//   - window.go is the merge window's view of a head's record (WindowView, WindowChecks): each
//     required check judged as GitHub's required check judges it, every other name by the
//     selection (cichecks.Select), and a name a gap touches unread.
//
// Facts keep the stream position of the message whose state they hold, as an (epoch, sequence)
// pair. A stub row holds the facts of a read about an object the record lacks.
package cievents
