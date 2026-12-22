// ci-test-results runs fixed proof readers on explicitly bound Actions artifacts.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type invocation struct {
	Schema                 int                  `json:"schema"`
	Mode                   string               `json:"mode"`
	State                  string               `json:"state"`
	Incomplete             bool                 `json:"incomplete"`
	StartedAt              string               `json:"started_at"`
	FinishedAt             string               `json:"finished_at,omitempty"`
	Profile                string               `json:"profile,omitempty"`
	ExpectedManifestSHA256 string               `json:"expected_manifest_sha256,omitempty"`
	ManifestSHA256         string               `json:"manifest_sha256,omitempty"`
	ProviderSHA            string               `json:"provider_sha,omitempty"`
	SourceCommit           string               `json:"source_commit,omitempty"`
	SourcePath             string               `json:"source_path,omitempty"`
	RunID                  string               `json:"run_id,omitempty"`
	Attempt                string               `json:"attempt,omitempty"`
	WorkflowRef            string               `json:"workflow_ref,omitempty"`
	IndependentOfRun       string               `json:"independent_of_run,omitempty"`
	Readers                []readerPin          `json:"readers,omitempty"`
	Arguments              []string             `json:"arguments,omitempty"`
	SideArguments          map[string][]string  `json:"side_arguments,omitempty"`
	Sources                []sourceObservation  `json:"sources,omitempty"`
	Files                  []fileIdentity       `json:"files,omitempty"`
	Reports                []reportObservation  `json:"reports,omitempty"`
	AbsentBase             []absenceObservation `json:"absent_base,omitempty"`
	ExitCode               *int                 `json:"reader_exit_code,omitempty"`
	Error                  string               `json:"error,omitempty"`
	output                 string
}

func (r *invocation) save() error {
	content, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	name := filepath.Join(r.output, "invocation.json")
	if err := writePrivate(name+".tmp", append(content, '\n')); err != nil {
		return err
	}
	return os.Rename(name+".tmp", name)
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	status, err := command(ctx, os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "ci-test-results:", err)
	}
	if err != nil && status == 0 {
		status = 1
	}
	if status < 0 {
		status = 1
	}
	os.Exit(status)
}

