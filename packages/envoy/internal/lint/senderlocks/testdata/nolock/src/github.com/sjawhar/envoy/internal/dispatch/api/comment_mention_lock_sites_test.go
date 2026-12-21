package api

type lockSite uint8

const lockSiteLane lockSite = 1

const retryLockSite = "scheduleRetry"

var mentionSenderLockSites = map[string]lockSite{ // want `^senderlocks: retryGate holds the Lock of "scheduleRetry", which mentionSenderLockSites does not name as lockSiteLane, a lane goroutine's$`
	"next": lockSiteLane, // want `^senderlocks: mentionSenderLockSites names "next", and no function of that name takes the sender's lock`
}
