// One dropped predicate, unchanged smoke bounds. Tests select plans explicitly.
// REDUCED binds workflow.qnt's REDUCE; faults_test.qnt runs each fault both ways.
module fault_basis {
  const POLICY: str
  const FAULT: str
  const REDUCED: bool
  const CI_FAILURES: int
  import examples.examplePlans from "./examples"
  import workflow(PLANS = examplePlans, TEXT = POLICY, DROP = FAULT, REDUCE = REDUCED, K = 1,
    CI_FAILS = CI_FAILURES, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1) as wf from "./workflow"
  action init = wf::init
  action step = wf::step
  invariant attestedDone = wf::attestedDone
  invariant attestedMerge = wf::attestedMerge
  invariant noOwnPass = wf::noOwnPass
  invariant oneStepPerAgent = wf::oneStepPerAgent
  invariant onlyAllowedStarts = wf::onlyAllowedStarts
  invariant startOrder = wf::startOrder
  invariant mergeOrder = wf::mergeOrder
  invariant doneStays = wf::doneStays
  invariant noLostWork = wf::noLostWork
  invariant oneFixPerHead = wf::oneFixPerHead
  invariant fixAlone = wf::fixAlone
  invariant oneRetroPerMerge = wf::oneRetroPerMerge
  invariant closeOnlyWhenDone = wf::closeOnlyWhenDone
  invariant completion = wf::completion
  invariant noSilentStuck = wf::noSilentStuck
  invariant restartable = wf::restartable
  temporal terminates = wf::terminates

  // Forward the instantiated definitions: re-exports can resolve the unbound module.
  val viol = wf::viol
  observation didSubReport = wf::didSubReport
  action initPlan(p) = wf::initPlan(p)
  action startTask(t) = wf::startTask(t)
  action acquire(s) = wf::acquire(s)
  action pass(s, b) = wf::pass(s, b)
  action reportFailure(s, ts, g) = wf::reportFailure(s, ts, g)
  action settle(t) = wf::settle(t)
  action rejoin(t) = wf::rejoin(t)
  action confirm(t, g) = wf::confirm(t, g)
  action stop(t) = wf::stop(t)
  action restart(t) = wf::restart(t)
  action ciReport(t, res) = wf::ciReport(t, res)
  action ciNotice(t) = wf::ciNotice(t)
  action startFix(t) = wf::startFix(t)
  action runFix(t) = wf::runFix(t)
  action endFix(t, pushes) = wf::endFix(t, pushes)
  action afterFix(t) = wf::afterFix(t)
  action lastDone(t) = wf::lastDone(t)
  action merge(t) = wf::merge(t)
  action subReport(t) = wf::subReport(t)
  action reportDefect(t) = wf::reportDefect(t)
  action tellAttested(t) = wf::tellAttested(t)
  action takeHead(t) = wf::takeHead(t)
  action nextChange = wf::nextChange
  action close = wf::close
}

// The property each planted fault breaks, by its fault test in faults_test.qnt;
// "" for a fault that breaks none (the README part gives the reason for each).
// `terminates` is temporal: TLC checks it, and no fixed-action test can show it.
module fault_catalog {
  pure val PROPERTY_OF: str -> str = Map(
    "start-needs" -> "startOrder", "part-parent" -> "startOrder", "part-added" -> "startOrder",
    "agent-free" -> "oneStepPerAgent", "fix-step-order" -> "onlyAllowedStarts",
    "fix-only-push" -> "fixAlone", "own-pass" -> "noOwnPass",
    "return-destination" -> "onlyAllowedStarts", "group-reported" -> "onlyAllowedStarts",
    "default-common-head" -> "onlyAllowedStarts", "preserve-done" -> "doneStays",
    "rejoin-repaired" -> "completion", "repeat-attestation" -> "terminates", "take-offer" -> "terminates",
    "last-at-head" -> "", "all-attesters" -> "attestedDone", "early-inputs" -> "attestedMerge",
    "no-open-fix" -> "doneStays", "current-ci" -> "completion", "separate-merge" -> "mergeOrder",
    "merge-needs" -> "mergeOrder", "merge-retro" -> "oneRetroPerMerge", "parts-done" -> "completion",
    "fix-eligible" -> "onlyAllowedStarts", "fix-once" -> "oneFixPerHead",
    "fix-drained" -> "onlyAllowedStarts", "ci-notice-once" -> "", "restart-stopped" -> "doneStays",
    "defect-after-last" -> "", "next-change-done" -> "", "close-done" -> "closeOnlyWhenDone",
    "close-ci" -> "", "close-no-defect" -> "closeOnlyWhenDone",
    "v-confirm-stale" -> "completion", "v-cleanup-readonly" -> "", "v-substitute" -> "completion",
    "v-late-defect" -> "completion", "v-serialize-joined" -> "oneStepPerAgent",
    "v-notify-head" -> "completion", "v-adopt-head" -> "attestedMerge", "v-targets-done" -> "completion",
    "refuse-cycle" -> "completion", "refuse-needs-part" -> "completion",
    "refuse-steps-and-owner" -> "completion", "refuse-unattested" -> "attestedDone",
    "refuse-attester-keyed" -> "completion", "refuse-merge-wait" -> "completion",
    "refuse-joined-key" -> "", "refuse-wait-cycle" -> "completion",
    // The witness check's control: the sub-owner's report never happens.
    "action-subReport" -> "completion"
  )
}

