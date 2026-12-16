// Package textversions fills search_text_versions, the keyword table of each past version of the
// searchable text of Dispatch's issues, comments, issue messages and asks (migration
// 20261120021308), from the event log, so a keyword search can be answered as that text stood at
// a past time (store.TextVersions).
//
// A version starts at an event that changes an item's text. The rules say which events those are
// and which version each one starts: versionRules holds the rule of each event type that can
// start one, and unchangingTypes names every other type with the reason it changes no searchable
// text, so that between them they sort every type the log can hold
// (TestEveryEventTypeIsSortedForTheKeywordFill, over eventswire.DispatchEventTypes and the types
// of production's log). The first event of each payload shape production's log holds is a
// fixture under testdata/payloads, which TestEveryProductionPayloadShapeGivesItsVersion decodes
// through the rules.
package textversions

import (
	"encoding/json"
	"time"
)

type event struct {
	ID         int64
	Type       string
	IssueKey   *string // the issue the event belongs to; nil for an event of no issue
	ArtifactID *string // the document of no issue the event belongs to; nil for any other event
	Project    string  // the key of its project; "" for an event of no project
	Seq        int32   // its seq in its owner's order
	CreatedAt  time.Time
	Payload    json.RawMessage
	// AskBody is the body of an ask's event as readEventsQuery reads it (askBodySQL): the
	// question, a space and ask_search_suffix of the options and the answer, made by the SQL
	// function the ask's own search column reads. It is nil for an event of any other type, and
	// for an ask's event whose payload holds no question.
	AskBody *string
	// PayloadBytes and RowBodyBytes are what readEventsQuery counted of the event against the
	// batch's bound (batchBytes): the bytes of its payload, for a type a rule reads, and of its
	// present row's body, for a post whose event cut its body; 0 otherwise.
	PayloadBytes, RowBodyBytes int64
}

type version struct {
	Kind       string  // kindIssue, kindComment, kindMessage or kindAsk
	ID         string  // the issue's key, or the comment's, message's or ask's uuid
	IssueKey   *string // nil for a comment or an ask on a project document
	ProjectKey string
	EventID    int64
	EventSeq   int32
	StartedAt  time.Time
	// Body is the text the row's body column holds, which the rules compare with the item's
	// latest version's to tell whether an event changed it, and which the insert writes: an
	// issue's title, a comment's or a message's whole body (decideVersions reads it from another
	// source where the event cut it), and an ask's body as readEventsQuery made it in SQL
	// (event.AskBody), its question, a space and ask_search_suffix of its options and answer. A
	// rule leaves it empty where neither the event nor an earlier version gives the issue's
	// title, as for an artifact.version of an issue with no version yet, whose title
	// decideVersions reads from the issue's rows.
	Body string
	// BodyFrom is where Body came from: bodyFromEvent, bodyFromRow, bodyFromHistory,
	// bodyFromBlocks or bodyFromCut, the values of the row's body_from.
	BodyFrom string
	// BodyTruncated is whether the event cut the post's body, which is then read whole from
	// another source.
	BodyTruncated bool
	// SpecArtifactID and SpecVersion are an issue's primary document and the version of it that
	// the issue's text held: nil on the rows of the other kinds, and where no event has named
	// them yet.
	SpecArtifactID *string
	SpecVersion    *int32
}

type latestVersion func(kind, id string) *version

func noLatest(string, string) *version { return nil }

type rule func(e event, latest latestVersion) (v version, started bool, err error)
