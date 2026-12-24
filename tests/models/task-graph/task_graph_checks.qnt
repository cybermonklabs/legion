// -*- mode: Bluespec; -*-
/// The instances of task_graph the checks run: every rule on (task_graph_all), and one mutant per
/// rule with that rule left out (task_graph_no_r1 .. task_graph_no_r7, and task_graph_no_mc without
/// Dispatch's before-merge check). Each allows three faults.

/// Every rule in force.
module task_graph_all {
  import task_graph(RULES = Set("R1", "R2", "R3", "R4", "R5", "R6", "R7", "MC"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val mergedWitness = M::mergedWitness
  /// P1 and P2 together, for `quint verify`.
  val p1AndP2 = M::p1 and M::p2
}

/// Every rule but R1.
module task_graph_no_r1 {
  import task_graph(RULES = Set("R2", "R3", "R4", "R5", "R6", "R7", "MC"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val mergedWitness = M::mergedWitness
}

/// Every rule but R2.
module task_graph_no_r2 {
  import task_graph(RULES = Set("R1", "R3", "R4", "R5", "R6", "R7", "MC"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val mergedWitness = M::mergedWitness
}

/// Every rule but R3.
module task_graph_no_r3 {
  import task_graph(RULES = Set("R1", "R2", "R4", "R5", "R6", "R7", "MC"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val mergedWitness = M::mergedWitness
}

/// Every rule but R4.
module task_graph_no_r4 {
  import task_graph(RULES = Set("R1", "R2", "R3", "R5", "R6", "R7", "MC"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val mergedWitness = M::mergedWitness
}

/// Every rule but R5.
module task_graph_no_r5 {
  import task_graph(RULES = Set("R1", "R2", "R3", "R4", "R6", "R7", "MC"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val mergedWitness = M::mergedWitness
}

/// Every rule but R6.
module task_graph_no_r6 {
  import task_graph(RULES = Set("R1", "R2", "R3", "R4", "R5", "R7", "MC"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val mergedWitness = M::mergedWitness
}

/// Every rule but R7.
module task_graph_no_r7 {
  import task_graph(RULES = Set("R1", "R2", "R3", "R4", "R5", "R6", "MC"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val mergedWitness = M::mergedWitness
}

/// Every rule but MC.
module task_graph_no_mc {
  import task_graph(RULES = Set("R1", "R2", "R3", "R4", "R5", "R6", "R7"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val mergedWitness = M::mergedWitness
}
