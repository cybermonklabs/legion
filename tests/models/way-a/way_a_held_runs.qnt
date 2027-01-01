// -*- mode: Bluespec; -*-
// Scripted runs of the variant "pass-moves-held": cases (a) to (i) and h2, and one case for each end of P1's third
// place, each with P1 as decided (VP1R), the restated P2, VP3 and P3 with its exception; faults F9, F10 and F11. Each
// passes on the form; each fault's run fails on its fault's copy.
module wayAHeldRuns {
  import wayAOpenBoth.* from "./way_a_open_both"

  action oread(r: str, p: int): bool = ofetch(r, p).then(ogive(r, p)).then(orcpt(r, p))
  // The check at the leader and, where it judged the look done, the delete on the version read at the start.
  action tDone(t: str, s: str): bool = tCheck(t, s).then(any { tDelete(t, s), all { o.procSt.get((t, s)) == "idle", o' = o } })
  // A try of t for s after the note: the held read, the write and the check.
  action otry(t: str, s: str): bool = tHeld(t, s).then(tWrite(t, s)).then(tDone(t, s))
  val hProps: bool = VP1R and VP2R and VP3 and LateWriteRepaired and ResignedLookKept and NoTakeLive
  // Message 7 for A; C ends; D's try for B ends "out", and A, which came with B, stays in D's record with the mark;
  // fan-out copies 7 into C's mailbox. P1 holds by its third place, P2 since D reads nothing of A. Fault P1N leaves D's
  // try unanswered (no mark): P1 fails. Fault P2A hands D copy 7 by the name A: P2 fails. D replaces C and reads copy
  // 7. B signs in again, so A's chain ends at B: B is told of 7 by the sign-in's word, and D still reads nothing;
  // without message 7, A's message after the sign-in lies in B's mailbox, and B reads it.
  action hKept: bool = oinitHeld(true).then(omsg("A")).then(oend("C")).then(tStart("D", "B")).then(tNote("D", "B"))
    .then(tHeld("D", "B")).then(tOut("D", "B")).then(ofan)
  // J8 "unversioned-delete" where the new words still see it: B ends; C's try for B writes B→C (5) and judges the
  // look done at the leader (B leads to running C); before its delete, B signs in again (its list at 6), which notes
  // the look (C, B) once more, a newer version; the delete is on the version that C's try read at its start. On the
  // form the newer look stays: when B ends again and message 7 for B lies in B's mailbox, C's try writes B→C (8) and
  // C reads 7. Under J8 the delete takes the newer look too: no look is left, C holds B, and 7 lies where nobody reads
  // it, so P1 fails.
  action hResigned: bool = oinitHeld(false).then(oend("B")).then(tStart("C", "B")).then(tNote("C", "B"))
    .then(tHeld("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B")).then(osignin("B")).then(tDelete("C", "B"))
  // A case that TLC found: from A→B (5), B→C (6), B signs in at 7, B ends, C ends, and C's late try writes B→C (8): the
  // look may go, and B's message 9 stands in C's chain, placed by P1's third place.
  action hGoneReader(p: str): bool = oinitHeldP(p, true).then(osignin("B")).then(oend("B")).then(oend("C"))
    .then(pStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B")).then(omsg("B")).then(ofan).then(ofan).then(ofan)
  // A resigned holder: from A→B (5), B→C (6), B signs in at 7 (the look (C, B) for C, whom B replaced), message 8 for
  // A, B and C end; C's pass for B reads B's list (7); D's try for C writes C→D (9); C's pass writes B→C (10), which
  // leads nowhere (C→D is older); B signs in over it (11), noting no new look, and ends. C's check finds B's own list
  // at the end of B's chain: no handover of B leads to a running session or to a gone one whose record names B, so the
  // look stays; D's check for C ends its look.
  action hOwnList: bool = oinitHeld(true).then(osignin("B")).then(omsg("A")).then(oend("B")).then(oend("C"))
    .then(pStart("C", "B")).then(tNote("C", "B")).then(tHeld("C", "B")).then(tStart("D", "C")).then(tNote("D", "C"))
    .then(tHeld("D", "C")).then(tWrite("D", "C")).then(tWrite("C", "B")).then(osignin("B")).then(oend("B"))
    .then(tDone("C", "B")).then(tDone("D", "C"))
  // The log then holds the five entries after the start that the search allows (APPEND), so D's handover needs one
  // more place. `roomOne` is a step of scripts alone, in no step set and no profile: it raises `base` by one, which
  // stands for a bound of six, only so that this case can show the end that the search stops before. The pass moves
  // the look to D, the end of C's chain; D's try writes B→D (12), and D reads A's message 8 through A→B, B→D.
  action roomOne: bool = o' = { ...o, base: o.base + 1 }
  // A case that TLC found for VP3 (four lists, A gone): B and C end; B's look for A stays; C, ended, takes B (B→C at
  // 5). The look waits while B's chain ends at gone C. D (the model's fifth session would be E; D plays it) replaces C
  // (C→D at 6); the pass moves the look to D, whose try writes A→D (7); message 8 for A lies in D's mailbox, and D
  // reads it.
  action hGoneEndIn(p: str): bool = oinitHeldP(p, false).then(oend("B")).then(oend("C")).then(tStart("B", "A"))
    .then(tStop("B", "A")).then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
  action hGoneEnd: bool = hGoneEndIn("pmhD")
  // From the chain A→B (5), B→C (6) with A and B gone, the whole log is lost and written back in the order of the
  // entries' first writings: C's list (7) and D's (8), each counting from its new number, and A→B (9) and B→C (10) with
  // the numbers of their first writings, 5 and 6, since the end after the loss is 6. A's chain still ends at C, and C
  // reads A's message 11.
  action hWritten: bool =
    oinitHeld(true).then(ologLoss).then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan).then(ofan)
  // The loss of the log's newest part: the log keeps 1-4, and A's message takes number 5 again; the read service writes
  // back A→B, first written as 5, above 4, under the new number 6, and B→C as 7. A's chain still ends at C, which reads
  // 5. Fault WB1 writes B→C back first (6), then A→B (7): A's handover is then the younger, A's chain leads nowhere,
  // and P1 fails. Fault WB2 keeps the old numbers: A→B at 6 names 5, the number of A's message at 5, and B→C at 7 names
  // 6. Their order stays, so A's chain still ends at C, C reads 5, and no property breaks.
  action hTail: bool = oinitHeld(true).then(olose(4)).then(omsg("A")).then(ofan).then(owriteBack).then(ofan).then(ofan)
  // Where a stopped session writes late (no P2 write): B's try for A is checked, B ends; C replaces B (B→C at 5); the
  // pass moves B's look to C; B's late try writes A→B (6), which leads nowhere by the older B→C. C's look for A writes
  // A→C (7) and ends, and C reads A's message 8. Fault F12 "older-left" ends C's look without the write: A's message
  // lies where nobody reads it, and P1 fails.
  action hLateWrite: bool = oinitHeld(false).then(oend("B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tHeld("B", "A")).then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(pMove1(1, "B", "A")).then(pMove2(1)).then(tWrite("B", "A")).then(tDone("B", "A"))
    .then(pStart("C", "A")).then(tNote("C", "A")).then(tHeld("C", "A"))
  // (a) WayC: A→B (5) lands above B→C (4) and leads nowhere; the look (B, A) stays, message 6 for A lies in A's
  // mailbox. The pass moves the look to C, whose try finds A leading nowhere and writes A→C (7); C reads 6.
  action hA: bool = oinitWay("pmh").then(tStart("B", "A")).then(oend("B")).then(tNote("B", "A")).then(tHeld("B", "A"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(tWrite("B", "A")).then(tDone("B", "A")).then(omsg("A")).then(ofan).then(ofan).then(ofan)
  // (c) The late look: C closes B's record; B's late service writes (B, A) and is refused at the note; B→C (4) is
  // written; the pass moves (B, A) to C, which writes A→C.
  action hC: bool = oinitWay("pmh").then(oend("B")).then(tStart("C", "B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tNote("C", "B")).then(otry("C", "B"))
  // (d) From the four lists: two passes move (B, A) to C at once; B signs in again (6), which notes the look (C, B)
  // for its former reader, and asks for A anew; the late pass's delete leaves the new look.
  action hD: bool = oinitHeld(false).then(oend("B")).then(tStart("C", "B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tNote("C", "B")).then(otry("C", "B")).then(pMove1(1, "B", "A"))
    .then(pMove1(2, "B", "A")).then(pMove2(1)).then(osignin("B")).then(tStart("B", "A")).then(pMove2(2))
  // B first: B writes A→B (7); C's try then finds A at live B, which C's record names (C replaced B), and C's look
  // for B is open: A and its look stay with C, and the look waits.
  action hDB: bool = hD.then(tNote("B", "A")).then(otry("B", "A")).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(tHeld("C", "A"))
  // (f) From A replaced by B and B by C: B signs in again (7) and holds A; C ends; D takes C (C→D at 8) and copies
  // C's names, A among them, but reads nothing of A and writes no entry for it; message 9 for A lies in B's mailbox.
  action hF: bool = oinitHeld(true).then(osignin("B")).then(oend("C")).then(tStart("D", "C")).then(tNote("D", "C"))
    .then(otry("D", "C")).then(omsg("A")).then(ofan).then(ofan).then(ofan)
  // (g) A leads to B (5), B is gone and nobody replaced it; C asks for A alone: nothing is written, C is told where
  // A's mail went and holds no A, and no look stays open. Then C replaces B (6), which brings A, and reads message 7.
  action hG: bool = oinitHeld(false).then(tStart("B", "A")).then(tNote("B", "A")).then(otry("B", "A")).then(oend("B"))
    .then(tStart("C", "A")).then(tNote("C", "A")).then(tHeld("C", "A")).then(tOut("C", "A"))
  // (h) first order: message 5 for A lies in A's mailbox; B takes A (A→B at 6) and ends without reading it. C asks for
  // B and for A, two replicas: one closes B's record and notes B and A in C's record; the other reads that A leads to
  // B, which C's record names, so A and its look stay; the first writes B→C (7); A's next try finds A leading to C, and
  // C reads 5.
  action hH: bool = oinitHeld(false).then(omsg("A")).then(ofan).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(otry("B", "A")).then(oend("B")).then(tStart("C", "B")).then(tNote("C", "B")).then(tStart("C", "A"))
    .then(tNote("C", "A")).then(tHeld("C", "A"))
  // (h2) case with D: A leads to B (5), B is gone. C asks for A and for B, D asks for B. A stays with C since C names
  // B; D wins B (B→D at 6); C's try for B finds B at D, which C does not name, and B goes out; A's next try finds A at
  // D, and A goes out too. D ends; no live session holds A.
  action hH2: bool = oinitHeld(false).then(tStart("B", "A")).then(tNote("B", "A")).then(otry("B", "A")).then(oend("B"))
    .then(tStart("C", "A")).then(tNote("C", "A")).then(tStart("C", "B")).then(tNote("C", "B")).then(tStart("D", "B"))
    .then(tNote("D", "B")).then(tHeld("C", "A"))
  // (i) second order, a limit of the design: A→B (6) lands above B→C (5), so A leads nowhere; the pass moves B's look
  // to C; C's try reads "nowhere"; B signs in again (7), so A leads to live B; message 8 for A lies in B's mailbox; C's
  // write A→C (9), whose condition is A's last entry alone, takes A's mail from B, which P3's exception allows. After
  // C's check and B's heartbeat: P1, the restated P2 and VP3 hold, B reads 8, and B is told that A's mail goes to C.
  action hI: bool = oinitHeld(false).then(tStart("B", "A")).then(oend("B")).then(tNote("B", "A")).then(tHeld("B", "A"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(tWrite("B", "A")).then(tDone("B", "A")).then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A"))
    .then(tNote("C", "A")).then(tHeld("C", "A")).then(osignin("B")).then(omsg("A")).then(ofan).then(ofan).then(ofan)
    .then(ofan).then(tWrite("C", "A"))
  // P1's third place, one case for each end. Message 5 for A lies unread in A's mailbox, and no live session holds A.
  // The chain ends at A itself (A is gone, with no handover): C replaces A and reads 5.
  action endSelf: bool = oinitHeld(false).then(omsg("A")).then(ofan)
  // The chain ends at a gone session whose record names A: B takes A (A→B at 6) and ends before it reads 5; C replaces
  // B (B→C at 7), gets A by B's record, and reads 5.
  action endGone: bool = oinitHeld(false).then(omsg("A")).then(ofan).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(otry("B", "A")).then(oend("B"))
  // A name's reader changes between C's read and its write: C's try for A reads at 9 that A leads nowhere (B→C 9 is
  // newer than C→D 8); D's B→D (10) brings A to running D; C's write A→C (11) takes A from D. A did not lead to D when
  // C's try read, so the widened exception allows it and D is owed a notice. Fault "exception-signin-only" keeps the
  // sign-in half alone, and NoTakeLive fails.
  action hLate: bool = oinitHeld(true).then(osignin("B")).then(oend("B")).then(oend("C")).then(tStart("C", "A"))
    .then(tNote("C", "A")).then(pStart("C", "B")).then(tNote("C", "B")).then(tHeld("C", "B")).then(tStart("D", "C"))
    .then(tNote("D", "C")).then(tHeld("D", "C")).then(tWrite("D", "C")).then(tWrite("C", "B")).then(tHeld("C", "A"))
    .then(tStart("D", "B")).then(tNote("D", "B")).then(tHeld("D", "B")).then(tWrite("D", "B")).then(tWrite("C", "A"))
}
