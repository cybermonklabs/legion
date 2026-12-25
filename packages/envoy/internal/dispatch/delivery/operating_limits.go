package delivery

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("attributionCandidateBound", attributionCandidateBound, "Maximum number of ranked issue candidates that pull request attribution reads for repository resolution."),
	oplimit.Duration("intakeHoldTTL", intakeHoldTTL, "Length of a delivery intake's hold after it takes or renews the hold, measured by the database clock. If the holder dies, a standby can take the hold on its next try after the lease expires."),
	oplimit.Duration("intakeHoldRenew", intakeHoldRenew, "Interval between renewals of a delivery intake's hold. The holder checks at the same interval that the durable consumer still delivers to it."),
	oplimit.Duration("durableBindInterval", durableBindInterval, "Interval between attempts by a standby delivery intake to take the hold for its durable consumer and then take over that consumer."),
	oplimit.Count("resultsComparisonSendsPerHour", ResultsComparisonSendsPerHour, "Most GitHub REST sends in any sliding hour that the results reads' comparison misses make across every Dispatch process (the results_comparison allowance), token requests, pages and retries included."),
	oplimit.Count("resultsRepairSendsPerHour", ResultsRepairSendsPerHour, "Most GitHub REST sends in any sliding hour that the delivery reconcile's re-reads of unread results facts and the history fill make together across every Dispatch process (the results_repair allowance)."),
	oplimit.Count("writerFactReads", WriterFactReads, "Most GitHub reads of results facts that one intake event or one result write makes; the facts past it are stored unread with the reason read_bound."),
	oplimit.Count("settleRounds", SettleRounds, "Most rounds of one settle of an issue's results facts, each of which reads the facts the store-only results reader reports missing."),
)
