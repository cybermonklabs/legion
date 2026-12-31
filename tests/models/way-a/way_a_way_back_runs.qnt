// -*- mode: Bluespec; -*-
module wayAWayBackRuns {
  import wayAWayBack.* from "./way_a_way_back"

  // X goes back: the tool's reading, the end, the count (the read service up or down) and the old side.
  action backWith(x: str, can: bool): bool = btoolRead(x).then(bend).then(bask(can)).then(boldAll)

  // First order: A has unread messages 4 and 5 and crashes; X takes it by the handover at 6 and goes back before it has
  // read them.
  action unreadThenHand: bool = binit.then(bmsg("A")).then(bmsg("A")).then(bhand("A", "X"))

  // Second order: A leads to X from 4; X is busy, and messages 5 and 6 for A lie unread in X's mailbox; A is opened
  // again at 7; X goes back.
  action openedAgain: bool = binit.then(bhand("A", "X")).then(bmsg("A")).then(bmsg("A")).then(bsignin("A"))

  // First case: A leads to B (4), message 5 for A lands in B's mailbox, then B leads to X (6), and X goes back. The
  // copy lies in B's mailbox under A's name.
  action throughB: bool = binit.then(bhand("A", "B")).then(bmsg("A")).then(bhand("B", "X"))
  // Message 4 for A lies in A's own mailbox; then A leads to B (5) and B to X (6): X reads A's mailbox through the
  // older link A to B.
  action olderLink: bool = binit.then(bmsg("A")).then(bhand("A", "B")).then(bhand("B", "X"))

  // After the end: A leads to X (4), X goes back (end at 5), and message 6 for A lies in A's own mailbox.
  action afterEnd: bool = binit.then(bhand("A", "X")).then(backWith("X", true)).then(bmsg("A"))
  // The chain A, B, X (handovers at 4 and 5), X goes back (end at 6): message 7 for A lies in A's own mailbox and 8 for
  // B in B's; A signs in again at 9 and finds 7.
  action chainAfterEnd: bool =
    binit.then(bhand("A", "B")).then(bhand("B", "X")).then(backWith("X", true)).then(bmsg("A")).then(bmsg("B"))
  // The second dead end: B is replaced by X (4); A's handover to B (5) is written while B's list does not stand, so it
  // leads to B's older handover; message 6 for A lies in A's own mailbox. Then B starts and reads it, or A does.
  action olderDead: bool = binit.then(bhand("B", "X")).then(bhandNoList("A", "B")).then(bmsg("A"))

  // First order: A has read message 4; A leads to B (5); message 6 for A goes to B, which reads it; A signs in over the
  // handover (7); message 8 for A is unread when A goes back. The old side begins at 7, not at 5.
  action signinOrder: bool = binit.then(bmsg("A")).then(bread("A")).then(bhand("A", "B")).then(bmsg("A"))
    .then(bread("B")).then(bsignin("A")).then(bmsg("A")).then(backWith("A", true))

  // Second order: A leads to B (4); A goes back while the handover stands, with the read service down at first; message
  // 5 for A goes to B, which reads it; the end lands at 6; message 7 is the old side's.
  action standsOrder: bool = binit.then(bhand("A", "B")).then(btoolRead("A")).then(bask(false)).then(bmsg("A"))
    .then(bread("B")).then(boldAll).then(bend).then(bmsg("A")).then(boldAll)
  // The same while B is back (5) at the reading and moves over again (6): message 7 for A goes to B again.
  action movedOverAgain: bool = binit.then(bhand("A", "B")).then(bbackOther("B")).then(btoolRead("A")).then(bask(false))
    .then(bsignin("B")).then(bmsg("A")).then(bread("B")).then(boldAll).then(bend).then(boldAll)

  // Third order: A has unread messages 4 and 5 and crashes; B takes it at 6 and reads none; A goes back and its end
  // lands at 7 over the handover. Nobody reads A's mailbox after that: the count takes 4 and 5, and the letter says
  // that A's mail went to B since 6.
  action ownBeforeHandover: bool = binit.then(bmsg("A")).then(bmsg("A")).then(bhand("A", "B")).then(backWith("A", true))
  // X has unread message 4; B takes it over (5) and reads none; X signs in again (6) and goes back before reading 4.
  // The old side begins at 6, so the count takes 4.
  action ownBeforeSignin: bool = binit.then(bmsg("X")).then(bhand("X", "B")).then(bsignin("X")).then(backWith("X", true))

  // The count's own path: fan-out stops after the handover A to X (4), so message 5 for A is not yet copied when X goes
  // back (end at 6). The first answer is "not known yet"; once fan-out has passed the end the count takes 5; if it has
  // not by the last ask, the letter says "there may be".
  action lagAsk: bool =
    binit.then(bhand("A", "X")).then(bfanStop).then(bmsg("A")).then(btoolRead("X")).then(bend).then(bask(true))

  // The old side serves the mover's name alone: A leads to X (4), X goes back (end 5); message 6 for A lies in A's
  // mailbox; A signs in again (7) and reads it.
  action otherNames: bool = afterEnd.then(boldAll).then(bsignin("A")).then(bread("A"))
}
