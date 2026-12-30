// -*- mode: Bluespec; -*-
module way_a_takeover_test {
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

  // N2: r1 sends u3 for s2 while P is public and pauses; a hub server holds the copy. r2 takes over, passes s2's list
  // and writes s2's row, and its follower stops after 5 s; the copy lands 4 minutes later. P closes, r2 passes u3 for
  // s2, and no write covers the copy.
  run shortFollowTest =
    initProfile("takeoverClose").then(s2GetsU3).then(pushAny).then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(writeRow("r2", "s2")).then(tick(STALL))
      .then(storeAny).then(close).then(readList("r2", false)).then(handle("r2", "s2", false)).then(tick(LIFE))
      .then(tick(LIFE)).then(reconnect("r2")).then(readIds("r2"))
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

  // N6: r2's tail read raises s1's number to the copy, but without the copy's message r2 does not skip u3 and stores
  // it again.
  run tailNoMarkTest =
    copyBeforeKeys.then(if (FAULT == "tail-no-mark") pushAny.then(storeAny) else noStep).expect(NoRepeat)

  // G1: the read of the copy that the refusal named finds nothing at a leader that lags; taken at once for damage, the
  // number becomes r2's condition without its message, and r2 stores u3 a second time.
  run notThereAsDamageTest =
    refusedThenLag.then(check("r2", "s1")).then(catchUp)
      .then(if (FAULT == "not-there-as-damage") resend("r2", "s1").then(pushAny).then(storeAny) else noStep)
      .expect(NoRepeat)

  // A copy stored before its keys: r2 skips u3 for s1 by the copy's message, which its tail read found, copies u3 for
  // s2, and writes the keys.
  run copyBeforeKeysCaseTest =
    copyBeforeKeys
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny)
      .then(wk("r2"))
      .expect(allHold and copiesOf("s1").size() == 1 and bkt.keys.get("s1").num == 1 and bkt.pseq == 3)

  // The upper row at a leader that lags: the copy is not there yet, so r2 asks again; once the leader has caught up, the
  // copy is r1's late copy of u3, and u3 counts as stored.
  run leaderLagCaseTest =
    refusedThenLag
      .then(check("r2", "s1")).then(catchUp).then(check("r2", "s1"))
      .expect(lagReadSeen == false and allHold and copiesOf("s1").size() == 1 and nodes.get("r2").pend.get("s1").st == "idle")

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
  // Under the new identity r1 goes back to the restored keys and place, and copies u3 again.
  run quorumReturnCaseTest =
    quorumReturn
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(wk("r1"))
      .expect(allHold and copiesOf("s1").size() == 1 and copiesOf("s2").size() == 1 and bkt.pseq == 3)
  // Fault T2: under the same identity r1 goes on from memory and writes its place past u3, whose copies are gone.
  run sameIdentityTest = quorumReturn.then(wk("r1")).expect(AtLeastOnce)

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