module fault_start_needs { import fault_basis(POLICY = "approved", FAULT = "start-needs", REDUCED = true, CI_FAILURES = 1).* }
module fault_part_parent { import fault_basis(POLICY = "approved", FAULT = "part-parent", REDUCED = true, CI_FAILURES = 1).* }
module fault_part_added { import fault_basis(POLICY = "approved", FAULT = "part-added", REDUCED = true, CI_FAILURES = 1).* }
module fault_agent_free { import fault_basis(POLICY = "approved", FAULT = "agent-free", REDUCED = true, CI_FAILURES = 1).* }
module fault_fix_step_order { import fault_basis(POLICY = "approved", FAULT = "fix-step-order", REDUCED = true, CI_FAILURES = 1).* }
module fault_fix_only_push { import fault_basis(POLICY = "approved", FAULT = "fix-only-push", REDUCED = true, CI_FAILURES = 1).* }
module fault_own_pass { import fault_basis(POLICY = "approved", FAULT = "own-pass", REDUCED = true, CI_FAILURES = 1).* }
module fault_return_destination { import fault_basis(POLICY = "approved", FAULT = "return-destination", REDUCED = true, CI_FAILURES = 1).* }
module fault_group_reported { import fault_basis(POLICY = "approved", FAULT = "group-reported", REDUCED = true, CI_FAILURES = 1).* }
module fault_default_common_head { import fault_basis(POLICY = "approved", FAULT = "default-common-head", REDUCED = true, CI_FAILURES = 1).* }
module fault_preserve_done { import fault_basis(POLICY = "approved", FAULT = "preserve-done", REDUCED = true, CI_FAILURES = 1).* }
module fault_rejoin_repaired { import fault_basis(POLICY = "approved", FAULT = "rejoin-repaired", REDUCED = true, CI_FAILURES = 1).* }
// `terminates` is the property for these two faults (fault_catalog).
module fault_repeat_attestation { import fault_basis(POLICY = "approved", FAULT = "repeat-attestation", REDUCED = true, CI_FAILURES = 1).* }
module fault_take_offer { import fault_basis(POLICY = "approved", FAULT = "take-offer", REDUCED = true, CI_FAILURES = 1).* }
module fault_last_at_head { import fault_basis(POLICY = "approved", FAULT = "last-at-head", REDUCED = true, CI_FAILURES = 1).* }
module fault_all_attesters { import fault_basis(POLICY = "approved", FAULT = "all-attesters", REDUCED = true, CI_FAILURES = 1).* }
module fault_early_inputs { import fault_basis(POLICY = "approved", FAULT = "early-inputs", REDUCED = true, CI_FAILURES = 1).* }
module fault_no_open_fix { import fault_basis(POLICY = "approved", FAULT = "no-open-fix", REDUCED = true, CI_FAILURES = 1).* }
module fault_current_ci { import fault_basis(POLICY = "approved", FAULT = "current-ci", REDUCED = true, CI_FAILURES = 1).* }
module fault_separate_merge { import fault_basis(POLICY = "approved", FAULT = "separate-merge", REDUCED = true, CI_FAILURES = 1).* }
module fault_merge_needs { import fault_basis(POLICY = "approved", FAULT = "merge-needs", REDUCED = true, CI_FAILURES = 1).* }
module fault_merge_retro { import fault_basis(POLICY = "approved", FAULT = "merge-retro", REDUCED = true, CI_FAILURES = 1).* }
module fault_parts_done { import fault_basis(POLICY = "approved", FAULT = "parts-done", REDUCED = true, CI_FAILURES = 1).* }
module fault_fix_eligible { import fault_basis(POLICY = "approved", FAULT = "fix-eligible", REDUCED = true, CI_FAILURES = 1).* }
// A second failed result at the unchanged head needs two CI failures.
module fault_fix_once { import fault_basis(POLICY = "approved", FAULT = "fix-once", REDUCED = true, CI_FAILURES = 2).* }
module fault_fix_drained { import fault_basis(POLICY = "approved", FAULT = "fix-drained", REDUCED = true, CI_FAILURES = 1).* }
module fault_ci_notice_once { import fault_basis(POLICY = "approved", FAULT = "ci-notice-once", REDUCED = true, CI_FAILURES = 1).* }
module fault_restart_stopped { import fault_basis(POLICY = "approved", FAULT = "restart-stopped", REDUCED = true, CI_FAILURES = 1).* }
module fault_defect_after_last { import fault_basis(POLICY = "approved", FAULT = "defect-after-last", REDUCED = true, CI_FAILURES = 1).* }
module fault_next_change_done { import fault_basis(POLICY = "approved", FAULT = "next-change-done", REDUCED = true, CI_FAILURES = 1).* }
module fault_close_done { import fault_basis(POLICY = "approved", FAULT = "close-done", REDUCED = true, CI_FAILURES = 1).* }
module fault_close_ci { import fault_basis(POLICY = "approved", FAULT = "close-ci", REDUCED = true, CI_FAILURES = 1).* }
module fault_close_no_defect { import fault_basis(POLICY = "approved", FAULT = "close-no-defect", REDUCED = true, CI_FAILURES = 1).* }

