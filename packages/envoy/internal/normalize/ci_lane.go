package normalize

import (
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
)

// GithubCIEnvelope is the CI-lane envelope of one delivery of input.Event, a CI-lane event
// (contracts.IsCILaneEvent): raw is the body as GitHub sent it, whose signature the webhook route
// checked over these bytes, and input.Body is the same body decoded. The payload is raw whole, so a
// reader of the stream reads every field GitHub sent; the summary names the action, the
// repository, the job or the run, and its status. The dedupe key is the GitHub lane's,
// github.<delivery>.
func GithubCIEnvelope(input GithubEnvelopeInput, raw []byte) contracts.Envelope {
	summary := workflowJobSummary
	if input.Event == contracts.GithubWorkflowRun {
		summary = workflowRunSummary
	}
	item := githubCIEnvelope(input, summary(input.Body))
	item.Payload = string(raw)
	return item
}

// GithubCIMarker is the payload of a marker envelope (GithubCIMarkerEnvelope): the delivery it
// stands for, named without its body. BodyOmitted says why the body is left out; a reader that
// needs a fact of the body reads the named object from GitHub once. RunAttempt is the attempt of
// the run, or of the job's run, that the delivery belongs to: GitHub's read of a run answers its
// latest attempt, so a reader that keys a run by its repository, id and attempt reads the attempt
// here.
type GithubCIMarker struct {
	BodyOmitted string `json:"body_omitted"`
	BodyBytes   int    `json:"body_bytes"`
	Event       string `json:"event"`
	Action      string `json:"action"`
	Delivery    string `json:"delivery"`
	Repository  string `json:"repository"`
	ObjectID    string `json:"object_id"`
	RunAttempt  string `json:"run_attempt"`
	HeadSHA     string `json:"head_sha"`
}

// GithubCIMarkerEnvelope is the CI-lane envelope that stands for a delivery of a CI-lane event
// whose envelope (GithubCIEnvelope) the hub cannot take whole: on the same subject and key, its
// payload is a GithubCIMarker naming the delivery, the repository, the job or the run, its run's
// attempt and its head commit, with bodyBytes, the size of the body GitHub sent, and reason, why
// the body is left out.
func GithubCIMarkerEnvelope(input GithubEnvelopeInput, bodyBytes int, reason string) contracts.Envelope {
	owner, repo := githubRepo(input.Body)
	marker := GithubCIMarker{
		BodyOmitted: reason,
		BodyBytes:   bodyBytes,
		Event:       input.Event,
		Action:      stringValue(input.Body["action"]),
		Delivery:    input.Delivery,
		Repository:  owner + "/" + repo,
		ObjectID:    nestedNumberString(input.Body, input.Event, "id"),
		RunAttempt:  nestedNumberString(input.Body, input.Event, "run_attempt"),
		HeadSHA:     nestedString(input.Body, input.Event, "head_sha"),
	}
	// A struct of strings and an int always encodes.
	payload, _ := json.Marshal(marker)
	item := githubCIEnvelope(input, fmt.Sprintf("%s %s %s/%s: body left out, %d bytes, %s", input.Event, marker.Action, owner, repo, bodyBytes, reason))
	item.Payload = string(payload)
	return item
}

func githubCIEnvelope(input GithubEnvelopeInput, summary string) contracts.Envelope {
	owner, repo := githubRepo(input.Body)
	return contracts.Envelope{
		EventID:        input.EventID,
		Source:         "github",
		SourceEventID:  input.Delivery,
		Topic:          contracts.GithubCISubject(owner, repo, input.Event),
		DedupeKey:      "github." + input.Delivery,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: OneLineSummary(summary),
		TraceID:        input.TraceID,
	}
}

func workflowJobSummary(body map[string]any) string {
	owner, repo := githubRepo(body)
	status := nestedString(body, "workflow_job", "status")
	if conclusion := nestedString(body, "workflow_job", "conclusion"); conclusion != "" {
		status += "/" + conclusion
	}
	return fmt.Sprintf("workflow_job %s %s/%s: %s run %s %s",
		stringValue(body["action"]), owner, repo,
		first(nestedString(body, "workflow_job", "name"), 90),
		nestedNumberString(body, "workflow_job", "run_id"), status)
}

func workflowRunSummary(body map[string]any) string {
	owner, repo := githubRepo(body)
	status := nestedString(body, "workflow_run", "status")
	if conclusion := nestedString(body, "workflow_run", "conclusion"); conclusion != "" {
		status += "/" + conclusion
	}
	return fmt.Sprintf("workflow_run %s %s/%s: %s run %s attempt %s %s %s",
		stringValue(body["action"]), owner, repo,
		first(nestedString(body, "workflow_run", "name"), 90),
		nestedNumberString(body, "workflow_run", "id"),
		nestedNumberString(body, "workflow_run", "run_attempt"),
		nestedString(body, "workflow_run", "event"), status)
}
