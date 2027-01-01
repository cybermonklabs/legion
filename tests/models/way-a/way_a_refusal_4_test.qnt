// -*- mode: Bluespec; -*-
module way_a_refusal_4_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"

  // Without the gap, r2 passes u4 for s2 silently.
  run listEndedTest = listEnded.expect(AtLeastOnce)
  // U1, upstream's answer 0: the resend is stored at 3 naming 0, and a walk back from s1's newest copy never reaches
  // u4's copy.
  run resendOverLostIndexTest = resendOverLostIndex.expect(WalkBackComplete)
  // The hub's build refuses the resend with an error, and it waits with its condition.
  run resendOverLostIndexCaseTest =
    resendOverLostIndex.expect(allHold and copiesOf("s1").size() == 2 and nodes.get("r1").pend.get("s1").st == "retry")
}
