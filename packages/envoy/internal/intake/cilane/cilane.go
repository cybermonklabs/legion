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
package cilane

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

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
		Payload:        string(payload),
		TraceID:        id.New(),
	}
	if err := item.Validate(); err != nil {
		return contracts.Envelope{}, fmt.Errorf("%w: its envelope is not one: %w", ErrUnprojectable, err)
	}
	return item, nil
}

// observation is the payload, in the contract's order of its members. A json.RawMessage member is
// one whose presence the source decides: nil where the source has no such member, so omitempty
// leaves it out, and the source's own null, string or array otherwise.
type observation struct {
	SchemaVersion int             `json:"schema_version"`
	Kind          string          `json:"kind"`
	Action        json.RawMessage `json:"action,omitempty"`
	Repo          string          `json:"repo"`
	RepositoryID  int64           `json:"repository_id"`
	DeliveryGUID  string          `json:"delivery_guid"`
	WorkflowJob   *workflowJob    `json:"workflow_job,omitempty"`
	WorkflowRun   *workflowRun    `json:"workflow_run,omitempty"`
	CheckRun      *checkRun       `json:"check_run,omitempty"`
}

// workflowJob is a workflow_job's retained members: its id as job_id, its run, its check run's URL,
// its state and times, and its runner.
type workflowJob struct {
	JobID           int64           `json:"job_id"`
	RunID           json.RawMessage `json:"run_id,omitempty"`
	RunAttempt      json.RawMessage `json:"run_attempt,omitempty"`
	CheckRunURL     json.RawMessage `json:"check_run_url,omitempty"`
	Status          json.RawMessage `json:"status,omitempty"`
	Conclusion      json.RawMessage `json:"conclusion,omitempty"`
	CreatedAt       json.RawMessage `json:"created_at,omitempty"`
	StartedAt       json.RawMessage `json:"started_at,omitempty"`
	CompletedAt     json.RawMessage `json:"completed_at,omitempty"`
	RunnerID        json.RawMessage `json:"runner_id,omitempty"`
	RunnerName      json.RawMessage `json:"runner_name,omitempty"`
	RunnerGroupName json.RawMessage `json:"runner_group_name,omitempty"`
	Labels          json.RawMessage `json:"labels,omitempty"`
}

// workflowRun is a workflow_run's retained members: its id as run_id, its attempt, its workflow's
// path, its triggering event, its state and its times.
type workflowRun struct {
	RunID        int64           `json:"run_id"`
	RunAttempt   json.RawMessage `json:"run_attempt,omitempty"`
	Path         json.RawMessage `json:"path,omitempty"`
	Event        json.RawMessage `json:"event,omitempty"`
	Status       json.RawMessage `json:"status,omitempty"`
	Conclusion   json.RawMessage `json:"conclusion,omitempty"`
	RunStartedAt json.RawMessage `json:"run_started_at,omitempty"`
	UpdatedAt    json.RawMessage `json:"updated_at,omitempty"`
}

// checkRun is a check_run's retained members: its id as check_run_id, its status, its completion
// and its App with its id alone.
type checkRun struct {
	CheckRunID  int64           `json:"check_run_id"`
	Status      json.RawMessage `json:"status,omitempty"`
	CompletedAt json.RawMessage `json:"completed_at,omitempty"`
	App         json.RawMessage `json:"app,omitempty"`
}

// The source members the projection reads. Every other member of the body is skipped unread.
type (
	sourceBody struct {
		Action      json.RawMessage `json:"action"`
		Repository  json.RawMessage `json:"repository"`
		WorkflowJob json.RawMessage `json:"workflow_job"`
		WorkflowRun json.RawMessage `json:"workflow_run"`
		CheckRun    json.RawMessage `json:"check_run"`
	}
	sourceRepository struct {
		ID       json.RawMessage `json:"id"`
		FullName json.RawMessage `json:"full_name"`
	}
	sourceWorkflowJob struct {
		ID              json.RawMessage `json:"id"`
		RunID           json.RawMessage `json:"run_id"`
		RunAttempt      json.RawMessage `json:"run_attempt"`
		CheckRunURL     json.RawMessage `json:"check_run_url"`
		Status          json.RawMessage `json:"status"`
		Conclusion      json.RawMessage `json:"conclusion"`
		CreatedAt       json.RawMessage `json:"created_at"`
		StartedAt       json.RawMessage `json:"started_at"`
		CompletedAt     json.RawMessage `json:"completed_at"`
		RunnerID        json.RawMessage `json:"runner_id"`
		RunnerName      json.RawMessage `json:"runner_name"`
		RunnerGroupName json.RawMessage `json:"runner_group_name"`
		Labels          json.RawMessage `json:"labels"`
	}
	sourceWorkflowRun struct {
		ID           json.RawMessage `json:"id"`
		RunAttempt   json.RawMessage `json:"run_attempt"`
		Path         json.RawMessage `json:"path"`
		Event        json.RawMessage `json:"event"`
		Status       json.RawMessage `json:"status"`
		Conclusion   json.RawMessage `json:"conclusion"`
		RunStartedAt json.RawMessage `json:"run_started_at"`
		UpdatedAt    json.RawMessage `json:"updated_at"`
	}
	sourceCheckRun struct {
		ID          json.RawMessage `json:"id"`
		Status      json.RawMessage `json:"status"`
		CompletedAt json.RawMessage `json:"completed_at"`
		App         json.RawMessage `json:"app"`
	}
	sourceApp struct {
		ID json.RawMessage `json:"id"`
	}
)

