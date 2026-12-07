module fixture {
  pure val CLIENTS = Set("a", "b")
  // The count of releases stops at this cap, so TLC's search of the model stays finite.
  pure val RELEASE_CAP = 8

  var holders: Set[str]
  var entered: Set[str]
  var releases: int

  action init = all {
    holders' = Set(),
    entered' = Set(),
    releases' = 0,
  }

  action acquire(c: str): bool = all {
    holders == Set(),
    holders' = holders.union(Set(c)),
    entered' = entered.union(Set(c)),
    releases' = releases,
  }

  action release(c: str): bool = all {
    holders.contains(c),
    holders' = holders.exclude(Set(c)),
    entered' = entered,
    releases' = if (releases < RELEASE_CAP) releases + 1 else releases,
  }

  action step = nondet c = CLIENTS.oneOf() any { acquire(c), release(c) }

  invariant mutex = holders.size() <= 1
  // Seven releases come first, so the witness needs 14 steps: more than the fast job's 12.
  observation bothEntered = entered == CLIENTS and releases >= 7

  run lockTest = init.then(acquire("a")).then(release("a")).then(acquire("b")).expect(mutex and entered == CLIENTS)
}
