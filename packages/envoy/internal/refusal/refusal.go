// Package refusal holds the causes that Envoy's programs name in a refusal, where a caller tells one
// cause from another.
package refusal

// Cause is the cause of a refusal. Its text stands in the answer.
type Cause string

const (
	PathElsewhere          Cause = "path_elsewhere"
	PathTooOld             Cause = "path_too_old"
	PrivateProjectsUnknown Cause = "private_projects_unknown"
	TopicNotInProject      Cause = "topic_not_in_project"
)

// String returns the cause's text.
func (c Cause) String() string { return string(c) }
