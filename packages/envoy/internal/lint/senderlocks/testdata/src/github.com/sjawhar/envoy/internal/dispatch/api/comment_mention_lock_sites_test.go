package api

type lockSite uint8

const (
	lockSiteNone lockSite = iota
	lockSiteLane
	lockSiteRefresh
	lockSiteModel
)

var mentionSenderLockSites = map[string]lockSite{
	"next": lockSiteLane, "claimKnown": lockSiteLane, // want `^senderlocks: mentionSenderLockSites names "claimKnown", and no function of that name takes the sender's lock: drop the entry, or name the function that takes it now$`
	retryLockSite:       lockSiteRefresh, // want `^senderlocks: retryGate holds the Lock of "scheduleRetry", which mentionSenderLockSites does not name as lockSiteLane, a lane goroutine's$`
	"retryLane":         lockSiteModel,
	"refreshHeldClaims": lockSiteRefresh,
	plannedName:         lockSiteLane, // want `^senderlocks: an entry of mentionSenderLockSites whose key the rule cannot read as a string constant$`
}

const retryLockSite = "scheduleRetry"

var plannedName = "next"

func (m *mentionSender) lockedInATest() {
	lockIt(m.mu) // allowed: a test file is outside the rule
	m.mu.Lock()  // allowed: a test file is outside the rule
}
