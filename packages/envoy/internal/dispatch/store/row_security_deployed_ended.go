//go:build testhooks

package store

import "slices"

const deployedEndedMigration = "20270102011700_events_deployed_not_judged"

const deployedEndedHead = "-- " + deployedEndedMigration + `.up.sql: the stamp of events no longer judges issue.deployed, which no build of this
-- release writes: a pull request's deploy is no event of its issue any more. A stored issue.deployed keeps the keys that it
-- has. One that the release before still writes during the roll is for the readers of every project.
--
-- Locks: none on a table. The function reads the same columns as before, so the triggers that the content stages made stay
-- as they are.
`

const deployedEndedDownHead = `-- Puts back events_row_security_stamp as 20270102002800_comment_act_tables.up.sql made it, which judges issue.deployed.
`

func beforeDeployedEnded(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	events := classes["events"]
	events.EveryProjectWhen = eventsOfEveryProject(judgedWithDeployed(), slices.Concat(ownerlessEventTypes, directPostEventTypes, commentActTypes))
	classes["events"] = events
	return classes
}

func contentBeforeDeployedEnded() RowSecurityList {
	return contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(beforeDeployedEnded(RowSecurityClasses))))
}

// RowSecurityDeployedEndedSQL replaces the stamp of events by one that does not judge issue.deployed.
func RowSecurityDeployedEndedSQL() (string, error) {
	return eventsStampSQL(deployedEndedHead, RowSecurityClasses)
}

// RowSecurityDeployedEndedDownSQL puts back the stamp of events that stood before.
func RowSecurityDeployedEndedDownSQL() (string, error) {
	return eventsStampSQL(deployedEndedDownHead, beforeDeployedEnded(RowSecurityClasses))
}