// project is the compact payload of the delivery, its summary, and the owner and the name of its
// repository, or why the mapper refuses it (ErrUnprojectable).
func project(kind, guid string, body []byte) (payload []byte, summary, owner, repo string, err error) {
	if !IsKind(kind) {
		return nil, "", "", "", fmt.Errorf("%w: the event %q is no kind of the CI lane", ErrUnprojectable, kind)
	}
	if strings.TrimSpace(guid) == "" {
		return nil, "", "", "", fmt.Errorf("%w: the delivery has no GUID", ErrUnprojectable)
	}
	var source sourceBody
	if err := json.Unmarshal(body, &source); err != nil {
		return nil, "", "", "", fmt.Errorf("%w: the body does not decode: %w", ErrUnprojectable, err)
	}
	var p fields
	out := observation{SchemaVersion: SchemaVersion, Kind: kind, DeliveryGUID: guid}
	out.Action = p.text("action", source.Action)
	var repository sourceRepository
	p.object("repository", source.Repository, &repository, true)
	out.RepositoryID = p.id("repository.id", repository.ID)
	out.Repo, owner, repo = p.fullName(repository.FullName)
	switch kind {
	case WorkflowJob:
		var job sourceWorkflowJob
		p.object(kind, source.WorkflowJob, &job, true)
		out.WorkflowJob = &workflowJob{
			JobID:           p.id(kind+".id", job.ID),
			RunID:           p.integer(kind+".run_id", job.RunID),
			RunAttempt:      p.integer(kind+".run_attempt", job.RunAttempt),
			CheckRunURL:     p.text(kind+".check_run_url", job.CheckRunURL),
			Status:          p.text(kind+".status", job.Status),
			Conclusion:      p.text(kind+".conclusion", job.Conclusion),
			CreatedAt:       p.text(kind+".created_at", job.CreatedAt),
			StartedAt:       p.text(kind+".started_at", job.StartedAt),
			CompletedAt:     p.text(kind+".completed_at", job.CompletedAt),
			RunnerID:        p.integer(kind+".runner_id", job.RunnerID),
			RunnerName:      p.text(kind+".runner_name", job.RunnerName),
			RunnerGroupName: p.text(kind+".runner_group_name", job.RunnerGroupName),
			Labels:          p.labels(kind+".labels", job.Labels),
		}
	case WorkflowRun:
		var run sourceWorkflowRun
		p.object(kind, source.WorkflowRun, &run, true)
		out.WorkflowRun = &workflowRun{
			RunID:        p.id(kind+".id", run.ID),
			RunAttempt:   p.integer(kind+".run_attempt", run.RunAttempt),
			Path:         p.text(kind+".path", run.Path),
			Event:        p.text(kind+".event", run.Event),
			Status:       p.text(kind+".status", run.Status),
			Conclusion:   p.text(kind+".conclusion", run.Conclusion),
			RunStartedAt: p.text(kind+".run_started_at", run.RunStartedAt),
			UpdatedAt:    p.text(kind+".updated_at", run.UpdatedAt),
		}
	case CheckRun:
		var check sourceCheckRun
		p.object(kind, source.CheckRun, &check, true)
		out.CheckRun = &checkRun{
			CheckRunID:  p.id(kind+".id", check.ID),
			Status:      p.text(kind+".status", check.Status),
			CompletedAt: p.text(kind+".completed_at", check.CompletedAt),
			App:         p.app(kind+".app", check.App),
		}
	}
	if p.err != nil {
		return nil, "", "", "", fmt.Errorf("%w: %w", ErrUnprojectable, p.err)
	}
	payload, err = json.Marshal(out)
	if err != nil {
		return nil, "", "", "", fmt.Errorf("%w: encode the payload: %w", ErrUnprojectable, err)
	}
	summary = kind
	var action string
	if json.Unmarshal(out.Action, &action) == nil && action != "" {
		summary += " " + action
	}
	return payload, contracts.OneLineSummary(summary), owner, repo, nil
}

