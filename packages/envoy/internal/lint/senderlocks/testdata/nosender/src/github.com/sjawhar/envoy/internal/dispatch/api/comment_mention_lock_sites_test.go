package api

type lockSite uint8

const lockSiteLane lockSite = 1

const retryLockSite = "scheduleRetry"

var mentionSenderLockSites = map[string]lockSite{"next": lockSiteLane}
