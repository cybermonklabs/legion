package roleholder

import "time"

const Unclaimed = "unclaimed"

const HolderLapsed = "holder_lapsed"

// UnclaimedText is what the listener says of a role that no session claims.
func UnclaimedText(role string) string {
	return "no holder for role " + role
}

func IsNoHolderReason(reason string) bool {
	return reason == Unclaimed || reason == HolderLapsed
}

const KeptRoleWindow = time.Hour

const MaxRoleKeeps = 3
