module mailboxTailTest {
  import promise.* from "./delivery_promise"

  run retainedExcludedTailTest = initProfile("restore")
    .then(restore(2, 2)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(registerN).then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(not(client("N").reading) and client("N").rseq == 5 and
      itemAt(5).ctx == "O" and itemAt(5).kind == "rebuild_complete" and not(activated("N")))

  run mergedReadKeepsSelectedMailboxesTest = initProfile("restartFanoutRestore")
    .then(registerN).then(copyStep(1)).then(restartOwner).then(restoreFanout(1)).then(restartOwner)
    .then(rebuildStep(3)).then(startN).then(readNext("N")).then(readNext("N"))
    .expect(activated("N") and not(client("N").reading) and client("N").rseq == 5 and
      itemAt(3).ctx == "N" and itemAt(3).kind == "register" and itemAt(5).ctx == "O")

  run restoredWatermarksVoidTest = initProfile("restartRestore")
    .then(registerN).then(startN).then(copyStep(1)).then(restartOwner).then(copyStep(2)).then(restore(2, 3))
    .then(restartOwner).then(readNext("N"))
    .expect(client("N").sid == 2 and client("N").accAt == -1 and client("N").regAt == -1)

  run excludedTailStartsReadTest = initProfile("restore")
    .then(registerN).then(startN).then(readNext("N"))
    .then(restoreFanout(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .expect(not(client("N").reading) and heartbeatEnabled("N"))
    .then(heartbeat("N")).then(readNext("N"))
    .expect(not(client("N").reading) and client("N").rseq == 4)
}
