package hostedci

import (
	"testing"
	"time"
)

func TestDecodeReadsAWorkflowRunDelivery(t *testing.T) {
	t.Parallel()
	got, err := Decode(runMessage(t, "delivery-run", "Example-Org/Example-Repo", exampleRun(30000001, 2, "completed", "failure")))
	if err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	updated := time.Date(2026, 12, 30, 10, 5, 0, 0, time.UTC)
	if got.Event != "workflow_run" || got.DeliveryID != "delivery-run" || got.Repository != "Example-Org/Example-Repo" || got.Omitted {
		t.Fatalf("Decode = %+v, want the run's delivery of Example-Org/Example-Repo, named as GitHub names it", got)
	}
	run := got.Run
	if run.ID != 30000001 || run.Attempt != 2 || run.WorkflowPath != ".github/workflows/envoy.yaml" || run.HeadBranch != "main" ||
		run.HeadSHA != exampleSHA || run.Event != "push" || run.Status != "completed" || run.Conclusion != "failure" ||
		run.StartedAt == nil || !run.StartedAt.Equal(started) || run.UpdatedAt == nil || !run.UpdatedAt.Equal(updated) {
		t.Errorf("Decode's run = %+v", run)
	}
}

func TestDecodeReadsAWorkflowJobDelivery(t *testing.T) {
	t.Parallel()
	got, err := Decode(jobMessage(t, "delivery-job", "example-org/example-repo", exampleJob(40000001, 30000001, 1, "in_progress", "")))
	if err != nil {
		t.Fatal(err)
	}
	job := got.Job
	if got.Event != "workflow_job" || got.DeliveryID != "delivery-job" || got.Repository != "example-org/example-repo" ||
		job.ID != 40000001 || job.RunID != 30000001 || job.RunAttempt != 1 || job.Name != "build" || job.HeadSHA != exampleSHA ||
		job.Status != "in_progress" || job.Conclusion != "" || job.StartedAt == nil || job.CompletedAt != nil {
		t.Errorf("Decode = %+v", got)
	}
}

func TestDecodeReadsABodyOmittedMarker(t *testing.T) {
	t.Parallel()
	got, err := Decode(omittedMessage(t, "workflow_job", "delivery-omitted", "Example-Org/example-repo", exampleJob(40000002, 30000001, 1, "completed", "success")))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Omitted || got.Event != "workflow_job" || got.DeliveryID != "delivery-omitted" || got.Repository != "Example-Org/example-repo" {
		t.Errorf("Decode = %+v, want an omitted body of Example-Org/example-repo's job, named as GitHub names it", got)
	}
}

func TestDecodeRefusesWhatIsNoRunOrJobDelivery(t *testing.T) {
	t.Parallel()
	noRun, _ := ciCopy(t, "workflow_run", "delivery-empty", "example-org/example-repo", exampleRun(30000001, 1, "completed", "success"))
	noRun.Payload = `{"action":"completed","repository":{"full_name":"example-org/example-repo"}}`
	onTopic := func(topic string) []byte {
		copied, _ := ciCopy(t, "workflow_run", "delivery-topic", "example-org/example-repo", exampleRun(30000001, 1, "completed", "success"))
		copied.Topic = topic
		return encoded(t, copied)
	}
	for name, data := range map[string][]byte{
		"not JSON":                          []byte("not json"),
		"another event":                     ciMessage(t, "check_run", "delivery-check", "example-org/example-repo", map[string]any{"id": 1, "status": "completed"}),
		"no run object":                     encoded(t, noRun),
		"a run with no id":                  runMessage(t, "delivery-noid", "example-org/example-repo", exampleRun(0, 1, "completed", "success")),
		"a job with no attempt":             jobMessage(t, "delivery-noattempt", "example-org/example-repo", exampleJob(40000003, 30000001, 0, "queued", "")),
		"no delivery id":                    runMessage(t, "", "example-org/example-repo", exampleRun(30000001, 1, "completed", "success")),
		"the CI lane's topic":               onTopic("notifications.ci.example-org.example-repo.workflow_run"),
		"GitHub's lane's topic of the copy": onTopic("notifications.github.example-org.example-repo.ci.workflow_run.completed"),
		"a copy topic without the action":   onTopic("envoy.ci.copies.example-org.example-repo.workflow_run"),
		"a copy topic with a token more":    onTopic("envoy.ci.copies.example-org.example-repo.workflow_run.completed.extra"),
		"a copy topic with an empty owner":  onTopic("envoy.ci.copies..example-repo.workflow_run.completed"),
	} {
		if got, err := Decode(data); err == nil {
			t.Errorf("%s: Decode = %+v, want a refusal", name, got)
		}
	}
	if _, err := Decode(onTopic("envoy.ci.copies.example-org.example-repo.workflow_run.completed")); err != nil {
		t.Fatalf("the control: Decode of the copy on its own topic = %v, want the run", err)
	}
}
