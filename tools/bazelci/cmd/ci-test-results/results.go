package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	gh "github.com/sjawhar/legion/tools/bazelci/github"
	"github.com/sjawhar/legion/tools/bazelci/results"
)

// A run attempt's result report (the artifact ci-results-<attempt> of ci.yaml's test-results job):
// report.json names the run, each leg artifact read and each source left unread; rows.jsonl holds
// one sourceRow for each TestResult of each invocation read.
const (
	reportFile   = "report.json"
	rowsFile     = "rows.jsonl"
	reportSchema = 1
	legPrefix    = "bazel-bep-"
)

// legRuns are the invocation directories of a leg's artifact that hold a bazel test's build
// events: the ordinary run's, and the daily pair's run from nothing (.github/scripts/ci-leg.sh).
var legRuns = []string{"ordinary", "fresh"}

// runIdentity is the run a row belongs to, as GitHub's API names it.
type runIdentity struct {
	ID             int64  `json:"id"`
	Attempt        int    `json:"attempt"`
	Repository     string `json:"repository"`
	HeadRepository string `json:"head_repository"`
	HeadSHA        string `json:"head_sha"`
	HeadBranch     string `json:"head_branch"`
	Event          string `json:"event"`
	Workflow       string `json:"workflow"`
}

// artifactIdentity is an artifact as GitHub's API lists it.
type artifactIdentity struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Digest    string    `json:"digest"`
	CreatedAt time.Time `json:"created_at"`
}

func identityOf(a gh.Artifact) artifactIdentity {
	return artifactIdentity{ID: a.ID, Name: a.Name, Digest: a.Digest, CreatedAt: a.CreatedAt}
}

// jobIdentity is the job that uploaded a leg's artifact: Token is the artifact's <job>-<leg>.
type jobIdentity struct {
	Token      string   `json:"token"`
	ID         int64    `json:"id,omitempty"`
	Name       string   `json:"name,omitempty"`
	RunnerName string   `json:"runner_name,omitempty"`
	Labels     []string `json:"labels,omitempty"`
}

// invocationIdentity is one bazel test of a leg: its directory in the artifact and what its rows say.
type invocationIdentity struct {
	Run      string   `json:"run"`
	UUID     string   `json:"uuid"`
	Configs  []string `json:"configs"`
	Whole    bool     `json:"whole"`
	Executed int      `json:"executed"`
	Failed   int      `json:"failed"`
}

// sourceRow is one row with where it came from. Report is the ci-results artifact that published
// it, which the daily reading adds.
type sourceRow struct {
	Target     string             `json:"target"`
	Run        runIdentity        `json:"run"`
	Artifact   artifactIdentity   `json:"artifact"`
	Report     *artifactIdentity  `json:"report,omitempty"`
	Job        jobIdentity        `json:"job"`
	Invocation invocationIdentity `json:"invocation"`
	results.Row
}

// unreadSource is a source the reading could not read, and why. Source is the catalog source's id
// (collection.go) when it is one; an invocation of a leg read has none.
type unreadSource struct {
	Source     string           `json:"source,omitempty"`
	Run        int64            `json:"run"`
	Attempt    int              `json:"attempt"`
	Artifact   artifactIdentity `json:"artifact"`
	Invocation string           `json:"invocation,omitempty"`
	// Final says no later read can read it: its contents are what they are (a log cut short, no
	// compact log, a run cancelled before its report). Final or not, an unread source leaves a
	// reading incomplete.
	Final  bool   `json:"final"`
	Reason string `json:"reason"`
}

// reportSource is one leg artifact read, with its job and the invocations read from it.
type reportSource struct {
	Artifact    artifactIdentity     `json:"artifact"`
	Job         jobIdentity          `json:"job"`
	Invocations []invocationIdentity `json:"invocations"`
}

// resultReport is report.json.
type resultReport struct {
	Schema  int            `json:"schema"`
	Run     runIdentity    `json:"run"`
	Sources []reportSource `json:"sources"`
	Unread  []unreadSource `json:"unread"`
}

// reportMetadata is what GitHub's API says of the run attempt a report is made for.
type reportMetadata struct {
	Run       runIdentity   `json:"run"`
	Artifacts []gh.Artifact `json:"artifacts"`
	Jobs      []gh.Job      `json:"jobs"`
}

