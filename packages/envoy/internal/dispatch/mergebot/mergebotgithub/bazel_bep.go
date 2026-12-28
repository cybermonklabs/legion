package mergebotgithub

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

const bepZipLimit = 128 << 20

// The recorder can move a build to bep.json and write the test summary
// before it writes the build summary. Only a record for this job and attempt
// can establish that a different command ran. Never take labels from it.
func recordedBazelPeer(archive *zip.Reader, runID, head, command string) bool {
	var summary struct {
		Version     int
		Producer    string
		RunID       string `json:"run_id"`
		HeadSHA     string `json:"head_sha"`
		Command     string
		Termination string
	}
	err := delivery.VisitArtifactEntry(archive, "ci-failed-targets.json", FailedTargetsLimit, func(input io.Reader) error {
		data, err := io.ReadAll(input)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, &summary)
	})
	if err != nil || summary.Version != 1 || summary.Producer != "github-actions" ||
		summary.RunID != runID || head == "" || summary.HeadSHA != head {
		return false
	}
	switch summary.Termination {
	case "exited", "interrupted", "timed_out":
		return command == "build" && summary.Command == "test" || command == "test" && summary.Command == "build"
	}
	return false
}

// FailedTargetsFromArchive keeps each complete invocation's diagnostics.
// Neither stream supplies the input graph needed to name or clear a member.
func FailedTargetsFromArchive(archive *zip.Reader, runID, head string) (*mergebot.FailedTargetsFile, error) {
	has := func(name string) bool {
		return slices.ContainsFunc(archive.File, func(f *zip.File) bool { return f.Name == name })
	}
	read := func(name, command string) (mergebot.BazelFailureStream, error) {
		var stream mergebot.BazelFailureStream
		err := delivery.VisitArtifactEntry(archive, name, runner.BazelBEPMaxBytes, func(input io.Reader) error {
			var err error
			stream, err = mergebot.ReadBazelFailureStream(input)
			return err
		})
		if err != nil {
			return mergebot.BazelFailureStream{}, fmt.Errorf("%s: %w", name, err)
		}
		if command != "" && stream.Command != command {
			return mergebot.BazelFailureStream{}, fmt.Errorf("%s: %w", name, runner.ErrIncompleteBazelBEP)
		}
		return stream, nil
	}
	if !has(ownCIBuildFile) {
		// A lone bep.json can hold either command. The recorder can move a
		// build here when a test ran without writing its event stream.
		stream, err := read(runner.BazelBEPFile, "")
		if err != nil || stream.File == nil {
			return nil, err
		}
		// On a pull request the recorder and Bazel name the tested merge
		// commit, while the Actions job can name the pull request head.
		if stream.HeadSHA != "" {
			head = stream.HeadSHA
		}
		// Without any trace of a peer the archive is indistinguishable
		// from a historical single invocation.
		if has("ci-failed-targets-build.json") || has("ci-failed-targets-build.part") ||
			stream.Command == "test" && has("build-exec.binpb.zst") ||
			stream.Command == "build" && has("test-exec.binpb.zst") ||
			recordedBazelPeer(archive, runID, head, stream.Command) {
			stream.File.Infrastructure = "the other Bazel event stream is missing"
		}
		return stream.File, nil
	}
	build, buildErr := read(ownCIBuildFile, "build")
	tests, testErr := read(runner.BazelBEPFile, "test")
	if build.File == nil && tests.File == nil {
		return nil, errors.Join(buildErr, testErr)
	}
	// A finished event and lastMessage close the file even on exit 8
	// (interrupted). Only a successful peer or a test with no eligible
	// targets (exit 4) can safely have no failure diagnostic.
	if build.File == nil {
		if buildErr != nil || build.ExitCode != 0 {
			tests.File.Infrastructure = "the build has no usable result"
		}
		return tests.File, nil
	}
	if tests.File == nil {
		if testErr != nil || (tests.ExitCode != 0 && tests.ExitCode != 4) {
			build.File.Infrastructure = "the test command has no usable result"
		}
		return build.File, nil
	}
	// The recorder writes a separate build summary in either order.
	// Tied or missing timestamps retain the historical build-first order.
	first, second := build.File, tests.File
	if !tests.Started.IsZero() && !build.Started.IsZero() && tests.Started.Before(build.Started) {
		first, second = tests.File, build.File
	}
	// Both commands can report the same failed dependency. Preserve distinct
	// failures for that label, including a test failure or a later signal.
	seen := make(map[string]int, len(first.Targets))
	for i, target := range first.Targets {
		if target.Status == "FAILED_TO_BUILD" {
			seen[target.Label] = i
		}
	}
	for _, target := range second.Targets {
		if i, found := seen[target.Label]; !found || !reflect.DeepEqual(first.Targets[i], target) {
			first.Targets = append(first.Targets, target)
		}
	}
	return first, nil
}

func (r Reads) readBEPFailure(ctx context.Context, owner, repo string, run int64, attempt int, head string, a delivery.FetchedArtifact) (*mergebot.FailedTargetsFile, error) {
	if a.ID <= 0 || a.RunID != 0 && a.RunID != run {
		return nil, fmt.Errorf("%w: no unique %s belonging to run %d", delivery.ErrArtifactNotFound, runner.BazelBEPArtifact, run)
	}
	var file *mergebot.FailedTargetsFile
	if err := delivery.VisitArtifactArchive(ctx, r.clock, r.client, owner, repo, a, bepZipLimit, func(archive *zip.Reader) error {
		var err error
		runID := fmt.Sprintf("%s/%s/%d/%d/%s", owner, repo, run, attempt, mergebot.CICheck)
		file, err = FailedTargetsFromArchive(archive, runID, head)
		if err != nil || file == nil {
			return err
		}
		var counts mergebot.OOMReading
		err = delivery.VisitArtifactEntry(archive, runner.BazelOOMFile, 4<<10, func(input io.Reader) error {
			data, err := io.ReadAll(input)
			if err != nil {
				return err
			}
			return json.Unmarshal(data, &counts)
		})
		// Missing or unusable counts deny a known cause, but do not erase the target labels.
		if err == nil {
			file.OOMKills = counts.Kills()
			file.OOMControl = counts.Control
		}
		return nil
	}); err != nil {
		return nil, err
	}
	// GitHub's artifact list is run-scoped, not attempt-scoped. Check after the download so
	// a rerun's replacement ZIP cannot explain the earlier attempt's jobs.
	latest, err := delivery.FetchWorkflowRun(ctx, r.clock, r.client, owner, repo, run)
	if err != nil {
		return nil, err
	}
	if latest.RunID != run || latest.RunAttempt == nil || *latest.RunAttempt != attempt {
		return nil, fmt.Errorf("%w: no %s bound to run %d attempt %d", delivery.ErrArtifactNotFound, runner.BazelBEPArtifact, run, attempt)
	}
	return file, nil
}

func unusableArtifact(err error) bool {
	return errors.Is(err, runner.ErrIncompleteBazelBEP) || errors.Is(err, delivery.ErrArtifactNotFound) || errors.Is(err, delivery.ErrArtifactTooLarge) ||
		errors.Is(err, delivery.ErrArtifactDigestMismatch) || errors.Is(err, delivery.ErrArtifactShape) || errors.Is(err, delivery.ErrRunRefused)
}
