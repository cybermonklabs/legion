package main

// GitHub's storage of the jobs' artifacts. Each job attempt of ci.yaml keeps two artifacts
// (tools/bazelci/github, ParseMember): bazel-results-<job>-<attempt> for 90 days and
// bazel-cache-<job>-<attempt> for 30 (ci.yaml's retention-days). The replay forecasts their
// storage from the artifact sizes of the change's own full run (--prototype-run); the cost reading
// takes it from the artifact lists of the window's runs (costs --artifact-lists). Each prints it
// apart from the bucket's cost, since GitHub prices it, not AWS.
//
// GitHub bills artifact storage in GB-months: a GB is 2^30 bytes, and the GB-hours of a month
// are divided by the hours of that month (bytehours.Months does the same). It bills that storage
// for private repositories only, and it bills no unit for an artifact's download (githubBilling).
// So neither reading counts downloads: each prints their quantity as "not measured" and their price
// as $0, with that rule. bazel-cache-* is an artifact, priced as artifact storage, and not the
// Actions cache, which GitHub prices apart.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bytehours"
	"github.com/sjawhar/legion/tools/bazelci/github"
)

const (
	// githubRead is the day GitHub's billing page and publicRepository's visibility were read.
	githubRead = "2026-12-06"
	// githubBilling is GitHub's page of what Actions bills: its "Storage measurement units" and
	// the storage it bills "For private repositories".
	githubBilling = "https://docs.github.com/en/billing/concepts/product-billing/github-actions"
	// publicRepository is the one repository whose visibility was read: `gh api
	// repos/cybermonklabs/legion` answered "visibility": "public" and "private": false on
	// githubRead.
	publicRepository = "cybermonklabs/legion"
)

// artifactFamily is one artifact family of a ci.yaml job, and the days GitHub keeps each of its
// artifacts: the retention-days of its upload in ci.yaml.
type artifactFamily struct {
	prefix string
	days   int
}

var artifactFamilies = [2]artifactFamily{{github.ResultsPrefix, 90}, {github.CachePrefix, 30}}

func (f artifactFamily) String() string { return fmt.Sprintf("%s* (%d days)", f.prefix, f.days) }

// familyOf is the index in artifactFamilies of the family a is a member of, or -1.
func familyOf(a github.Artifact) int {
	for i, f := range artifactFamilies {
		if _, ok := github.ParseMember(a, f.prefix); ok {
			return i
		}
	}
	return -1
}

// takesFamilyPrefix says name begins with a family's prefix. An artifact so named that is no
// member has no <job>-<attempt> suffix.
func takesFamilyPrefix(name string) bool {
	for _, f := range artifactFamilies {
		if strings.HasPrefix(name, f.prefix) {
			return true
		}
	}
	return false
}

// artifactsPage is one page of GitHub's list of a run's artifacts.
type artifactsPage struct {
	TotalCount *int             `json:"total_count"`
	Artifacts  []listedArtifact `json:"artifacts"`
}

