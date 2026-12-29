package specsource

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type SpecSource struct {
	Project   string      `json:"project"`
	Repo      string      `json:"repo"`
	Branch    string      `json:"branch"`
	Enabled   bool        `json:"enabled"`
	CreatedBy model.Actor `json:"created_by"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
}
