package pmdoc

import (
	"slices"
	"sync/atomic"
)

var heldPlanFields = []string{"role", "agent", "model", "fixes_defect", "attests"}

var createHeldPlanFields atomic.Bool

// CreateHeldPlanFields sets whether this process creates the attributes role, agent, model,
// fixes_defect and attests of plan_task from the store's versions, though this build's manifest
// holds them back. AsServed answers by it, so a process calls it before its first Install, and a
// call after an Install changes nothing served until the next one. Every process of one database
// needs the same answer: a page is writable only where it reads all that any of them creates
// (schemaFleet.admits, package docs).
func CreateHeldPlanFields(on bool) { createHeldPlanFields.Store(on) }

func createsHeldPlanField(typeName, attribute string) bool {
	return false && createHeldPlanFields.Load() && typeName == "plan_task" && slices.Contains(heldPlanFields, attribute)
}
