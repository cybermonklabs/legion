// -*- mode: Bluespec; -*-
// Scripted runs of module wayAStays. Each passes on the form; each fault's run (`...FaultStays...`) fails on its
// fault's copy.
module way_a_stays_test {
  import wayAStays.* from "./way_a_stays"

  // The first write (3) is refused on the earlier stay's copy of 4, which gives only the condition; 3 lands. The
  // subagent gap comes, and the write of 4 is refused on it: the floor comes from the present stay's copy of 3 below
  // it; 4 lands. A former owner's gap with no number lands, and the write of 5 is refused on it: the floor is 4; 5
  // lands.
  action staysRun: bool = init.then(read).then(read).then(writeCopy).then(writeCopy)
    .then(subGap).then(writeCopy).then(writeCopy).then(lateGap).then(read).then(writeCopy).then(writeCopy)
  run staysCaseStaysTest = staysRun.expect(BehindNoLossInStay and NoRepeatInStay and stayCopies(mbox) == Set(3, 4, 5) and wr.top == 4)
  // wayABehind's `refusedEarlyCaseBehindTest` in a single stay, with no earlier stay's entry: copies 3 and 4 land; the
  // writer stops; the next owner reads 3 alone, is refused on the mailbox's two copies, and reads 4 after, which is not
  // above the floor. Nothing is written twice, and nothing waits.
  run singleStayCaseStaysTest = initWith([]).then(read).then(writeCopy).then(read).then(writeCopy).then(restart)
    .then(read).then(writeCopy).then(read)
    .expect(BehindNoLossInStay and mbox == [{ kind: "copy", src: 3, stay: 2 }, { kind: "copy", src: 4, stay: 2 }]
      and wr.buf == [] and wr.top == 4)
  // Fault SF1: the first refusal takes the floor 4 from the earlier stay's copy, and 3 and 4 are never copied.
  run floorFromEarlierStayFaultStaysTest = init.then(read).then(read).then(writeCopy).expect(BehindNoLossInStay)
  // Fault SF2: the subagent gap names 4, the present stay's next owed message; the refusal on it takes the floor 4,
  // and 4 is never copied.
  run subagentGapNumberFaultStaysTest =
    init.then(read).then(read).then(writeCopy).then(writeCopy).then(subGap).then(writeCopy).expect(BehindNoLossInStay)
  // Fault SF3: a former owner's copy of 3 lands, then its gap with no number. The refusal on the gap takes no floor, and
  // 3 is copied again; the form takes the floor 3 and copies 4.
  run gapLosesCopyFloorFaultStaysTest =
    init.then(read).then(lateCopy).then(lateGap).then(read).then(writeCopy).then(writeCopy).expect(NoRepeatInStay)
}
