// -*- mode: Bluespec; -*-
/// The instances of task_graph the checks run: every rule on (task_graph_all), and one mutant per
/// rule with that rule left out (task_graph_no_<rule>). Each allows three faults.

/// Every rule in force.
module task_graph_all {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
  /// P1 and P2 together, for `quint verify`.
  val p1AndP2 = M::p1 and M::p2
}

/// Every rule but R1.
module task_graph_no_r1 {
  import task_graph(RULES = Set("R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but R2.
module task_graph_no_r2 {
  import task_graph(RULES = Set("R1", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but R3.
module task_graph_no_r3 {
  import task_graph(RULES = Set("R1", "R2", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but MERGE.
module task_graph_no_merge {
  import task_graph(RULES = Set("R1", "R2", "R3", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but R4.
module task_graph_no_r4 {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but R5.
module task_graph_no_r5 {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but R6.
module task_graph_no_r6 {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but R7.
module task_graph_no_r7 {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but MC.
module task_graph_no_mc {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but TOLD.
module task_graph_no_told {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but LOOP.
module task_graph_no_loop {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but CIOPEN.
module task_graph_no_ciopen {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but CIFOLD.
module task_graph_no_cifold {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but CISHARE.
module task_graph_no_cishare {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but LOCK.
module task_graph_no_lock {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but SUBFIRST.
module task_graph_no_subfirst {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but OWNREV.
module task_graph_no_ownrev {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but WAKE.
module task_graph_no_wake {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but PARENTWAKE.
module task_graph_no_parentwake {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "GAP", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but GAP.
module task_graph_no_gap {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "ACKAFTER", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but ACKAFTER.
module task_graph_no_ackafter {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ELIGIBLE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Every rule but ELIGIBLE.
module task_graph_no_eligible {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Control: only waits that name another issue, and blocked_by and parent edits, take the lock.
module task_graph_lock_cross {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ACKAFTER", "ELIGIBLE", "LOCKCROSS"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Control: the receiver acknowledges an event at its receipt, before it applies it.
module task_graph_ackbefore {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ELIGIBLE", "ACKBEFORE"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}

/// Not chosen: TAIL instead of ACKAFTER (the receiver compares its last number with the stream's).
module task_graph_tail {
  import task_graph(RULES = Set("R1", "R2", "R3", "MERGE", "R4", "R5", "R6", "R7", "MC", "TOLD", "LOOP", "CIOPEN", "CIFOLD", "CISHARE", "LOCK", "SUBFIRST", "OWNREV", "WAKE", "PARENTWAKE", "GAP", "ELIGIBLE", "TAIL"), MAX_FAULTS = 3) as M from "./task_graph"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val p3 = M::p3
  val p4 = M::p4
  val p5 = M::p5
  val p6 = M::p6
  val p7 = M::p7
  val p8 = M::p8
  val p9 = M::p9
  val p10 = M::p10
  val mergedWitness = M::mergedWitness
}
