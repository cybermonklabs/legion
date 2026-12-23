package runner

import (
	"encoding/json"
	"fmt"
	"regexp"
	"time"
)

type EventKind string

const (
	EventStarted     EventKind = "started"
	EventFinished    EventKind = "finished"
	EventUnavailable EventKind = "unavailable"
)

type Event struct {
	Kind       EventKind
	RunID      string
	Repository string
	StagingID  string
	Push       int
	SHA        string
	Arch       string
	OccurredAt time.Time

	ExecutorService  string
	RequestedTargets int
	SelectionDigest  string

	Verdict             string
	Cause               string
	FailedTargets       int
	FailedTargetsDigest string

	Reason             string
	Detail             string
	FailuresSeen       int
	FailuresSeenDigest string
}

func (e Event) SourceEventID() string { return e.RunID + ":" + string(e.Kind) }

var projectToken = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func ValidProjectToken(token string) bool { return projectToken.MatchString(token) }

var repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func ValidRepository(repo string) bool { return repoName.MatchString(repo) }

type payload struct {
	SourceEventID string    `json:"source_event_id"`
	RunID         string    `json:"run_id"`
	Repository    string    `json:"repository"`
	StagingID     string    `json:"staging_id"`
	Push          int       `json:"push"`
	SHA           string    `json:"sha"`
	Arch          string    `json:"arch"`
	OccurredAt    time.Time `json:"occurred_at"`

	ExecutorService  *string `json:"executor_service,omitempty"`
	RequestedTargets *int    `json:"requested_targets,omitempty"`
	SelectionDigest  *string `json:"selection_digest,omitempty"`

	Verdict             *string `json:"verdict,omitempty"`
	Cause               *string `json:"cause,omitempty"`
	FailedTargets       *int    `json:"failed_targets,omitempty"`
	FailedTargetsDigest *string `json:"failed_targets_digest,omitempty"`

	Reason             *string `json:"reason,omitempty"`
	Detail             *string `json:"detail,omitempty"`
	FailuresSeen       *int    `json:"failures_seen,omitempty"`
	FailuresSeenDigest *string `json:"failures_seen_digest,omitempty"`
}

func (e Event) MarshalPayload() ([]byte, error) {
	p := payload{
		SourceEventID: e.SourceEventID(), RunID: e.RunID, Repository: e.Repository, StagingID: e.StagingID,
		Push: e.Push, SHA: e.SHA, Arch: e.Arch, OccurredAt: e.OccurredAt.UTC(),
	}
	switch e.Kind {
	case EventStarted:
		p.ExecutorService, p.RequestedTargets, p.SelectionDigest = &e.ExecutorService, &e.RequestedTargets, &e.SelectionDigest
	case EventFinished:
		p.Verdict, p.Cause, p.FailedTargets, p.FailedTargetsDigest = &e.Verdict, &e.Cause, &e.FailedTargets, &e.FailedTargetsDigest
	case EventUnavailable:
		p.Reason, p.Detail, p.FailuresSeen, p.FailuresSeenDigest = &e.Reason, &e.Detail, &e.FailuresSeen, &e.FailuresSeenDigest
	}
	return json.Marshal(p)
}

func UnmarshalPayload(kind EventKind, data []byte) (Event, error) {
	var p payload
	if err := json.Unmarshal(data, &p); err != nil {
		return Event{}, err
	}
	e := Event{
		Kind: kind, RunID: p.RunID, Repository: p.Repository, StagingID: p.StagingID,
		Push: p.Push, SHA: p.SHA, Arch: p.Arch, OccurredAt: p.OccurredAt,
	}
	fill(&e.ExecutorService, p.ExecutorService)
	fill(&e.RequestedTargets, p.RequestedTargets)
	fill(&e.SelectionDigest, p.SelectionDigest)
	fill(&e.Verdict, p.Verdict)
	fill(&e.Cause, p.Cause)
	fill(&e.FailedTargets, p.FailedTargets)
	fill(&e.FailedTargetsDigest, p.FailedTargetsDigest)
	fill(&e.Reason, p.Reason)
	fill(&e.Detail, p.Detail)
	fill(&e.FailuresSeen, p.FailuresSeen)
	fill(&e.FailuresSeenDigest, p.FailuresSeenDigest)
	if p.SourceEventID != e.SourceEventID() {
		return Event{}, fmt.Errorf("payload source_event_id %q is not the event's identity %q", p.SourceEventID, e.SourceEventID())
	}
	return e, nil
}

func fill[T any](field *T, value *T) {
	if value != nil {
		*field = *value
	}
}
