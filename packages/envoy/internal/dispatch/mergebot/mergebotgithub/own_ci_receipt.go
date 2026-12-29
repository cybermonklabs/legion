package mergebotgithub

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// ownCIServiceBuildStep is the step of job ci that runs the build on the build service, in place
// of Build and test on the runner. A run whose listing holds it with any conclusion but skipped took
// the service's path, and its result is the service's, which only a receipt the reader can check
// tells.
const ownCIServiceBuildStep = "Build and test on the build service"

// ownCIReceiptRun is the run whose receipt the reader asks for, as GitHub gives it: the repository,
// the run, and the attempt and job the reader reads. The job is the GitHub job id. labels is the
// prefix of the build service's annotation and label keys on a CREATE request, which the deployment
// configures (example.com/ in the tests).
type ownCIReceiptRun struct {
	repository   string
	repositoryID int64
	run          int64
	attempt      int
	job          int64
	labels       string
}

// ownCIReceiptEvidence is what a run on the build service leaves for the reader. receipt is the
// service's ci-route-receipt.json; binding the ci-route-binding.json the producer wrote when the run
// submitted its work, and observer the binding of a later attempt that collected the result, if any;
// manifest the CREATE request the run submitted, if the reader holds it. custody says the producer's
// custody of the binding and the CREATE was verified apart from that observer: a digest that matches
// a document the same untrusted party supplied proves nothing about where the work ran.
type ownCIReceiptEvidence struct {
	receipt, binding, observer, manifest []byte
	custody                              bool
}

type ownCIReceipt struct {
	V            int             `json:"v"`
	Repository   string          `json:"repository"`
	RepositoryID int64           `json:"repository_id"`
	Run          string          `json:"run"`
	Attempt      string          `json:"attempt"`
	Observer     string          `json:"observer_attempt"`
	Exit         *int            `json:"exit"`
	Execution    *ownCIExecution `json:"execution"`
}

type ownCIExecution struct {
	Manifest  string  `json:"manifest_sha256"`
	Binding   string  `json:"binding_sha256"`
	Recipe    string  `json:"recipe_sha256"`
	Mode      string  `json:"command_mode"`
	GitHubJob string  `json:"github_job"`
	JobID     int64   `json:"github_job_id"`
	StartedAt *string `json:"started_at"`
	EndedAt   *string `json:"ended_at"`
	Result    string  `json:"result"`
}

type ownCIBinding struct {
	Repository   string `json:"repository"`
	RepositoryID int64  `json:"repository_id"`
	Run          int64  `json:"run"`
	Attempt      int    `json:"attempt"`
	Job          int64  `json:"job"`
	GitHubJob    string `json:"github_job"`
	RouteJob     string `json:"route_job"`
	Mode         string `json:"mode"`
	Recipe       string `json:"recipe_sha256"`
}

type ownCICreate struct {
	Metadata struct {
		Annotations map[string]string `json:"annotations"`
		Labels      map[string]string `json:"labels"`
	} `json:"metadata"`
}

