// -*- mode: Bluespec; -*-
// Scripted runs of module wayARow. Each passes on the form; each fault's run (`...FaultRow...`) fails on its fault's
// copy.
module way_a_row_test {
  import wayARow.* from "./way_a_row"

  action six: bool = rpass(6).then(rrenew)
  action day: bool = six.then(six).then(six).then(six)
  action fiveDays: bool = day.then(day).then(day).then(day).then(day)
  action away72: bool = rpass(6).then(rpass(6)).then(rpass(6)).then(rpass(6)).then(rpass(6)).then(rpass(6))
    .then(rpass(6)).then(rpass(6)).then(rpass(6)).then(rpass(6)).then(rpass(6)).then(rpass(6))
  // An agent with nothing unread is away 72 hours, its list unrenewed, and signs in again; the row still stands when
  // fan-out meets the new list, and the agent hears "nothing".
  action away: bool = rinit.then(rleave).then(away72).then(rback).then(rask)
  // The same with fan-out standing still 72 hours from the last renewal that it met.
  action stillOn: bool = rinit.then(six).then(rstill).then(day).then(day).then(day).then(rgo).then(rask)
  // The last copy is 80 hours old and has ended; the row was renewed an hour ago; the next copy is refused with 0. The
  // row's copy time says that the copy ended by age, and the next copy is written.
  action oldCopy: bool =
    rinit.then(rcopy).then(day).then(day).then(day).then(six).then(rpass(1)).then(rrenew).then(rpass(1)).then(rcopy)
  run quietCaseRowTest = rinit.then(fiveDays).then(rask).expect(rowChecks and rs.answer == "nothing")
  // An agent that renews its list but reads nothing for five days, with one unread copy, which ends after 72 hours.
  run suspendedCaseRowTest = rinit.then(rcopy).then(fiveDays).then(rask).expect(rowChecks and rs.answer == "gap")
  // The agent read its copy before those five days: "nothing".
  run readCaseRowTest = rinit.then(rcopy).then(rread).then(fiveDays).then(rask).expect(rowChecks and rs.answer == "nothing")
  run awayCaseRowTest = away.expect(rowChecks and rs.answer == "nothing")
  // Fault RW1: the row ended at 72 hours, fan-out writes the gap entry, and the agent hears of a gap that is none.
  run awayFaultRowTest = away.expect(RowNoFalseGap)
  run stillCaseRowTest = stillOn.expect(rowChecks and rs.answer == "nothing")
  run stillFaultRowTest = stillOn.expect(RowNoFalseGap)
  run oldCopyCaseRowTest = oldCopy.expect(rowChecks and rs.items.length() == 2)
  // Fault RW2: the renewal wrote its own time as the copy's, so the copy looks an hour old, and the sign stops fan-out.
  run oldCopyFaultRowTest = oldCopy.expect(RowNoFalseSign)
}
