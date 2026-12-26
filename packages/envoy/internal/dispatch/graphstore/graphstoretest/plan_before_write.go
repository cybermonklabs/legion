package graphstoretest

import "maps"

// PlanBeforeWrite is the register of the store's prior-lock writers (planBeforeWrite), a fresh
// map for each caller.
func PlanBeforeWrite() map[string][2]string { return maps.Clone(planBeforeWrite) }

// planBeforeWrite names each writer of the store that takes a prior node row lock, as
// StoreWriteCallSites names a site, with the call that registers its graph transaction's plan and
// the call that then locks or writes, in that order: a graph transaction declares its whole plan
// on its first graph batch, so the plan's call comes first in the function. The code rule
// storewriters holds each site's function to calling the first before the second.
var planBeforeWrite = map[string][2]string{
	"api/going.go#appendGoingEvent":                  {"beginGoingFrame", "QueueFrameTuple"},
	"api/going.go#lockGoingRun":                      {"LockInteraction", "WriteRun"},
	"api/going.go#goRunGone":                         {"beginGoingRun", "WriteState"},
	"goingrun/interaction.go#sweepGoingConversation": {"lockSweptGoingRunInteractions", "WriteState"},
	"graphcensus/backfill.go#writeOwedRun":           {"beginRunWrite", "WriteRun"},
	"graphcensus/backfill.go#writeRunFrames":         {"beginRunWrite", "LockInteraction"},
	"graphcensus/backfill.go#writeGoneRun":           {"beginRunWrite", "LockInteraction"},
	"graphstore/interaction.go#WriteRun":             {"Register", "Write"},
	"graphstore/reasoning.go#Retarget":               {"EnableGraphTransaction", "planRetarget"},
}
