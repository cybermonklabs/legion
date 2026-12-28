module claim_clock_test {
  import stall_notice_envoy(
    PRS=Set("A","B"),READS=Set(true),MAX_HEAD=0,MAX_BASE=0,MAX_LOST=0,MAX_REPEAT=0,
    MAX_CLOSE=0,MAX_OFFLINE=0,MAX_LEAVE=0,MAX_SUBSCRIBE=0,MAX_CRASH=0,LEASE_TICKS=3,RENEW_TICKS=3,
  ).* from "./stall_notice_envoy"

  run twoEarlierQueriesExceedOneClaimTest = initClaimClock.then(step).then(step).then(step).then(step)
    .expect(env.clock.now==4 and env.clock.passAt==0 and inflight.get("A").length()==0)

  run laterChunkClaimsAfterPassClockExpiredTest = initClaimClock.then(step).then(step).then(step).then(step).then(step)
    .expect(env.clock.owner.get("B")==1 and env.clock.until.get("B")==7 and inflight.get("B").length()==1)

  run competingReaderCannotStealLaterChunkTest = initClaimClock.then(step).then(step).then(step).then(step).then(step).then(step)
    .expect(env.clock.phase==6 and env.clock.owner.get("B")==1 and inflight.get("B").length()==1 and freshChunkClaims)
}
