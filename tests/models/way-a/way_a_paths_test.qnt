// -*- mode: Bluespec; -*-
// Scripted runs of module wayAPaths.
module way_a_paths_test {
  import wayAPaths.* from "./way_a_paths"

  // B2: b replaces a, its names come and it reads a's old mailbox; b's list ends; a message to a is published, and only
  // then does c move here, replace b and name b and a. The ended list keeps a's name, so the copy goes into b's
  // mailbox, and c reads it there. Fault S5 drops the inherited names at the end: b, which is to get it, never does.
  action endedList =
    pinit("chain")
      .then(preplace("b")).then(pnames("b"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
      .then(preadOld("b", "a"))
      .then(plistEnd("b")).then(ppublish("Da"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
      .then(pmove(0)).then(preplace("c")).then(pnames("c"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))

  // A's program writes a list that names b's direct name and not T. The list is refused whole, so a's list before it
  // (T) still counts: a gets the message of T and not b's direct mail.
  action foreignNameList =
    pinit("behind")
      .then(plist("a", Set("Db"))).then(ppublish("T")).then(ppublish("Db"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(pbatch("r1"))

  // Direct mail for c waits in the log (Dc at 3, then T at 4) when c starts here as a new session at 5. Its first list
  // starts a mark from 3; the read-back copies Dc and not T, and the mark goes.
  action newWithMail =
    pinit("newSession")
      .then(ppublish("Dc")).then(ppublish("T")).then(pnew("c"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(pbatch("r1"))

  // T3: a is replaced by b and b's names come; a wakes (signs in again), so Da leaves b's list and a gets its direct
  // mail; a leaves again (its list ends), and its ended list keeps Da, since no later list holds it.
  action wakeLeave: bool =
    pinit("chain").then(preplace("b")).then(pnames("b")).then(psignin("a")).then(ppublish("Da"))
      .then(plistEnd("a")).then(ppublish("Da"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))

  // R4: c moves here owed from place 2, then its program writes a list without T. With the read-back judging by the
  // newest list, u3 is passed over for c, though c's move list owed it.
  run newestListBehindTest =
    pinit("behind").then(ppublish("T")).then(pmove(2)).then(plist("c", Set())).then(pliveStep("r1"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(prbStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(pclear("r1", "c")).then(pbatch("r1"))
      .expect(AtLeastOnceP)

  // S2: a chain of three: b replaces a, c moves here and replaces b. With only the direct predecessor's name added,
  // c's list lacks a's name: a's next direct message goes to a and b, and c, which holds a's mail now, never gets it.
  run directPredecessorOnlyTest =
    pinit("chain").then(preplace("b")).then(pnames("b")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1")).then(preadOld("b", "a")).then(pmove(0))
      .then(preplace("c")).then(pnames("c")).then(ppublish("Da")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(pclear("r1", "c")).then(pbatch("r1"))
      .expect(AtLeastOnceP)

  // C1: Chain's rules, then FastChain's order: b replaces a, its names come and it reads a's old mailbox; c moves here
  // and replaces b, its names come, then b signs in again. With the names that came through b kept, c's list keeps a's
  // name, so c gets a's direct mail while b is live.
  run chainSigninTest =
    pinit("chain").then(preplace("b")).then(pnames("b")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1")).then(preadOld("b", "a")).then(pmove(0))
      .then(preplace("c")).then(pnames("c")).then(psignin("b")).then(ppublish("Da")).then(pliveStep("r1"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(prbStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .expect(DirectMailPrivate)

  // The same chain with the repair: a's mail published before b signs in again goes to c, and the one after it to b
  // alone, since a's name came to c through b.
  run chainSigninCaseTest =
    pinit("chain")
      .then(preplace("b")).then(pnames("b"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
      .then(preadOld("b", "a"))
      .then(pmove(0)).then(preplace("c")).then(pnames("c")).then(ppublish("Da")).then(psignin("b")).then(ppublish("Da"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(pliveStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(pbatch("r1"))
      .expect(DirectMailPrivate and AtLeastOnceP and chainMoveSeen and boxes.get("b").indices().exists(i => boxes.get("b")[i] == 10)
        and not(boxes.get("c").indices().exists(i => boxes.get("c")[i] == 10)))
  run endedListTest = endedList.expect(AtLeastOnceP)
  run endedListCaseTest = endedList.then(preadOld("c", "b"))
    .expect(AtLeastOnceP and DirectMailPrivate and boxes.get("b").indices().exists(i => boxes.get("b")[i] == 6)
      and oldRead.contains(("c", 6)))
  run foreignNameListCaseTest = foreignNameList
    .expect(AtLeastOnceP and DirectMailPrivate and boxes.get("a") == [4])
  // Fault P1: the list counts with the foreign name filtered out, so a follows nothing.
  run listFilteredTest = foreignNameList.expect(AtLeastOnceP)
  // Fault S1: the list counts whole, so a gets b's direct mail instead of T.
  run uncheckedDirectNameTest = foreignNameList.expect(AtLeastOnceP)
  run newWithMailCaseTest =
    newWithMail.then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(pclear("r1", "c")).then(pbatch("r1"))
      .expect(AtLeastOnceP and DirectMailPrivate and boxes.get("c") == [3] and not(pb.marks.get("c").on))
  // Fault D1: the first list starts no mark, and Dc, which waited for c, is never copied.
  run newNoMarkTest = newWithMail.expect(AtLeastOnceP)
  run wakeLeaveCaseTest =
    wakeLeave.expect(AtLeastOnceP and DirectMailPrivate and boxes.get("a") == [6, 8] and boxes.get("b") == [])
  // Fault "ended-drops-own" (T3): an ended list drops its own direct name, and Da after a left lands nowhere.
  run endedDropsOwnTest = wakeLeave.expect(AtLeastOnceP)
}
