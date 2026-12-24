package roleholder

import (
	"time"

	"github.com/sjawhar/envoy/internal/session"
)

const Unclaimed = "unclaimed"

const HolderLapsed = "holder_lapsed"

func IsNoHolderReason(reason string) bool {
	return reason == Unclaimed || reason == HolderLapsed
}

func HoldsControllerRole(state string, handedBack bool) bool {
	return !handedBack && (session.State(state) == session.Live || session.State(state) == session.Unresponsive)
}

const KeptRoleWindow = time.Hour

const MaxRoleKeeps = 3
