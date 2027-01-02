// -*- mode: Bluespec; -*-
module way_a_names_test {
  import wayANames.* from "./way_a_names"

  action keep2: bool = r2s' = r2s
  action keep1: bool = r1s' = r1s

  // Rule 1 with a stop between the two writes: the read service takes Da out of b's list and stops; the tool asks
  // again, the end is written, and `ended` comes. b is replaced right after; c takes b's names but not Da. Once the end
  // has left the log, a message to a goes by the old path alone, and c does not get Da.
  action moveBackStop: bool =
    all { r1init, r2init }.then(all { moveBack, keep2 }).then(all { takeName, keep2 })
      .then(all { askAgain, keep2 }).then(all { askAgain, keep2 })
      .then(all { replaceHolder, keep2 }).then(all { hours(ENDLIFE), keep2 }).then(all { mailToA, keep2 })

  // Rule 2: b crashes with its own list in flight; c replaces b and takes its names; b's late list lands above c's. A
  // message to a goes to c, which reads its own mailbox.
  action lateHolderList: bool =
    all { r1init, r2init }.then(all { cReplacesB, keep1 }).then(all { lateList, keep1 }).then(all { mailToA2, keep1 })
  run moveBackCaseTest = moveBackStop.expect(OnePath and DeliveredR1 and not(r1s.clist.contains("Da")))
  // Fault "no-note": c takes Da back with b's other names, and after 72 hours both paths deliver.
  run noNoteTest = moveBackStop.expect(OnePath)
  // Fault "end-first": the end is written, the read service stops, the tool asks again and hears `ended` with Da still
  // in b's list; after 72 hours both paths deliver.
  run endFirstTest =
    all { r1init, r2init }.then(all { moveBack, keep2 }).then(all { askAgain, keep2 }).then(all { askAgain, keep2 })
      .then(all { hours(ENDLIFE), keep2 }).then(all { mailToA, keep2 })
      .expect(OnePath)
  run lateListCaseTest = lateHolderList.expect(InheritedMailRead and r2s.copies[0]._2 == "c")
  // Fault "late-list-names": the late list's place decides; the message goes to b's mailbox above the place up to which
  // c read it, which nobody reads.
  run lateListNamesTest = lateHolderList.expect(InheritedMailRead)
}
