// The planted fault of the main modules (plan_workflow.qnt, sim_ci.qnt, deep.qnt, sim_deep.qnt):
// DROP is "" for none, else one rule of workflow.qnt `RULES`, one refusal of `refusalFaults` or one
// action. FOCUS is "" for every setup, else the name of the one fixture (examples.qnt `FIXTURES`)
// that the fault's runs start from. Each patch of faults/ changes these two lines; gen/faults.ts
// writes them.
module drop {
  pure val DROP = ""
  pure val FOCUS = ""
}
