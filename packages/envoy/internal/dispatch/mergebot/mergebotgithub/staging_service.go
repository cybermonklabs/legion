package mergebotgithub

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

func failedOnlyAtServiceVerdict(job delivery.FetchedJob) bool {
	if job.Status != "completed" || !failedExactly(job.Conclusion) {
		return false
	}
	found := false
	for _, step := range job.Steps {
		if step.Status != "completed" || step.Conclusion == nil {
			return false
		}
		switch *step.Conclusion {
		case "success", "skipped":
		case "failure":
			if step.Name != serviceCIVerdictStep || found {
				return false
			}
			found = true
		default:
			return false
		}
	}
	return found
}

func (r Reads) stagingServiceFailures(ctx context.Context, owner, repo string, run mergebot.GroupRun, job delivery.FetchedJob) (mergebot.RunFailures, error) {
	results := mergebot.RunFailures{Jobs: []mergebot.FailedJob{{Name: job.Name, CheckRunID: job.CheckRunID}}}
	receipt, err := r.authenticatedServiceCIReceipt(ctx, owner, repo, "staging", job.HeadSHA, run.ID, job)
	if err != nil {
		return results, err
	}
	if receipt.PullRequest != 0 || receipt.TestedSHA != job.HeadSHA || receipt.BaseSHA == job.HeadSHA || receipt.BaseRef != "main" {
		return results, errors.New("service result does not identify the staged CI run")
	}
	var file *mergebot.FailedTargetsFile
	switch receipt.Conclusion {
	case "cancelled":
	case "failure":
		data, err := r.verifiedServiceCIArchive(ctx, receipt)
		if err != nil {
			return results, err
		}
		file, err = readStagingServiceFailure(data, receipt)
		if err != nil {
			return results, err
		}
	default:
		return results, nil
	}
	latest, err := delivery.FetchWorkflowRun(ctx, r.clock, r.client, owner, repo, run.ID)
	if err != nil {
		return results, err
	}
	writer, err := r.writerSlug(ctx)
	if err != nil {
		return results, err
	}
	if !sameStagingServiceAttempt(latest, writer, run, job, receipt) {
		return results, errors.New("the staged CI run no longer identifies the failed service attempt")
	}
	results.Cancelled = receipt.Conclusion == "cancelled"
	results.Jobs[0].Evidence = mergebot.FailedTargetEvidence{File: file}
	return results, nil
}

func sameStagingServiceAttempt(run delivery.FetchedRun, writer string, staged mergebot.GroupRun, job delivery.FetchedJob, receipt serviceCIReceipt) bool {
	return writer != "" && run.Actor == writer+"[bot]" && run.Path == ".github/workflows/ci.yaml" &&
		run.Event != nil && *run.Event == "push" && run.HeadBranch != nil && strings.HasPrefix(*run.HeadBranch, "automation/merge-bot/") &&
		receipt.Ref == "refs/heads/"+*run.HeadBranch && run.RunID == staged.ID && run.RunAttempt != nil &&
		*run.RunAttempt == staged.Attempt && staged.Attempt == job.RunAttempt && run.HeadSHA == job.HeadSHA &&
		run.Status == "completed" && failedExactly(run.Conclusion)
}

func readStagingServiceFailure(data []byte, receipt serviceCIReceipt) (*mergebot.FailedTargetsFile, error) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	var proof serviceCITimeoutProof
	if err := delivery.VisitArtifactEntry(archive, "run-record.json", ownCIEventLimit, func(input io.Reader) error {
		data, err := io.ReadAll(input)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, &proof)
	}); err != nil {
		return nil, err
	}
	if proof.serviceCIResultBinding != receipt.serviceCIResultBinding || proof.ManagerJobUID == "" || proof.WorkerJobUID == "" ||
		proof.ManagerJobUID == proof.WorkerJobUID || proof.PodUID == "" || proof.ObservedExitCode == nil ||
		!serviceCIProofDigest.MatchString(receipt.Selection.SHA256) || proof.SelectionSHA256 != receipt.Selection.SHA256 || !proof.InventoryPassed {
		return nil, errors.New("the staged service record does not bind the worker, attempt and selected targets")
	}
	var failedEntry string
	switch proof.FirstFailedPhase {
	case "build":
		if slices.Equal(proof.Phases, []string{"build.json"}) {
			failedEntry = "build.json"
		}
	case "test":
		if slices.Equal(proof.Phases, []string{"build.json", runner.BazelBEPFile}) {
			failedEntry = runner.BazelBEPFile
		}
	}
	if failedEntry == "" {
		return nil, errors.New("the staged service record does not identify its first failed Bazel phase")
	}
	for _, item := range archive.File {
		switch item.Name {
		case "build.json", runner.BazelBEPFile, "test-build.json", "go-work-sum-bep.json":
			if !slices.Contains(proof.Phases, item.Name) {
				return nil, errors.New("a staged Bazel stream was not present in the phase journal")
			}
		}
	}
	if err := delivery.VisitArtifactEntry(archive, "affected-targets.txt", FailedTargetsLimit, func(input io.Reader) error {
		data, err := io.ReadAll(input)
		if err != nil {
			return err
		}
		if files.SHA256(data) != receipt.Selection.SHA256 {
			return errors.New("the staged service selected another set of targets")
		}
		return nil
	}); err != nil {
		return nil, err
	}
	for _, entry := range proof.Phases {
		want := 0
		if entry == failedEntry {
			want = *proof.ObservedExitCode
			if want != 1 && want != 3 {
				return nil, nil
			}
		}
		if err := readStagingServicePhase(archive, entry, proof, want); err != nil {
			return nil, err
		}
	}
	return readBEPFailureEntry(archive, failedEntry)
}

func readStagingServicePhase(archive *zip.Reader, entry string, proof serviceCITimeoutProof, want int) error {
	return delivery.VisitArtifactEntry(archive, entry, runner.BazelBEPMaxBytes, func(input io.Reader) error {
		stream, err := readOwnCIStream(input)
		if err != nil {
			return err
		}
		if stream.invalidBounds || !stream.finished || !stream.lastMessage || stream.exitCode == nil || *stream.exitCode != want ||
			(want == 0 && (!stream.success || stream.failure)) || stream.base != proof.BaseSHA || stream.tested != proof.TestedSHA ||
			stream.kind != "merged-range" || !matchesServiceCIPhase(entry, proof.SelectionFile, stream) {
			return fmt.Errorf("private %s did not record the expected staged Bazel phase", entry)
		}
		return nil
	})
}
