package store

// OwnerReadsTaskWorkflow reads the task state of an issue that the caller is admitted to, its hidden pull requests
// included. It decides and answers for that issue alone, and every answer is cut for its reader.
const OwnerReadsTaskWorkflow OwnerRule = "read the whole task state of an admitted issue"

// OwnerReadsTaskInputs judges whether the work that an issue's tasks wait for is delivered, hidden work included. A
// task that needs hidden work would else never start; what it waits for is cut from every answer.
const OwnerReadsTaskInputs OwnerRule = "judge the work that an issue's tasks wait for"

// OwnerReadsTeamPlan reads the plan task of the issue whose team takes outside work, once the caller is proven to be
// the daemon of that issue's project.
const OwnerReadsTeamPlan OwnerRule = "read the plan task of the caller's own team"

// OwnerReadsPlanGraph follows needs, delegations and blockers between plans through hidden issues, to refuse a circle
// and to find who waits for a removed task. It names no hidden issue in a refusal.
const OwnerReadsPlanGraph OwnerRule = "follow the dependencies between plans"
