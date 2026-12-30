package outbox

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

const waitedForEveryKeep = "it waited for this role three times, for an hour each"

func undeliveredRefused(refusal error) string {
	return fmt.Sprintf("Envoy refused it, and would refuse it again (`%v`)", refusal)
}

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

func endedAfterEveryKeep(doubt bool, _ string) rolesend.Account {
	why := waitedForEveryKeep
	if !doubt {
		why += ", and no session took it"
	}
	known := rolesend.TellCopy(doubt, why)
	known.Own = true
	return known
}
