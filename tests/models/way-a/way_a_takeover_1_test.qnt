// -*- mode: Bluespec; -*-
module way_a_takeover_1_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }

  // N9: r1 passes s2's list and writes s2's row; its copy of u3 for s2 waits at a hub server when its answer times out,
  // and the header read finds nothing. P closes, the copy lands, r1's connection ends, and on the next one r1 judges
  // u3 anew and skips it for s2. With the follower stopped at the header read, s2's number never covers the copy.
  run followerStopsAtReadTest =
    initProfile("lateCopy").then(publish("A")).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(writeRow("r1", "s2")).then(handle("r1", "s2", false)).then(pushAny).then(resolve("r1", "s2")).then(close)
      .then(tick(STALL)).then(storeAny).then(tick(LIFE)).then(r1Again).then(readList("r1", false))
      .then(handle("r1", "s2", false))
      .expect(NumberCurrent)

  // N7: r1 passes s2's list and writes s2's row; its copy of u3 for s2 leaves near the end of its connection, and a
  // hub server holds it past that end. On the next connection r1 forgets the lost answer instead of resolving it: no
  // header read, and no follower until the margin has passed. P closes, r1 judges u3 anew and skips it for s2; the
  // copy lands, and s2's number never covers it.
  run resendOnlyTest =
    initProfile("lateCopy").then(publish("A")).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(writeRow("r1", "s2")).then(tick(LIFE - STALL)).then(readList("r1", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(tick(STALL)).then(r1Again).then(close).then(readList("r1", false))
      .then(if (FAULT == "resend-only") handle("r1", "s2", false).then(tick(4)).then(storeAny) else noStep)
      .expect(NumberCurrent)

  // A copy stored before its keys: r2 skips u3 for s1 by the copy's message, which its tail read found, copies u3 for
  // s2, and writes the keys.
  run copyBeforeKeysCaseTest =
    copyBeforeKeys
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny)
      .then(wk("r2"))
      .expect(allHold and copiesOf("s1").size() == 1 and bkt.keys.get("s1").num == 1 and bkt.pseq == 3)

  // The full stream: r1's copy of u3 for s1 is refused while the stream is full and waits; r1 pauses and r2 takes over
  // while the stream is still full. r2's copy is refused too, and is stored once room returns.
  run fullWaitsCaseTest =
    initProfile("allMeet")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny)
      .then(fill).then(storeAny)
      .then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(pushAny).then(storeAny)
      .then(room)
      .then(resend("r2", "s1")).then(pushAny).then(storeAny)
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny)
      .then(wk("r2"))
      .expect(bkt.pseq == 3 and copiesOf("s1").size() == 1 and allHold)
}
