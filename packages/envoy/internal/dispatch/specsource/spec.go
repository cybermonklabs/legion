package specsource

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type SpecSource struct {
	Project   string
	Repo      string
	Branch    string
	Enabled   bool
	CreatedBy model.Actor
	CreatedAt time.Time
	UpdatedAt time.Time
}
