package hostedci

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// Decode reads one message of the CI copy stream: the copy the webhook listener stores of one
// workflow_run or workflow_job delivery on GitHub's lane (contracts.GithubCICopy), whose payload is
// GitHub's whole body or, where the hub could not take the body whole, its marker
// (contracts.GithubCICopyMarker). The event is the copy's topic's event token. The repository is the
// body's repository.full_name as GitHub names it, in its case; the delivery id is the envelope's
// source event id. It refuses any other topic or event and a run or job without its id, attempt or
// status.
func Decode(data []byte) (Delivery, error) {
	envelope, err := listenerwire.DecodeEnvelope(data)
	if err != nil {
		return Delivery{}, fmt.Errorf("hostedci: read the envelope: %w", err)
	}
	event := copyEvent(envelope.Topic)
	if event != contracts.GithubWorkflowRun && event != contracts.GithubWorkflowJob {
		return Delivery{}, fmt.Errorf("hostedci: the topic %q is no copy of a workflow run or job", envelope.Topic)
	}
	delivery := Delivery{Event: event, DeliveryID: envelope.SourceEventID}
	var marker contracts.GithubCIMarker
	if json.Unmarshal([]byte(envelope.Payload), &marker) == nil && marker.BodyOmitted != "" {
		delivery.Omitted = true
		delivery.Repository = marker.Repository
		if delivery.DeliveryID == "" {
			delivery.DeliveryID = marker.Delivery
		}
		return delivery, delivery.check()
	}
	var body ciBody
	if err := json.Unmarshal([]byte(envelope.Payload), &body); err != nil {
		return Delivery{}, fmt.Errorf("hostedci: read the %s body: %w", event, err)
	}
	delivery.Repository = body.Repository.FullName
	switch event {
	case contracts.GithubWorkflowRun:
		if body.WorkflowRun == nil {
			return Delivery{}, errors.New("hostedci: a workflow_run body without its run")
		}
		run := body.WorkflowRun
		delivery.Run = RunEvent{
			ID: run.ID, Attempt: run.RunAttempt, WorkflowPath: run.Path, HeadBranch: run.HeadBranch, HeadSHA: run.HeadSHA,
			Event: run.Event, Status: run.Status, Conclusion: run.Conclusion,
		}
		if delivery.Run.StartedAt, err = optionalTime(run.RunStartedAt); err != nil {
			return Delivery{}, err
		}
		if delivery.Run.UpdatedAt, err = optionalTime(run.UpdatedAt); err != nil {
			return Delivery{}, err
		}
	default:
		if body.WorkflowJob == nil {
			return Delivery{}, errors.New("hostedci: a workflow_job body without its job")
		}
		job := body.WorkflowJob
		delivery.Job = JobEvent{
			ID: job.ID, RunID: job.RunID, RunAttempt: job.RunAttempt, Name: job.Name, HeadSHA: job.HeadSHA,
			Status: job.Status, Conclusion: job.Conclusion,
		}
		if delivery.Job.StartedAt, err = optionalTime(job.StartedAt); err != nil {
			return Delivery{}, err
		}
		if delivery.Job.CompletedAt, err = optionalTime(job.CompletedAt); err != nil {
			return Delivery{}, err
		}
	}
	return delivery, delivery.check()
}

type ciBody struct {
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	WorkflowRun *struct {
		ID           int64  `json:"id"`
		RunAttempt   int64  `json:"run_attempt"`
		Path         string `json:"path"`
		HeadBranch   string `json:"head_branch"`
		HeadSHA      string `json:"head_sha"`
		Event        string `json:"event"`
		Status       string `json:"status"`
		Conclusion   string `json:"conclusion"`
		RunStartedAt string `json:"run_started_at"`
		UpdatedAt    string `json:"updated_at"`
	} `json:"workflow_run"`
	WorkflowJob *struct {
		ID          int64  `json:"id"`
		RunID       int64  `json:"run_id"`
		RunAttempt  int64  `json:"run_attempt"`
		Name        string `json:"name"`
		HeadSHA     string `json:"head_sha"`
		Status      string `json:"status"`
		Conclusion  string `json:"conclusion"`
		StartedAt   string `json:"started_at"`
		CompletedAt string `json:"completed_at"`
	} `json:"workflow_job"`
}

// copyEvent is the event token of topic, a copy's subject on the CI copy stream:
// cievidence.CopiesSubjectPrefix, the owner, the name, the event and the delivery's action, each one
// segment (contracts.GitHubCICopyReferenceStreamSubject). It is "" for any other topic.
func copyEvent(topic string) string {
	rest, ok := strings.CutPrefix(topic, cievidence.CopiesSubjectPrefix)
	tokens := strings.Split(rest, ".")
	if !ok || len(tokens) != 4 || slices.Contains(tokens, "") {
		return ""
	}
	return tokens[2]
}

func optionalTime(value string) (*time.Time, error) {
	if value == "" {
		return nil, nil
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil, fmt.Errorf("hostedci: read the time %q: %w", value, err)
	}
	return &parsed, nil
}

func (d Delivery) check() error {
	switch {
	case d.DeliveryID == "":
		return errors.New("hostedci: a delivery without its id")
	case !deliveryRepositoryForm.MatchString(d.Repository):
		return errors.New("hostedci: a delivery without an owner/name repository")
	case d.Omitted:
		return nil
	case d.Event == contracts.GithubWorkflowRun && (d.Run.ID <= 0 || d.Run.Attempt <= 0 || d.Run.Status == ""):
		return errors.New("hostedci: a workflow run without its id, attempt or status")
	case d.Event == contracts.GithubWorkflowJob && (d.Job.ID <= 0 || d.Job.RunID <= 0 || d.Job.RunAttempt <= 0 || d.Job.Status == ""):
		return errors.New("hostedci: a workflow job without its id, run, attempt or status")
	}
	return nil
}
