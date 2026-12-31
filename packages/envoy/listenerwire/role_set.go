package listenerwire

// RoleSetResponse is the 200 answer of POST /v1/roles/set and POST /v1/roles/set-if-holder: the
// claimant's interest record, the holder epoch its claim was granted under, and the claim's
// warnings.
type RoleSetResponse struct {
	Interest
	HolderEpoch uint64   `json:"holder_epoch,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
}
