package cireconcile

import "time"

// counts is what one pass did, as its one log line reports it.
type counts struct {
	// paced says the requests of this count are paced by the pass's pause (Reconciler.pace): a
	// pass's are; the verify loop's, which answers a listener waiting on it, are not, and wait for
	// the loop's own starts instead, which every answer it runs at once shares (paceVerify).
	paced bool
	// marks says the pass runs beside a listener that marks records (besideMarks), as the marks
	// this process has read of the bucket stood once the pass's own read of them ended (readMarks),
	// which decides which heads it waits on, which it reads again at once and which a record
	// carries. marksRead says the pass's own read of the marks succeeded; a pass whose read failed
	// runs on what the process's reads before it found, and on the older listener's rule, clearing
	// no stamp, where none has succeeded yet.
	marks     bool
	marksRead bool
	// unread counts the heads the pass took up (unreadHeads): the open pull request heads an
	// event left unread for CI, and beside the older listener, where the process knows which
	// listener ran in the last hour, every open head it took up, stamped or not. recorded counts
	// those of them whose record carried them already, which the pass stamps with no GitHub read,
	// and heads those it read from GitHub whole.
	unread   int
	recorded int
	heads    int
	// restRequests counts the REST reads the pass sent. queries counts the GraphQL queries it sent
	// GitHub for the CI rollups of the heads a process's first pass takes up (readRollups), which
	// that read's own line reports rather than the pass line. The pass paces each of both (pace).
	restRequests int
	queries      int
	// records counts the records the pass changed, one for each head a write of the pass changed
	// the record of: a head's runs, suites and statuses all write the one record cistore.Key names.
	records int
	// failed counts the heads whose read failed, which the pass reads again after a wait, and
	// gaveUp the heads it stamped though it could not read them, a failure no later read mends
	// (permanentVerifyFailure).
	failed int
	gaveUp int
	// waiting counts the heads the pass read whose record carries nothing after the read -- no
	// webhook writes it, as for a fork's head, or it holds no check run -- and whose answer stamped
	// nothing, which it left unread to read again (waits.go). answered counts those whose record
	// carries nothing after the read but whose answer shows later CI reaching the head without a
	// read, so the pass stamped them (takeUpHead, stampAnswered): beside a listener that marks
	// records, an answer that holds no check run, suite or status at all is one. held counts the
	// heads it left out of this pass because they wait still.
	waiting  int
	answered int
	held     int
	// deadline says the pass's own bound ended it, so the heads it did not reach are the next
	// pass's to take up.
	deadline bool
	// runCalls counts the calls the pass made of GitHub for CI-results runs (readCIResultsRuns):
	// each page of a listing of one workflow's runs of one repository, each read of one run, which
	// sends several requests that restRequests, a head's requests alone, does not count, and each
	// listing of the jobs of a run GitHub held queued past CIResultsQueueLimit (abandonedRun). The
	// pass paces each of them (pace). runPages counts the pages alone.
	runCalls int
	runPages int
	// runsListed counts the completed CI-results runs the pass listed: a run that the hour's listing
	// (readRecentRuns) and the sweep or the listing from the watermark (readRunsOf) both list in one
	// pass is counted by each. runsRead counts those of them whose latest attempt no read was
	// recorded of, which it read (delivery.CIResults.Read). Of the runs read, runsRecorded is those
	// whose read recorded the run's results, runsRefused those whose read refused the run and
	// runsPending those GitHub had not completed; a run another reader recorded in between is none
	// of these. runsFailed counts the runs whose read failed, those whose record of a read the pass
	// could not ask for and those queued past CIResultsQueueLimit whose jobs it could not list, and
	// runsCapped the runs no read was recorded of that the pass left unread once it had read
	// CIResultsReadsPerPass: each waits for the next pass. runsAbandoned counts the runs it moved
	// past unread because GitHub left them queued with no job, and runsNotFound those it moved past
	// because GitHub answered 404 for the jobs of one it left queued (abandonedRun), each time a
	// listing lists one.
	runsListed    int
	runsRead      int
	runsRecorded  int
	runsRefused   int
	runsPending   int
	runsFailed    int
	runsCapped    int
	runsAbandoned int
	runsNotFound  int
	// firstHead and lastHead are the first and the last head the pass read from GitHub, kept as the
	// head's own parts and spelled `owner/repo#number` for the line alone (report).
	firstHead headName
	lastHead  headName
}

// headName is one head as the pass's line names it: the repository in the casing GitHub itself
// gives it, and the pull request's number.
type headName struct {
	owner  string
	repo   string
	number string
}

