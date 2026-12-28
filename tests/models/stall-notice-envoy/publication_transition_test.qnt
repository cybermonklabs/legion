module publication_transition_test {
  import stall_notice_envoy(
    PRS=Set("A"),READS=Set(true),MAX_HEAD=1,MAX_BASE=1,MAX_LOST=0,
    MAX_REPEAT=0,MAX_CLOSE=0,MAX_OFFLINE=0,MAX_LEAVE=0,MAX_SUBSCRIBE=0,MAX_CRASH=0,LEASE_TICKS=3,RENEW_TICKS=3,
  ).* from "./stall_notice_envoy"
  action start=initWith(Map("A"->true),Map("A"->true),Map("A"->true),true)
  run readNow=readStart("A").then(applyAnswer("A"))
  run obsoletePendingHeadKeepsStandingRecipientsTest=start.then(applyHeadEvent("A"))
    .then(compute("A")).then(readNow).then(tick).then(tick).then(readNow)
    .then(pushBaseWith(Map("A"->false),false)).then(applyBaseEvent).then(compute("A")).then(readNow)
    .then(publish("A"))
    .expect(rec.get("A").standing == -1 and rec.get("A").reached == Set() and rec.get("A").history.contains((0,1)))
}
