// -*- mode: Bluespec; -*-
/// A lock that processes take one at a time. It is the model the runner's Apalache byte
/// comparison transpiles in CI: lock_checks.qnt instantiates it twice, once with a temporal
/// property, as the catalog's check modules instantiate their models.
module lock {
  const PROCS: Set[str]

  var holder: str
  var taken: int

  action init = all {
    holder' = "",
    taken' = 0,
  }

  action take(p: str): bool = all {
    holder == "",
    taken < 2,
    holder' = p,
    taken' = taken + 1,
  }

  action leave: bool = all {
    holder != "",
    holder' = "",
    taken' = taken,
  }

  action step = {
    nondet p = PROCS.oneOf()
    any {
      take(p),
      leave,
    }
  }

  val mutex = holder == "" or PROCS.contains(holder)
  temporal released = always(holder != "" implies eventually(holder == ""))
}
