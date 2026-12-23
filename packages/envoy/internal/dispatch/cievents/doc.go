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
//   - record.go reads a head's record (Read): its runs, suites and the attempt each run is placed in,
//     whether the record knows the head, and the gaps that keep a name from reading as passed
//     (Head.Missing, Head.Touched), among them a suite short of its newest attempt's runs (Suite.Short).
//   - repair.go is the repair step (RepairStep), which the delivery reconcile's pass runs: it reads
//     the view ci_repair_needs, and for each object a later event proves owed and due by the
//     intake's cutoff it reads the one object from GitHub and publishes the answer on the CI lane
//     (internal/dispatch/lanerepair), where the intake applies it. It writes none of the record;
//     its one write is the check-state mark of a head a need gave up at.
//     repair_readers.go holds the reader of each object kind (Readers).
//   - window.go is the merge window's view of a head's record (WindowView, WindowChecks): each
//     required check judged as GitHub's required check judges it, every other name by the
//     selection (cichecks.Select), and a name a gap touches unread.
//
// Every row keeps the facts the repair reads its due times from (first_stored_at, the delivery and
// message times, the newest read's time, status and phase), and the stream position of the message
// whose state it holds, as an (epoch, sequence) pair. A stub row holds those facts alone, of a read
// about an object the record lacks.
package cievents
