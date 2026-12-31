// -*- mode: Bluespec; -*-

module stall_notice_envoy_scenarios {
  pure val idle = {
    head:0,base:0,lost:0,repeat:0,close:0,offline:0,leave:0,subscribe:0,crash:0,
    lateRecovery:0,streamExpiry:false,scanDeadline:true,
  }
  pure val conflict = {conflicts:true,subscribed:true,reads:true,limits:idle,namespace:0,number:"1"}
  pure val nextHead = {...conflict,limits:{...idle,head:1}}
  pure val cleanBase = {...conflict,conflicts:false,limits:{...idle,base:1}}
  pure val repeatedBase = {...conflict,limits:{...idle,base:2}}
  pure val redelivery = {...conflict,limits:{...idle,repeat:1}}
  pure val terminal = {...conflict,limits:{...idle,close:1}}
  pure val offline = {...conflict,limits:{...idle,offline:1}}
  pure val newcomer = {...conflict,subscribed:false,limits:{...idle,subscribe:1}}
  pure val replacement = {...conflict,limits:{...idle,leave:1,subscribe:1}}
  pure val crashReplacement = {...replacement,limits:{...replacement.limits,crash:1}}
  pure val cleanReplacement = {...replacement,conflicts:false,limits:{...replacement.limits,base:1}}
  pure val inactiveHead = {...replacement,limits:{...replacement.limits,head:1}}
  pure val inactiveBase = {...replacement,limits:{...replacement.limits,base:1}}
  pure val inactiveReopen = {...replacement,limits:{...replacement.limits,close:1}}
  pure val lostBase = {...cleanBase,limits:{...cleanBase.limits,lost:1}}
  pure val returning = {...conflict,limits:{...idle,head:1,repeat:1,streamExpiry:true}}
  pure val lateRecovery = {...conflict,limits:{...idle,crash:1,lateRecovery:1}}
  pure val beforeChange = {...conflict,reads:false}
  pure val noSubscriber = {...conflict,subscribed:false}
  pure val unboundedScan = {...conflict,limits:{...idle,scanDeadline:false}}
  pure val ci = Set(
    conflict,nextHead,cleanBase,repeatedBase,redelivery,terminal,offline,newcomer,replacement,
    crashReplacement,cleanReplacement,lostBase,returning,lateRecovery,beforeChange,noSubscriber,unboundedScan,
    inactiveHead,inactiveBase,inactiveReopen,
    {...conflict,namespace:1}, {...conflict,namespace:2}, {...conflict,namespace:3},
    {...conflict,namespace:4,number:"0"}, {...conflict,namespace:5,number:"2147483648"}, {...conflict,namespace:6,number:"2147483647"},
    {...conflict,namespace:7},
  )
  pure val deep = ci.union(Set(
    {...conflict,limits:{...idle,head:2}},
    {...conflict,limits:{...idle,base:3}},
    {...conflict,limits:{...idle,repeat:2}},
    {...conflict,limits:{...idle,close:2}},
    {...conflict,limits:{...idle,offline:2}},
    {...conflict,limits:{...idle,leave:2,subscribe:2}},
    {...conflict,limits:{...idle,crash:2}},
    {...conflict,limits:{...idle,head:1,base:1}},
  ))
}
