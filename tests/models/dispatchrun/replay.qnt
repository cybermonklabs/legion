module dispatchrunReplay {
  import dispatchrun as D from "./dispatchrun"
  var i: int
  action init = all { i' = 0, D::init }
  action step = all {
    i' = i + 1,
    any {
      all { i == 0, D::claim(1) },
      all { i == 1, D::mint(1, 1) },
      all { i == 2, D::send(1, 1) },
      all { i == 3, D::crash(1) },
      all { i == 4, D::expire },
      all { i == 5, D::claim(2) },
      all { i == 6, D::mint(2, 2) },
      all { i == 7, D::send(2, 2) },
      all { i == 8, D::start(2) },
      all { i == 9, D::start(1) },
      all { i == 10, D::bind(2) },
      all { i == 11, D::probe(1) },
      all { i == 12, D::probe(2) },
      all { i == 13, D::input(1) },
      all { i == 14, D::input(1) },
      all { i == 15, D::finish },
      all { i == 16, D::terminal(2) },
      all { i == 17, D::probe(2) },
      all { i == 18, D::sweep },
      all { i == 19, D::closeConfirmed },
      all { i == 20, D::sweep },
    }
  }
  val allSafe = D::allSafe
}

module dispatchrunLateReplay {
  import dispatchrun as D from "./dispatchrun"
  var i: int
  action init = all { i' = 0, D::init }
  action step = all {
    i' = i + 1,
    any {
      all { i == 0, D::claim(1) },
      all { i == 1, D::mint(1, 1) },
      all { i == 2, D::send(1, 1) },
      all { i == 3, D::terminal(1) },
      all { i == 4, D::sweep },
      all { i == 5, D::start(1) },
      all { i == 6, D::probe(1) },
      all { i == 7, D::sweep },
      all { i == 8, D::closeConfirmed },
      all { i == 9, D::sweep },
    }
  }
  val allSafe = D::allSafe
}
