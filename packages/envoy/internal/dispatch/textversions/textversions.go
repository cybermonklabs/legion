package textversions

import (
	"encoding/json"
	"time"
)

type event struct {
	ID                         int64
	Type                       string
	IssueKey                   *string
	ArtifactID                 *string
	Project                    string
	FileSession                string
	Seq                        int32
	CreatedAt                  time.Time
	Payload                    json.RawMessage
	AskBody                    *string
	PayloadBytes, RowBodyBytes int64
}

type version struct {
	Kind           string
	ID             string
	IssueKey       *string
	ProjectKey     string
	EventID        int64
	EventSeq       int32
	StartedAt      time.Time
	Body           string
	BodyFrom       string
	BodyTruncated  bool
	SpecArtifactID *string
	SpecVersion    *int32
}

type latestVersion func(kind, id string) *version

func noLatest(string, string) *version { return nil }

type rule func(e event, latest latestVersion) (v version, started bool, err error)
