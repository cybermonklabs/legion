// One dropped predicate, unchanged smoke bounds. Tests select plans explicitly.
module fault_basis {
  const POLICY: str
  const FAULT: str
  import examples.examplePlans from "./examples"
  import workflow(PLANS = examplePlans, TEXT = POLICY, DROP = FAULT, K = 1,
    CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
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

module fault_start_needs { import fault_basis(POLICY = "approved", FAULT = "start-needs").* }
module fault_part_parent { import fault_basis(POLICY = "approved", FAULT = "part-parent").* }
module fault_part_added { import fault_basis(POLICY = "approved", FAULT = "part-added").* }
module fault_agent_free { import fault_basis(POLICY = "approved", FAULT = "agent-free").* }
module fault_fix_step_order { import fault_basis(POLICY = "approved", FAULT = "fix-step-order").* }
module fault_fix_only_push { import fault_basis(POLICY = "approved", FAULT = "fix-only-push").* }
module fault_own_pass { import fault_basis(POLICY = "approved", FAULT = "own-pass").* }
module fault_return_destination { import fault_basis(POLICY = "approved", FAULT = "return-destination").* }
module fault_group_reported { import fault_basis(POLICY = "approved", FAULT = "group-reported").* }
module fault_default_common_head { import fault_basis(POLICY = "approved", FAULT = "default-common-head").* }
module fault_preserve_done { import fault_basis(POLICY = "approved", FAULT = "preserve-done").* }
module fault_rejoin_repaired { import fault_basis(POLICY = "approved", FAULT = "rejoin-repaired").* }
module fault_repeat_attestation { import fault_basis(POLICY = "approved", FAULT = "repeat-attestation").* }
module fault_take_offer { import fault_basis(POLICY = "approved", FAULT = "take-offer").* }
module fault_last_at_head { import fault_basis(POLICY = "approved", FAULT = "last-at-head").* }
module fault_all_attesters { import fault_basis(POLICY = "approved", FAULT = "all-attesters").* }
module fault_early_inputs { import fault_basis(POLICY = "approved", FAULT = "early-inputs").* }
module fault_no_open_fix { import fault_basis(POLICY = "approved", FAULT = "no-open-fix").* }
module fault_current_ci { import fault_basis(POLICY = "approved", FAULT = "current-ci").* }
module fault_separate_merge { import fault_basis(POLICY = "approved", FAULT = "separate-merge").* }
module fault_merge_needs { import fault_basis(POLICY = "approved", FAULT = "merge-needs").* }
module fault_merge_retro { import fault_basis(POLICY = "approved", FAULT = "merge-retro").* }
module fault_parts_done { import fault_basis(POLICY = "approved", FAULT = "parts-done").* }
module fault_fix_eligible { import fault_basis(POLICY = "approved", FAULT = "fix-eligible").* }
module fault_fix_once { import fault_basis(POLICY = "approved", FAULT = "fix-once").* }
module fault_fix_drained { import fault_basis(POLICY = "approved", FAULT = "fix-drained").* }
module fault_ci_notice_once { import fault_basis(POLICY = "approved", FAULT = "ci-notice-once").* }
module fault_restart_stopped { import fault_basis(POLICY = "approved", FAULT = "restart-stopped").* }
module fault_defect_after_last { import fault_basis(POLICY = "approved", FAULT = "defect-after-last").* }
module fault_next_change_done { import fault_basis(POLICY = "approved", FAULT = "next-change-done").* }
module fault_close_done { import fault_basis(POLICY = "approved", FAULT = "close-done").* }
module fault_close_ci { import fault_basis(POLICY = "approved", FAULT = "close-ci").* }
module fault_close_no_defect { import fault_basis(POLICY = "approved", FAULT = "close-no-defect").* }
module fault_terminal_stutter { import fault_basis(POLICY = "approved", FAULT = "terminal-stutter").* }

module fault_v_confirm_stale { import fault_basis(POLICY = "variant", FAULT = "v-confirm-stale").* }
module fault_v_cleanup_readonly { import fault_basis(POLICY = "variant", FAULT = "v-cleanup-readonly").* }
module fault_v_substitute { import fault_basis(POLICY = "variant", FAULT = "v-substitute").* }
module fault_v_late_defect { import fault_basis(POLICY = "variant", FAULT = "v-late-defect").* }
module fault_v_serialize_joined { import fault_basis(POLICY = "variant", FAULT = "v-serialize-joined").* }
module fault_v_notify_head { import fault_basis(POLICY = "variant", FAULT = "v-notify-head").* }
module fault_v_adopt_head { import fault_basis(POLICY = "variant", FAULT = "v-adopt-head").* }
module fault_v_targets_done { import fault_basis(POLICY = "variant", FAULT = "v-targets-done").* }

module fault_refuse_cycle { import fault_basis(POLICY = "approved", FAULT = "refuse-cycle").* }
module fault_refuse_needs_part { import fault_basis(POLICY = "approved", FAULT = "refuse-needs-part").* }
module fault_refuse_steps_and_owner { import fault_basis(POLICY = "approved", FAULT = "refuse-steps-and-owner").* }
module fault_refuse_unattested { import fault_basis(POLICY = "approved", FAULT = "refuse-unattested").* }
module fault_refuse_attester_keyed { import fault_basis(POLICY = "approved", FAULT = "refuse-attester-keyed").* }
module fault_refuse_merge_wait { import fault_basis(POLICY = "approved", FAULT = "refuse-merge-wait").* }
module fault_refuse_joined_key { import fault_basis(POLICY = "approved", FAULT = "refuse-joined-key").* }
module fault_refuse_wait_cycle { import fault_basis(POLICY = "variant", FAULT = "refuse-wait-cycle").* }

module fault_action_subReport { import fault_basis(POLICY = "approved", FAULT = "action-subReport").* }
