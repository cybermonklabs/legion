// Package delivery has lost the census of its kinds of change.
package delivery // want `^changekinds: no test file of package delivery declares changeKinds with a value, so nothing holds the kinds the change log's check constraint must admit to the package's ChangeKind constants$`

// ChangeKindRun is a kind of change.
const ChangeKindRun = "run" // allowed: no census, so the rule reads no kind
