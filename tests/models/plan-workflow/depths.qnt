// Each instance binds REDUCE: false runs every interleaving, true runs Legion's
// own reactions to quiescence before the next act of an agent, the environment
// or the owner (workflow.qnt, `enabledWork`).
module smoke_approved {
  import examples.examplePlans from "./examples"
  import workflow(PLANS = examplePlans, TEXT = "approved", DROP = "", REDUCE = false, K = 1,
    CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1).* from "./workflow"
}

module smoke_variant {
  import examples.examplePlans from "./examples"
  import workflow(PLANS = examplePlans, TEXT = "variant", DROP = "", REDUCE = false, K = 1,
    CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1).* from "./workflow"
}

module smoke_approved_reduced {
  import examples.examplePlans from "./examples"
  import workflow(PLANS = examplePlans, TEXT = "approved", DROP = "", REDUCE = true, K = 1,
    CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1).* from "./workflow"
}

module smoke_variant_reduced {
  import examples.examplePlans from "./examples"
  import workflow(PLANS = examplePlans, TEXT = "variant", DROP = "", REDUCE = true, K = 1,
    CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1).* from "./workflow"
}

module default_approved {
  import examples.defaultPlan from "./examples"
  import workflow(PLANS = List(defaultPlan), TEXT = "approved", DROP = "", REDUCE = false, K = 1,
    CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1).* from "./workflow"
}

module default_approved_reduced {
  import examples.defaultPlan from "./examples"
  import workflow(PLANS = List(defaultPlan), TEXT = "approved", DROP = "", REDUCE = true, K = 1,
    CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1).* from "./workflow"
}

// The two five-task plans of the root spec's Design, reduced, for TLC.
module attestation_approved_reduced {
  import examples.attestation from "./examples"
  import workflow(PLANS = List(attestation), TEXT = "approved", DROP = "", REDUCE = true, K = 1,
    CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0,
    DEFECTS = 0).* from "./workflow"
}

module five_tasks_approved_reduced {
  import examples.fiveTasks from "./examples"
  import workflow(PLANS = List(fiveTasks), TEXT = "approved", DROP = "", REDUCE = true, K = 1,
    CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0,
    DEFECTS = 0).* from "./workflow"
}
