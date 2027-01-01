// -*- mode: Bluespec; -*-

module stall_notice_envoy_fast_liveness {
  import stall_notice_envoy_scenarios as S from "./stall_notice_envoy_scenarios"
  import stall_notice_envoy(
    PRS=Set("A"),READS=Set(false,true),MAX_HEAD=1,MAX_BASE=1,MAX_LOST=1,MAX_REPEAT=0,
    MAX_CLOSE=1,MAX_OFFLINE=0,MAX_LEAVE=1,MAX_SUBSCRIBE=1,MAX_CRASH=0,
  ) as M from "./stall_notice_envoy"
  var phase: int
  action init = {
    nondet scenario=0.to(4).oneOf()
    nondet reads=Set(false,true).oneOf()
    all {
      phase'=if(scenario==3) 0 else 12,
      M::initWithLimits(Map("A"->true),Map("A"->scenario!=1),Map("A"->true),if(scenario==0) reads else true,
        if(scenario==3) {...S::idle,leave:1,subscribe:1,close:1}
        else if(scenario==1) {...S::idle,base:1,lost:1}
        else if(scenario==2) {...S::idle,scanDeadline:false}
        else if(scenario==4) {...S::idle,head:1}
        else S::idle),
    }
  }
  action step = any {
      all {phase<12,phase'=phase+1,any {
        all {phase==0,M::applyHeadEvent("A")},
        all {phase==1,M::compute("A")},
        all {Set(2,6).contains(phase),M::readStart("A")},
        all {Set(3,7).contains(phase),M::applyAnswer("A")},
        all {Set(4,5).contains(phase),M::tick},
        all {phase==8,M::publish("A")},
        all {phase==9,M::deliver("A")},
        all {phase==10,M::leave("A")},
        all {phase==11,M::subscribe("A")},
      }},
      all {phase>=12,phase'=phase,M::step},
      all {phase'=phase,M::stutter},
  }
  temporal told: int = M::told
  temporal guardsAgree =
    always(eventually(mustChange(step, (phase, M::vars)))) or M::guardsAgreeOnStutters
  temporal toldCurrent = M::toldCurrent
  temporal toldBeforeTheChange = M::toldBeforeTheChange or M::toldCurrentBeforeTheChange
  temporal toldDespiteALostEvent = M::toldDespiteALostEvent or M::toldCurrentDespiteALostEvent
  temporal toldWithoutEvents = M::toldWithoutEvents or M::toldCurrentWithoutEvents
  temporal toldWithoutGitHub = M::toldWithoutGitHub or M::toldCurrentWithoutGitHub
  temporal toldWithoutReads = M::toldWithoutReads or M::toldCurrentWithoutReads
  temporal toldWithoutTicks = M::toldWithoutTicks or M::toldCurrentWithoutTicks
  temporal toldWithoutPublish = M::toldWithoutPublish or M::toldCurrentWithoutPublish
  temporal toldWithoutSessions = M::toldWithoutSessions or M::toldCurrentWithoutSessions
  temporal toldWithoutLateCopies = M::toldWithoutLateCopies or M::toldCurrentWithoutLateCopies
  temporal toldWithoutScanDeadline = M::toldWithoutScanDeadline or M::toldCurrentWithoutScanDeadline
  temporal toldWithoutRetention = M::toldWithoutRetention or M::toldCurrentWithoutRetention
}
