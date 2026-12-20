package api

type lockSite uint8

const lockSiteLane lockSite = 1

const parkLockSite = "park"

var mentionSenderLockSites = map[string]lockSite{ // want `^senderlocks: parkGate holds the Lock of "park", which mentionSenderLockSites does not name as lockSiteLane, a lane goroutine's$`
	"next": lockSiteLane, // want `^senderlocks: mentionSenderLockSites names "next", and no function of that name takes the sender's lock`
}
