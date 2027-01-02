package outbox

import "github.com/sjawhar/envoy/internal/dispatch/rolesend"

const keptForItsHour = "no session took it within the hour that Envoy kept it for this role"

type undeliveredCopy struct {
	eventID int64
	role    string
	keeps   int
	tell    tellCopy
}

type tellCopy func(doubt bool, reason string) rolesend.Account

func endedAfterItsHour(doubt bool, _ string) rolesend.Account {
	known := rolesend.TellCopy(doubt, keptForItsHour)
	known.Own = true
	return known
}
