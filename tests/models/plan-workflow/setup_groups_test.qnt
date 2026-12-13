// deep.qnt's population as the model selects it for a FOCUS, so that the CI groups of setup_groups.qnt are
// checked against the setups Legion admits, not against a list written beside them.
module setup_group_selection {
  const FOCUS_NAMES: Set[str]
  import plan_form.REDUCE_CHAINS_UNCODED from "./plan_form"
  import examples.FIXTURES from "./examples"
  import examples.WITNESSES from "./examples"
  import examples.REFUSED_EXAMPLES from "./examples"
  import corpus_INFRA_1232_normal as INFRA_1232_normal from "./corpus/INFRA-1232-normal"
  import workflow(PLANS = [INFRA_1232_normal::PLAN],
    TEXTS = Set("approved"),
    SETUPS = FIXTURES.concat(WITNESSES).concat(REFUSED_EXAMPLES), DROP = "", FOCUS = FOCUS_NAMES, REDUCE = true,
    REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 1, STOPS = 0,
    VERSIONS = 0, DEFECTS = 1, WITNESS_FLAGS = true) as wf from "./workflow"

  pure val names: Set[str] = wf::ownSetups.map(r => r.name).union(wf::planSetups.map(r => r.plan.name))
  pure val selected = wf::setups
}

module setup_groups_test {
  import setup_groups.* from "./setup_groups"
  import setup_group_selection(FOCUS_NAMES = Set()) as whole
  import setup_group_selection(FOCUS_NAMES = groups.foldl(Set(), (all, g) => all.union(g))) as every
  import setup_group_selection(FOCUS_NAMES = group03) as many
  import setup_group_selection(FOCUS_NAMES = group62) as twins
  import setup_group_selection(FOCUS_NAMES = plan) as corpus

  // A partition of the population: every name in one nonempty group, and no name in two.
  pure def partitions(parts: List[Set[str]], population: Set[str]): bool = and {
    parts.foldl(Set(), (all, g) => all.union(g)) == population,
    parts.foldl(0, (n, g) => n + g.size()) == population.size(),
    parts.foldl(true, (ok, g) => ok and g != Set())
  }

  pure val groupsPartitionTheAdmittedPopulationTest = assert(partitions(groups, whole::names))
  // The union of the groups selects the very setups that the empty set selects, each with its own bounds.
  pure val groupsTogetherSelectTheWholeHoldTest = assert(every::selected == whole::selected)
  pure val groupSelectsItsNamesAloneTest = assert(many::names == group03 and many::selected.size() == group03.size())
  pure val sameInitialStateTwinsStayInTheirGroupTest = assert(twins::names == group62 and group62.size() == 8)
  pure val corpusPlanGroupSelectsThePlanAloneTest =
    assert(corpus::names == Set("INFRA-1232-normal") and corpus::selected.size() == 1)
  pure val missingGroupIsCaughtTest = assert(not(partitions(groups.slice(1, groups.length()), whole::names)))
  pure val duplicateGroupIsCaughtTest = assert(not(partitions(groups.append(group64), whole::names)))
  pure val refusedSetupIsCaughtTest = assert(not(partitions(groups.append(Set("steps-and-owner")), whole::names)))
  pure val emptyGroupIsCaughtTest = assert(not(partitions(groups.append(Set()), whole::names)))
}
