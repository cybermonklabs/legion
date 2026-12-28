// -*- mode: Bluespec; -*-

/// The counterexamples of the red-team report on cybermonklabs/legion #14785 at 986bf66a
/// (RedTeam14785-986bf66a-report.md, "Counterexamples at the pin" 1 to 5), each as the trace that
/// reaches it in the design `before`. interest_clocks_after_test.qnt runs the same schedules on the
/// design after. Time is in units of five seconds.
module interest_clocks_before_test {
  import interest_clocks(
    DESIGN = "before", LISTENERS = Set(1), LOFFSETS = Set(0), ROFFSETS = Set(0),
    HOLD = false, SCAN_BOUNDED = true, MAX_NOW = 200, MAX_TOGGLES = 4, MAX_WEBHOOKS = 2, MAX_STOPS = 1,
    MAX_JUMP = 6, STOP_BOUND = 132,
  ).* from "./interest_clocks"

  action start(loff: int, roff: int): bool = initWith(Map(1 -> loff), roff, Map(1 -> 0))

  /// Thirty seconds pass and the listener scans both records. (A run is one helper per cycle: the
  /// Rust evaluator refuses an expression nested deeper than 128 levels.)
  run cycle: bool = tickBy(6).then(scanStart(1)).then(scanOne(1, "T")).then(scanOne(1, "C")).then(scanEnd(1))

  /// Report counterexample 1 (D1): the listener's clock is 55 s ahead. The scan after the last
  /// session left writes the ended deadline (its clock less the grace) successfully, and the reader's
  /// grace still keeps the owed read due 55 s later on its own clock.
  run d1SkewedDepartureLeavesReadsDueTest =
    start(11, 0).then(join)
    .then(scanStart(1)).then(scanOne(1, "T")).then(scanEnd(1))
    .then(resolveStart).then(resolveWrite)
    .then(claim).then(answer(false))
    .then(tickBy(1)).then(leave).then(tickBy(5))
    .then(scanStart(1))
    .then(departCapture(1, "T")).then(departWrite(1, "T"))
    .then(departCapture(1, "C")).then(departWrite(1, "C"))
    .then(scanEnd(1))
    .then(all { assert(g.endedBy.get("C") and rec.get("C").until == 5), claim })
    .expect(not(departureEndsReads))

  /// Report counterexample 2, first sequence (D2a): the subscription leaves after the scan lists it
  /// and before scanOne asks the sessions. scanOne writes nothing, the record counts as reached, and
  /// the departure loop skips it.
  run d2aSessionLeavesInsideTheScanTest =
    start(0, 0).then(join)
    .then(scanStart(1)).then(scanOne(1, "T")).then(scanEnd(1))
    .then(resolveStart).then(resolveWrite)
    .then(claim).then(answer(false))
    .then(tickBy(6))
    .then(scanStart(1)).then(leave)
    .then(scanOne(1, "T")).then(scanOne(1, "C"))
    .then(scanEnd(1))
    .then(all { assert(g.endedBy.get("C")), claim })
    .expect(not(departureEndsReads))

  /// Report counterexample 2, second sequence (D2b): Dispatch claims the record after departOne
  /// captured its revision; the departure's write then finds another revision and gives up, and the
  /// UNKNOWN answer's retry reads again.
  run d2bClaimDefeatsTheDepartureTest =
    start(0, 0).then(join)
    .then(scanStart(1)).then(scanOne(1, "T")).then(scanEnd(1))
    .then(resolveStart).then(resolveWrite)
    .then(claim).then(answer(false))
    .then(tickBy(1)).then(leave).then(tickBy(5))
    .then(scanStart(1))
    .then(departCapture(1, "C"))
    .then(claim)
    .then(departWrite(1, "C"))
    .then(departCapture(1, "T")).then(departWrite(1, "T"))
    .then(scanEnd(1))
    .then(answer(false))
    .then(tickBy(6))
    .then(all { assert(g.endedBy.get("C") and rec.get("C").until == 120), claim })
    .expect(not(departureEndsReads))

  /// Report counterexample 2, third sequence (D2c): a head webhook reads a session and pauses; the
  /// last session leaves and a scan ends the interest; the webhook resumes and writes a full lease.
  run d2cStaleWebhookRestoresTheLeaseTest =
    start(0, 0).then(join)
    .then(scanStart(1)).then(scanOne(1, "T")).then(scanEnd(1))
    .then(resolveStart).then(resolveWrite)
    .then(claim).then(answer(false))
    .then(tickBy(5))
    .then(whStart)
    .then(leave).then(tickBy(1))
    .then(scanStart(1))
    .then(departCapture(1, "T")).then(departWrite(1, "T"))
    .then(departCapture(1, "C")).then(departWrite(1, "C"))
    .then(scanEnd(1))
    .then(whWrite)
    .then(all { assert(g.endedBy.get("C") and rec.get("C").until == 126), claim })
    .expect(not(departureEndsReads))

  /// Report counterexample 3 (D2, topic resolution): the reader reads the topic record's live
  /// deadline and pauses; the last session leaves, a scan ends and prunes the topic record; the reader
  /// resumes and writes an owed canonical record with the deadline it read.
  run d23ResolutionAfterTheDepartureTest =
    start(0, 0).then(join)
    .then(scanStart(1)).then(scanOne(1, "T")).then(scanEnd(1))
    .then(resolveStart)
    .then(leave).then(tickBy(6))
    .then(scanStart(1)).then(departCapture(1, "T")).then(departWrite(1, "T")).then(scanEnd(1))
    .then(resolveWrite)
    .then(all { assert(g.endedBy.get("C") and not(rec.get("T").kept)), claim })
    .expect(not(departureEndsReads))

  /// Report counterexample 4 (D3): the listener's clock is 55 s ahead when it stores its deadline;
  /// the listener stops and the session leaves. The reader's first claim 60 s later leaves the
  /// deadline under its clamp, and the grace keeps reads due past the documented 11 minutes. Main
  /// stops these reads after 90 s, so the same calls also exceed main's.
  run d3NoScanBoundUnderSkewTest =
    start(11, 0).then(join)
    .then(scanStart(1)).then(scanOne(1, "T")).then(scanEnd(1))
    .then(resolveStart).then(resolveWrite)
    .then(stop(1)).then(leave)
    .then(tickBy(12))
    .then(claim).then(answer(false))
    .then(tickBy(120))
    .then(all { assert(g.lastDone == 0 and now == 132 and rec.get("C").until == 131), claim })
    .expect(not(claimsStopAfterTheListeners) and not(callsWithinMainInterest))

  /// Report counterexample 5 (D4): the reader's clock is 5 min 30 s ahead. The scan 5 minutes after
  /// the renewal skips (exactly 5 minutes are left); 30 s later, before the next scan's renewal
  /// commits, the reader sees its clock equal to the deadline plus the grace and refuses the owed read
  /// of a subscribed record.
  run d4GraceBoundaryRefusesASubscribedReadTest =
    start(0, 66).then(join)
    .then(scanStart(1)).then(scanOne(1, "T")).then(scanEnd(1))
    .then(resolveStart).then(resolveWrite)
    .then(cycle).then(cycle).then(cycle).then(cycle).then(cycle).then(cycle)
    .then(cycle).then(cycle).then(cycle).then(cycle).then(cycle)
    .then(tickBy(6))
    .expect(now == 72 and g.reachedC and rec.get("C").until == 126 and not(subscribedReadsStayDue))
}
