module restore_limit_test {
  import mark_copy.* from "./mark_copy"
  action hear: bool = all {
    nondet a = w.lane.filter(a => a.s == "S").oneOf()
    ownerHears(a),
  }
  action beforeRestore = init
    .then(ownerSuspend("S"))
    .then(fanMark)
    .then(fanCopy)
    .then(fanRecord)
    .then(fanAnswer)
    .then(hear)
    .then(takeBackup)
    .then(retireArrives("S"))
    .then(retireLands("S"))
    .then(fanRetire("S"))
  action retired = beforeRestore
    .then(fanCopy)
    .then(fanRecord)
    .then(fanAnswer)
    .then(retireAnswersDone("S"))
    .expect(retiredHasNoMark)
  action recovered = retired
    .then(wholeRestore)
    .then(fanStarts)
    .then(reconSettle("S"))
    .then(reconSettle("T"))
    .then(reconNextPass)
    .then(reconSettle("S"))
    .then(reconSettle("T"))
    .then(reconFinishes)
    .expect(retiredHasNoMark)
    .expect(rec("S").has and not(rec("S").ended) and w.retireDone.contains("S") and not(w.heads.get("S").live))
    .expect(gh.allowedId.get("S") == rec("S").writeId and gh.paths.contains("restoreWakeStored"))
  run wholeRestoreLosesRetireEndTest = recovered
    .expect(not(SESSIONS.forall(s =>
      (w.retireDone.contains(s) and marksCurrent) implies not(rec(s).has and not(rec(s).ended)))))
  run sameNOverwriteDischargesAllowanceTest = recovered
    .then(any { postRestoreOverwrite("S"), all { not(faultIs("restore-same-n-overwrite")), emit(A("check", "", 0), w, gh) } })
    .expect(retiredHasNoMark)
}