// reportMetadataRecord is metadata.json: reportMetadata with each artifact as artifactObservation,
// which keeps no workflow_run.head_branch. The run's ref stays in Run, as each row holds it.
// `report --metadata` reads the file back as reportMetadata.
type reportMetadataRecord struct {
	Run       runIdentity           `json:"run"`
	Artifacts []artifactObservation `json:"artifacts"`
	Jobs      []gh.Job              `json:"jobs"`
}

func (m reportMetadata) record() reportMetadataRecord {
	r := reportMetadataRecord{Run: m.Run, Artifacts: make([]artifactObservation, 0, len(m.Artifacts)), Jobs: m.Jobs}
	for i := range m.Artifacts {
		r.Artifacts = append(r.Artifacts, observeArtifact(&m.Artifacts[i]))
	}
	return r
}

// fetchMetadata reads the run attempt, its artifacts and its jobs through the API.
func fetchMetadata(ctx context.Context, client *gh.Client, repository string, run int64, attempt int) (reportMetadata, error) {
	r, err := client.Attempt(ctx, run, attempt)
	if err != nil {
		return reportMetadata{}, err
	}
	head := ""
	if r.HeadRepository != nil {
		head = r.HeadRepository.FullName
	}
	meta := reportMetadata{Run: runIdentity{ID: r.ID, Attempt: attempt, Repository: r.Repository.FullName, HeadRepository: head,
		HeadSHA: r.HeadSHA, HeadBranch: r.HeadBranch, Event: r.Event, Workflow: r.Path}}
	if meta.Run.Repository != repository || r.RunAttempt != attempt {
		return reportMetadata{}, fmt.Errorf("run %d attempt %d is of %s at attempt %d, not of %s", run, attempt, meta.Run.Repository, r.RunAttempt, repository)
	}
	if meta.Artifacts, err = client.Artifacts(ctx, run); err != nil {
		return reportMetadata{}, err
	}
	if meta.Jobs, err = client.Jobs(ctx, run, attempt); err != nil {
		return reportMetadata{}, err
	}
	return meta, nil
}

// jobName is the name GitHub gives the matrix job whose leg uploads bazel-bep-<job>-<leg>:
// "<job> (<leg>)". A token with no leg names no job.
func jobName(token string) string {
	i := strings.LastIndexByte(token, '-')
	if i < 0 {
		return ""
	}
	return token[:i] + " (" + token[i+1:] + ")"
}

// jobOf is the job whose matrix leg uploaded the artifact bazel-bep-<job>-<leg>.
func jobOf(token string, jobs []gh.Job) jobIdentity {
	id := jobIdentity{Token: token}
	name := jobName(token)
	for _, j := range jobs {
		if name != "" && j.Name == name {
			id.ID, id.Name, id.RunnerName, id.Labels = j.ID, j.Name, j.RunnerName, j.Labels
		}
	}
	return id
}

// buildReport reads the leg artifacts that legs holds, each bazel-bep-<job>-<leg> as
// actions/download-artifact unpacked it, for the run attempt meta names. A leg artifact of the
// run that legs does not hold, an invocation directory with no compact log, and one whose build
// events and log cannot be read together are unread, each with its reason.
func buildReport(legs string, meta reportMetadata) (*resultReport, []sourceRow, error) {
	report := &resultReport{Schema: reportSchema, Run: meta.Run, Sources: []reportSource{}, Unread: []unreadSource{}}
	var rows []sourceRow
	artifacts := slices.Clone(meta.Artifacts)
	slices.SortFunc(artifacts, func(a, b gh.Artifact) int { return strings.Compare(a.Name, b.Name) })
	for _, a := range artifacts {
		if !strings.HasPrefix(a.Name, legPrefix) {
			continue
		}
		unread := func(run string, final bool, reason string) {
			report.Unread = append(report.Unread, unreadSource{Run: meta.Run.ID, Attempt: meta.Run.Attempt, Artifact: identityOf(a), Invocation: run, Final: final, Reason: reason})
		}
		dir := filepath.Join(legs, a.Name)
		if _, err := os.Stat(dir); err != nil {
			unread("", false, fmt.Sprintf("the artifact was not downloaded: %v", err))
			continue
		}
		source := reportSource{Artifact: identityOf(a), Job: jobOf(strings.TrimPrefix(a.Name, legPrefix), meta.Jobs), Invocations: []invocationIdentity{}}
		for _, run := range legRuns {
			runDir := filepath.Join(dir, run)
			if _, err := os.Stat(filepath.Join(runDir, results.EventsFile)); err != nil {
				continue
			}
			if _, err := os.Stat(filepath.Join(runDir, results.CompactFile)); err != nil {
				unread(run, true, fmt.Sprintf("the run left build events and no %s", results.CompactFile))
				continue
			}
			inv, err := results.ReadDir(runDir)
			if err != nil {
				unread(run, true, err.Error())
				continue
			}
			id := invocationIdentity{Run: run, UUID: inv.UUID, Configs: inv.Configs, Whole: inv.Whole, Executed: inv.Executed, Failed: inv.Failed}
			source.Invocations = append(source.Invocations, id)
			for _, r := range inv.Rows {
				rows = append(rows, sourceRow{Target: r.Result.Label, Run: meta.Run, Artifact: source.Artifact, Job: source.Job, Invocation: id, Row: r})
			}
		}
		if len(source.Invocations) > 0 {
			report.Sources = append(report.Sources, source)
		}
	}
	return report, rows, nil
}

