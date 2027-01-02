// -*- mode: Bluespec; -*-
/// The instances of lock_order that the checks run.
module lock_order_ci {
  import lock_order(AT_ONCE = 2) as M from "./lock_order"
  action init = M::init
  action step = M::step
  val noWaitCycle = M::noWaitCycle
  val rowsWrittenUnderTheirTree = M::rowsWrittenUnderTheirTree
  val movesHoldBothTrees = M::movesHoldBothTrees
  val treesShareNoRow = M::treesShareNoRow
  val projectsShareOnlyAdmission = M::projectsShareOnlyAdmission
  val twoTreesAtOnce = M::twoTreesAtOnce
  temporal everyTransactionEnds = M::everyTransactionEnds
}

module lock_order_deep {
  import lock_order(AT_ONCE = 3) as M from "./lock_order"
  action init = M::init
  action step = M::step
  val noWaitCycle = M::noWaitCycle
  val rowsWrittenUnderTheirTree = M::rowsWrittenUnderTheirTree
  val movesHoldBothTrees = M::movesHoldBothTrees
  val treesShareNoRow = M::treesShareNoRow
  val projectsShareOnlyAdmission = M::projectsShareOnlyAdmission
  val twoTreesAtOnce = M::twoTreesAtOnce
  temporal everyTransactionEnds = M::everyTransactionEnds
}
