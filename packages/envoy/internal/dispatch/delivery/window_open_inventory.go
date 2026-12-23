package delivery

import "time"

type OpenPullInventory struct {
	Repo       string
	PassAt     time.Time
	Heads      map[int]string
	ClaimsOnly bool
	DirectBase *string
}
