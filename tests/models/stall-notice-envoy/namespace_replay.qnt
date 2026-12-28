module stall_notice_envoy_namespace_sequence {
  const AMBIGUOUS: bool
  import stall_notice_envoy(
    PRS=Set("A","B"),READS=Set(true),MAX_HEAD=1,MAX_BASE=1,MAX_LOST=0,MAX_REPEAT=0,
    MAX_CLOSE=0,MAX_OFFLINE=0,MAX_LEAVE=0,MAX_SUBSCRIBE=0,MAX_CRASH=0,
  ) as M from "./stall_notice_envoy"
  var phase: int
  action init = all {phase'=0,M::initNamespaceCase(AMBIGUOUS,"1",false)}
  action step = all {
    phase<11,phase'=phase+1,
    any {
      all {phase==0,M::requestNamespace},
      all {phase==1,M::discoverNamespace},
      all {phase==2,M::scanTargets},
      all {Set(3,7).contains(phase),M::readPass},
      all {Set(4,8).contains(phase),M::applyPass},
      all {Set(5,6).contains(phase),M::tick},
      all {phase==9,M::publishNamespace},
      all {phase==10,M::deliverNamespace},
    },
  }
  val canonicalRepositoryIdentity = M::canonicalRepositoryIdentity
}
module stall_notice_envoy_namespace_single {
  import stall_notice_envoy_namespace_sequence(AMBIGUOUS=false).*
}
module stall_notice_envoy_namespace_ambiguous {
  import stall_notice_envoy_namespace_sequence(AMBIGUOUS=true).*
}
