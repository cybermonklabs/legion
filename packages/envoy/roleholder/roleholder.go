package roleholder

import "time"

const Unclaimed = "unclaimed"

const HolderLapsed = "holder_lapsed"

func IsNoHolderReason(reason string) bool {
	return reason == Unclaimed || reason == HolderLapsed
}

const KeptRoleWindow = time.Hour

const KeptCopyExpiryLag = time.Hour

const MaxRoleKeeps = 3
