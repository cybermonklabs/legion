package model

import "time"

// DeployRecordedEventPayload is the deployment announcement on an affected open issue.
type DeployRecordedEventPayload struct {
	Repo       string    `json:"repo"`
	Program    string    `json:"program"`
	Commit     string    `json:"commit"`
	DeployedAt time.Time `json:"deployed_at"`
	Source     string    `json:"source"`
}

// DeployRecorded binds deploy.recorded writers and readers to its payload type.
var DeployRecorded = declareEventPayload[DeployRecordedEventPayload]("deploy.recorded")
