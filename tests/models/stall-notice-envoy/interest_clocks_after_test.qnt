// -*- mode: Bluespec; -*-

/// The schedules of interest_clocks_before_test.qnt on the design after: interest only the scan
/// writes, on change; one heartbeat per scan; the reader stops after STOP units of its own clock with
/// no heartbeat change. Each run ends with the read the design before made not due, and every
/// property holding. Time is in units of five seconds.
module interest_clocks_after_test {
  import interest_clocks(
    DESIGN = "after", LISTENERS = Set(1), LOFFSETS = Set(0), ROFFSETS = Set(0),
    HOLD = true, SCAN_BOUNDED = true, MAX_NOW = 200, MAX_TOGGLES = 4, MAX_WEBHOOKS = 2, MAX_STOPS = 1,
    MAX_JUMP = 1, STOP_BOUND = 13,
  ).* from "./interest_clocks"

  action start(loff: int, roff: int): bool = initWith(Map(1 -> loff), roff, Map(1 -> 0))

  /// Thirty seconds pass and the listener scans both records. (A run is one helper per cycle: the
  /// Rust evaluator refuses an expression nested deeper than 128 levels.)
  run cycle: bool = tickBy(6).then(scanStart(1)).then(scanWrite(1, "T")).then(scanWrite(1, "C")).then(scanEnd(1))

  /// Whether the reader would claim C now, after the look a claim makes first.
  val cDue = due(rec.get("C"), look(rd, hb, now + env.roff), now + env.roff)

  val allHold = departureEndsReads and claimsStopAfterTheListeners and subscribedReadsStayDue and callsWithinMainInterest

  /// A session subscribes; the first scan writes the topic record; the reader resolves it; the next
  /// scan writes the canonical record subscribed.
  run subscribed(loff: int, roff: int): bool =
    start(loff, roff).then(join)
    .then(scanStart(1)).then(scanWrite(1, "T")).then(scanEnd(1))
    .then(tickBy(1))
    .then(resolveStart).then(resolveWrite)
    .then(all { assert(rec.get("C").interest == "" and not(cDue)), tickBy(5) })
    .then(scanStart(1)).then(scanWrite(1, "T")).then(scanWrite(1, "C")).then(scanEnd(1))

  run setup(loff: int, roff: int): bool =
    subscribed(loff, roff).then(claim).then(answer(false))

  /// D1's schedule: the scan after the departure writes ended, whatever the clocks.
  run d1DepartureEndsTheReadsTest =
    setup(11, 0)
    .then(tickBy(1)).then(leave).then(tickBy(5))
    .then(scanStart(1)).then(scanWrite(1, "T")).then(scanWrite(1, "C")).then(scanEnd(1))
    .expect(g.endedBy.get("C") and rec.get("C").interest == "ended" and not(cDue) and allHold)

  /// D2a's schedule: the subscription leaves after the scan lists it. The scan's check of each
  /// record reads the sessions at its write, finds none and ends the interest.
  run d2aTheScanEndsWhatItFindsUnsubscribedTest =
    setup(0, 0)
    .then(tickBy(6))
    .then(scanStart(1)).then(leave)
    .then(scanWrite(1, "T")).then(scanWrite(1, "C"))
    .then(scanEnd(1))
    .expect(g.endedBy.get("C") and rec.get("C").interest == "ended" and not(rec.get("T").kept) and not(cDue) and allHold)

  /// The session leaves between the scan's two checks: the canonical record, checked with the
  /// session, stays subscribed until the next scan, inside main's lease from that check; the topic
  /// record, checked without it, is deleted.
  run sessionLeavesBetweenTheChecksTest =
    setup(0, 0)
    .then(tickBy(6))
    .then(scanStart(1)).then(scanWrite(1, "C")).then(leave).then(scanWrite(1, "T")).then(scanEnd(1))
    .then(all { assert(rec.get("C").interest == "subscribed" and not(rec.get("T").kept) and cDue), claim })
    .then(answer(false))
    .then(tickBy(6))
    .then(scanStart(1)).then(scanWrite(1, "C")).then(scanEnd(1))
    .expect(rec.get("C").interest == "ended" and not(cDue) and allHold)

