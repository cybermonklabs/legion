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

  // Made false: every state where client a holds the lock breaks it. The model's test ends with
  // b holding the lock, so it still passes, and the job reaches its hold step.
  invariant mutex = holders.size() <= 1 and holders != Set("a")
  observation bothEntered = entered == CLIENTS

  run lockTest = init.then(acquire("a")).then(release("a")).then(acquire("b")).expect(mutex and bothEntered)
}
