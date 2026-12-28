module interest_timing_test {
  import stall_notice_envoy(
    PRS=Set("A"),READS=Set(true),MAX_HEAD=0,MAX_BASE=0,MAX_LOST=0,MAX_REPEAT=0,
    MAX_CLOSE=0,MAX_OFFLINE=0,MAX_LEAVE=1,MAX_SUBSCRIBE=0,MAX_CRASH=0,LEASE_TICKS=3,RENEW_TICKS=3,
  ).* from "./stall_notice_envoy"
  action start=initWith(Map("A"->true),Map("A"->true),Map("A"->true),true)
  run readNow=readStart("A").then(applyAnswer("A"))
  run departureBeforeFirstScanStopsUnknownRetriesTest=start.then(applyHeadEvent("A"))
    .then(leave("A")).then(readNow).then(tick).then(readNow).then(tick).then(readNow).then(tick)
    .expect(rec.get("A").interest == 0 and not(due(rec.get("A"))))
}
