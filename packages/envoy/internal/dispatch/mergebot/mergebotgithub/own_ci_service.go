package mergebotgithub

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

const serviceCIVerdictStep = "Await the build service verdict"

// ServiceCIEvidenceLimit preserves the merge bot's size bound on a CI evidence archive.
const ServiceCIEvidenceLimit = bepZipLimit

var serviceCIProofDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

type serviceCIResultBinding struct {
	RepositoryID int64  `json:"repository_id"`
	RunID        int64  `json:"run_id"`
	RunAttempt   int    `json:"run_attempt"`
	JobID        int64  `json:"job_id"`
	PullRequest  int    `json:"pull_request"`
	BaseRef      string `json:"base_ref"`
	SourceSHA    string `json:"source_sha"`
	TestedSHA    string `json:"tested_sha"`
	BaseSHA      string `json:"base_sha"`
	Mode         string `json:"mode"`
	Ref          string `json:"ref"`
}

type serviceCITimeoutProof struct {
	serviceCIResultBinding
	ManagerJobUID    string   `json:"manager_job_uid"`
	WorkerJobUID     string   `json:"worker_job_uid"`
	PodUID           string   `json:"pod_uid"`
	TimeoutSeconds   int      `json:"timeout_seconds"`
	StopReason       string   `json:"stop_reason"`
	InventoryPassed  bool     `json:"inventory"`
	SlowCasesPassed  bool     `json:"slow_cases"`
	SmallTests       *int     `json:"small_tests"`
	SelectionSHA256  string   `json:"selection_sha256"`
	SelectionFile    string   `json:"selection_file"`
	Phases           []string `json:"phases"`
	FirstFailedPhase string   `json:"first_failed_phase"`
	ObservedExitCode *int     `json:"observed_exit_code"`
}

type serviceCIReceipt struct {
	serviceCIResultBinding
	EvidenceSHA256     string `json:"evidence_sha256"`
	WorkerRecordSHA256 string `json:"worker_record_sha256"`
	TimeoutSeconds     int    `json:"timeout_seconds,omitempty"`
	Selection          struct {
		SHA256 string `json:"sha256"`
	} `json:"selection"`
	Conclusion string `json:"-"`
}

// WithServiceCIEvidence installs the private store used by the service-backed CI controller.
func (r Reads) WithServiceCIEvidence(read func(context.Context, string) ([]byte, error)) Reads {
	r.serviceCIEvidence = read
	return r
}

func (r Reads) ownCIService(ctx context.Context, owner, name string, run delivery.FetchedRun, job delivery.FetchedJob, number int, head, baseRef string) (mergebot.OwnCI, error) {
	fact := func(state mergebot.OwnCIState, why string) mergebot.OwnCI { return ownCIFact(state, run.RunID, why) }
	if *run.RunAttempt != 1 || r.serviceCIEvidence == nil {
		return fact(mergebot.OwnCIUnread, "service_evidence"), nil
	}
	receipt, err := r.authenticatedServiceCIReceipt(ctx, owner, name, "pr", head, run.RunID, job)
	if err != nil {
		return fact(mergebot.OwnCIUnread, "service_check"), err
	}
	if receipt.PullRequest != number || receipt.BaseRef != baseRef || receipt.Ref != fmt.Sprintf("refs/pull/%d/merge", number) ||
		receipt.TestedSHA == head {
		return fact(mergebot.OwnCIUnread, "service_identity"), nil
	}
	if receipt.Conclusion == "failure" || receipt.Conclusion == "cancelled" {
		return fact(mergebot.OwnCINotPassed, "service_"+receipt.Conclusion), nil
	}
	if receipt.Conclusion != "timed_out" {
		return fact(mergebot.OwnCIUnread, "service_conclusion"), nil
	}
	if receipt.TimeoutSeconds != 20*60 {
		return fact(mergebot.OwnCINotPassed, "service_timed_out"), nil
	}
	data, err := r.verifiedServiceCIArchive(ctx, receipt)
	if err != nil {
		return fact(mergebot.OwnCIUnread, "service_evidence"), err
	}
	state, why, err := readServiceCITimeout(data, receipt.serviceCIResultBinding)
	if err != nil || state != mergebot.OwnCIStoppedAtLimit {
		return fact(state, why), err
	}
	latest, err := delivery.FetchWorkflowRun(ctx, r.clock, r.client, owner, name, run.RunID)
	if err != nil || latest.RunID != run.RunID || latest.RunAttempt == nil || *latest.RunAttempt != *run.RunAttempt ||
		latest.HeadSHA != head || latest.Status != "completed" || !failedExactly(latest.Conclusion) {
		return fact(mergebot.OwnCIUnread, "service_attempt"), err
	}
	return fact(state, ""), nil
}

