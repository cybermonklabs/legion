/// A release, where p1 runs the build before fast batches and p2 the new one with its batches off.
module publish_order_release_test {
  import publish_order(EVENTS = 2, FAULTS = 1, STOPS = 0, SECOND = Set(), MIN_BATCH = 3, EARLIER = Set("p1"), SECOND_EARLIER = Set()).* from "./publish_order"

  action stay = all { same_process, same_rest }
  action arrives(p: str): bool = if (canArrive(process.get(p).out.get(TOPIC))) arrive(p, TOPIC) else stay
  action hears(p: str): bool = if (answered(process.get(p).out.get(TOPIC))) hear(p, TOPIC) else stay

  // p1 does not know that its hold ran out between two passes. It reads and sends two events that p2 never counted as
  // sent before, and the stream has not committed the second.
  run batchesBesideTheEarlierBuildTest = init.then(lapse).then(ask("p2")).then(readHighest("p2"))
    .then(commit).then(commit).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC)).then(arrive("p1", TOPIC))
    .then(read("p2")).then(arrives("p2")).then(hears("p2")).then(arrives("p2")).then(hears("p2")).then(record("p2"))
    .expect(nothingLost)
}
