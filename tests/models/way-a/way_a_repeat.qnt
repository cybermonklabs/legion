module wayARepeat {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a"

  action restored: bool =
    copiedIn("logRestore").then(writeRow("r1", "s1")).then(logRestore(3)).then(reconnect("r2")).then(readIds("r2"))
      .then(takeover("r2"))
  run repeatBeforeProbe = restored.expect(NoRepeat)
  run repeatAfterRestoreProbe = restored.then(r2Copies("s1")).expect(not(NoRepeat) and allButRepeat
    and ghost.repeats == Set(("s1", 1, 3)) and log.id == 2)
}
