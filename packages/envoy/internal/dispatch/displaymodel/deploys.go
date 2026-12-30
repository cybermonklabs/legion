package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Deploy is model.Deploy, the deploy row of deploy.written's payload, under the name its display
// readers use.
type Deploy = model.Deploy

type CheckDeploy struct {
	Program    string    `json:"program"`
	Commit     string    `json:"commit"`
	DeployedAt time.Time `json:"deployed_at"`
}
