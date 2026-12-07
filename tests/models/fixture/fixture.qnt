module fixture {
  pure val CLIENTS = Set("a", "b")
  // The count of releases stops at this cap, so TLC's search of the model stays finite.
  pure val RELEASE_CAP = 16

  var holders: Set[str]
  var entered: Set[str]
  var releases: int

  action init = all {
    holders' = Set(),
    entered' = Set(),
    releases' = 0,
  }

  // A planted failing state for the deep run's negative control: once the lock was released 15
  // times, acquire skips its guard, and a second client takes the held lock at step 32, past the
  // deep simulator's 30 steps and within TLC's search, which is exhaustive.
  action acquire(c: str): bool = all {
    holders == Set() or releases >= 15,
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
  observation bothEntered = entered == CLIENTS

  run lockTest = init.then(acquire("a")).then(release("a")).then(acquire("b")).expect(mutex and bothEntered)
}