// ownCIReceiptVerdict is what a build service receipt says of the run, where the reader can check
// it: passed, not_passed with Why service_not_run (the service stopped the run before its command
// started) or service_timed_out (the command reached its limit), or unread. A native timeout never
// reads as the hosted one (mergebot.OwnCIStoppedAtLimit), whose terms stay those of Build and test.
// Every receipt the reader cannot tie to the run and to the work it submitted is unread, the code
// naming the first fault: no receipt (service_receipt); a released receipt with no execution
// record, whose null exit cannot tell a timeout from a run that never started (service_null_exit),
// or with one and no manifest digest or command mode (service_missing_<field>); a binding that is
// not the one the receipt names, or that differs from the receipt (service_binding); a binding of
// another run, attempt or job (service_run); a CREATE with another digest or that names another
// job, run or attempt (service_manifest), or another repository (service_repository); and, after all
// those checks, a receipt without the producer's custody (service_custody). A receipt can be
// internally consistent, correctly hashed, and still describe another repository's work.
func ownCIReceiptVerdict(want ownCIReceiptRun, evidence ownCIReceiptEvidence) (mergebot.OwnCIState, string) {
	unread := func(why string) (mergebot.OwnCIState, string) { return mergebot.OwnCIUnread, why }
	if len(evidence.receipt) == 0 {
		return unread("service_receipt")
	}
	var receipt ownCIReceipt
	if err := json.Unmarshal(evidence.receipt, &receipt); err != nil || receipt.V != 1 {
		return unread("service_receipt")
	}
	execution := receipt.Execution
	if execution == nil {
		if receipt.Exit == nil {
			return unread("service_null_exit")
		}
		return unread("service_missing_manifest_sha256_command_mode")
	}
	var missing []string
	if execution.Manifest == "" {
		missing = append(missing, "manifest_sha256")
	}
	if execution.Mode == "" {
		missing = append(missing, "command_mode")
	}
	if len(missing) > 0 {
		return unread("service_missing_" + strings.Join(missing, "_"))
	}
	var binding ownCIBinding
	if ownCIDigest(evidence.binding) != execution.Binding || json.Unmarshal(evidence.binding, &binding) != nil ||
		binding.Repository != receipt.Repository || binding.RepositoryID != receipt.RepositoryID ||
		strconv.FormatInt(binding.Run, 10) != receipt.Run || strconv.Itoa(binding.Attempt) != receipt.Attempt ||
		binding.Job != execution.JobID || binding.GitHubJob != execution.GitHubJob || binding.Mode != execution.Mode ||
		binding.Recipe != execution.Recipe {
		return unread("service_binding")
	}
	if binding.Repository != want.repository || binding.RepositoryID != want.repositoryID || binding.Run != want.run ||
		(binding.Attempt != want.attempt || binding.Job != want.job) && !ownCIObserves(evidence.observer, evidence.binding, binding, receipt, want) {
		return unread("service_run")
	}
	if evidence.manifest != nil {
		var create ownCICreate
		if ownCIDigest(evidence.manifest) != execution.Manifest || json.Unmarshal(evidence.manifest, &create) != nil {
			return unread("service_manifest")
		}
		annotations, labels := create.Metadata.Annotations, create.Metadata.Labels
		if annotations[want.labels+"repository"] != binding.Repository ||
			annotations[want.labels+"ci-repository-id"] != strconv.FormatInt(binding.RepositoryID, 10) {
			return unread("service_repository")
		}
		if annotations[want.labels+"ci-github-job-id"] != strconv.FormatInt(binding.Job, 10) ||
			labels[want.labels+"ci-run"] != strconv.FormatInt(binding.Run, 10) ||
			labels[want.labels+"ci-attempt"] != strconv.Itoa(binding.Attempt) || labels[want.labels+"ci-job"] != binding.RouteJob {
			return unread("service_manifest")
		}
	}
	if !evidence.custody {
		return unread("service_custody")
	}
	started, startedOK := ownCIReceiptTime(execution.StartedAt)
	ended, endedOK := ownCIReceiptTime(execution.EndedAt)
	switch {
	case execution.Result == "passed" && receipt.Exit != nil && *receipt.Exit == 0 && startedOK && endedOK && !ended.Before(started):
		return mergebot.OwnCIPassed, ""
	case execution.Result == "not_run" && receipt.Exit == nil && execution.StartedAt == nil:
		return mergebot.OwnCINotPassed, "service_not_run"
	case execution.Result == "timed_out" && receipt.Exit == nil && startedOK:
		return mergebot.OwnCINotPassed, "service_timed_out"
	}
	return unread("service_result")
}

// ownCIObserves is whether observer is the binding of the attempt and job the reader reads, which
// collected the result of the binding's attempt: the same binding, key for key, but for its later
// attempt, its job and its deadline.
func ownCIObserves(observer, original []byte, binding ownCIBinding, receipt ownCIReceipt, want ownCIReceiptRun) bool {
	var later ownCIBinding
	var fields, kept map[string]json.RawMessage
	if json.Unmarshal(observer, &later) != nil || json.Unmarshal(observer, &fields) != nil || json.Unmarshal(original, &kept) != nil ||
		later.Attempt != want.attempt || later.Job != want.job || later.Attempt <= binding.Attempt ||
		strconv.Itoa(later.Attempt) != receipt.Observer {
		return false
	}
	for _, key := range []string{"attempt", "job", "deadline_at"} {
		delete(fields, key)
		delete(kept, key)
	}
	if len(fields) != len(kept) {
		return false
	}
	for key, value := range kept {
		if !bytes.Equal(fields[key], value) {
			return false
		}
	}
	return true
}

func ownCIReceiptTime(value *string) (time.Time, bool) {
	if value == nil {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, *value)
	return at, err == nil
}

func ownCIDigest(data []byte) string {
	if data == nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
