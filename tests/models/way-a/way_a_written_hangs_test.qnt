// -*- mode: Bluespec; -*-
// Scripted runs of the hangs in module wayAWritten. The closing is at C. Each passes on the form; each fault's run
// fails on its fault's copy.
module way_a_written_hangs_test {
  import wayAWritten.* from "./way_a_written"

  pure val C = 100
  pure val TWOCLOSE = LAST + LISTSTILL + STALE
  action wsame: bool = all { wenv' = wenv, wkeepJudges, wkeepGhost }
  action noticeIf(s: str): bool = if (wenv.rule) notice(s) else wsame
  // Time passes for d s while server s hangs; with the rule, Dispatch sees a hang longer than SHORT in its NOTE + 1st
  // second, and not a shorter one.
  action hangFor(s: str, d: int): bool =
    if (d > unseenLimit) wtick(NOTE + 1).then(noticeIf(s)).then(wtick(d - NOTE - 1)) else wtick(d)
  // The list's leader stands still at the closing for LISTSTILL; it wakes, and the STALE that the wake gives passes.
  action closingHang(p: str, r: bool): bool =
    winitRule(p, r).then(wtick(C)).then(listStill).then(wclose).then(hangFor(LIST, LISTSTILL)).then(listWake)
      .then(wtick(STALE))
  // A first hang at the end of the closing's initial stale window maximizes the old-list window.
  action lateHang(p: str, r: bool): bool =
    winitRule(p, r).then(wtick(C)).then(wclose).then(wtick(STALE)).then(listStill)
      .then(hangFor(LIST, LISTSTILL)).then(listWake).then(wtick(STALE))
  // In the last second of that STALE the leader stands still again for d (budget k), wakes, and STALE passes again.
  action leaderAgain(k: str, d: int): bool = listStillFor(k).then(hangFor(LIST, d)).then(listWake).then(wtick(STALE))
  // r1 signs in on h1, whose clock stepped back, reads the old list and stands still with it.
  action signInOld: bool = connect("r1", "h1", CLOCK).then(readListAs("r1", "public")).then(standStill("r1"))
  // A message is written in r1's connection's last second; r1 comes back and judges it.
  action lastSecond: bool =
    wtick(LIFE + CLOCK + CLOSING - 1).then(wpublish).then(deliver("r1")).then(comeBack("r1")).then(judgeMsg("r1", 0))
  // h1 stands still from r1's connection's last second for hh.
  action hubAtEnd(hh: int): bool = wtick(LIFE + CLOCK + CLOSING - 1).then(hubStill("h1")).then(hangFor("h1", hh))
  // A message is written in the second in which h1 resumes; h1 passes it on, and r1 comes back and judges it.
  action atResume: bool = wpublish.then(hubResume("h1")).then(comeBack("r1")).then(judgeMsg("r1", 0))

  // Order (1): the list's leader stands still at the closing, wakes, stands still again in the last second of its STALE
  // and wakes again; r1 signs in at the end of that STALE; h1 stands still from the connection's last second; r1 judges
  // by the old list a message written as h1 resumes. Without the rule: TWOCLOSE + HOLD (2,079 s; 2,164 s with a hub
  // hang of 480 s), past WAIT. With the rule the WAIT begins again when Dispatch sees h1's hang.
  action orderOne(p: str, r: bool, hh: int): bool =
    closingHang(p, r).then(leaderAgain("still", LISTSTILL)).then(signInOld).then(hubAtEnd(hh)).then(atResume)
  // Order (2): the list's leader stands still at the closing and wakes; r1 signs in at the end of its STALE; h1 stands
  // still from the connection's last second, resumes, and stands still again in that second, before it ends the
  // connection; r1 judges by the old list a message written as h1 resumes again. Without the rule: LAST + 2 HOLD (1,974
  // s; 2,144 s with hub hangs of 480 s), past WAIT.
  action orderTwo(p: str, r: bool, hh: int): bool =
    closingHang(p, r).then(signInOld).then(hubAtEnd(hh)).then(hubResume("h1")).then(hubStill("h1"))
      .then(hangFor("h1", hh)).then(atResume)
  action leaderThrice(r: bool): bool =
    lateHang("threeHangs", r).then(leaderAgain("still", LISTSTILL)).then(leaderAgain("still", LISTSTILL))
      .then(signInOld).then(lastSecond)
  run orderOneCaseTest = orderOne("threeHangs", false, HOLD).expect(not(WrittenSecrecy) and oldLatest == TWOCLOSE + HOLD)
  run orderOne480CaseTest =
    orderOne("threeHangs480", false, HOLDLONG).expect(not(WrittenSecrecy) and oldLatest == TWOCLOSE + HOLDLONG)
  run orderOneRuleCaseTest = orderOne("threeHangs", true, HOLD)
    .expect(WrittenSecrecy and oldLatest == TWOCLOSE + HOLD and wenv.restartAt == C + TWOCLOSE + NOTE + 1)
  run orderOneRule480CaseTest = orderOne("threeHangs480", true, HOLDLONG)
    .expect(WrittenSecrecy and oldLatest == TWOCLOSE + HOLDLONG and wenv.restartAt == C + TWOCLOSE + NOTE + 1)
  run orderTwoCaseTest = orderTwo("threeHangs", false, HOLD).expect(not(WrittenSecrecy) and oldLatest == LAST + 2 * HOLD)
  run orderTwo480CaseTest =
    orderTwo("threeHangs480", false, HOLDLONG).expect(not(WrittenSecrecy) and oldLatest == LAST + 2 * HOLDLONG)
  run orderTwoRuleCaseTest = orderTwo("threeHangs", true, HOLD)
    .expect(WrittenSecrecy and oldLatest == LAST + 2 * HOLD and wenv.restartAt == C + LAST + HOLD + NOTE + 1)
  // The leader hangs at the end of the initial stale window, then at the end of each wake's stale window.
  // Two hangs reach 1,704 s; three reach 2,204 s. Only the latter exceed the wait.
  run leaderTwiceCaseTest =
    lateHang("twoHangs", false).then(leaderAgain("still", LISTSTILL)).then(signInOld).then(lastSecond)
      .expect(WrittenSecrecy and oldLatest == TWOLAST)
  run leaderThriceCaseTest = leaderThrice(false).expect(not(WrittenSecrecy) and oldLatest == THREELAST)
  run leaderThriceRuleCaseTest =
    leaderThrice(true).expect(WrittenSecrecy and oldLatest == THREELAST and wenv.restartAt == C + STALE + 2 * (LISTSTILL + STALE) + NOTE + 1)
  // Two seen long hangs plus two unseen 12-s hangs reach 1,768 s without a restart, leaving 32 s.
  run unseenShortCaseTest =
    lateHang("hangsShort", true).then(leaderAgain("short", SHORT)).then(leaderAgain("short", SHORT))
      .then(leaderAgain("still", LISTSTILL)).then(signInOld).then(lastSecond)
      .expect(WrittenSecrecy and oldLatest == UNSEENLAST and wenv.restartAt == -1 and wenv.hangs == 2)
  // Two seen hangs and two unseen 20-s hangs, each at the leader's last stale second: 1,784 s, leaving 16 s.
  run unseenTwentyCaseTest =
    lateHang("hangsShort20", true).then(leaderAgain("short", 20)).then(leaderAgain("short", 20))
      .then(leaderAgain("still", LISTSTILL)).then(signInOld).then(lastSecond)
      .expect(WrittenSecrecy and oldLatest == 1784 and oldSlack == 16 and wenv.restartAt == -1 and wenv.hangs == 2)

  // Fault "servers-not-hangs": order (1) has hangs of two servers only, so the WAIT does not begin again.
  run serversNotHangsTest = orderOne("threeHangs", true, HOLD).expect(WrittenSecrecy)
  // Fault "ongoing-not-counted": the list's leader stands still NOTE + 2 s before the closing, and Dispatch sees it
  // before the closing; the count begins while it still hangs, and the fault does not count it. Two more hangs of the
  // leader count two, so the WAIT does not begin again; r1 judges by the old list a message written 2,172 s after the
  // closing.
  run ongoingNotCountedTest =
    winitRule("threeHangs", true).then(wtick(C - NOTE - 2)).then(listStill).then(wtick(NOTE + 1)).then(notice(LIST))
      .then(wtick(1)).then(wclose).then(wtick(LISTSTILL - NOTE - 2)).then(listWake).then(wtick(STALE))
      .then(leaderAgain("still", LISTSTILL)).then(leaderAgain("still", LISTSTILL)).then(signInOld).then(lastSecond)
      .expect(WrittenSecrecy)
}