func (r Reads) authenticatedServiceCIReceipt(ctx context.Context, owner, name, mode, head string, runID int64, job delivery.FetchedJob) (serviceCIReceipt, error) {
	if owner != "cybermonklabs" || name != "legion" || runID <= 0 || job.ID <= 0 ||
		job.RunAttempt <= 0 || job.StartedAt == nil || job.CompletedAt == nil || job.StartedAt.IsZero() {
		return serviceCIReceipt{}, errors.New("incomplete GitHub CI attempt identity")
	}
	app, _, err := r.client.AppIdentity(ctx)
	if err != nil {
		return serviceCIReceipt{}, err
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return serviceCIReceipt{}, err
	}
	const checkName = "legion-build-service"
	external := fmt.Sprintf("legion-ci:%d:%d:%s", runID, job.RunAttempt, mode)
	checks, err := r.client.CheckRunsAt(ctx, token, owner, name, head, checkName)
	if err != nil {
		return serviceCIReceipt{}, err
	}
	checks = slices.DeleteFunc(checks, func(c githubapp.CheckRun) bool {
		return c.AppID != app || c.ExternalID != external || c.HeadSHA != head || c.Name != checkName
	})
	if len(checks) != 1 || checks[0].ID <= 0 || checks[0].Status != "completed" {
		return serviceCIReceipt{}, errors.New("the GitHub App did not publish exactly one completed receipt for the CI attempt")
	}
	check := checks[0]
	body, status, err := r.client.CheckRunJSON(ctx, token, owner, name, check.ID)
	if err != nil {
		return serviceCIReceipt{}, err
	}
	if status != http.StatusOK {
		return serviceCIReceipt{}, fmt.Errorf("GitHub answered HTTP %d reading the service receipt", status)
	}
	var details struct {
		ID          int64     `json:"id"`
		Name        string    `json:"name"`
		ExternalID  string    `json:"external_id"`
		HeadSHA     string    `json:"head_sha"`
		Status      string    `json:"status"`
		Conclusion  string    `json:"conclusion"`
		CompletedAt time.Time `json:"completed_at"`
		App         struct{ ID int64 }
		Output      struct{ Text string }
	}
	if err := json.Unmarshal(body, &details); err != nil {
		return serviceCIReceipt{}, errors.New("GitHub returned an unreadable service check")
	}
	if details.ID != check.ID || details.App.ID != app || details.Name != checkName ||
		details.ExternalID != external || details.HeadSHA != head || details.Status != "completed" ||
		details.Conclusion != check.Conclusion || details.CompletedAt.Before(*job.StartedAt) || details.CompletedAt.After(*job.CompletedAt) {
		return serviceCIReceipt{}, errors.New("the GitHub App's service check does not belong to the CI job's lifetime")
	}
	var receipt serviceCIReceipt
	if err := json.Unmarshal([]byte(details.Output.Text), &receipt); err != nil {
		return serviceCIReceipt{}, errors.New("the GitHub App's service check has unreadable result data")
	}
	if receipt.RepositoryID != 1146927990 || receipt.Mode != mode || receipt.RunID != runID || receipt.RunAttempt != job.RunAttempt ||
		receipt.JobID != job.ID || receipt.SourceSHA != head || !commitid.Valid(receipt.TestedSHA) || !commitid.Valid(receipt.BaseSHA) {
		return serviceCIReceipt{}, errors.New("the GitHub App's service result does not bind the exact CI attempt")
	}
	receipt.Conclusion = details.Conclusion
	return receipt, nil
}

