package outbox

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
)

const (
	undeliveredAfterEveryKeep   = "it was kept for this role until its three tries were used up, and no session took it"
	undeliveredLastKeepUnproven = "it was kept for this role until its three tries were used up, and Envoy did not confirm whether the last copy arrived"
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
