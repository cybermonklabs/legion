module closed_interest_test {
  import stall_notice_envoy(
    PRS=Set("A"),READS=Set(true),MAX_HEAD=0,MAX_BASE=0,MAX_LOST=0,MAX_REPEAT=0,
    MAX_CLOSE=1,MAX_OFFLINE=0,MAX_LEAVE=1,MAX_SUBSCRIBE=1,MAX_CRASH=0,LEASE_TICKS=3,RENEW_TICKS=3,
  ).* from "./stall_notice_envoy"
  action start=initWith(Map("A"->true),Map("A"->true),Map("A"->true),true)
  run readNow=readStart("A").then(applyAnswer("A"))
  run closedWhileUnsubscribedCannotTellLaterSessionTest=start.then(applyHeadEvent("A"))
    .then(compute("A")).then(readNow).then(tick).then(tick).then(readNow)
    .then(publish("A")).then(deliverWith("A",0)).then(leave("A"))
    .then(close("A")).then(applyHeadEvent("A"))
    .expect(rec.get("A").owed and rec.get("A").interest == 0 and not(due(rec.get("A"))))
    .then(subscribe("A")).then(scan("A")).then(readNow)
    .expect(rec.get("A").closed and rec.get("A").standing == -1 and inbox.get("A") == Set() and rec.get("A").history.contains((0,1)))
}
