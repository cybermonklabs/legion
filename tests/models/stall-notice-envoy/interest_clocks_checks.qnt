// -*- mode: Bluespec; -*-

/// The design at cybermonklabs/legion #14785's head 986bf66a. Its four properties fail: D1 and D2
/// (departureEndsReads), D3 (claimsStopAfterTheListeners), D4 (subscribedReadsStayDue), and the
/// call count against main (callsWithinMainInterest). Clocks: a listener up to 59 s, and the reader
/// up to 5 min 30 s, either side of real time. Time can step up to 2 minutes at once where no scan or
/// answer is due, so a trace past the 11-minute lease stays short.
module interest_clocks_before {
  import interest_clocks(
    DESIGN = "before", LISTENERS = Set(1), LOFFSETS = Set(-11, 0, 11), ROFFSETS = Set(-66, 0, 66),
    HOLD = false, SCAN_BOUNDED = true, MAX_NOW = 160, MAX_TOGGLES = 2, MAX_WEBHOOKS = 1, MAX_STOPS = 1,
    MAX_JUMP = 24, STOP_BOUND = 132,
  ) as M from "./interest_clocks"
  action init = M::init
  action step = M::step
  val departureEndsReads = M::departureEndsReads
  val claimsStopAfterTheListeners = M::claimsStopAfterTheListeners
  val subscribedReadsStayDue = M::subscribedReadsStayDue
  val callsWithinMainInterest = M::callsWithinMainInterest
}

/// The round-D design: interest only the scan writes, on change; one heartbeat per scan; the reader
/// judges the listeners stopped after STOP units of its own clock with no heartbeat change. Two
/// listeners, so a scan of one can race the other's, and a reader clock on real time or 5 min 30 s
/// ahead of it (the design reads no listener clock).
module interest_clocks_after {
  import interest_clocks(
    DESIGN = "after", LISTENERS = Set(1, 2), LOFFSETS = Set(0), ROFFSETS = Set(0, 66),
    HOLD = true, SCAN_BOUNDED = true, MAX_NOW = 24, MAX_TOGGLES = 3, MAX_WEBHOOKS = 1, MAX_STOPS = 2,
    MAX_JUMP = 1, STOP_BOUND = 13,
  ) as M from "./interest_clocks"
  action init = M::init
  action step = M::step
  val departureEndsReads = M::departureEndsReads
  val claimsStopAfterTheListeners = M::claimsStopAfterTheListeners
  val subscribedReadsStayDue = M::subscribedReadsStayDue
  val callsWithinMainInterest = M::callsWithinMainInterest
  val readWhileSubscribed = M::readWhileSubscribed
  val departureObserved = M::departureObserved
  val heldWebhookRead = M::heldWebhookRead
  val stoppedListenersRefused = M::stoppedListenersRefused
}

/// The design after for TLC, part one: departures. TLC enumerates every interleaving of one
/// listener that never stops, a session that joins and leaves, one webhook and the reader's topic
/// resolution, for 80 seconds from the listener's first scan, with the reader's clock 5 min 30 s ahead
/// of real time (the design reads only differences of it). The reader's claims are probes that leave
/// the record as it was (claimProbe), so the calls checked include every call a claim could start.
/// Part two (interest_clocks_after_stop_tlc) stops the listener and keeps real claims and answers;
/// a session that joins again is left to the simulator and to rejoinedSessionIsReadTest. The first
/// scan is at time 0, since a later first scan only shifts a trace in time. Two listeners are left to
/// the simulator: each scan check reads the sessions at its write, so a second listener adds
/// heartbeats and checks of the same kind, and its state multiplies the state space.
module interest_clocks_after_tlc {
  import interest_clocks(
    DESIGN = "after", LISTENERS = Set(1), LOFFSETS = Set(0), ROFFSETS = Set(66),
    HOLD = true, SCAN_BOUNDED = true, MAX_NOW = 16, MAX_TOGGLES = 2, MAX_WEBHOOKS = 1, MAX_STOPS = 0,
    MAX_JUMP = 1, STOP_BOUND = 13,
  ) as M from "./interest_clocks"
  action init = M::initWith(Map(1 -> 0), 66, Map(1 -> 0))
  action step = any {
    M::tick, M::join, M::leave, M::whStart, M::whWrite, M::claimProbe, M::resolveStart, M::resolveWrite,
    nondet x = Set("T", "C").oneOf()
    any { M::scanStart(1), M::scanEnd(1), M::scanWrite(1, x) },
  }
  val departureEndsReads = M::departureEndsReads
  val claimsStopAfterTheListeners = M::claimsStopAfterTheListeners
  val subscribedReadsStayDue = M::subscribedReadsStayDue
  val callsWithinMainInterest = M::callsWithinMainInterest
  val readWhileSubscribed = M::readWhileSubscribed
  val departureObserved = M::departureObserved
  val heldWebhookRead = M::heldWebhookRead
}