// String is the name the line carries, and "" for a head the pass never marked, which is what
// a pass that read no head at all reports.
func (n headName) String() string {
	if n.number == "" {
		return ""
	}
	return n.owner + "/" + n.repo + "#" + n.number
}

// mark records one head the pass read from GitHub, which the line names when it is the first or
// the last of them.
func (c *counts) mark(head pullHead) {
	name := headName{owner: head.owner, repo: head.repo, number: head.number}
	if c.firstHead.number == "" {
		c.firstHead = name
	}
	c.lastHead = name
}

// report writes the one INFO line a pass logs. Its records and rate limit fields keep their names:
// an alarm counts a pass's records and its rate limits by them.
//
// The line says what the pass took up and what that cost GitHub: the heads it took up
// (heads_unread, counts.unread), how many of them the webhooks had recorded already
// (heads_recorded) and how many it read from GitHub (heads), the first and the last of those
// (first_head, last_head), the requests it sent for them (requests), the records it changed
// (records), the heads whose read failed and wait to be read again (heads_failed), the heads whose
// record carries nothing after their read and are left to be read again (heads_waiting), the heads
// a read stamped though their record carries nothing, because its answer shows that later CI
// reaches them without a read (heads_answered, takeUpHead), which heads_waiting does not count,
// the heads it left out because they wait still (heads_held), the heads it gave up for a failure
// no later read mends (heads_given_up), whether it ran beside a listener that marks records
// (listener_marks), whether its own read of the bucket's webhook marks succeeded (marks_read),
// whether its own bound ended it (deadline_reached) and how long it took. heads_answered is in the
// line alone, and ci_reconcile_passes gets no column for it, as it gets none for heads_waiting.
// Then the pages of the listings of CI-results runs it asked GitHub for once the heads were taken
// up or had spent their share of its bound (CIResultsShare) (ci_results_run_pages), the completed
// runs those listed
// (ci_results_runs_listed), those it read because no read of their latest attempt was recorded
// (ci_results_runs_read), and of those the reads that recorded the
// run's results (ci_results_runs_recorded), refused the run (ci_results_runs_refused), found it
// not completed (ci_results_runs_pending) or failed (ci_results_runs_failed), the runs it left
// unread once it had read CIResultsReadsPerPass (ci_results_runs_capped), and the runs it moved
// past because GitHub left them queued with no job (ci_results_runs_abandoned) or answered 404 for
// the jobs of one it left queued (ci_results_runs_not_found). These stay in the line alone, and
// ci_reconcile_passes gets no column for them: each read is recorded once, with its outcome, in
// spec_check_run_reads, and a column would change the passes routes' documents (both OpenAPI
// documents' PassCounts) for counts the line already carries. Last, what this process's
// verify loop spent on the listener's read requests since the line before (read_requests_read,
// read_request_requests). Read requests another process answers are on that process's verify
// lines ("ci verify read a held head from GitHub", requests). A process that answers read requests
// and runs no pass writes no pass line, so each answer's requests are also on its own INFO line.
// The hourly check of the App's installations (checkApp) is counted in the rate reading under
// ci_reconcile, not in this pass line.
func (r *Reconciler) report(c *counts, at *stop, took time.Duration) {
	attrs := []any{
		"heads_unread", c.unread,
		"heads_recorded", c.recorded,
		"heads", c.heads,
		"records", c.records,
		"rate_limited", at != nil,
	}
	if at != nil {
		attrs = append(attrs, "rate_limit_scope", at.scope, "rate_limit_until", at.until.UTC().Format(time.RFC3339))
	}
	attrs = append(attrs,
		"requests", c.restRequests,
		"heads_failed", c.failed,
		"heads_waiting", c.waiting,
		"heads_answered", c.answered,
		"heads_held", c.held,
		"heads_given_up", c.gaveUp,
		"listener_marks", c.marks,
		"marks_read", c.marksRead,
		"first_head", c.firstHead.String(),
		"last_head", c.lastHead.String(),
		"deadline_reached", c.deadline,
		"duration", took.String(),
		"ci_results_run_pages", c.runPages,
		"ci_results_runs_listed", c.runsListed,
		"ci_results_runs_read", c.runsRead,
		"ci_results_runs_recorded", c.runsRecorded,
		"ci_results_runs_refused", c.runsRefused,
		"ci_results_runs_pending", c.runsPending,
		"ci_results_runs_failed", c.runsFailed,
		"ci_results_runs_capped", c.runsCapped,
		"ci_results_runs_abandoned", c.runsAbandoned,
		"ci_results_runs_not_found", c.runsNotFound,
		"read_requests_read", r.readRequestsRead.Swap(0),
		"read_request_requests", r.readRequestCalls.Swap(0))
	r.Logger.Info("ci reconcile pass", attrs...)
}
