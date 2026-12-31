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
//   - jobs_log_owed.go is the second workflow_job handler (JobLogOwedHandler, effect
//     ci_job_log_owed): a job that completed failed or timed out, or whose refusal receipt (an
//     `if: always()` step named "github-rate-refusals <n> whole|lost" or "... unknown") counts a
//     refusal, says lost or says unknown, owes one download of its log; a job cancelled after a step
//     ran with no receipt owes an unread line and no download (ci_job_logs_owed.download false).
//     joblogrefusals.Reader reads the rows.
//   - record.go reads a head's record (Read): its runs, suites and the attempt each run is placed in,
//     whether the record knows the head, and the gaps that keep a name from reading as passed
//     (Head.Missing, Head.Touched), among them a suite short of its newest attempt's runs (Suite.Short).
//     ReadHeads reads many heads with the same statements, each looking up one head at a time: their
//     `offset 0` keeps the planner from reading a whole table once many heads are asked. laneGapRules
//     tests the state, the event and the age outside its search by commit, since a partial index holds
//     the rows that pass them, and the planner would otherwise read all of those rows for each head.
//   - record_evidence.go reads the part of a head's record that a review waits for (ReadEvidence), in one
//     statement, for a transaction in which the statements of ReadHeads would each have their own snapshot.
//   - repair.go runs bounded receipt recovery in the delivery reconcile pass.
//     It reads an object only when its unapplied copy is known lost, and publishes
//     the answer for the intake to apply.
//     repair_readers.go holds the reader of each object kind (Readers).
//   - window.go is the merge window's view of a head's record (WindowView, WindowChecks): each
//     required check judged as GitHub's required check judges it, every other name by the
//     selection (cichecks.Select), and a name a gap touches unread.
//
// Facts keep the stream position of the message whose state they hold, as an (epoch, sequence)
// pair. A stub row holds the facts of a read about an object the record lacks.
package cievents
