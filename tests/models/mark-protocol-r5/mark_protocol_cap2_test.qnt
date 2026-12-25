// -*- mode: Bluespec; -*-
/// Two partitions contend for the count key, then both sessions hold actual records.
module mark_protocol_cap2_test {
  import mark_protocol(CAP = 2).* from "./mark_protocol"

  run twoRecordsAfterCountConflictTest = initWith(List("oT"))
    .then(ownerSuspend("S")).then(ownerSuspend("T"))
    .then(fanRead("p1")).then(fanRead("p2"))
    .then(fanCountWrite("p1")).then(fanCountWrite("p2"))
    .expect(countConflictRetried and st.count == 1 and not(st.pending.get("p2").has))
    .then(fanCreate("p1"))
    .then(fanRead("p2")).then(fanCountWrite("p2")).then(fanCreate("p2"))
    .expect(rec("S").has and rec("T").has and st.count == 2
      and countMatchesRecords and countWithinCap and allInvariants)
}
