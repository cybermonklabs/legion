package roleholder

import "time"

const Unclaimed = "unclaimed"

const HolderLapsed = "holder_lapsed"

const HolderReserved = "holder_reserved"

func IsNoHolderReason(reason string) bool {
	return reason == Unclaimed || reason == HolderLapsed || reason == HolderReserved
}

const KeptRoleWindow = time.Hour

const MaxRoleKeeps = 3
