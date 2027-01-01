// -*- mode: Bluespec; -*-
module way_a_takeover_2_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }

  // Fault 4: r1 writes s1's row after its list and before its copies, and r2 writes it after its takeover, so no
  // missing-row gap comes between the late copy and r2's write. r1 copies u3 for s1 and pauses with its copy of u4 in
  // flight; r2 takes over (its tail read raises s1's number to u3's copy), and r1's late copy of u4 lands. A restore of
  // the log keeps only the lists, and u5 takes sequence 3 of the new log. r2's write of u5 is refused by the copy of
  // u4, whose sequence 4 is compared without the log's identity, so u5 counts as there already.
  run numberWithoutLogTest =
    initProfile("logRestore").then(publish("B")).then(publish("B")).then(handle("r1", "s1", false))
      .then(writeRow("r1", "s1")).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny)
      .then(storeAny).then(handle("r1", "s1", false)).then(pushAny).then(pause("r1")).then(takeover("r2"))
      .then(writeRow("r2", "s1")).then(storeAny).then(logRestore(2)).then(reconnect("r2")).then(readIds("r2"))
      .then(publish("B")).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(check("r2", "s1"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(pushAny)
      .then(storeAny).then(wk("r2"))
      .expect(AtLeastOnce)

  // N6: r2's tail read raises s1's number to the copy, but without the copy's message r2 does not skip u3 and stores
  // it again.
  run tailNoMarkTest =
    copyBeforeKeys.then(if (FAULT == "tail-no-mark") pushAny.then(storeAny) else noStep).expect(NoRepeat)

  // The upper row at a leader that lags: the copy is not there yet, so r2 asks again; once the leader has caught up, the
  // copy is r1's late copy of u3, and u3 counts as stored.
  run leaderLagCaseTest =
    refusedThenLag
      .then(check("r2", "s1")).then(catchUp).then(check("r2", "s1"))
      .expect(lagReadSeen == false and allHold and copiesOf("s1").size() == 1 and nodes.get("r2").pend.get("s1").st == "idle")

  // allMeet's case: after a restore of the mailbox stream r1 writes u4 for s1 and pauses with it in flight; the stream
  // fills, and r2 takes over: two owners, a full stream and a restore at once.
  run allMeetCaseTest =
    initProfile("allMeet")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(takeBackup)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny)
      .then(mboxRestore)
      .then(r1Again)
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(pause("r1"))
      .then(fill)
      .then(reconnect("r2")).then(readIds("r2")).then(takeover("r2"))
      .expect(allMeetSeen and allHold)
}
