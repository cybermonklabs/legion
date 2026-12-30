package store

// OwnerReadsTaskInputs reads an admitted issue's task state with the work that its tasks wait for, hidden work included.
// A task that needs hidden work would else never start, or start before that work is delivered. Every answer is cut for its reader.
const OwnerReadsTaskInputs OwnerRule = "judge the work that an issue's tasks wait for"

// OwnerReadsPlanGraph follows needs, delegations and blockers between plans through hidden issues, to refuse a circle and to
// find the plans that wait for a removed task. A refusal names no hidden issue and no length of the circle.
const OwnerReadsPlanGraph OwnerRule = "follow the dependencies between plans"
