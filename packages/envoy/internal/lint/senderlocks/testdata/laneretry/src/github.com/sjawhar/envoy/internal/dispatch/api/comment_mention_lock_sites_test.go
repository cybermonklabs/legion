package api

type lockSite uint8

const lockSiteLane lockSite = 1

const retryLockSite = "scheduleRetry"

var mentionSenderLockSites = map[string]lockSite{ // allowed: each lock site named, scheduleRetry a lane's
	"next":        lockSiteLane,
	retryLockSite: lockSiteLane,
}
