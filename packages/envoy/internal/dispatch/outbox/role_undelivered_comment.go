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

// tellCopy says what Dispatch knows of a copy that ended, given what the copy's rows hold of its tries:
// whether one of them may have arrived (doubt), and why the last one since its last keep ended
// nothing, or an empty text.
type tellCopy func(doubt bool, reason string) rolesend.Account

func endedFor(why string) tellCopy {
	return func(doubt bool, _ string) rolesend.Account { return rolesend.TellCopy(doubt, why) }
}

func endedAfterEveryKeep(doubt bool, _ string) rolesend.Account {
	if doubt {
		return rolesend.TellCopy(true, waitedForEveryKeep)
	}
	return rolesend.TellCopy(false, waitedForEveryKeep+", and no session took it")
}
