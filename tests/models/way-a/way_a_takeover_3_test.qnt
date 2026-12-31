// -*- mode: Bluespec; -*-
module way_a_takeover_3_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }

  // N1, which leaves rule B out too: r1 stores u3 for s2 while P is public and pauses before its keys. r2 takes over;
  // with no tail read and no comparison its number for s2 stays 0, and its follower starts above the copy. r2 passes
  // s2's list and writes s2's row (NumberCurrent leaves out a row still to be written). P closes; r2 passes u3 for s2,
  // and no later write covers the copy once the follower has stopped.
  run noTailReadTest =
    initProfile("takeoverClose").then(s2GetsU3).then(pushAny).then(storeAny).then(pause("r1")).then(takeover("r2"))
      .then(close).then(readList("r2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(writeRow("r2", "s2")).then(handle("r2", "s2", false)).then(tick(LIFE)).then(tick(LIFE))
      .then(reconnect("r2")).then(readIds("r2"))
      .expect(NumberCurrent)

  // G1: the read of the copy that the refusal named finds nothing at a leader that lags; taken at once for damage, the
  // number becomes r2's condition without its message, and r2 stores u3 a second time.
  run notThereAsDamageTest =
    refusedThenLag.then(check("r2", "s1")).then(catchUp)
      .then(if (FAULT == "not-there-as-damage") resend("r2", "s1").then(pushAny).then(storeAny) else noStep)
      .expect(NoRepeat)

  // The lag row: r2's follower read r1's late copy of u3 from a server ahead of the leader. The leader changes to one
  // that lags, and refuses r2's write of u4 naming 0 from its own view. r2's own copy is not there yet; once it is, it
  // is s1's copy of u3: a lag, and r2 appends again on its own number.
  run lagRowCaseTest =
    initProfile("leaderLag")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(pause("r1")).then(takeover("r2"))
      .then(storeAny).then(followTail("r2"))
      .then(leaderLag)
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
      .then(check("r2", "s1")).then(catchUp).then(check("r2", "s1"))
      .then(resend("r2", "s1")).then(pushAny).then(storeAny)
      .expect(allHold and copiesOf("s1").size() == 2 and ghost.alerts == 0)
}
