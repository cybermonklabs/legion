package outbox

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

const (
	undeliveredAfterEveryKeep   = "it waited for this role three times, for an hour each, and no session took it"
	undeliveredLastKeepUnproven = "it waited for this role three times, for an hour each, and Envoy did not confirm whether the last copy arrived"
)

func undeliveredRefused(refusal error) string {
	return fmt.Sprintf("Envoy refused it, and would refuse it again (`%v`)", refusal)
}

type undeliveredCopy struct {
	eventID int64
	role    string
	keeps   int
	known   rolesend.Account
}
