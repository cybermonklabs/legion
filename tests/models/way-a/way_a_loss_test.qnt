// -*- mode: Bluespec; -*-
// Scripted runs of module wayALoss.
module way_a_loss_test {
  import wayALoss.* from "./way_a_loss"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { le' = le, llog' = llog, lmb' = lmb, lb' = lb, lo' = lo, lsnap' = lsnap, lg' = lg }

  val lAllHold: bool = AtLeastOnceL and NumberNeverLowered and ChainIntactL
  action round = lread.then(lappend("s1")).then(lappend("s2"))

  // T8: s1's copy of u2 is lost under the same identity, and s2's copy of u2 takes its number. s1's write of u3 is
  // refused; at s1's number stands s2's copy.
  action t8 =
    linit("mboxLoss")
      .then(lpublish).then(round).then(lbatch)
      .then(lpublish).then(lread).then(lappend("s1"))
      .then(lmboxLoss(2)).then(lappend("s2")).then(lbatch)
      .then(lpublish).then(lread).then(lappend("s1"))

  // T8C: after the first loss is declared and repaired, a second loss takes envoy_fanout's last writes (its loss value
  // with them) and the mailbox's last copies again. The owner reads its stored state again, s1's write of u3 is
  // refused by s2's copy at s1's number, and a second loss is declared.
  action t8c =
    linit("lossTwice")
      .then(lpublish).then(round).then(lbatch)
      .then(lpublish).then(lread).then(lappend("s1"))
      .then(lmboxLoss(2)).then(lappend("s2")).then(lbatch)
      .then(lpublish).then(lread).then(lappend("s1"))
      .then(ldeclare).then(lrb("s1")).then(lrb("s1")).then(round).then(lbatch)
      .then(lmboxLoss(3)).then(lbktLoss)
      .then(lread).then(lappend("s1"))
      .then(ldeclare)

  // T8D: s1 moved here and caught up from u1 and u2, three hours old; two minutes later the mailbox loses its last
  // copies. Nobody writes on, so the sign comes after a minute.
  action t8d =
    linit("caughtUp")
      .then(lrb("s1")).then(lrb("s1")).then(lrb("s1")).then(lbatch)
      .then(ltick(LMIN)).then(lpublish).then(round).then(lbatch)
      .then(ltick(LMIN)).then(lmboxLoss(2))
      .then(lpublish).then(lread).then(lappend("s2")).then(ltick(LMIN)).then(lappend("s2"))
      .then(ldeclare)

  // T8B: the log loses u2 under the same identity; u3 and u4 take numbers 2 and 3. The live path reads 3, and the
  // round's check of its starting place 2 finds u3 there: the log's sign. The place goes back, and every copy carries
  // the log's loss value, so u3 and u4 are copied under the new pair.
  action t8b =
    linit("logLoss")
      .then(lpublish).then(round).then(lpublish).then(round).then(lbatch)
      .then(llogLoss(1)).then(lpublish).then(lpublish)
      .then(round).then(lbatch).then(ldeclare)
      .then(round).then(round).then(round).then(lbatch)

  // T8E: the owner stores copies for u1 and u2 (log numbers up to 2) and stops before it writes its state; the log
  // loses u2, and u3 and u4 take numbers 2 and 3. The new owner's tail read finds copies naming log number 2, where
  // the log now holds u3: the log's sign.
  action t8e =
    linit("lateTakeover")
      .then(lpublish).then(lpublish).then(round).then(round)
      .then(llogLoss(1)).then(lpublish).then(lpublish)
      .then(lcrash)

  // A loss inside a round, against the log's sign as edited: the round passes 2 and 3 after its start at place 1; the
  // log loses u3, u4 takes number 3 and u5 number 4, and the round goes on at 4. The check of place 1 after the read
  // finds u1, and the next round's check of place 4 finds u5; u4 at 3 is never read.
  action lossInsideRound =
    linit("logLoss")
      .then(lpublish).then(lpublish).then(lpublish)
      .then(round).then(lbatch).then(round).then(round)
      .then(llogLoss(2)).then(lpublish).then(lpublish)
      .then(round)
  // The per-session rule: s1 is behind from u2, the message after its surviving copy of u1.
  run mboxLossCaseTest =
    t8.then(ldeclare).then(lrb("s1")).then(lrb("s1")).then(round).then(lbatch)
      .expect(lAllHold and mboxLossDeclaredSeen)
  // T8A, the damage rule alone, and T8M, the minute rule alone: s1 appends u3 on the refusal's number, naming its own
  // number (s2's copy) before, and u2 stays lost for s1.
  run damageRuleTest = t8.then(if (FAULT == "damage-rule") lappend("s2").then(lbatch) else noStep).expect(AtLeastOnceL)
  run minuteOnlyTest = t8.then(if (FAULT == "minute-only") lappend("s2").then(lbatch) else noStep).expect(AtLeastOnceL)
  // A random value: the second loss has a pair of its own.
  run lossTwiceCaseTest = t8c.then(lrb("s1")).then(lrb("s1")).then(round).then(lbatch).expect(lAllHold)
  // A count: the second loss writes the first loss's value again, and s1's number goes down under it.
  run lossCountTest = t8c.expect(NumberNeverLowered)
  run caughtUpCaseTest =
    t8d.then(lrb("s1")).then(lrb("s1")).then(lrb("s1")).then(lrb("s1")).then(lrb("s2")).then(lrb("s2"))
      .then(round).then(lbatch)
      .expect(lAllHold)
  // The slice goes back ten minutes by time: u1 and u2 lie three hours back, and nobody copies them for s1 again.
  run sliceBackByTimeTest =
    t8d.then(if (FAULT == "slice-back-by-time") round.then(round).then(lbatch) else noStep).expect(AtLeastOnceL)
  run logLossCaseTest = t8b.expect(lAllHold and logLossDeclaredSeen)
  // Without the loss value, u3 at 2 counts as copied by s's copy of u4 at 3, which the old pair's number names.
  run noLogLossValueTest = t8b.expect(AtLeastOnceL)

  // G2: the round's check at its start finds u2 at place 2; the log then loses u2, u3 takes number 2, and the round
  // reads u4 at 3 and writes place 3 past u3.
  run checkAtStartTest =
    linit("logLoss")
      .then(if (FAULT == "log-check-at-start") lstartRound.then(lpublish).then(round).then(lpublish).then(round)
        .then(lbatch).then(lstartRound).then(llogLoss(1)).then(lpublish).then(lpublish).then(round).then(lbatch)
          else noStep)
      .expect(AtLeastOnceL)
  run lateTakeoverCaseTest = t8e.then(ldeclare).then(round).then(round).then(round).then(lbatch).expect(lAllHold)
  // Without the check the new owner skips u3 by the newest-message rule.
  run noTakeoverLogCheckTest =
    t8e.then(if (FAULT == "no-takeover-log-check") round.then(round).then(round).then(lbatch) else noStep)
      .expect(AtLeastOnceL)
  run lossInsideRoundFindingTest = lossInsideRound.then(lbatch).expect(not(AtLeastOnceL))
}
