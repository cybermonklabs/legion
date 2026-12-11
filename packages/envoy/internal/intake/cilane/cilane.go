// Package cilane is the CI lane's compact projection (R20 of the intake spec): for each GitHub
// delivery of workflow_job, workflow_run or check_run, of any action and from any repository, one
// generic CI observation in the standard Envelope, on notifications.ci.<owner>.<repo>.<kind>. Its
// payload holds exactly the fields of the CI-lane contract's "Compact CI observations" for its
// kind, and no other member of the source: schema_version 1, kind, action, repo, repository_id,
// delivery_guid and the one object of its kind. Each identifier is decoded from the body's JSON
// number straight into an int64, never through a float64, and each retained member keeps its
// presence as the source has it: an absent member stays absent, a null stays null, an empty string
// or array stays empty, and labels keep their order. A delivery whose routing identity is missing
// or no int64, or a retained member of the wrong type, is a projection the mapper refuses
// (ErrUnprojectable), which no copy of the same body would project either.
//
// Projection validates the raw body in one pass and borrows only retained member
// spans. Labels are checked element by element without allocating an array, then
// streamed into one exactly sized payload buffer. Measurement text and labels
// have no intermediate copy. Routing identity is decoded into the returned
// subject strings; the action summary unescapes only its bounded first line.
package cilane

import (
	"fmt"
	"unsafe"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

// SchemaVersion is the payload's schema_version.
const SchemaVersion = 1

// The three kinds the CI lane publishes, each a GitHub event, the token that ends its subject and
// the member of the payload that holds its object.
const (
	WorkflowJob = "workflow_job"
	WorkflowRun = "workflow_run"
	CheckRun    = "check_run"
)

// Kinds is every kind the lane publishes, so a test that walks them covers a kind added later.
func Kinds() []string { return []string{WorkflowJob, WorkflowRun, CheckRun} }

// IsKind reports whether event, a delivery's X-GitHub-Event, is a kind the lane publishes.
func IsKind(event string) bool {
	switch event {
	case WorkflowJob, WorkflowRun, CheckRun:
		return true
	}
	return false
}

// ErrUnprojectable is wrapped by the error of a delivery whose projection the mapper refuses: it
// is an ErrRefused, the delivery's own, since every copy of the same body is refused the same way.
var ErrUnprojectable = fmt.Errorf("%w: a projection the CI lane's mapper refuses", bus.ErrRefused)

// Topic is the CI-lane subject of a delivery of kind from the repository owner/repo: each of the
// two made one subject token as the GitHub lane makes them (contracts.SanitizeSubjectSegment).
func Topic(owner, repo, kind string) string {
	return bus.CISubjects + "." + contracts.SanitizeSubjectSegment(owner) + "." + contracts.SanitizeSubjectSegment(repo) + "." + kind
}

// Envelope is the CI-lane observation of the GitHub delivery guid of event kind whose whole body,
// signature checked by the receiver over these bytes, is body: the standard Envelope with source
// github, source_event_id the GUID, dedupe_key github.<GUID>, the compact payload as a JSON string,
// and the kind and the action as its summary, which carries no dropped display data. It refuses a
// delivery of another event, and one the mapper refuses, with ErrUnprojectable.
func Envelope(kind, guid string, body []byte) (contracts.Envelope, error) {
	payload, summary, owner, repo, err := project(kind, guid, body)
	if err != nil {
		return contracts.Envelope{}, err
	}
	item := contracts.Envelope{
		EventID:        id.New(),
		Source:         "github",
		SourceEventID:  guid,
		Topic:          Topic(owner, repo, kind),
		DedupeKey:      "github." + guid,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: summary,
		Payload:        unsafe.String(unsafe.SliceData(payload), len(payload)),
		TraceID:        id.New(),
	}
	if err := item.Validate(); err != nil {
		return contracts.Envelope{}, fmt.Errorf("%w: its envelope is not one: %w", ErrUnprojectable, err)
	}
	return item, nil
}
