// Package cievents is Dispatch's CI record, written only from CI-lane messages (INFRA-3663, plan
// plan-ci-from-events, W2-E1 to W2-E4): the GitHub deliveries the listener publishes on the lane,
// and the repair and backfill answers Dispatch publishes there. The CI-lane intake
// (internal/dispatch/delivery) applies each message with the handlers of its kind (handlers.go)
// inside one transaction a batch; this package holds those handlers and the reader of the record.
//
//   - runs.go is the check_run handler (CheckRunHandler, effect ci_check_run): one ci_check_runs row
//     a check run, keyed by GitHub's check-run id, ordered by cievidence.CompareRun, so the record
//     holds the source's order of a run's states, never the order they arrived in. A repair answer is
//     ordered as a read answer with its boundary, the stream's (epoch, sequence) when the read began.
//   - jobs.go is the workflow_job handler (WorkflowJobHandler, effect ci_workflow_job): one
//     ci_workflow_jobs row a job, its latest state, never deleted.
//   - record.go reads a head's record (Read): its runs, whether the record knows the head, and the
//     gaps that keep a name from reading as passed (Head.Missing, Head.Touched).
//   - repair.go is the repair step (RepairStep), which the delivery reconcile's pass runs: it reads
//     the view ci_repair_needs, and for each object a later event proves owed and due by the
//     intake's cutoff it reads the one object from GitHub and publishes the answer on the CI lane
//     (internal/dispatch/lanerepair), where the intake applies it. It writes no table.
//
// Every row keeps the facts the repair reads its due times from (first_stored_at, the delivery and
// message times, the newest read's time, status and phase), and the stream position of the message
// whose state it holds, as an (epoch, sequence) pair. A stub row holds those facts alone, of a read
// about an object the record lacks.
package cievents