  /// D2b's schedule: a claim inside the departure scan does not stop the scan's ended write.
  run d2bClaimDoesNotDefeatTheDepartureTest =
    setup(0, 0)
    .then(tickBy(1)).then(leave).then(tickBy(5))
    .then(scanStart(1))
    .then(claim)
    .then(scanWrite(1, "C")).then(scanWrite(1, "T"))
    .then(scanEnd(1))
    .then(answer(false))
    .then(tickBy(6))
    .expect(g.endedBy.get("C") and not(cDue) and allHold)

  /// D2c's schedule: the paused webhook owes a read and writes no interest.
  run d2cStaleWebhookOwesOnlyTest =
    setup(0, 0)
    .then(tickBy(5))
    .then(whStart)
    .then(leave).then(tickBy(1))
    .then(scanStart(1)).then(scanWrite(1, "T")).then(scanWrite(1, "C")).then(scanEnd(1))
    .then(whWrite)
    .expect(g.endedBy.get("C") and rec.get("C").owed and rec.get("C").interest == "ended" and not(cDue) and allHold)

  /// D2's topic-resolution schedule: the canonical record the reader writes carries no interest.
  run d23ResolutionWritesNoInterestTest =
    start(0, 0).then(join)
    .then(scanStart(1)).then(scanWrite(1, "T")).then(scanEnd(1))
    .then(tickBy(1))
    .then(resolveStart)
    .then(leave).then(tickBy(5))
    .then(scanStart(1)).then(scanWrite(1, "T")).then(scanEnd(1))
    .then(resolveWrite)
    .expect(g.endedBy.get("C") and rec.get("C").owed and rec.get("C").interest == "" and not(cDue) and allHold)

  /// D3's schedule: the listener stops after a heartbeat at 30 s. The reader claims at 60 s and
  /// 90 s, and refuses at 120 s: 65 s of its own clock passed with no heartbeat change.
  run d3StoppedListenerBoundTest =
    setup(11, 0)
    .then(stop(1)).then(leave)
    .then(tickBy(6)).then(claim).then(answer(false))
    .then(tickBy(6)).then(claim).then(answer(false))
    .then(tickBy(6))
    .then(all { assert(now == 24 and g.lastDone == 6 and not(cDue)), claim })
    .expect(g.stoppedRefused and allHold)

  /// D4's schedule: with the reader's clock 5 min 30 s ahead, the owed read of the subscribed record
  /// stays due through the same scans.
  run d4NoBoundaryOnAnyClockTest =
    subscribed(0, 66)
    .then(cycle).then(cycle).then(cycle).then(cycle).then(cycle)
    .then(cycle).then(cycle).then(cycle).then(cycle).then(cycle)
    .then(tickBy(6))
    .expect(now == 72 and g.reachedC and cDue and allHold)

  /// A webhook that saw no session holds its read until the next scan, which ends the interest; main
  /// ends its lease at that webhook, so a read there would be a call main does not make.
  run webhookWithNoSessionHoldsItsReadTest =
    subscribed(0, 0).then(claim).then(answer(true))
    .then(tickBy(1)).then(leave)
    .then(whStart).then(whWrite)
    .then(all { assert(rec.get("C").owed and rec.get("C").awaits and not(cDue) and g.held), tickBy(5) })
    .then(scanStart(1)).then(scanWrite(1, "T")).then(scanWrite(1, "C")).then(scanEnd(1))
    .expect(rec.get("C").interest == "ended" and not(cDue) and allHold)

  /// A session that joins again is read after the next scan writes the record subscribed.
  run rejoinedSessionIsReadTest =
    setup(0, 0)
    .then(tickBy(1)).then(leave).then(tickBy(5))
    .then(scanStart(1)).then(scanWrite(1, "T")).then(scanWrite(1, "C")).then(scanEnd(1))
    .then(join).then(tickBy(6))
    .then(scanStart(1)).then(scanWrite(1, "T")).then(scanWrite(1, "C")).then(scanEnd(1))
    .then(all { assert(rec.get("C").interest == "subscribed" and cDue), claim })
    .expect(allHold)
}
