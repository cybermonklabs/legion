package delivery

import "time"

type OpenPullInventory struct {
	Repo   string
	PassAt time.Time
	Heads  map[int]string
	// ClaimsOnly marks a witness from a completed every-pull-request pass.
	ClaimsOnly bool
	// DirectBase is set by a census-only read, even when GitHub gave no base.
	DirectBase *string
}
