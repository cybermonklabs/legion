package outbox

import "github.com/sjawhar/envoy/internal/dispatch/rolesend"

const (
	keptForEveryTry = "it was kept for this role until its three tries were used up"
	refusedForGood  = "Envoy refused it, and would refuse it again"
)

type undeliveredCopy struct {
	eventID int64
	role    string
	keeps   int
	tell    tellCopy
}

type tellCopy func(doubt bool, reason string) rolesend.Account

func endedFor(why string) tellCopy {
	return func(doubt bool, _ string) rolesend.Account { return rolesend.TellCopy(doubt, why) }
}

// endedInOwnWords is endedFor with a why that holds no text of Envoy or of the bus.
func endedInOwnWords(why string) tellCopy {
	return func(doubt bool, _ string) rolesend.Account {
		known := rolesend.TellCopy(doubt, why)
		known.Own = true
		return known
	}
}

func endedAfterEveryKeep(doubt bool, _ string) rolesend.Account {
	why := keptForEveryTry
	if !doubt {
		why += ", and no session took it"
	}
	known := rolesend.TellCopy(doubt, why)
	known.Own = true
	return known
}