// listedArtifact is one artifact as GitHub's list gives it. Each field is a pointer, so a field
// the list lacks is refused rather than read as zero.
type listedArtifact struct {
	ID          *int64     `json:"id"`
	Name        *string    `json:"name"`
	SizeInBytes *int64     `json:"size_in_bytes"`
	Expired     bool       `json:"expired"`
	CreatedAt   *time.Time `json:"created_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
	WorkflowRun *struct {
		ID *int64 `json:"id"`
	} `json:"workflow_run"`
}

// artifact is e as a github.Artifact. Every artifact needs its id, its name and its run; a member
// of a family also needs its size, its creation and an expiry after its creation, which its
// storage is counted from.
func (e listedArtifact) artifact() (github.Artifact, error) {
	if e.ID == nil || e.Name == nil || e.WorkflowRun == nil || e.WorkflowRun.ID == nil {
		return github.Artifact{}, errors.New("an artifact with no id, name or workflow_run.id")
	}
	a := github.Artifact{ID: *e.ID, Name: *e.Name, Expired: e.Expired}
	a.WorkflowRun.ID = *e.WorkflowRun.ID
	if e.SizeInBytes != nil {
		a.SizeInBytes = *e.SizeInBytes
	}
	if e.CreatedAt != nil {
		a.CreatedAt = e.CreatedAt.UTC()
	}
	if e.ExpiresAt != nil {
		a.ExpiresAt = e.ExpiresAt.UTC()
	}
	if familyOf(a) < 0 {
		return a, nil
	}
	switch {
	case e.SizeInBytes == nil || a.SizeInBytes < 0:
		return a, fmt.Errorf("%s (%d) has no size_in_bytes", a.Name, a.ID)
	case e.CreatedAt == nil:
		return a, fmt.Errorf("%s (%d) has no created_at", a.Name, a.ID)
	case e.ExpiresAt == nil:
		return a, fmt.Errorf("%s (%d) has no expires_at", a.Name, a.ID)
	case !a.ExpiresAt.After(a.CreatedAt):
		return a, fmt.Errorf("%s (%d) expires at %s, not after its creation at %s", a.Name, a.ID, github.Stamp(a.ExpiresAt), github.Stamp(a.CreatedAt))
	}
	return a, nil
}

// readArtifactPages reads what `gh api --paginate` prints for a run's artifacts: one or more pages
// of GitHub's list-artifacts answer ({"total_count": n, "artifacts": [...]}), one after another.
// It keeps each artifact once, by its id, so a page saved twice counts once. An artifact never
// changes what it is billed for, so it refuses an id listed twice with another name, size,
// creation, expiry or run, and it refuses a list whose count of artifacts is not GitHub's
// total_count, since such a list misses some.
func readArtifactPages(r io.Reader) ([]github.Artifact, error) {
	dec := json.NewDecoder(r)
	total := -1
	seen := map[int64]github.Artifact{}
	var out []github.Artifact
	for page := 0; ; page++ {
		var p artifactsPage
		if err := dec.Decode(&p); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("page %d: %w", page, err)
		}
		switch {
		case p.TotalCount == nil:
			return nil, fmt.Errorf("page %d: no total_count, so it is no page of GitHub's list of artifacts", page)
		case total >= 0 && *p.TotalCount != total:
			return nil, fmt.Errorf("page %d: total_count %d, and an earlier page gives %d", page, *p.TotalCount, total)
		}
		total = *p.TotalCount
		for _, e := range p.Artifacts {
			a, err := e.artifact()
			if err != nil {
				return nil, fmt.Errorf("page %d: %w", page, err)
			}
			if old, ok := seen[a.ID]; ok {
				if !sameBilling(old, a) {
					return nil, fmt.Errorf("page %d: artifact %d is listed twice, as %s and as %s", page, a.ID, billing(old), billing(a))
				}
				continue
			}
			seen[a.ID] = a
			out = append(out, a)
		}
	}
	switch {
	case total < 0:
		return nil, errors.New("no page of GitHub's list of artifacts")
	case len(out) != total:
		return nil, fmt.Errorf("it lists %d artifacts, and GitHub's total_count is %d", len(out), total)
	}
	return out, nil
}

// sameBilling says a and b agree on what GitHub bills an artifact for: its name, its size, its
// creation, its expiry and its run.
func sameBilling(a, b github.Artifact) bool {
	return a.Name == b.Name && a.SizeInBytes == b.SizeInBytes && a.CreatedAt.Equal(b.CreatedAt) && a.ExpiresAt.Equal(b.ExpiresAt) && a.WorkflowRun.ID == b.WorkflowRun.ID
}

// billing writes what sameBilling compares.
func billing(a github.Artifact) string {
	return fmt.Sprintf("%s of run %d, %d bytes, created %s, expiring %s", a.Name, a.WorkflowRun.ID, a.SizeInBytes, github.Stamp(a.CreatedAt), github.Stamp(a.ExpiresAt))
}

// artifactUsage is the storage of one family's artifacts.
type artifactUsage struct {
	Artifacts int
	// Bytes is the artifacts' size_in_bytes, each artifact counted once.
	Bytes int64
	// ByteHours is each artifact's bytes times the hours it was kept; GBMonths, the same over
	// 2^30 bytes and over the hours of each hour's calendar month (UTC).
	ByteHours, GBMonths float64
}

// keep adds size bytes kept over [from, to).
func (u *artifactUsage) keep(size int64, from, to time.Time) {
	u.Bytes += size
	u.ByteHours += float64(size) * to.Sub(from).Hours()
	u.GBMonths += float64(size) / bytehours.GB * bytehours.Months(from, to)
}

// artifactStoragePrice is the price of a GB-month of repo's artifact storage, and the rule and
// source that give it. known is false for a repository whose visibility was not read: GitHub
// bills a private repository's storage, and this command holds no price for it.
func artifactStoragePrice(repo string) (price float64, known bool, rule string) {
	if repo == publicRepository {
		return 0, true, fmt.Sprintf("$0 a GB-month: GitHub bills artifact storage for private repositories only, and %s is public (gh api repos/%s, read %s); a GB is 2^30 bytes and a month the hours of its calendar month (%s, read %s)",
			repo, repo, githubRead, githubBilling, githubRead)
	}
	return 0, false, fmt.Sprintf("unknown: GitHub bills artifact storage for private repositories only, and the visibility of %s was not read, so no price is given (%s, read %s)",
		repo, githubBilling, githubRead)
}

// printArtifactRows writes each family's storage per merged change with its price, then the
// artifacts' downloads and the price's rule.
func printArtifactRows(w io.Writer, repo string, use [2]artifactUsage, merged int) {
	price, known, rule := artifactStoragePrice(repo)
	if merged <= 0 {
		fmt.Fprintln(w, "  no change merged in the window, so no figure per merged change")
	} else {
		n := float64(merged)
		fmt.Fprintf(w, "  %-28s %10s %16s %18s %10s %12s %10s\n", "", "artifacts", "stored bytes", "byte-hours", "GB-months", "$ a GB-month", "storage $")
		for i, f := range artifactFamilies {
			u := use[i]
			perGB, dollars := "unknown", "unknown"
			if known {
				perGB, dollars = fmt.Sprintf("%g", price), fmt.Sprintf("%.6f", u.GBMonths*price/n)
			}
			fmt.Fprintf(w, "  %-28s %10.1f %16.0f %18.0f %10.6f %12s %10s\n", f, float64(u.Artifacts)/n, float64(u.Bytes)/n, u.ByteHours/n, u.GBMonths/n, perGB, dollars)
		}
	}
	fmt.Fprintf(w, "  artifact downloads: not measured, $0: GitHub bills no unit for an artifact's download, since its billing page bills Actions compute and storage alone (%s, read %s)\n", githubBilling, githubRead)
	fmt.Fprintf(w, "  artifact storage price: %s; bazel-cache-* is an artifact, not the Actions cache, which GitHub prices apart\n", rule)
}

// artifactPrototype is what one full run stored of each family: for each job a full run starts,
// the pair of artifacts of its newest attempt.
type artifactPrototype struct {
	run       int64
	jobs      int
	bytes     [2]int64
	artifacts [2]int
	// older counts the members of a job's earlier attempts, left out.
	older int
}

// producers is the job of each pair of artifacts that a full run of jobs uploads (ci.yaml): the
// changes job, each entry of the shard plan, and browser-report.
func producers(jobs []Job) []string {
	out := make([]string, 0, len(jobs)+2)
	out = append(out, "changes")
	for _, j := range jobs {
		out = append(out, j.Artifact)
	}
	return append(out, "browser-report")
}

// newPrototype reads arts, the artifacts of the run id, as a full run of the jobs that expected
// names. It takes each job's newest attempt over both families, and that attempt must hold the
// job's bazel-results-* and bazel-cache-* artifacts: an earlier attempt's artifact never stands in
// for one it lacks. Each job of expected with no such pair, and each job of the run that expected
// does not name, refuses the run, named, since the forecast would count a missing job as no bytes.
func newPrototype(run int64, arts []github.Artifact, expected []string) (artifactPrototype, error) {
	p := artifactPrototype{run: run}
	// pairs holds each job's attempts, each with its member of each family.
	pairs := map[string]map[int]*[2]*github.Member{}
	newest := map[string]int{}
	for _, a := range arts {
		for i, f := range artifactFamilies {
			m, ok := github.ParseMember(a, f.prefix)
			if !ok {
				continue
			}
			attempts := pairs[m.Job]
			if attempts == nil {
				attempts = map[int]*[2]*github.Member{}
				pairs[m.Job] = attempts
			}
			pair := attempts[m.Attempt]
			if pair == nil {
				pair = &[2]*github.Member{}
				attempts[m.Attempt] = pair
			}
			if pair[i] != nil {
				return p, fmt.Errorf("run %d holds two artifacts named %s (%d and %d)", run, a.Name, pair[i].ID, a.ID)
			}
			pair[i] = &m
			newest[m.Job] = max(newest[m.Job], m.Attempt)
		}
	}
	var gaps []string
	want := map[string]bool{}
	for _, job := range expected {
		if want[job] {
			continue
		}
		want[job] = true
		attempt, ok := newest[job]
		if !ok {
			gaps = append(gaps, job+": no artifact")
			continue
		}
		pair := pairs[job][attempt]
		for i, f := range artifactFamilies {
			if pair[i] == nil {
				gaps = append(gaps, fmt.Sprintf("%s attempt %d: no %s* artifact", job, attempt, f.prefix))
			}
		}
	}
	for _, job := range slices.Sorted(maps.Keys(pairs)) {
		if !want[job] {
			gaps = append(gaps, job+": no job of the shard plan")
		}
	}
	if len(gaps) > 0 {
		return p, fmt.Errorf("run %d is no complete full run of the jobs: %s", run, strings.Join(gaps, "; "))
	}
	p.jobs = len(want)
	for job, attempts := range pairs {
		for attempt, pair := range attempts {
			for i, m := range pair {
				switch {
				case m == nil:
				case attempt != newest[job]:
					p.older++
				default:
					p.bytes[i] += m.SizeInBytes
					p.artifacts[i]++
				}
			}
		}
	}
	return p, nil
}

// readPrototypeArtifacts reads the artifact list of the run id: the saved pages of file, or else
// what gh api reads, written to save where it is not "".
func readPrototypeArtifacts(ctx context.Context, repo string, run int64, file, save string, stderr io.Writer) ([]github.Artifact, error) {
	source := file
	var data []byte
	var err error
	if file != "" {
		data, err = os.ReadFile(file)
	} else {
		source = fmt.Sprintf("repos/%s/actions/runs/%d/artifacts?per_page=100", repo, run)
		data, err = gh(ctx, stderr, "api", "--paginate", source)
	}
	if err != nil {
		return nil, err
	}
	arts, err := runArtifacts(data, source, run)
	if err != nil {
		return nil, err
	}
	if save != "" {
		if err := os.WriteFile(save, data, 0o644); err != nil {
			return nil, err
		}
	}
	return arts, nil
}

// runArtifacts reads data, the artifact list pages that source names, each of whose artifacts
// must be of the run.
func runArtifacts(data []byte, source string, run int64) ([]github.Artifact, error) {
	arts, err := readArtifactPages(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}
	for _, a := range arts {
		if a.WorkflowRun.ID != run {
			return nil, fmt.Errorf("%s lists artifact %s (%d) of run %d", source, a.Name, a.ID, a.WorkflowRun.ID)
		}
	}
	return arts, nil
}

// forecastArtifacts is the storage of runs' artifacts: each run stores what p's run stored, each
// artifact kept from the run's start for its family's days.
func forecastArtifacts(p artifactPrototype, runs []Run) [2]artifactUsage {
	var use [2]artifactUsage
	for ri := range runs {
		start := runs[ri].Start
		for i, f := range artifactFamilies {
			use[i].Artifacts += p.artifacts[i]
			use[i].keep(p.bytes[i], start, start.AddDate(0, 0, f.days))
		}
	}
	return use
}

// printArtifactForecast writes the replay's forecast of GitHub's storage of the runs' artifacts
// per merged change, with the assumptions it takes.
func printArtifactForecast(w io.Writer, repo string, p artifactPrototype, runs []Run, merged int) {
	cancelled, forks := 0, 0
	for i := range runs {
		if runs[i].Cancelled() {
			cancelled++
		}
		if runs[i].Fork {
			forks++
		}
	}
	results, cache := artifactFamilies[0].prefix, artifactFamilies[1].prefix
	fmt.Fprintf(w, "GitHub's storage of the jobs' artifacts per merged change (over %d merged changes), a forecast apart from the bucket's cost:\n", merged)
	fmt.Fprintf(w, "  assumed: each of the window's %d pull-request runs and merge-group builds (%d of them cancelled, %d from forks) stores what run %d, the change's own full run, stored for its %d jobs (changes, each entry of the shard plan, browser-report), each job's newest attempt with both its artifacts: %s* %d artifacts, %d bytes in all; %s* %d artifacts, %d bytes in all (%d artifacts of a job's earlier attempts left out)\n",
		len(runs), cancelled, forks, p.run, p.jobs, results, p.artifacts[0], p.bytes[0], cache, p.artifacts[1], p.bytes[1], p.older)
	fmt.Fprintf(w, "  assumed: GitHub keeps each artifact from its run's start for its family's retention-days in ci.yaml, %s* %d days and %s* %d days; the window's scheduled and dispatched runs are not counted\n",
		results, artifactFamilies[0].days, cache, artifactFamilies[1].days)
	printArtifactRows(w, repo, forecastArtifacts(p, runs), merged)
}

// artifactRun is one line of --artifact-lists: a run and the file of its saved artifact list.
type artifactRun struct {
	id   int64
	file string
}

func readArtifactRuns(path string) ([]artifactRun, error) {
	lines, err := readList(path, "run", "file")
	if err != nil {
		return nil, err
	}
	runs := make([]artifactRun, 0, len(lines))
	for _, l := range lines {
		id, err := strconv.ParseInt(l.id, 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("%s: the run %q is no run id", path, l.id)
		}
		runs = append(runs, artifactRun{id: id, file: l.path})
	}
	return runs, nil
}

// readRunArtifacts reads run's saved artifact list, each of whose artifacts must be the run's.
func readRunArtifacts(run artifactRun) ([]github.Artifact, error) {
	data, err := os.ReadFile(run.file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("its artifact list %s is gone", run.file)
	}
	if err != nil {
		return nil, err
	}
	return runArtifacts(data, run.file, run.id)
}

// artifactReading is GitHub's storage, inside a window, of the artifacts of the runs listed.
type artifactReading struct {
	use [2]artifactUsage
	// read counts the runs whose lists were read; unknown holds a line for each run whose list
	// was not, which the sums leave out.
	read    int
	unknown []string
	// outside counts the members kept only outside the window; other, the artifacts of no family;
	// strays names each artifact that takes a family's prefix but is no member.
	outside, other int
	strays         []string
}

// readArtifactStorage reads the runs' artifact lists and counts each member's bytes over the
// hours of [since, until) from its created_at to its expires_at. A run whose list it cannot read
// is UNKNOWN, with the reason; a list read with no member is a run that kept nothing.
func readArtifactStorage(runs []artifactRun, since, until time.Time) artifactReading {
	var r artifactReading
	for _, run := range runs {
		arts, err := readRunArtifacts(run)
		if err != nil {
			r.unknown = append(r.unknown, fmt.Sprintf("UNKNOWN run %d: %v", run.id, err))
			continue
		}
		r.read++
		for _, a := range arts {
			i := familyOf(a)
			if i < 0 {
				if takesFamilyPrefix(a.Name) {
					r.strays = append(r.strays, fmt.Sprintf("run %d artifact %s (%d)", run.id, a.Name, a.ID))
				} else {
					r.other++
				}
				continue
			}
			from, to := a.CreatedAt, a.ExpiresAt
			if from.Before(since) {
				from = since
			}
			if to.After(until) {
				to = until
			}
			if !to.After(from) {
				r.outside++
				continue
			}
			r.use[i].Artifacts++
			r.use[i].keep(a.SizeInBytes, from, to)
		}
	}
	return r
}

// print writes the reading per merged change, apart from the bucket's cost.
func (r artifactReading) print(w io.Writer, repo string, merged int) {
	results, cache := artifactFamilies[0].prefix, artifactFamilies[1].prefix
	fmt.Fprintln(w, "GitHub's storage of the jobs' artifacts inside the window, from the runs' artifact lists, apart from the bucket's cost:")
	fmt.Fprintf(w, "runs: %d listed, %d read, %d UNKNOWN (the sums leave them out)\n", r.read+len(r.unknown), r.read, len(r.unknown))
	for _, line := range r.unknown {
		fmt.Fprintln(w, line)
	}
	fmt.Fprintf(w, "  each %s* and %s* artifact counts from its created_at to its expires_at, inside the window: %d and %d artifacts; %d kept only outside the window and %d of other names, not charged\n",
		results, cache, r.use[0].Artifacts, r.use[1].Artifacts, r.outside, r.other)
	for _, s := range r.strays {
		fmt.Fprintf(w, "  not charged: %s takes a family's prefix but has no <job>-<attempt> suffix\n", s)
	}
	fmt.Fprintf(w, "per merged change (over %d merged changes):\n", merged)
	printArtifactRows(w, repo, r.use, merged)
}
