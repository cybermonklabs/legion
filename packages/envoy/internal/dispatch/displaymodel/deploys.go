package displaymodel

import "time"

type CheckDeploy struct {
	Program    string    `json:"program"`
	Commit     string    `json:"commit"`
	DeployedAt time.Time `json:"deployed_at"`
}