func command(ctx context.Context, args []string) (int, error) {
	if len(args) == 0 {
		return 2, fmt.Errorf("use proof, diagnose, record, profiles, train-lines, reading-report, report, rows, keys, collect, assemble or analyze")
	}
	switch args[0] {
	case "report":
		return reportCommand(ctx, args[1:])
	case "rows", "keys":
		return rowsCommand(args[0], args[1:])
	case "collect":
		return collectCommand(ctx, args[1:])
	case "assemble":
		return assembleCommand(args[1:])
	case "analyze":
		return analyzeCommand(args[1:])
	case "profiles":
		if len(args) != 1 {
			return 2, fmt.Errorf("profiles takes no arguments")
		}
		return 0, json.NewEncoder(os.Stdout).Encode(struct {
			Supported []string             `json:"supported"`
			Pins      map[string]readerPin `json:"pins"`
			Race      []readerPin          `json:"race_pins"`
			Readings  map[string]readerPin `json:"reading_pins"`
			Bun       []readerPin          `json:"bun_pins"`
		}{supportedProfiles, readerPins, racePins, readingPins, bunPins})
	case "replay-call", "record-call":
		// A reading's gh or dispatch shim runs these; nobody runs them by hand.
		if len(args) < 2 {
			return 2, fmt.Errorf("%s needs a tool", args[0])
		}
		if args[0] == "replay-call" {
			return replay(args[1], args[2:]), nil
		}
		return record(ctx, args[1], args[2:]), nil
	case "train-lines":
		return trainLinesCommand(ctx, args[1:])
	case "reading-report":
		return readingReportCommand(ctx, args[1:])
	case "proof", "diagnose", "record":
	default:
		return 2, fmt.Errorf("unknown command %q", args[0])
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	manifest := flags.String("manifest", "", "local submitted manifest (diagnose only)")
	capturesPath := flags.String("captures", "", "JSON map of source key to captured archive/log path (diagnose and record only)")
	session := flags.String("session", "", "the recorded gh session of a reading, appended to when it exists (record only)")
	cacheDir := flags.String("cache-dir", "", "a reading's persistent cache directory, from which a stopped recording resumes (record only)")
	limit := flags.Duration("reading-limit", 0, "how long a window reading may run before it stops and fails (a window reading in proof needs it; no other profile takes it)")
	digest := flags.String("manifest-sha256", "", "exact submitted manifest SHA256")
	output := flags.String("output", "", "retained report directory, separate from input captures")
	commit := flags.String("source-commit", "", "exact same-repository manifest commit (proof only)")
	path := flags.String("source-path", "", "manifest blob path at source-commit (proof only)")
	independent := flags.String("independent-of-run", "", "earlier invocation run id, never this run")
	sourceRepository := flags.String("source-repository", "", "local Git directory holding the bound commits (diagnose only)")
	if err := flags.Parse(args[1:]); err != nil {
		return 2, err
	}
	if flags.NArg() != 0 || *output == "" {
		return 2, fmt.Errorf("output is required; no positional arguments are accepted")
	}
	absolute, err := filepath.Abs(*output)
	if err != nil {
		return 2, err
	}
	if *session != "" {
		// The reading's shims run in its own directory, so they need the session's whole path.
		if *session, err = filepath.Abs(*session); err != nil {
			return 2, err
		}
	}
	if args[0] != "proof" {
		if _, err := os.Stat(absolute); !errors.Is(err, os.ErrNotExist) {
			return 2, fmt.Errorf("%s requires a new output directory, separate from all captures", args[0])
		}
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return 1, err
	}
	r := &invocation{Schema: 1, Mode: "diagnostic-only", State: "incomplete", Incomplete: true, StartedAt: time.Now().UTC().Format(time.RFC3339Nano), output: absolute}
	switch args[0] {
	case "proof":
		r.Mode, r.ProviderSHA = "actions-own-token", os.Getenv("GITHUB_SHA")
		r.RunID, r.Attempt, r.WorkflowRef = os.Getenv("GITHUB_RUN_ID"), os.Getenv("GITHUB_RUN_ATTEMPT"), os.Getenv("GITHUB_WORKFLOW_REF")
	case "record":
		r.Mode = "diagnostic-recording"
	}
	r.SourceCommit, r.SourcePath, r.ExpectedManifestSHA256, r.IndependentOfRun = *commit, *path, *digest, *independent
	if err := r.save(); err != nil {
		return 1, err
	}
	for _, name := range []string{"report.txt", "reader.stderr", "diagnostic.log"} {
		if err := writePrivate(filepath.Join(absolute, name), nil); err != nil {
			return 1, err
		}
	}
	if *cacheDir != "" {
		if *cacheDir, err = filepath.Abs(*cacheDir); err != nil {
			return 2, err
		}
	}
	return execute(ctx, args[0], *manifest, *capturesPath, *session, *sourceRepository, *digest, readingOptions{limit: *limit, cacheDir: *cacheDir}, r)
}

func execute(ctx context.Context, mode, manifestPath, capturesPath, sessionPath, sourceRepository, expectedDigest string, o readingOptions, r *invocation) (status int, err error) {
	status = 1
	var scratch string
	defer func() {
		if scratch != "" {
			err = errors.Join(err, os.RemoveAll(scratch))
		}
		if err != nil {
			r.State, r.Incomplete, r.Error = "incomplete", true, err.Error()
			err = errors.Join(err, writePrivate(filepath.Join(r.output, "diagnostic.log"), []byte(r.Mode+": "+err.Error()+"\n")))
		}
		r.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		err = errors.Join(err, r.save())
	}()
	if !digestPattern.MatchString(expectedDigest) {
		return 2, fmt.Errorf("manifest-sha256 must be 64 lowercase hexadecimal characters")
	}
	var runID uint64
	if mode == "proof" {
		if manifestPath != "" || capturesPath != "" || sessionPath != "" || sourceRepository != "" {
			return 2, fmt.Errorf("proof refuses local manifests, diagnostic captures and local source repositories")
		}
		if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("GITHUB_REPOSITORY") != proofRepository || os.Getenv("GITHUB_EVENT_NAME") != "workflow_dispatch" || os.Getenv("GITHUB_REF") != "refs/heads/main" || r.WorkflowRef != proofRepository+"/.github/workflows/ci-proof-reader.yaml@refs/heads/main" || !commitPattern.MatchString(r.ProviderSHA) {
			return 1, fmt.Errorf("proof requires the main-only shared Actions workflow; use diagnose for captured-input inspection")
		}
		if os.Getenv("GITHUB_TOKEN") == "" || os.Getenv("GH_TOKEN") != os.Getenv("GITHUB_TOKEN") {
			return 1, fmt.Errorf("proof requires the reading job's own token in GITHUB_TOKEN and GH_TOKEN")
		}
		runID, err = strconv.ParseUint(r.RunID, 10, 64)
		if err != nil {
			return 1, fmt.Errorf("invalid Actions run identity")
		}
		if _, err := strconv.ParseUint(r.Attempt, 10, 32); err != nil {
			return 1, fmt.Errorf("invalid Actions attempt identity")
		}
		if !commitPattern.MatchString(r.SourceCommit) || !validMember(r.SourcePath) {
			return 2, fmt.Errorf("source commit/path must identify one immutable manifest blob")
		}
	} else if manifestPath == "" || r.SourceCommit != "" || r.SourcePath != "" || r.IndependentOfRun != "" {
		return 2, fmt.Errorf("%s needs a local manifest, and refuses live-source/independence claims", mode)
	} else if mode == "diagnose" && (capturesPath == "" || sessionPath != "") {
		return 2, fmt.Errorf("diagnose needs local captures and takes no session")
	} else if mode == "record" && sessionPath == "" {
		return 2, fmt.Errorf("record needs a new session file")
	}
	if r.IndependentOfRun != "" {
		id, err := strconv.ParseUint(r.IndependentOfRun, 10, 64)
		if err != nil || id == 0 || id == runID {
			return 2, fmt.Errorf("independent-of-run must be another positive run id; independence still needs separate tester execution")
		}
	}
	scratch, err = os.MkdirTemp("", "ci-proof-reader-")
	if err != nil {
		return 1, err
	}
	var content []byte
	if mode == "proof" {
		content, err = manifestBlob(ctx, scratch, r.SourceCommit, r.SourcePath)
	} else {
		content, err = os.ReadFile(manifestPath)
	}
	if err != nil {
		return 1, err
	}
	r.ManifestSHA256 = fmt.Sprintf("%x", sha256.Sum256(content))
	if err := writePrivate(filepath.Join(r.output, "input.json"), content); err != nil {
		return 1, err
	}
	if r.ManifestSHA256 != expectedDigest {
		return 1, fmt.Errorf("manifest sha256: expected %s, actual %s", expectedDigest, r.ManifestSHA256)
	}
	var m proofManifest
	if err := decodeStrict(content, &m); err != nil {
		return 2, err
	}
	r.Profile = m.Profile
	if err := r.save(); err != nil {
		return 1, err
	}
	if err := m.validate(); err != nil {
		return 2, err
	}
	if err := o.refuse(mode, m.Profile); err != nil {
		return 2, err
	}
	if isReadingProfile(m.Profile) {
		status, err = runReading(ctx, mode, &m, capturesPath, sessionPath, scratch, o, r)
	} else {
		status, err = runSourceProfile(ctx, mode, &m, capturesPath, sourceRepository, scratch, r)
	}
	if status >= 0 {
		r.ExitCode = &status
	}
	if err != nil {
		return status, err
	}
	if status < 0 {
		return 1, fmt.Errorf("reader did not return an exit status")
	}
	if m.Profile == "race-api-976" {
		info, statErr := os.Stat(filepath.Join(r.output, "race.json"))
		if statErr != nil || info.Size() == 0 {
			return status, errors.Join(fmt.Errorf("race reader did not produce a complete timing/parity result; see reader.stderr"), statErr)
		}
		if err := r.inventory("race-model", "", "race.json", filepath.Join(r.output, "race.json")); err != nil {
			return status, err
		}
	}
	if err := r.inventory("reader-stdout", "", "report.txt", filepath.Join(r.output, "report.txt")); err != nil {
		return status, err
	}
	if err := r.inventory("reader-stderr", "", "reader.stderr", filepath.Join(r.output, "reader.stderr")); err != nil {
		return status, err
	}
	r.Incomplete = false
	if mode != "proof" {
		r.State = "diagnostic-complete"
	} else {
		r.State = "reader-complete"
	}
	return status, nil
}

// runSourceProfile reads a profile's bound sources and reports and runs its pinned reader.
func runSourceProfile(ctx context.Context, mode string, m *proofManifest, capturesPath, sourceRepository, scratch string, r *invocation) (status int, err error) {
	var captures map[string]string
	if mode == "diagnose" {
		raw, err := os.ReadFile(capturesPath)
		if err != nil {
			return 1, err
		}
		if err := decodeStrict(raw, &captures); err != nil {
			return 2, err
		}
		if captures == nil || len(captures) != len(m.Sources) {
			return 2, fmt.Errorf("captures must name exactly the submitted sources")
		}
		for _, s := range m.Sources {
			p, ok := captures[s.Key]
			if !ok {
				return 2, fmt.Errorf("missing capture %s", s.Key)
			}
			p, err = filepath.Abs(p)
			if err != nil {
				return 2, err
			}
			if p == r.output || strings.HasPrefix(p, r.output+string(filepath.Separator)) {
				return 2, fmt.Errorf("diagnostic captures must be outside retained report directory")
			}
			captures[s.Key] = p
		}
	}
	files, err := acquireSources(ctx, m, scratch, captures, r)
	if err != nil {
		return 1, err
	}
	src, err := newSourceRepo(ctx, scratch, sourceRepository, mode == "proof")
	if err != nil {
		return 1, err
	}
	var reports []preparedReport
	// The Bun profile checks its own reports: a refused one is an UNSUPPORTED row of its result.
	if m.Profile != "kept-bun-v1" {
		if reports, err = prepareReports(ctx, m, files, src, scratch, r); err != nil {
			return 1, err
		}
	}
	work := filepath.Join(scratch, "reader")
	switch m.Profile {
	case "kept-go-v9":
		base, head, populationErr := keptPopulation(ctx, m, reports, src, r)
		if populationErr != nil {
			return 1, populationErr
		}
		script, writeErr := writePinnedReader(m.Profile, keptV9, work)
		if writeErr != nil {
			return 1, writeErr
		}
		o := m.Options
		o.Base, o.Head = base, head
		args, argsErr := readerArguments(m.Profile, o)
		if argsErr != nil {
			return 1, argsErr
		}
		r.Readers, r.Arguments = []readerPin{readerPins[m.Profile]}, append([]string{"python3", "-I", script}, args...)
		if err := r.save(); err != nil {
			return 1, err
		}
		status, err = runPinnedReader(ctx, m.Profile, o, script, r.output)
	case "race-api-976":
		var head []string
		for _, p := range reports {
			head = append(head, p.path)
		}
		status, err = runRaceReader(ctx, m, files, head, work, r.output, r)
	case "same-suite-v1":
		status, err = runSameSuite(ctx, m, files, reports, src, r.output, r)
	case "runs-recorded-v1":
		status, err = runRunsRecorded(ctx, m, files, reports, src, mode == "proof", r.output, r)
	case "kept-bun-v1":
		status, err = runKeptBun(ctx, m, files, src, work, r.output, r)
	}
	return status, err
}

func manifestBlob(ctx context.Context, scratch, commit, path string) ([]byte, error) {
	dir := filepath.Join(scratch, "manifest.git")
	for _, args := range [][]string{{"init", "--bare", "--quiet", dir}, {"--git-dir=" + dir, "fetch", "--quiet", "--depth=1", "--no-tags", "https://github.com/" + proofRepository + ".git", commit}} {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Env = childEnv()
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("fetch manifest commit: %w", err)
		}
	}
	cmd := exec.CommandContext(ctx, "git", "--git-dir="+dir, "cat-file", "blob", commit+":"+path)
	cmd.Env = childEnv()
	cmd.Stderr = os.Stderr
	return cmd.Output()
}