func (r Reads) verifiedServiceCIArchive(ctx context.Context, receipt serviceCIReceipt) ([]byte, error) {
	if r.serviceCIEvidence == nil || !serviceCIProofDigest.MatchString(receipt.EvidenceSHA256) ||
		!serviceCIProofDigest.MatchString(receipt.WorkerRecordSHA256) {
		return nil, errors.New("the service did not name verified private CI evidence")
	}
	data, err := r.serviceCIEvidence(ctx, receipt.EvidenceSHA256)
	if err != nil {
		return nil, err
	}
	if len(data) > ServiceCIEvidenceLimit || files.SHA256(data) != receipt.EvidenceSHA256 {
		return nil, errors.New("private evidence archive size or digest did not match the service receipt")
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("open private CI evidence: %w", err)
	}
	if err := delivery.VisitArtifactEntry(archive, "worker-record.json", ownCIEventLimit, func(input io.Reader) error {
		record, err := io.ReadAll(input)
		if err != nil {
			return err
		}
		if files.SHA256(record) != receipt.WorkerRecordSHA256 {
			return errors.New("the archived run record differs from the supervisor's receipt")
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return data, nil
}

func readServiceCITimeout(data []byte, binding serviceCIResultBinding) (mergebot.OwnCIState, string, error) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return mergebot.OwnCIUnread, "service_evidence", err
	}
	var proof serviceCITimeoutProof
	if err := delivery.VisitArtifactEntry(archive, "run-record.json", ownCIEventLimit, func(input io.Reader) error {
		body, err := io.ReadAll(input)
		if err != nil {
			return err
		}
		return json.Unmarshal(body, &proof)
	}); err != nil {
		return mergebot.OwnCIUnread, "service_evidence", err
	}
	if proof.serviceCIResultBinding != binding || proof.ManagerJobUID == "" || proof.WorkerJobUID == "" ||
		proof.ManagerJobUID == proof.WorkerJobUID || proof.PodUID == "" || proof.TimeoutSeconds != 20*60 || proof.StopReason != "build-test-deadline" ||
		proof.SmallTests == nil || *proof.SmallTests < 0 || !serviceCIProofDigest.MatchString(proof.SelectionSHA256) {
		return mergebot.OwnCIUnread, "service_identity", nil
	}
	if !proof.InventoryPassed || !proof.SlowCasesPassed {
		return mergebot.OwnCINotPassed, "service_checks", nil
	}
	var workspaceGuard bool
	if err := delivery.VisitArtifactEntry(archive, "affected-targets.txt", FailedTargetsLimit, func(input io.Reader) error {
		body, err := io.ReadAll(input)
		if err != nil {
			return err
		}
		if files.SHA256(body) != proof.SelectionSHA256 {
			return errors.New("the private selected patterns do not match their digest")
		}
		for _, line := range bytes.Split(body, []byte{'\n'}) {
			label := strings.TrimPrefix(strings.TrimPrefix(string(line), "@"), "@")
			workspaceGuard = workspaceGuard || string(line) == "//..." || label == "//bazel/go:check_go_work_sum"
		}
		return nil
	}); err != nil {
		return mergebot.OwnCIUnread, "service_selection", err
	}
	phases := []string{"test-build.json", "bep.json", "go-work-sum-bep.json", "build.json"}
	if !workspaceGuard {
		phases = slices.Delete(phases, 2, 3)
	}
	if len(proof.Phases) == 0 || len(proof.Phases) > len(phases) || !slices.Equal(proof.Phases, phases[:len(proof.Phases)]) {
		return mergebot.OwnCIUnread, "service_phases", nil
	}
	for _, entry := range archive.File {
		switch entry.Name {
		case "test-build.json", "bep.json", "go-work-sum-bep.json", "build.json":
			if !slices.Contains(proof.Phases, entry.Name) {
				return mergebot.OwnCIUnread, "service_phases", nil
			}
		}
	}
	for i, name := range proof.Phases {
		var stream ownCIStream
		if err := delivery.VisitArtifactEntry(archive, name, runner.BazelBEPMaxBytes, func(input io.Reader) error {
			var err error
			stream, err = readOwnCIStream(input)
			if err != nil {
				return err
			}
			_, err = io.Copy(io.Discard, input)
			return err
		}); err != nil {
			return mergebot.OwnCIUnread, "service_streams", err
		}
		if stream.failure || stream.finished && !stream.success && !(name == "bep.json" && stream.noTests && *proof.SmallTests == 0) {
			return mergebot.OwnCINotPassed, "bazel_failure", nil
		}
		if !matchesServiceCIPhase(name, proof.SelectionFile, stream) ||
			stream.base != binding.BaseSHA || stream.kind != ownCIBaseKind || stream.tested != binding.TestedSHA ||
			stream.finished != (i < len(proof.Phases)-1) {
			return mergebot.OwnCIUnread, "service_streams", nil
		}
	}
	return mergebot.OwnCIStoppedAtLimit, "", nil
}

func matchesServiceCIPhase(name, selectionFile string, stream ownCIStream) bool {
	command := "test"
	if name == "test-build.json" || name == "build.json" {
		command = "build"
	}
	if stream.command != command {
		return false
	}
	switch name {
	case "go-work-sum-bep.json":
		return stream.patterns == "" && slices.Equal(stream.requestedPatterns, []string{"//bazel/go:check_go_work_sum"})
	case "test-build.json", "bep.json":
		return selectionFile != "" && stream.patterns == selectionFile && slices.Contains(stream.commandOptions, "--test_size_filters=small")
	case "build.json":
		return selectionFile != "" && stream.patterns == selectionFile && slices.Contains(stream.commandOptions, "--build_tag_filters=-manual")
	}
	return false
}
