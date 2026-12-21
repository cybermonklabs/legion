module namespace_test {
  import stall_notice_envoy(
    PRS=Set("A","B"),READS=Set(true),MAX_HEAD=1,MAX_BASE=1,MAX_LOST=0,MAX_REPEAT=0,
    MAX_CLOSE=0,MAX_OFFLINE=0,MAX_LEAVE=0,MAX_SUBSCRIBE=0,MAX_CRASH=0,
  ).* from "./stall_notice_envoy"

  action readNow = readPass.then(applyPass)
  action confirm = readNow.then(tick).then(tick).then(readNow)

  run dottedTargetIsActuallyReadTest = initNamespaceCase(false,"1",false)
    .then(requestNamespace).then(discoverNamespace).then(confirm)
    .then(publishNamespace).then(deliverNamespace)
    .expect(watch.canonicalReads==Set(("A","acme/site.io")) and
      watch.canonicalPublishes==Set(("A","acme/site.io")) and watch.receipts==Set(("A",1,0)) and canonicalRepositoryIdentity)

  run ambiguousTargetsAreBothReadPublishedAndReceivedTest = initNamespaceCase(true,"1",false)
    .then(requestNamespace).then(discoverNamespace).then(confirm)
    .then(publishNamespace).then(deliverNamespace)
    .expect(watch.canonicalReads==Set(("A","acme/site.io"),("B","acme/site_io")) and
      watch.canonicalPublishes==Set(("A","acme/site.io"),("B","acme/site_io")) and
      watch.receipts==Set(("A",1,0),("B",1,0)) and canonicalRepositoryIdentity and onceForEachHead)

  run formerSubjectFindsCurrentCanonicalTargetTest = initNamespaceCase(false,"1",true)
    .then(requestNamespace).then(discoverNamespace).then(confirm).then(publishNamespace).then(deliverNamespace)
    .expect(watch.receipts==Set(("A",1,0)) and watch.canonicalReads==Set(("A","acme/site.io")) and canonicalRepositoryIdentity)

  run zeroRejectedBeforeDiscoveryTest = initNamespaceCase(false,"0",false).then(requestNamespace)
    .expect(env.namespace.rejected and not(env.namespace.requested) and not(rec.get("A").kept) and canonicalRepositoryIdentity)
  run oversizedIntRejectedBeforeDiscoveryTest = initNamespaceCase(false,"2147483648",false).then(requestNamespace)
    .expect(env.namespace.rejected and not(env.namespace.requested) and not(rec.get("A").kept) and canonicalRepositoryIdentity)
  run maximumPositiveIntStartsDiscoveryTest = initNamespaceCase(false,"2147483647",false).then(requestNamespace).then(discoverNamespace)
    .expect(rec.get("A").owed and canonicalRepositoryIdentity)

  run zeroHasNoPullRequestDeliveryObligationTest = initNamespaceCase(false,"0",false)
    .expect(not(stuckAt("A",0)))
  run oversizedIntHasNoPullRequestDeliveryObligationTest = initNamespaceCase(false,"2147483648",false)
    .expect(not(stuckAt("A",0)))
  run validNamespaceKeepsItsDeliveryObligationTest = initNamespaceCase(false,"1",false)
    .expect(stuckAt("A",0)).then(requestNamespace).then(discoverNamespace).then(confirm)
    .then(publishNamespace).then(deliverNamespace).expect(received("A",1,0))

  // This mutation does not change an observer. A real read must expose the wrong address.
  action plantGuessedTarget = all {
    env'={...env,namespace:{...env.namespace,bindings:env.namespace.bindings.set("A",env.namespace.normalized)}},
    gh'=gh,net'=net,rec'=rec,inflight'=inflight,subs'=subs,session'=session,live'=live,stream'=stream,inbox'=inbox,watch'=watch,
  }
  run wrongOperationalLookupIsObservedTest = initNamespaceCase(false,"1",false)
    .then(requestNamespace).then(discoverNamespace).then(plantGuessedTarget).expect(canonicalRepositoryIdentity)
    .then(readPass).expect(not(canonicalRepositoryIdentity) and watch.canonicalReads==Set(("A","acme/site_io")))
}
