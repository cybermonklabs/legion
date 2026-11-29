// The planted fault of the main modules (plan_workflow.qnt, sim_ci.qnt, deep.qnt, sim_deep.qnt):
// "" for none, else one rule of workflow.qnt `RULES`, one refusal of `refusalFaults` or one action.
// Each patch of faults/ changes the line of DROP; gen/faults.ts writes them.
module drop {
  pure val DROP = ""
}