// writeReport writes the report of the legs into out.
func writeReport(legs string, meta reportMetadata, out string) error {
	report, rows, err := buildReport(legs, meta)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	if err := writeJSONFile(filepath.Join(out, reportFile), report); err != nil {
		return err
	}
	return writeRows(filepath.Join(out, rowsFile), rows)
}

func writeJSONFile(name string, v any) error {
	data, err := encodeJSON(v)
	if err != nil {
		return err
	}
	return os.WriteFile(name, data, 0o644)
}

func writeRows(name string, rows []sourceRow) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return os.WriteFile(name, buf.Bytes(), 0o644)
}

// readRows reads dir's rows.jsonl.
func readRows(dir string) ([]sourceRow, error) {
	f, err := os.Open(filepath.Join(dir, rowsFile))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return decodeRows(f)
}

// inputRows are the rows of a report or interval directory, or each row once of every interval of
// a collection, or of a reading's artifact's collection/.
func inputRows(dir string) ([]sourceRow, error) {
	dir = collectionDirOf(dir)
	if _, err := os.Stat(filepath.Join(dir, collectionFile)); err != nil {
		return readRows(dir)
	}
	c, _, err := loadCollection(dir)
	if err != nil {
		return nil, err
	}
	var rows []sourceRow
	seen := map[rowKey]bool{}
	for _, iv := range c.Intervals {
		for _, r := range iv.Rows {
			if key := keyOf(r); !seen[key] {
				seen[key] = true
				rows = append(rows, r)
			}
		}
	}
	return rows, nil
}

func decodeRows(r io.Reader) ([]sourceRow, error) {
	var rows []sourceRow
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for n := 1; scanner.Scan(); n++ {
		var row sourceRow
		dec := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&row); err != nil {
			return nil, fmt.Errorf("row %d: %w", n, err)
		}
		rows = append(rows, row)
	}
	return rows, scanner.Err()
}

// keyFaults names each row whose key breaks R7's rule: an executed row holds a whole key, a row a
// remote or disk cache served holds its logged spawn's key, and a row the local action cache
// served holds none.
func keyFaults(rows []sourceRow) []string {
	var faults []string
	for _, r := range rows {
		id := fmt.Sprintf("run %d %s %s %s (run %d, shard %d, attempt %d)", r.Run.ID, r.Job.Token, r.Invocation.Run, r.Target, r.Result.Run, r.Result.Shard, r.Result.Attempt)
		switch r.Source {
		case results.SourceExecuted, results.SourceRemoteCache:
			if !r.Keyed() {
				faults = append(faults, fmt.Sprintf("%s: %s and its key is %q (%s)", id, r.Source, r.Key, r.KeyReason))
			}
		case results.SourceLocalCache:
			if r.Key != "" {
				faults = append(faults, fmt.Sprintf("%s: the local action cache served it, and it holds the key %s", id, r.Key))
			}
		}
	}
	return faults
}

