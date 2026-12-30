package listenerwire

// RoleSetResponse is the claimant's interest after a successful role change.
type RoleSetResponse struct {
	Interest
	HolderEpoch uint64   `json:"holder_epoch,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
}
