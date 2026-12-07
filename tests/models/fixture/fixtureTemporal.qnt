// A scratch copy of fixture.qnt for a negative control: the same lock, with one temporal property.
module fixtureTemporal {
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
  observation bothEntered = entered == CLIENTS
  // Once client a has entered, it stays entered: no action takes a client out of entered.
  temporal aStaysEntered = always(entered.contains("a") implies always(entered.contains("a")))

  run lockTest = init.then(acquire("a")).then(release("a")).then(acquire("b")).expect(mutex and bothEntered)
}