// reportCommand is `report --input <dir> --out <dir> [--metadata <file>]`: the run attempt's
// result report of the bazel-bep-* artifacts downloaded under --input. Without --metadata it
// reads the attempt from GitHub's API with GITHUB_TOKEN, as GITHUB_REPOSITORY, GITHUB_RUN_ID and
// GITHUB_RUN_ATTEMPT name it, and keeps what it read as metadata.json (reportMetadataRecord).
func reportCommand(ctx context.Context, args []string) (int, error) {
	flags := flag.NewFlagSet("report", flag.ContinueOnError)
	legs := flags.String("input", "", "the directory of the run's downloaded bazel-bep-* artifacts")
	out := flags.String("out", "", "the report directory to write")
	metadata := flags.String("metadata", "", "the run attempt's API metadata, read offline in place of the API")
	if err := flags.Parse(args); err != nil {
		return 2, err
	}
	if *legs == "" || *out == "" || flags.NArg() != 0 {
		return 2, errors.New("report takes --input and --out, and --metadata where it reads no API")
	}
	var meta reportMetadata
	if *metadata != "" {
		data, err := os.ReadFile(*metadata)
		if err != nil {
			return 1, err
		}
		if err := json.Unmarshal(data, &meta); err != nil {
			return 1, fmt.Errorf("%s: %w", *metadata, err)
		}
	} else {
		repository := os.Getenv("GITHUB_REPOSITORY")
		run, errRun := strconv.ParseInt(os.Getenv("GITHUB_RUN_ID"), 10, 64)
		attempt, errAttempt := strconv.Atoi(os.Getenv("GITHUB_RUN_ATTEMPT"))
		if repository == "" || errRun != nil || errAttempt != nil {
			return 2, errors.New("report without --metadata needs GITHUB_REPOSITORY, GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT")
		}
		client := gh.NewClient(gh.DefaultAPI(), repository, os.Getenv("GITHUB_TOKEN"))
		var err error
		if meta, err = fetchMetadata(ctx, client, repository, run, attempt); err != nil {
			return 1, err
		}
	}
	if err := writeReport(*legs, meta, *out); err != nil {
		return 1, err
	}
	if *metadata == "" {
		if err := writeJSONFile(filepath.Join(*out, "metadata.json"), meta.record()); err != nil {
			return 1, err
		}
	}
	report, err := readReport(*out)
	if err != nil {
		return 1, err
	}
	fmt.Printf("ci-test-results report: run %d attempt %d: %d leg artifact(s) read, %d source(s) unread\n", meta.Run.ID, meta.Run.Attempt, len(report.Sources), len(report.Unread))
	for _, u := range report.Unread {
		fmt.Printf("  unread: %s %s: %s\n", u.Artifact.Name, u.Invocation, u.Reason)
	}
	return 0, nil
}

func readReport(dir string) (*resultReport, error) {
	data, err := os.ReadFile(filepath.Join(dir, reportFile))
	if err != nil {
		return nil, err
	}
	var r resultReport
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("%s: %w", reportFile, err)
	}
	if r.Schema != reportSchema {
		return nil, fmt.Errorf("%s: schema %d, and this reader reads %d", reportFile, r.Schema, reportSchema)
	}
	return &r, nil
}

// rowsCommand is `rows --input <dir> [--run <id>]` and `keys --input <dir> [--run <id>]`: the
// rows of a report, an interval or a collection as JSON lines, or their key counts and faults;
// keys exits 1 on a fault.
func rowsCommand(name string, args []string) (int, error) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	input := flags.String("input", "", "a report, interval or collection directory")
	run := flags.Int64("run", 0, "only this run's rows")
	if err := flags.Parse(args); err != nil {
		return 2, err
	}
	if *input == "" || flags.NArg() != 0 {
		return 2, fmt.Errorf("%s takes --input and an optional --run", name)
	}
	rows, err := inputRows(*input)
	if err != nil {
		return 1, err
	}
	if *run != 0 {
		rows = slices.DeleteFunc(rows, func(r sourceRow) bool { return r.Run.ID != *run })
	}
	if name == "rows" {
		enc := json.NewEncoder(os.Stdout)
		for _, r := range rows {
			if err := enc.Encode(r); err != nil {
				return 1, err
			}
		}
		return 0, nil
	}
	counts := map[string]int{}
	reasons := map[string]int{}
	for _, r := range rows {
		state := "keyed"
		switch {
		case r.Key == "":
			state = "no key"
		case r.Key == results.KeyUnknown:
			state = "unknown"
			reasons[r.KeyReason]++
		}
		counts[r.Source+" "+state]++
	}
	for _, k := range slices.Sorted(maps.Keys(counts)) {
		fmt.Printf("%s: %d\n", k, counts[k])
	}
	for _, k := range slices.Sorted(maps.Keys(reasons)) {
		fmt.Printf("unknown because %s: %d\n", k, reasons[k])
	}
	faults := keyFaults(rows)
	for _, f := range faults {
		fmt.Println("fault:", f)
	}
	if len(faults) > 0 {
		return 1, nil
	}
	return 0, nil
}
