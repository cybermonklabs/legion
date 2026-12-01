module repository_identity_test {
  // The topic is deliberately lossy. Storage for two signed canonical names must not be.
  pure def topicName(repo: str): str = if (repo == "site.io") "site_io" else repo
  pure def recordKey(repo: str): str = repo
  var records: str -> str
  var request: { generation: int, reading: int, due: bool, resolved: bool, canonicalObserved: bool, canonicalDue: bool, targets: Set[str], receipts: Set[(str,str)] }
  action init = all {
    records' = Map("site.io"->"", "site_io"->""),
    request' = {generation:1,reading:0,due:true,resolved:false,canonicalObserved:false,canonicalDue:false,targets:Set(),receipts:Set()},
  }
  action observe(repo: str): bool = all {
    records' = records.set(recordKey(repo),repo), request' = request,
  }
  action beginResolution = all {
    request' = {...request,reading:request.generation}, records' = records,
  }
  action newGeneration = all {
    request' = {...request,generation:request.generation+1,due:true,resolved:false}, records' = records,
  }
  action resolutionFailed = all {
    request' = {...request,due:if (request.reading == request.generation) false else request.due}, records' = records,
  }
  action resolutionSucceeded = all {
    request' = {...request,resolved:request.reading == request.generation,canonicalObserved:request.reading == request.generation,canonicalDue:true}, records' = records,
  }
  action readCanonical = all {
    request' = {...request,canonicalDue:false}, records' = records,
  }
  // A steady scan: the listener's first canonical scan separately owes a reconciliation read.
  action scanCanonical = all {
    request' = {...request,canonicalDue:request.canonicalDue or not(request.canonicalObserved)}, records' = records,
  }
  action discoverRepositories(matches: Set[str]): bool = all {
    matches.size() > 0,
    request' = {...request,resolved:true,targets:matches},
    records' = matches.fold(records,(known,repo) => known.set(recordKey(repo),repo)),
  }
  pure val currentCatalog = Set("site.io","site_io")
  pure val cachedSubset = Set("site_io")
  action discoverCurrentCatalog = discoverRepositories(currentCatalog)
  // The discovery projection records which canonical targets can deliver to the late session.
  action receiveDiscovered(repo: str): bool = all {
    request.targets.contains(repo),
    request' = {...request,receipts:request.receipts.union(Set((repo,"late")))}, records' = records,
  }
  action scanDiscovery = all {
    request' = request, records' = records,
  }
  action scanNewSession = newGeneration
  val canonicalRecordsAreDistinct = Set("site.io","site_io").forall(repo =>
    records.keys().contains(recordKey(repo)) implies records.get(recordKey(repo)) == repo)
  run signedRepositoriesKeepSeparateRecordsTest = init
    .expect(topicName("site.io") == topicName("site_io"))
    .then(observe("site.io")).then(observe("site_io"))
    .expect(canonicalRecordsAreDistinct)
  run oldResolutionDoesNotSettleNewRequestTest = init.then(beginResolution).then(newGeneration)
    .then(resolutionSucceeded).expect(request.due and not(request.resolved))
  run oldResolutionFailureDoesNotDelayNewRequestTest = init.then(beginResolution).then(newGeneration)
    .then(resolutionFailed).expect(request.due and not(request.resolved))
  run resolvedSessionIsNotFreshAgainTest = init.then(beginResolution).then(resolutionSucceeded)
    .then(readCanonical).then(scanCanonical).expect(not(request.canonicalDue))
  run ambiguousCatalogTellsBothRepositoriesTest = init
    .then(discoverRepositories(Set("site.io","site_io")))
    .then(receiveDiscovered("site.io")).then(receiveDiscovered("site_io"))
    .expect(canonicalRecordsAreDistinct and request.receipts == Set(("site.io","late"),("site_io","late")))
  run resolvedDiscoverySurvivesScanTest = init.then(discoverRepositories(Set("site.io")))
    .then(scanDiscovery).expect(request.resolved)
  run cachedSubsetCannotSettleDiscoveryTest = init.expect(cachedSubset != currentCatalog).then(discoverCurrentCatalog)
    .expect(request.targets == currentCatalog)
  run laterSessionRefreshesCatalogTest = init.then(discoverRepositories(cachedSubset))
    .then(scanNewSession).expect(request.due and not(request.resolved))
    .then(discoverCurrentCatalog).expect(request.targets == currentCatalog)
}