module fault_v_confirm_stale { import fault_basis(POLICY = "variant", FAULT = "v-confirm-stale", REDUCED = true, CI_FAILURES = 1).* }
module fault_v_cleanup_readonly { import fault_basis(POLICY = "variant", FAULT = "v-cleanup-readonly", REDUCED = true, CI_FAILURES = 1).* }
module fault_v_substitute { import fault_basis(POLICY = "variant", FAULT = "v-substitute", REDUCED = true, CI_FAILURES = 1).* }
module fault_v_late_defect { import fault_basis(POLICY = "variant", FAULT = "v-late-defect", REDUCED = true, CI_FAILURES = 1).* }
module fault_v_serialize_joined { import fault_basis(POLICY = "variant", FAULT = "v-serialize-joined", REDUCED = true, CI_FAILURES = 1).* }
module fault_v_notify_head { import fault_basis(POLICY = "variant", FAULT = "v-notify-head", REDUCED = true, CI_FAILURES = 1).* }
module fault_v_adopt_head { import fault_basis(POLICY = "variant", FAULT = "v-adopt-head", REDUCED = true, CI_FAILURES = 1).* }
module fault_v_targets_done { import fault_basis(POLICY = "variant", FAULT = "v-targets-done", REDUCED = true, CI_FAILURES = 1).* }

module fault_refuse_cycle { import fault_basis(POLICY = "approved", FAULT = "refuse-cycle", REDUCED = true, CI_FAILURES = 1).* }
module fault_refuse_needs_part { import fault_basis(POLICY = "approved", FAULT = "refuse-needs-part", REDUCED = true, CI_FAILURES = 1).* }
module fault_refuse_steps_and_owner { import fault_basis(POLICY = "approved", FAULT = "refuse-steps-and-owner", REDUCED = true, CI_FAILURES = 1).* }
module fault_refuse_unattested { import fault_basis(POLICY = "approved", FAULT = "refuse-unattested", REDUCED = true, CI_FAILURES = 1).* }
module fault_refuse_attester_keyed { import fault_basis(POLICY = "approved", FAULT = "refuse-attester-keyed", REDUCED = true, CI_FAILURES = 1).* }
module fault_refuse_merge_wait { import fault_basis(POLICY = "approved", FAULT = "refuse-merge-wait", REDUCED = true, CI_FAILURES = 1).* }
module fault_refuse_joined_key { import fault_basis(POLICY = "approved", FAULT = "refuse-joined-key", REDUCED = true, CI_FAILURES = 1).* }
module fault_refuse_wait_cycle { import fault_basis(POLICY = "variant", FAULT = "refuse-wait-cycle", REDUCED = true, CI_FAILURES = 1).* }

module fault_action_subReport { import fault_basis(POLICY = "approved", FAULT = "action-subReport", REDUCED = true, CI_FAILURES = 1).* }
