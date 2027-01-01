// -*- mode: Bluespec; -*-
module way_a_renewals_test {
  import wayAOpenBoth.* from "./way_a_open_both"
  import wayAOpenBothRuns.* from "./way_a_open_both_runs"

  // Fault "renewal-new-number": the renewal at 6 takes the number 6, and B's handover (5) is older than it.
  run renewalNewNumberTest = renewA.expect(noOlderTarget)
}
