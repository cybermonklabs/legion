module fixture {
  pure val CLIENTS = Set("a", "b")

  var holders: Set[str]
  var entered: Set[str]

  action init = all {
    holders' = Set(),
    entered' = Set(),
  }

  action acquire(c: str): bool = all {
    holders == Set(),
    holders' = holders.union(Set(c)),
    entered' = entered.union(Set(c)),
  }

  action release(c: str): bool = all {
    holders.contains(c),
    holders' = holders.exclude(Set(c)),
    entered' = entered,
  }

  action step = nondet c = CLIENTS.oneOf() any { acquire(c), release(c) }

  invariant mutex = holders.size() <= 1
  // Unreachable: both clients would hold the lock at once, which mutex forbids.
  observation bothEntered = entered == CLIENTS and holders.size() == 2

  run lockTest = init.then(acquire("a")).then(release("a")).then(acquire("b")).expect(mutex and entered == CLIENTS)
}
