// -*- mode: Bluespec; -*-
// The look-list variant's orders, each with its case and its planted faults. Each passes on the form; each fault's run
// fails on its fault's copy.
module wayAListRuns {
  import wayAOpenBoth.* from "./way_a_open_both"

  action oread(r: str, p: int): bool = ofetch(r, p).then(ogive(r, p)).then(orcpt(r, p))
  val lProps: bool = VP1R and VP2R and VP3L and LateWriteRepaired and ResignedLookKeptL and NoTakeLive and NoStrandedL
    and LateLookOpen and LateLeadsLive and FiveComes
  // The end of the look for s, in its four steps; a try of t for s after its start, in three.
  action lEnd(s: str): bool = leRead(s).then(leRec(s)).then(leUnf(s)).then(leDel(s))
  action lTry(t: str, s: str): bool = lNote(t, s).then(lHeld(t, s)).then(lWrite(t, s))
  // One more place in the log than the search allows (scripts only, as in wayAHeldRuns).
  action roomOne: bool = o' = { ...o, base: o.base + 1 }
  // Section 1's order (four lists, A gone): A's message 5 lies in A's mailbox; B asks for A, and its try writes A→B
  // (6); the look ends with A in B's record and then in B's `unfinished`, and B reads 5.
  action lRace: bool = oinitListP(false).then(omsg("A")).then(ofan).then(lAsk("B", "A")).then(lNote("B", "A"))
  // From the chain (A→B 5, B→C 6): B signs in (7), A's message 8 lies in B's mailbox, and B ends; C's heartbeat reads
  // that A and B lead to B, and decides to take them out; after five minutes C's pass writes B→C (9) and ends the look,
  // with A and B in C's `unfinished` already. The form writes them again, so the heartbeat's write is refused, and C
  // reads 8. Fault (b) "unf-write-skipped" leaves that write out, and 8 waits where C no longer reads.
  action lStale: bool = oinitListP(true).then(osignin("B")).then(omsg("A")).then(ofan).then(ofan).then(oend("B"))
    .then(hbRead("C")).then(ofive("B")).then(lPass("C", "B")).then(lTry("C", "B")).then(lEnd("B")).then(hbWrite("C"))
  // From the four lists: A's message 5 lies in A's mailbox; B's try writes A→B (6) and the look ends with A in B's
  // `unfinished`; B ends, and C's try writes B→C (7). B signs in again over its handover (8) and reads 5. Fault (c)
  // "out-over-hand": B's program, starting over its handover, sends a heartbeat that reads that A leads to C and
  // decides to take A out; the sign-in finds A in B's `unfinished` and writes nothing; the heartbeat's write finds its
  // version, and 5 waits in A's mailbox, whose chain ends at B again.
  action lOver: bool = oinitListP(false).then(omsg("A")).then(ofan).then(lAsk("B", "A")).then(lTry("B", "A"))
    .then(lEnd("A")).then(oend("B")).then(lAsk("C", "B")).then(lTry("C", "B")).then(lEnd("B"))
  // A leads nowhere with its look open (four lists): B asks for A, and its try reads A's list; B ends; D's try writes
  // B→D (5); B's try writes A→B (6), which leads nowhere, since B→D is older. The pass hands A to D, B's reader (7).
  // Fault (d) "look-ends-nowhere" ends the look while A leads nowhere: no look is left, and nobody writes A over.
  action lNowhere: bool = oinitListP(false).then(lAsk("B", "A")).then(lNote("B", "A")).then(lHeld("B", "A"))
    .then(oend("B")).then(lAsk("D", "B")).then(lTry("D", "B")).then(lEnd("B")).then(lWrite("B", "A"))
  // The first one in the look is gone and the second is there (four lists): B asks for A and its service stops; B ends;
  // C asks for A and hears `later`; the pass passes over B and hands A to C (5); the look ends with B's gap. Fault (e)
  // "walk-stops-first" stops at B, and the look waits although C is there.
  action lFirstGone: bool = oinitListP(false).then(lAsk("B", "A")).then(tStop("B", "A")).then(oend("B"))
    .then(lAsk("C", "A"))
  // Condition, from a start where B's record lacks A although A→B (6) stands and the look for A, for B, is open; A's
  // message 5 lies in A's mailbox. The look's end puts A into B's record, then into its `unfinished`, and B reads 5.
  // Fault (f) "no-reader-record" leaves B's record without A: 5 waits where nobody reads it; when B ends and C replaces
  // B, C's record gets no A either.
  action lNoRecord: bool = oinitNoRecord.then(ofan).then(ofan).then(lEnd("A"))
  // The order on the list, from the chain (A→B 5, B→C 6): B signs in (7), the look for B is for C, the former reader; B
  // ends; after five minutes C's pass for B reads B's list; C asks for A, which leads to gone B, and the look for A
  // begins with C; C ends; D's try writes C→D (8); C's pass writes B→C (9), which leads nowhere; C's try for A reads
  // that A leads nowhere; D's pass for B (C's reader is D) writes B→D (10), so A leads to running D; C's try writes A→C
  // (11), which leads nowhere again: a late write by the second half of P3's exception, and D is owed a notice.
  action lLate: bool = oinitListP(true).then(osignin("B")).then(oend("B")).then(ofive("B")).then(lPass("C", "B"))
    .then(lNote("C", "B")).then(lHeld("C", "B")).then(lAsk("C", "A")).then(lNote("C", "A")).then(oend("C"))
    .then(lAsk("D", "C")).then(lTry("D", "C")).then(lWrite("C", "B")).then(lHeld("C", "A")).then(lPass("D", "B"))
    .then(lTry("D", "B")).then(lWrite("C", "A"))
  // The wait for the five minutes ends: from the chain (A→B 5, B→C 6), B signs in over its handover (7), so C, the
  // former reader, comes last in B's look; A's message 8 lies in B's mailbox; B ends. No state is quiet while the look
  // waits, and the five-minute step can come; after it C's pass can begin.
  action lWait: bool = oinitListP(true).then(osignin("B")).then(omsg("A")).then(ofan).then(ofan).then(oend("B"))
  // A session comes back past the search's limit of sign-ins. It is defined here, outside wayAOpenBoth, so that no
  // search can take this step: scripts only. The same for one more message of a session.
  action scriptReturn(s: str): bool = all { not(o.live.get(s)), o' = signedIn(o, s) }
  action scriptMsg(n: str): bool = o' = appended(o, { kind: "msg", sess: n, to: "", num: 0 })
  // Everybody is gone, and a look is left: four lists; C and then B ask for A; D, C and B end; dead D asks for B and
  // for C; B signs in and ends twice; D's try writes C→D (8), and C's try then writes A→C (9), which leads nowhere. All
  // four are gone, the look for A, [C, B], waits with nobody's reader there, and copy 5 waits in A's mailbox for
  // whoever comes back (P1's place in the look-list form).
  action lGone1: bool = oinitListP(false).then(lAsk("C", "A")).then(lNote("C", "A")).then(oend("D"))
    .then(lAsk("B", "A")).then(tStop("C", "A")).then(lPass("C", "A")).then(tStop("C", "A")).then(lPass("C", "A"))
    .then(omsg("A")).then(lNote("C", "A")).then(oend("C")).then(ofan).then(lHeld("C", "A")).then(oend("B"))
    .then(lAsk("D", "B")).then(osignin("B")).then(ofan).then(oend("B")).then(lAsk("D", "C")).then(tStop("D", "B"))
    .then(osignin("B")).then(ofan).then(lNote("D", "C")).then(lHeld("D", "C")).then(oend("B")).then(lWrite("D", "C"))
    .then(lWrite("C", "A")).then(ofan).then(leRead("C")).then(ofan).then(leRec("C")).then(leUnf("C")).then(leDel("C"))
  // A look stays behind a gone session: from the chain (A→B 5, B→C 6) D asks for B; B signs in over its handover, so
  // the look for B is [D, C] with C the former reader; D ends; A's message 7 reaches C; B signs in again and ends;
  // after the five minutes C's pass for B begins; C ends; D's try writes C→D (10), and C's try then writes B→C (11),
  // which leads nowhere. All four are gone; B's look waits with nobody's reader there, and A leads nowhere through B
  // with no look of its own.
  action lGone2: bool = oinitListP(true).then(lAsk("D", "B")).then(hbRead("C")).then(omsg("A")).then(lNote("D", "B"))
    .then(osignin("B")).then(oend("D")).then(ofan).then(oend("B")).then(ofan).then(ofetch("C", 7)).then(ogive("C", 7))
    .then(osignin("B")).then(oend("B")).then(orcpt("C", 7)).then(ofive("B")).then(lPass("C", "B"))
    .then(lHeld("D", "B")).then(tStop("D", "B")).then(lNote("C", "B")).then(hbWrite("C")).then(lHeld("C", "B"))
    .then(ofan).then(oend("C")).then(lAsk("D", "C")).then(lNote("D", "C")).then(lHeld("D", "C")).then(lWrite("D", "C"))
    .then(leRead("C")).then(lWrite("C", "B")).then(ofan).then(ofan).then(leRec("C")).then(leUnf("C")).then(leDel("C"))
  // Mail of A (12, one more than the search allows) and of B (13) comes while both lead nowhere. D comes back: the
  // look for B moves to D, and D reads the mail of B and of A, although A has no look of its own. C comes back: B→C
  // (11) leads to C again, the look ends, and C reads both.
  action lGone2Mail: bool = lGone2.then(roomOne).then(scriptMsg("A")).then(roomOne).then(omsg("B")).then(ofan)
    .then(ofan)
  // The pass moves a look on: C and then B ask for A; C ends; the pass goes to B, whose try notes A in B's record; B
  // ends, and its try stops; C's try writes A→C (6); the look ends, and B gets its notice, which marks A in B's record;
  // B signs in again. A's mail waits for whoever replaces C (VP1R): B holds A only along with its ended try and was
  // answered so.
  action lMark: bool = oinitListP(false).then(lAsk("C", "A")).then(oend("D")).then(omsg("A")).then(ofan)
    .then(lNote("C", "A")).then(tStop("C", "A")).then(lPass("C", "A")).then(lAsk("B", "A")).then(tStop("C", "A"))
    .then(lPass("C", "A")).then(tStop("C", "A")).then(lPass("C", "A")).then(lNote("C", "A")).then(oend("C"))
    .then(lPass("B", "A")).then(lNote("B", "A")).then(oend("B")).then(lAsk("C", "B")).then(lHeld("C", "A"))
    .then(tStop("B", "A")).then(tStop("C", "B")).then(lWrite("C", "A")).then(ofan).then(leRead("A"))
    .then(osignin("B")).then(leRec("A")).then(ofan).then(leUnf("A")).then(leDel("A"))
  // A note that comes after the notice: from the chain (A→B 5, B→C 6), A's message 7 is stored; C ends; D asks for B;
  // the look ends, and D hears that B went to C; fan-out copies 7 into C's mailbox; then D's try notes B, which brings
  // A, and stops. D was told already, and nobody left in B's list leads to D, so the note gets the mark. Fault
  // "look-end-silent" tells D nothing, so no mark: D holds A unanswered.
  action lNoteLate: bool = oinitListP(true).then(omsg("A")).then(oend("C")).then(lAsk("D", "B")).then(lEnd("B"))
    .then(ofan).then(lNote("D", "B")).then(tStop("D", "B"))
  // One stall lands at most one write to nowhere for a name (four lists, A gone): C asks for A, and its try reads A's
  // list (1); B asks for A; C ends, and the pass hands A to B, whose try reads 1 too; D's try writes C→D (5); B ends,
  // and D's try writes B→D (6); C's try writes A→C (7), which leads nowhere. B's try is refused: A's last entry is no
  // longer the one that it read. Fault "write-without-condition" lands B's write A→B (8) too, which leads nowhere
  // again.
  action lTwoTries: bool = oinitListP(false).then(lAsk("C", "A")).then(lNote("C", "A")).then(lHeld("C", "A"))
    .then(lAsk("B", "A")).then(oend("C")).then(lPass("B", "A")).then(lNote("B", "A")).then(lHeld("B", "A"))
    .then(lAsk("D", "C")).then(lTry("D", "C")).then(oend("B")).then(lAsk("D", "B")).then(lTry("D", "B"))
    .then(lWrite("C", "A")).then(lWrite("B", "A"))
}