// fields reads the source's retained members, keeping the first refusal it meets, so a projection
// reads as the contract's roster and refuses once at its end.
type fields struct{ err error }

// refuse keeps why the member name refuses the projection, unless an earlier member did.
func (p *fields) refuse(name, why string) {
	if p.err == nil {
		p.err = fmt.Errorf("%s %s", name, why)
	}
}

// null reports whether raw is the source's own null.
func null(raw json.RawMessage) bool { return string(raw) == "null" }

// object decodes raw, the member name, into into: a JSON object, and where it is required one that
// is present and not null.
func (p *fields) object(name string, raw json.RawMessage, into any, required bool) {
	if raw == nil || null(raw) {
		if required {
			p.refuse(name, "is absent or null")
		}
		return
	}
	if raw[0] != '{' {
		p.refuse(name, "is no object")
		return
	}
	if err := json.Unmarshal(raw, into); err != nil {
		p.refuse(name, "does not decode: "+err.Error())
	}
}

// id is the routing identifier name: present, a JSON integer an int64 holds, decoded straight
// into one, and above zero, as every GitHub id is.
func (p *fields) id(name string, raw json.RawMessage) int64 {
	if raw == nil || null(raw) {
		p.refuse(name, "is absent or null")
		return 0
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		p.refuse(name, "is no integer an int64 holds: "+err.Error())
		return 0
	}
	if n <= 0 {
		p.refuse(name, "is not above zero")
		return 0
	}
	return n
}

// integer is the member name as the source has it, absent or null as it is, and otherwise a JSON
// integer an int64 holds, written back as that int64's decimal.
func (p *fields) integer(name string, raw json.RawMessage) json.RawMessage {
	if raw == nil || null(raw) {
		return raw
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		p.refuse(name, "is no integer an int64 holds: "+err.Error())
		return nil
	}
	return json.RawMessage(strconv.FormatInt(n, 10))
}

// text is the member name as the source has it: absent, null, or a JSON string, the empty string
// among them.
func (p *fields) text(name string, raw json.RawMessage) json.RawMessage {
	if raw == nil || null(raw) {
		return raw
	}
	if raw[0] != '"' {
		p.refuse(name, "is no string")
		return nil
	}
	return raw
}

// labels is a job's labels as the source has them: absent, null, or an array, the empty one among
// them, of strings and nulls in their order.
func (p *fields) labels(name string, raw json.RawMessage) json.RawMessage {
	if raw == nil || null(raw) {
		return raw
	}
	if raw[0] != '[' {
		p.refuse(name, "is no array")
		return nil
	}
	var elements []json.RawMessage
	if err := json.Unmarshal(raw, &elements); err != nil {
		p.refuse(name, "does not decode: "+err.Error())
		return nil
	}
	for i, element := range elements {
		if !null(element) && element[0] != '"' {
			p.refuse(fmt.Sprintf("%s[%d]", name, i), "is neither a string nor null")
			return nil
		}
	}
	return raw
}

// app is a check run's App with its id alone: absent or null as the source has it, and otherwise an
// object holding id where the source's App holds one, null or an int64 as there.
func (p *fields) app(name string, raw json.RawMessage) json.RawMessage {
	if raw == nil || null(raw) {
		return raw
	}
	var app sourceApp
	p.object(name, raw, &app, false)
	if p.err != nil {
		return nil
	}
	encoded, err := json.Marshal(struct {
		ID json.RawMessage `json:"id,omitempty"`
	}{ID: p.integer(name+".id", app.ID)})
	if err != nil {
		p.refuse(name, "does not encode: "+err.Error())
		return nil
	}
	return encoded
}

// fullName is the repository's full_name, owner/name, with its owner and its name, each of which
// the subject holds as one token.
func (p *fields) fullName(raw json.RawMessage) (fullName, owner, repo string) {
	if raw == nil || null(raw) {
		p.refuse("repository.full_name", "is absent or null")
		return "", "", ""
	}
	if err := json.Unmarshal(raw, &fullName); err != nil {
		p.refuse("repository.full_name", "is no string")
		return "", "", ""
	}
	owner, repo, found := strings.Cut(fullName, "/")
	if !found || owner == "" || repo == "" || strings.Contains(repo, "/") {
		p.refuse("repository.full_name", fmt.Sprintf("%q is no owner/name", fullName))
		return "", "", ""
	}
	return fullName, owner, repo
}
