module smoke_approved {
  import examples.examplePlans from "./examples"
  import workflow(PLANS = examplePlans, TEXT = "approved", DROP = "", K = 1,
    CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1).* from "./workflow"
}

module smoke_variant {
  import examples.examplePlans from "./examples"
  import workflow(PLANS = examplePlans, TEXT = "variant", DROP = "", K = 1,
    CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1).* from "./workflow"
}

module default_approved {
  import examples.defaultPlan from "./examples"
  import workflow(PLANS = List(defaultPlan), TEXT = "approved", DROP = "", K = 1,
    CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1).* from "./workflow"
}
