// Package textversions fills search_text_versions, the keyword table of each past version of the
// searchable text of Dispatch's issues, comments, issue messages and asks (migration
// 20261120021308), from the event log, so a keyword search can be answered as that text stood at
// a past time (store.TextVersions).
//
// A version starts at an event that changes an item's text. The rules say which events those are
// and which version each one starts: versionRules holds the rule of each event type that can
// start one, and unchangingTypes names every other type with the reason it changes no searchable
// text, so that between them they sort every type the log can hold
// (TestEveryEventTypeIsSortedForTheKeywordFill, over contracts.DispatchEventTypes and the types
// of production's log). The first event of each payload shape production's log holds is a
// fixture under testdata/payloads, which TestEveryProductionPayloadShapeGivesItsVersion decodes
// through the rules.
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