/// The design after for TLC, part two: a listener that stops. TLC enumerates every interleaving of
/// one listener that may stop for good, one session that joins and stays, the reader's claims,
/// answers and topic resolution, for 100 seconds from the listener's first scan, with the reader's
/// clock 5 min 30 s ahead of real time. No webhook: part one checks them.
module interest_clocks_after_stop_tlc {
  import interest_clocks(
    DESIGN = "after", LISTENERS = Set(1), LOFFSETS = Set(0), ROFFSETS = Set(66),
    HOLD = true, SCAN_BOUNDED = true, MAX_NOW = 20, MAX_TOGGLES = 1, MAX_WEBHOOKS = 0, MAX_STOPS = 1,
    MAX_JUMP = 1, STOP_BOUND = 13,
  ) as M from "./interest_clocks"
  action init = M::initWith(Map(1 -> 0), 66, Map(1 -> 0))
  action step = M::step
  val departureEndsReads = M::departureEndsReads
  val claimsStopAfterTheListeners = M::claimsStopAfterTheListeners
  val subscribedReadsStayDue = M::subscribedReadsStayDue
  val callsWithinMainInterest = M::callsWithinMainInterest
  val readWhileSubscribed = M::readWhileSubscribed
  val stoppedListenersRefused = M::stoppedListenersRefused
}

/// The grace boundary of the design before (red-team counterexample 5, D4) for the simulator: the
/// listener 55 s behind real time and Dispatch 5 min 30 s ahead, one session that stays, no webhook
/// and no stop, so the renewal at half life leaves a window in each cycle where a subscribed owed
/// read is not due. Its traces are traces of interest_clocks_before.
module interest_clocks_before_grace {
  import interest_clocks(
    DESIGN = "before", LISTENERS = Set(1), LOFFSETS = Set(-11), ROFFSETS = Set(66),
    HOLD = false, SCAN_BOUNDED = true, MAX_NOW = 160, MAX_TOGGLES = 1, MAX_WEBHOOKS = 0, MAX_STOPS = 0,
    MAX_JUMP = 6, STOP_BOUND = 132,
  ) as M from "./interest_clocks"
  action init = M::init
  action step = any {
    M::tick, M::join, M::claim, M::answer(false), M::resolveStart, M::resolveWrite,
    nondet x = Set("T", "C").oneOf()
    any { M::scanStart(1), M::scanEnd(1), M::scanOne(1, x), M::departCapture(1, x), M::departWrite(1, x) },
  }
  val subscribedReadsStayDue = M::subscribedReadsStayDue
}

/// The simulator's region for the design before: the reader never gets a final answer, so an owed
/// read stays owed (on the 30-second ladder) long enough to meet each boundary. Its traces are
/// traces of interest_clocks_before.
module interest_clocks_before_traces {
  import interest_clocks(
    DESIGN = "before", LISTENERS = Set(1), LOFFSETS = Set(-11, 0, 11), ROFFSETS = Set(-66, 0, 66),
    HOLD = false, SCAN_BOUNDED = true, MAX_NOW = 160, MAX_TOGGLES = 2, MAX_WEBHOOKS = 1, MAX_STOPS = 1,
    MAX_JUMP = 24, STOP_BOUND = 132,
  ) as M from "./interest_clocks"
  action init = M::init
  action step = any {
    M::tick, M::join, M::leave, M::whStart, M::whWrite, M::claim, M::answer(false), M::resolveStart, M::resolveWrite,
    nondet x = Set("T", "C").oneOf()
    any { M::scanStart(1), M::scanEnd(1), M::stop(1), M::scanOne(1, x), M::departCapture(1, x), M::departWrite(1, x) },
  }
  val departureEndsReads = M::departureEndsReads
  val claimsStopAfterTheListeners = M::claimsStopAfterTheListeners
  val subscribedReadsStayDue = M::subscribedReadsStayDue
  val callsWithinMainInterest = M::callsWithinMainInterest
}
