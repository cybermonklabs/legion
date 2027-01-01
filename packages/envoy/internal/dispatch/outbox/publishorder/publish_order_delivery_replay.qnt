module publish_order_delivery_ci {
  import publish_order_delivery as M from "./publish_order_delivery"
  action init = M::init
  action step = M::step
  val onlyCommitted = M::onlyCommitted
  val once = M::once
  val directOrder = M::directOrder
  val sessionInOrder = M::sessionInOrder
  val settledWhole = M::settledWhole
  val refusedIsFinal = M::refusedIsFinal
  val inOrder = M::inOrder
}

module publish_order_delivery_owners_replay {
  import publish_order_delivery as M from "./publish_order_delivery"
  var at: int
  action init = all { M::init, at' = 0 }
  action path =
    if (at == 0) M::commit("a", Set(M::TOPIC))
    else if (at == 1) M::commit("b", Set(M::TOPIC))
    else if (at == 2) M::commit("a", Set(M::TOPIC))
    else if (at == 3) M::read
    else if (at == 4) M::send(1, M::TOPIC)
    else if (at == 5) M::send(2, M::TOPIC)
    else if (at == 6) M::store(2, M::TOPIC)
    else if (at == 7) M::answer(2, M::TOPIC)
    else if (at == 8) M::mark(2)
    else if (at == 9) M::store(1, M::TOPIC)
    else if (at == 10) M::answer(1, M::TOPIC)
    else if (at == 11) M::send(3, M::TOPIC)
    else if (at == 12) M::store(3, M::TOPIC)
    else if (at == 13) M::answer(3, M::TOPIC)
    else if (at == 14) M::mark(1)
    else if (at == 15) M::mark(3)
    else M::read
  action step = all { path, at' = at + 1 }
}

module publish_order_delivery_forward_replay {
  import publish_order_delivery as M from "./publish_order_delivery"
  var at: int
  action init = all { M::init, at' = 0 }
  action path =
    if (at == 0) M::commit("a", Set(M::TOPIC, M::ROLE))
    else if (at == 1) M::read
    else if (at == 2) M::send(1, M::TOPIC)
    else if (at == 3) M::send(1, M::ROLE)
    else if (at == 4) M::store(1, M::TOPIC)
    else if (at == 5) M::answer(1, M::TOPIC)
    else if (at == 6) M::store(1, M::ROLE)
    else if (at == 7) M::noAnswer(1, M::ROLE)
    else if (at == 8) M::send(1, M::ROLE)
    else if (at == 9) M::store(1, M::ROLE)
    else if (at == 10) M::answer(1, M::ROLE)
    else if (at == 11) M::mark(1)
    else M::read
  action step = all { path, at' = at + 1 }
}

module publish_order_delivery_kept_replay {
  import publish_order_delivery as M from "./publish_order_delivery"
  var at: int
  action init = all { M::init, at' = 0 }
  action path =
    if (at == 0) M::commit("a", Set(M::TOPIC, M::KEPT))
    else if (at == 1) M::read
    else if (at == 2) M::send(1, M::TOPIC)
    else if (at == 3) M::send(1, M::KEPT)
    else if (at == 4) M::store(1, M::TOPIC)
    else if (at == 5) M::answer(1, M::TOPIC)
    else if (at == 6) M::store(1, M::KEPT)
    else if (at == 7) M::answer(1, M::KEPT)
    else if (at == 8) M::handoverFailed(1)
    else if (at == 9) M::commit("a", Set(M::TOPIC, M::ROLE))
    else if (at == 10) M::read
    else if (at == 11) M::send(2, M::TOPIC)
    else if (at == 12) M::send(2, M::ROLE)
    else if (at == 13) M::store(2, M::TOPIC)
    else if (at == 14) M::answer(2, M::TOPIC)
    else if (at == 15) M::store(2, M::ROLE)
    else if (at == 16) M::answer(2, M::ROLE)
    else if (at == 17) M::drain(1)
    else M::read
  action step = all { path, at' = at + 1 }
  val inOrder = M::inOrder
}

module publish_order_delivery_refusal_replay {
  import publish_order_delivery as M from "./publish_order_delivery"
  var at: int
  action init = all { M::init, at' = 0 }
  action path =
    if (at == 0) M::commit("a", Set(M::TOPIC, M::SESSION))
    else if (at == 1) M::commit("a", Set(M::TOPIC, M::SESSION))
    else if (at == 2) M::read
    else if (at == 3) M::send(1, M::TOPIC)
    else if (at == 4) M::send(1, M::SESSION)
    else if (at == 5) M::refuse(1, M::SESSION)
    else if (at == 6) M::store(1, M::TOPIC)
    else if (at == 7) M::answer(1, M::TOPIC)
    else if (at == 8) M::send(2, M::TOPIC)
    else if (at == 9) M::store(2, M::TOPIC)
    else if (at == 10) M::answer(2, M::TOPIC)
    else if (at == 11) M::store(1, M::SESSION)
    else if (at == 12) M::answer(1, M::SESSION)
    else if (at == 13) M::send(2, M::SESSION)
    else if (at == 14) M::refuse(2, M::SESSION)
    else if (at == 15) M::refuse(2, M::SESSION)
    else if (at == 16) M::mark(1)
    else if (at == 17) M::mark(2)
    else M::read
  action step = all { path, at' = at + 1 }
}

module publish_order_delivery_http_replay {
  import publish_order_delivery as M from "./publish_order_delivery"
  var at: int
  action init = all { M::init, at' = 0 }
  action path =
    if (at == 0) M::commit("a", Set(M::HTTP))
    else if (at == 1) M::read
    else if (at == 2) M::send(1, M::HTTP)
    else if (at == 3) M::store(1, M::HTTP)
    else if (at == 4) M::noAnswer(1, M::HTTP)
    else if (at == 5) M::send(1, M::HTTP)
    else if (at == 6) M::store(1, M::HTTP)
    else if (at == 7) M::answer(1, M::HTTP)
    else if (at == 8) M::mark(1)
    else M::read
  action step = all { path, at' = at + 1 }
}

module publish_order_delivery_drain_replay {
  import publish_order_delivery as M from "./publish_order_delivery"
  var at: int
  action init = all { M::init, at' = 0 }
  action path =
    if (at == 0) M::commit("a", Set(M::KEPT))
    else if (at == 1) M::read
    else if (at == 2) M::send(1, M::KEPT)
    else if (at == 3) M::store(1, M::KEPT)
    else if (at == 4) M::answer(1, M::KEPT)
    else if (at == 5) M::drain(1)
    else if (at == 6) M::commit("a", Set(M::ROLE))
    else if (at == 7) M::read
    else if (at == 8) M::send(2, M::ROLE)
    else if (at == 9) M::store(2, M::ROLE)
    else if (at == 10) M::answer(2, M::ROLE)
    else if (at == 11) M::drain(1)
    else M::read
  action step = all { path, at' = at + 1 }
}

module publish_order_delivery_wake_replay {
  import publish_order_delivery as M from "./publish_order_delivery"
  var at: int
  action init = all { M::init, at' = 0 }
  action path =
    if (at == 0) M::commit("a", Set(M::TOPIC))
    else if (at == 1) M::commit("a", Set(M::TOPIC))
    else if (at == 2) M::readWakes(Set(1, 2))
    else if (at == 3) M::send(1, M::TOPIC)
    else if (at == 4) M::send(1, M::WAKE)
    else if (at == 5) M::store(1, M::TOPIC)
    else if (at == 6) M::answer(1, M::TOPIC)
    else if (at == 7) M::send(2, M::TOPIC)
    else if (at == 8) M::store(2, M::TOPIC)
    else if (at == 9) M::answer(2, M::TOPIC)
    else if (at == 10) M::store(1, M::WAKE)
    else if (at == 11) M::answer(1, M::WAKE)
    else if (at == 12) M::send(2, M::WAKE)
    else if (at == 13) M::store(2, M::WAKE)
    else if (at == 14) M::answer(2, M::WAKE)
    else if (at == 15) M::mark(1)
    else if (at == 16) M::mark(2)
    else M::read
  action step = all { path, at' = at + 1 }
}

module publish_order_delivery_controller_replay {
  import publish_order_delivery as M from "./publish_order_delivery"
  var at: int
  action init = all { M::init, at' = 0 }
  action path =
    if (at == 0) M::commit("a", Set(M::ROLE))
    else if (at == 1) M::commit("a", Set(M::ROLE))
    else if (at == 2) M::read
    else if (at == 3) M::send(1, M::ROLE)
    else if (at == 4) M::store(1, M::ROLE)
    else if (at == 5) M::answer(1, M::ROLE)
    else if (at == 6) M::send(2, M::ROLE)
    else if (at == 7) M::store(2, M::ROLE)
    else if (at == 8) M::answer(2, M::ROLE)
    else if (at == 9) M::mark(1)
    else if (at == 10) M::mark(2)
    else M::read
  action step = all { path, at' = at + 1 }
}

module publish_order_delivery_record_replay {
  import publish_order_delivery as M from "./publish_order_delivery"
  var at: int
  action init = all { M::init, at' = 0 }
  action path =
    if (at == 0) M::commitRecord("a", Set(M::TOPIC))
    else if (at == 1) M::read
    else if (at == 2) M::send(1, M::TOPIC)
    else if (at == 3) M::store(1, M::TOPIC)
    else if (at == 4) M::answer(1, M::TOPIC)
    else if (at == 5) M::mark(1)
    else M::read
  action step = all { path, at' = at + 1 }
}

module publish_order_delivery_kept_handover_replay {
  import publish_order_delivery as M from "./publish_order_delivery"
  var at: int
  action init = all { M::init, at' = 0 }
  action path =
    if (at == 0) M::commit("a", Set(M::TOPIC, M::KEPT))
    else if (at == 1) M::read
    else if (at == 2) M::send(1, M::TOPIC)
    else if (at == 3) M::send(1, M::KEPT)
    else if (at == 4) M::store(1, M::TOPIC)
    else if (at == 5) M::answer(1, M::TOPIC)
    else if (at == 6) M::store(1, M::KEPT)
    else if (at == 7) M::answer(1, M::KEPT)
    else if (at == 8) M::handoverFailed(1)
    else if (at == 9) M::mark(1)
    else if (at == 10) M::commit("a", Set(M::TOPIC, M::ROLE))
    else if (at == 11) M::read
    else if (at == 12) M::send(2, M::TOPIC)
    else if (at == 13) M::send(2, M::ROLE)
    else if (at == 14) M::store(2, M::TOPIC)
    else if (at == 15) M::answer(2, M::TOPIC)
    else if (at == 16) M::store(2, M::ROLE)
    else if (at == 17) M::answer(2, M::ROLE)
    else if (at == 18) M::mark(2)
    else M::read
  action step = all { path, at' = at + 1 }
}

module publish_order_delivery_mailbox_replay {
  import publish_order_delivery as M from "./publish_order_delivery"
  var at: int
  action init = all { M::init, at' = 0 }
  action path =
    if (at == 0) M::commit("a", Set(M::TOPIC, M::ROLE))
    else if (at == 1) M::commit("a", Set(M::TOPIC, M::SESSION))
    else if (at == 2) M::commit("a", Set(M::TOPIC, M::HTTP))
    else if (at == 3) M::read
    else if (at == 4) M::send(1, M::TOPIC)
    else if (at == 5) M::send(1, M::ROLE)
    else if (at == 6) M::store(1, M::TOPIC)
    else if (at == 7) M::answer(1, M::TOPIC)
    else if (at == 8) M::send(2, M::TOPIC)
    else if (at == 9) M::store(2, M::TOPIC)
    else if (at == 10) M::answer(2, M::TOPIC)
    else if (at == 11) M::send(3, M::TOPIC)
    else if (at == 12) M::store(3, M::TOPIC)
    else if (at == 13) M::answer(3, M::TOPIC)
    else if (at == 14) M::store(1, M::ROLE)
    else if (at == 15) M::answer(1, M::ROLE)
    else if (at == 16) M::send(2, M::SESSION)
    else if (at == 17) M::store(2, M::SESSION)
    else if (at == 18) M::answer(2, M::SESSION)
    else if (at == 19) M::send(3, M::HTTP)
    else if (at == 20) M::store(3, M::HTTP)
    else if (at == 21) M::answer(3, M::HTTP)
    else if (at == 22) M::mark(1)
    else if (at == 23) M::mark(2)
    else if (at == 24) M::mark(3)
    else M::read
  action step = all { path, at' = at + 1 }
}
