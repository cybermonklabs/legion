package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	gh "github.com/sjawhar/legion/tools/bazelci/github"
	"github.com/sjawhar/legion/tools/bazelci/results"
)

const (
	// dailyPrefix names the artifact each attempt of .github/workflows/ci-test-daily.yaml
	// publishes: its collection under collection/ and its outputs under reading/.
	dailyPrefix = "ci-test-daily-"
	// earlierName is a reading's first attempt's artifact: only a first attempt collects.
	earlierName   = dailyPrefix + "1"
	collectionDir = "collection"
	reportPrefix  = "ci-results-"
	// reportAttempts are the run attempts whose ci-results-<attempt> reports discovery lists by
	// name. It finds a run by them or by its legs; a run's later attempts' reports it takes from
	// the run's own artifact list.
	reportAttempts = 5
	// legsPerJob is how many legs of each test job discovery lists by name: ci.yaml runs at most
	// 12, 15 and 7 (.github/ci-notes/ci-job-targets.md, "The job layout").
	legsPerJob = 16
	// memberLimit bounds one member read from a downloaded archive.
	memberLimit = 2 << 30
)

// producerStart is the start of the first UTC day from which every run of ci.yaml on main
// publishes its ci-results reports. An interval that ends by then is recorded as before the
// producer and no source of it is read. The zero time says no producer has merged: every interval
// is before it. The pull request that adds the producer sets it.
var producerStart time.Time

// legNames are the leg artifacts by which discovery finds the runs that published results: every
// leg of each of ci.yaml's three test jobs, so a re-run of any leg is found.
var legNames = func() []string {
	var names []string
	for _, job := range []string{"test-arm64", "test-x86_64", "test-browser"} {
		for leg := 1; leg <= legsPerJob; leg++ {
			names = append(names, fmt.Sprintf("%s%s-%d", legPrefix, job, leg))
		}
	}
	return names
}()

// inPopulation says the reading reads the run's results: a pull-request run, a merge group, the
// schedule, and a dispatch of main, of a merge bot's staging or merge-group ref, or of the train.
func inPopulation(r gh.Run) bool {
	switch r.Event {
	case "pull_request", "merge_group", "schedule":
		return true
	case "workflow_dispatch":
		return r.HeadBranch == "main" || strings.HasPrefix(r.HeadBranch, "automation/merge-bot/") ||
			strings.HasPrefix(r.HeadBranch, "gh-readonly-queue/main/") || strings.HasPrefix(r.HeadBranch, "force-march/")
	}
	return false
}

// fork says the artifact's run came from another repository than the one it ran in.
func fork(a gh.Artifact) bool { return a.WorkflowRun.HeadRepositoryID != a.WorkflowRun.RepositoryID }

// runInventory is a run as GitHub's API names it now, with every artifact it holds.
type runInventory struct {
	run       *gh.Run
	artifacts []gh.Artifact
}

// collector reads intervals of ci.yaml's results through the REST API. A diagnosis reads named
// runs whatever their event, and all their legs. producer is producerStart, which a test sets.
type collector struct {
	client      *gh.Client
	repository  string
	scratch     string
	diagnostic  bool
	producer    time.Time
	inventories map[int64]runInventory
	jobs        map[int64][]gh.Job
}

func newCollector(client *gh.Client, repository, scratch string) *collector {
	return &collector{client: client, repository: repository, scratch: scratch, producer: producerStart,
		inventories: map[int64]runInventory{}, jobs: map[int64][]gh.Job{}}
}

// collect writes into out the collection of the reading whose cutoff is until, and returns its
// record. With runs, it reads those runs alone into one interval, a diagnosis. It writes what it
// read whatever stopped it, so a reading cut at its deadline publishes its progress and names
// what it left unread.
func (co *collector) collect(ctx context.Context, rec collectionRecord, runs []int64, out string) (collectionRecord, error) {
	until := rec.Until
	rec.Schema, rec.Repository, rec.Since, rec.Diagnostic = intervalSchema, co.repository, until.Add(-24*time.Hour), len(runs) > 0
	rec.Commits, rec.Own, rec.Problems = []string{}, []string{}, []string{}
	var intervals []loadedInterval
	if len(runs) > 0 {
		co.diagnostic = true
		iv := newInterval(co.repository, rec.Since, until)
		for _, id := range runs {
			iv.Catalog.add(catalogSource{ID: sourceID(kindRun, id), Kind: kindRun, Run: id})
		}
		iv.Catalog.Discovery = true
		co.process(ctx, &iv)
		intervals = append(intervals, iv)
		rec.Own = append(rec.Own, stamp(until))
	} else {
		earlier, err := co.client.NamedArtifacts(ctx, earlierName, until.Add(-(readingDays+1)*24*time.Hour))
		if err != nil {
			fmt.Fprintf(os.Stderr, "ci-test-results collect: earlier readings could not be listed, so each interval is read from its sources: %v\n", err)
		}
		earlier = slices.DeleteFunc(earlier, func(a gh.Artifact) bool { return a.Expired || fork(a) || a.WorkflowRun.HeadBranch != "main" })
		cache := map[int64]map[string]loadedInterval{}
		for k := range readingDays {
			to := until.Add(-time.Duration(k) * 24 * time.Hour)
			from := to.Add(-24 * time.Hour)
			if co.producer.IsZero() || !to.After(co.producer) {
				intervals = append(intervals, beforeProducer(co.repository, from, to))
				continue
			}
			held, ok := co.earlierInterval(ctx, earlier, cache, to)
			if ok && held.Record.Complete && k > 0 {
				intervals = append(intervals, held)
				continue
			}
			iv := newInterval(co.repository, from, to)
			if ok && held.Catalog != nil {
				// Resume: keep what the earlier reading read, and retry what it left unread and could
				// read later.
				iv = held
				iv.Record.Unread = slices.DeleteFunc(slices.Clone(iv.Record.Unread), func(u unreadSource) bool { return !u.Final && u.Source != "" })
			}
			if !iv.Catalog.Discovery {
				co.discover(ctx, &iv)
			}
			co.process(ctx, &iv)
			intervals = append(intervals, iv)
			rec.Own = append(rec.Own, stamp(to))
		}
	}
	if commits, err := co.client.BranchCommits(ctx, "main", until.Add(-readingDays*24*time.Hour), until); err != nil {
		rec.Problems = append(rec.Problems, fmt.Sprintf("the commits of main could not be listed: %v", err))
	} else {
		rec.Commits = commits
	}
	rec.Readings = co.client.Readings()
	if rec.Readings == nil {
		rec.Readings = []gh.RateReading{}
	}
	rec.Complete = len(rec.Problems) == 0 && !slices.ContainsFunc(intervals, func(iv loadedInterval) bool { return !iv.complete() })
	return rec, writeCollection(out, &rec, intervals)
}

// earlierInterval is the interval ending to from the newest earlier reading on main that holds it
// complete, else from the newest that holds it at all.
func (co *collector) earlierInterval(ctx context.Context, earlier []gh.Artifact, cache map[int64]map[string]loadedInterval, to time.Time) (loadedInterval, bool) {
	var partial *loadedInterval
	for _, a := range earlier {
		held, ok := cache[a.ID]
		if !ok {
			held = co.readDaily(ctx, a)
			cache[a.ID] = held
		}
		iv, ok := held[stamp(to)]
		if !ok || iv.Record.Repository != co.repository {
			continue
		}
		if iv.Record.Origin == 0 {
			iv.Record.Origin = a.WorkflowRun.ID
		}
		if iv.Record.Complete {
			return iv, true
		}
		if partial == nil {
			partial = &iv
		}
	}
	if partial != nil {
		return *partial, true
	}
	return loadedInterval{}, false
}

// readDaily reads the whole intervals an earlier reading's artifact holds under collection/; one it
// cannot read, or that is no whole reading of its catalog, it holds none of.
func (co *collector) readDaily(ctx context.Context, a gh.Artifact) map[string]loadedInterval {
	held := map[string]loadedInterval{}
	dir, err := os.MkdirTemp(co.scratch, "daily-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "ci-test-results collect: %v\n", err)
		return held
	}
	defer os.RemoveAll(dir)
	err = co.withArchive(ctx, a, func(z *zip.Reader) error {
		for _, f := range z.File {
			parts := strings.Split(f.Name, "/")
			if len(parts) != 4 || parts[0] != collectionDir || parts[1] != intervalsDir || path.Clean(f.Name) != f.Name ||
				(parts[3] != intervalFile && parts[3] != rowsFile && parts[3] != catalogFile) {
				continue
			}
			data, err := readMember(f)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Join(dir, parts[2]), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, parts[2], parts[3]), data, 0o644); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "ci-test-results collect: the earlier reading %s (%d) of run %d is not read: %v\n", a.Name, a.ID, a.WorkflowRun.ID, err)
		return held
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return held
	}
	for _, e := range entries {
		iv, err := loadInterval(filepath.Join(dir, e.Name()))
		if err == nil && stamp(iv.Record.Until) == e.Name() && len(iv.faults()) == 0 {
			held[e.Name()] = iv
		}
	}
	return held
}

// withArchive downloads the artifact into the scratch directory, hands its archive to read, and
// deletes the download.
func (co *collector) withArchive(ctx context.Context, a gh.Artifact, read func(*zip.Reader) error) error {
	f, err := os.CreateTemp(co.scratch, "artifact-*.zip")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	defer os.Remove(name)
	if err := co.client.Download(ctx, a, name); err != nil {
		return err
	}
	z, err := zip.OpenReader(name)
	if err != nil {
		return err
	}
	defer z.Close()
	return read(&z.Reader)
}

func readMember(f *zip.File) ([]byte, error) {
	if f.UncompressedSize64 > memberLimit {
		return nil, fmt.Errorf("%s holds %d bytes, more than %d", f.Name, f.UncompressedSize64, memberLimit)
	}
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, memberLimit))
}

// extract writes each regular file of the archive under dir as data, refusing a member whose path
// leaves dir.
func extract(z *zip.Reader, dir string) error {
	for _, f := range z.File {
		if strings.HasSuffix(f.Name, "/") {
			continue
		}
		if !f.Mode().IsRegular() {
			return fmt.Errorf("the archive's %s is no regular file", f.Name)
		}
		if path.IsAbs(f.Name) || path.Clean(f.Name) != f.Name || f.Name == ".." || strings.HasPrefix(f.Name, "../") {
			return fmt.Errorf("the archive's %s leaves its directory", f.Name)
		}
		data, err := readMember(f)
		if err != nil {
			return err
		}
		name := filepath.Join(dir, filepath.FromSlash(f.Name))
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(name, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// discover lists the interval's runs into its catalog: each run, of this repository, that published
// a leg artifact or a ci-results report in it. A listing that fails stops discovery, which the next
// reading of the interval finishes.
func (co *collector) discover(ctx context.Context, iv *loadedInterval) {
	from, to := iv.Record.From, iv.Record.Until
	names := slices.Clone(legNames)
	for attempt := 1; attempt <= reportAttempts; attempt++ {
		names = append(names, reportPrefix+strconv.Itoa(attempt))
	}
	runs := map[int64]bool{}
	for _, name := range names {
		listed, err := co.client.NamedArtifacts(ctx, name, from)
		if err != nil {
			iv.Record.Unread = append(iv.Record.Unread, unreadSource{Source: discoverySource, Reason: fmt.Sprintf("discovery stopped: %v", err)})
			return
		}
		for _, a := range listed {
			if !fork(a) && !a.CreatedAt.Before(from) && a.CreatedAt.Before(to) {
				runs[a.WorkflowRun.ID] = true
			}
		}
	}
	for _, run := range slices.Sorted(maps.Keys(runs)) {
		iv.Catalog.add(catalogSource{ID: sourceID(kindRun, run), Kind: kindRun, Run: run})
	}
	iv.Catalog.Discovery = true
}

// unread names the catalog source unread.
func (iv *loadedInterval) unread(s catalogSource, final bool, reason string) {
	u := unreadSource{Source: s.ID, Run: s.Run, Attempt: s.Attempt, Final: final, Reason: reason}
	if s.Artifact != nil {
		u.Artifact = identityOf(*s.Artifact)
	}
	iv.Record.Unread = append(iv.Record.Unread, u)
}

// inWindow says the artifact was published in the interval; a diagnosis reads every one.
func (co *collector) inWindow(iv *loadedInterval, a gh.Artifact) bool {
	return co.diagnostic || (!a.CreatedAt.Before(iv.Record.From) && a.CreatedAt.Before(iv.Record.Until))
}

// process reads each catalog source the interval has not read, resolved or named unread. Resolving
// a run catalogs its reports and legs, and reading a report can catalog legs, which it then reads.
// Once ctx ends it reads nothing more and names each source left unread.
func (co *collector) process(ctx context.Context, iv *loadedInterval) {
	handled := iv.processed()
	for _, u := range iv.Record.Unread {
		handled[u.Source] = true
	}
	for i := 0; i < len(iv.Catalog.Sources); i++ {
		s := iv.Catalog.Sources[i]
		if handled[s.ID] {
			continue
		}
		handled[s.ID] = true
		if err := ctx.Err(); err != nil {
			iv.unread(s, false, fmt.Sprintf("the reading stopped before it read this source: %v", err))
			continue
		}
		switch s.Kind {
		case kindRun:
			co.resolveRun(ctx, iv, s)
		case kindReport:
			co.readReport(ctx, iv, s)
		case kindLeg:
			co.readLeg(ctx, iv, s)
		}
	}
}

// inventory is the run as GitHub's API names it now and its every artifact, read once a reading.
func (co *collector) inventory(ctx context.Context, id int64) (runInventory, error) {
	if inv, ok := co.inventories[id]; ok {
		return inv, nil
	}
	run, err := co.client.Run(ctx, id)
	if err != nil {
		return runInventory{}, err
	}
	artifacts, err := co.client.Artifacts(ctx, id)
	if err != nil {
		return runInventory{}, err
	}
	inv := runInventory{run: run, artifacts: artifacts}
	co.inventories[id] = inv
	return inv, nil
}

// reportAttempt is the attempt a ci-results-<attempt> artifact's name gives.
func reportAttempt(name string) (int, bool) {
	attempt, err := strconv.Atoi(strings.TrimPrefix(name, reportPrefix))
	return attempt, strings.HasPrefix(name, reportPrefix) && err == nil && attempt > 0
}

// resolveRun resolves a run that published results in the interval: one still running is unread,
// and one outside the reading's population has none to read. Otherwise it catalogs every
// ci-results report of the run published in the interval, of any attempt, and, to read from its
// original, each leg artifact published in the interval after the run's newest report, which no
// report can hold.
func (co *collector) resolveRun(ctx context.Context, iv *loadedInterval, s catalogSource) {
	inv, err := co.inventory(ctx, s.Run)
	if err != nil {
		iv.unread(s, false, fmt.Sprintf("its run could not be read: %v", err))
		return
	}
	run := inv.run
	resolved := func(outcome string) {
		iv.Record.Runs = append(iv.Record.Runs, resolvedRun{Run: s.Run, Attempt: run.RunAttempt, Outcome: outcome})
	}
	switch {
	case run.Status != "completed":
		iv.unread(s, false, fmt.Sprintf("the run is %s", run.Status))
		return
	case !co.diagnostic && (run.Fork() || !inPopulation(*run)):
		resolved(fmt.Sprintf("not of the reading's population: %s of %s", run.Event, run.HeadBranch))
		return
	}
	var newestReport time.Time
	for _, a := range inv.artifacts {
		if _, ok := reportAttempt(a.Name); ok && a.CreatedAt.After(newestReport) {
			newestReport = a.CreatedAt
		}
	}
	reports, legs := 0, 0
	for _, a := range inv.artifacts {
		if !co.inWindow(iv, a) {
			continue
		}
		if attempt, ok := reportAttempt(a.Name); ok {
			iv.Catalog.add(catalogSource{ID: sourceID(kindReport, a.ID), Kind: kindReport, Run: s.Run, Attempt: attempt, Artifact: &a})
			reports++
		} else if strings.HasPrefix(a.Name, legPrefix) && newestReport.Before(a.CreatedAt) {
			iv.Catalog.add(catalogSource{ID: sourceID(kindLeg, a.ID), Kind: kindLeg, Run: s.Run, Attempt: run.RunAttempt, Artifact: &a})
			legs++
		}
	}
	resolved(fmt.Sprintf("attempt %d: %d report(s) cataloged, and %d leg(s) that no report can hold", run.RunAttempt, reports, legs))
}

// reportPart is one report.json and rows.jsonl of a ci-results archive: at its root, or in the
// directory of each ci-rows-<job>-<leg> artifact that ci-ok's merge step put in it.
type reportPart struct {
	report *resultReport
	rows   []sourceRow
	hasRow bool
}

// readReport reads one ci-results report into the interval. Each part must agree with GitHub's
// API (reconcile); its rows that the reading keeps are stamped with the report and take their leg
// artifact's identity from the API. Each leg of the run published before the report that no part
// declares, and each leg a part could not read, is cataloged to read from its original. A report
// that cannot be read whole, or that the API contradicts, is superseded by its run's original legs.
func (co *collector) readReport(ctx context.Context, iv *loadedInterval, s catalogSource) {
	a := *s.Artifact
	inv, err := co.inventory(ctx, s.Run)
	if err != nil {
		iv.unread(s, false, fmt.Sprintf("its run could not be read: %v", err))
		return
	}
	if a.Expired {
		co.supersede(iv, s, inv, "the report expired")
		return
	}
	parts := map[string]*reportPart{}
	var corrupt error
	err = co.withArchive(ctx, a, func(z *zip.Reader) error {
		for _, f := range z.File {
			dir, base := path.Split(f.Name)
			if (base != reportFile && base != rowsFile) || strings.Count(dir, "/") > 1 || path.Clean(f.Name) != f.Name {
				continue
			}
			data, err := readMember(f)
			if err != nil {
				return err
			}
			p := parts[dir]
			if p == nil {
				p = &reportPart{}
				parts[dir] = p
			}
			if base == reportFile {
				var r resultReport
				if err := decodeStrict(data, &r); err != nil {
					corrupt = fmt.Errorf("%s%s: %w", dir, reportFile, err)
					return nil
				}
				p.report = &r
			} else if p.rows, err = decodeRows(bytes.NewReader(data)); err != nil {
				corrupt = fmt.Errorf("%s%s: %w", dir, rowsFile, err)
				return nil
			} else {
				p.hasRow = true
			}
		}
		return nil
	})
	if err != nil {
		iv.unread(s, false, fmt.Sprintf("the report could not be downloaded: %v", err))
		return
	}
	if corrupt == nil && len(parts) == 0 {
		corrupt = fmt.Errorf("the archive holds no %s", reportFile)
	}
	var identities map[int64]artifactIdentity
	if corrupt == nil {
		identities, corrupt = reconcile(parts, a, s.Attempt, inv)
	}
	if corrupt != nil {
		co.supersede(iv, s, inv, corrupt.Error())
		return
	}
	id := identityOf(a)
	iv.Record.Reports = append(iv.Record.Reports, id)
	declared := map[int64]bool{}
	for _, dir := range slices.Sorted(maps.Keys(parts)) {
		p := parts[dir]
		for _, src := range p.report.Sources {
			declared[src.Artifact.ID] = true
		}
		for _, u := range p.report.Unread {
			if u.Artifact.ID != 0 {
				declared[u.Artifact.ID] = true
			}
			if !u.Final && u.Artifact.ID != 0 {
				co.catalogLeg(iv, inv, u.Artifact, u.Attempt)
				continue
			}
			iv.Record.Unread = append(iv.Record.Unread, u)
		}
		for _, r := range p.rows {
			if kept(r) {
				r.Report, r.Artifact = &id, identities[r.Artifact.ID]
				iv.Rows = append(iv.Rows, r)
			}
		}
	}
	for _, l := range inv.artifacts {
		if strings.HasPrefix(l.Name, legPrefix) && !l.CreatedAt.After(a.CreatedAt) && !declared[l.ID] {
			iv.Catalog.add(catalogSource{ID: sourceID(kindLeg, l.ID), Kind: kindLeg, Run: s.Run, Attempt: s.Attempt, Artifact: &l})
		}
	}
}

// catalogLeg catalogs a leg a report named unread, to read from its original: the run's artifact of
// that id, or the report's own identity of it, which reading it then names gone.
func (co *collector) catalogLeg(iv *loadedInterval, inv runInventory, leg artifactIdentity, attempt int) {
	a := gh.Artifact{ID: leg.ID, Name: leg.Name, Digest: leg.Digest, CreatedAt: leg.CreatedAt}
	if i := slices.IndexFunc(inv.artifacts, func(o gh.Artifact) bool { return o.ID == leg.ID }); i >= 0 {
		a = inv.artifacts[i]
	}
	iv.Catalog.add(catalogSource{ID: sourceID(kindLeg, a.ID), Kind: kindLeg, Run: inv.run.ID, Attempt: attempt, Artifact: &a})
}

// supersede sets the report aside for its run's original legs published by the time it was: each is
// cataloged to read. With no such leg left, the report is unread.
func (co *collector) supersede(iv *loadedInterval, s catalogSource, inv runInventory, reason string) {
	legs := 0
	for _, l := range inv.artifacts {
		if strings.HasPrefix(l.Name, legPrefix) && !l.CreatedAt.After(s.Artifact.CreatedAt) {
			iv.Catalog.add(catalogSource{ID: sourceID(kindLeg, l.ID), Kind: kindLeg, Run: s.Run, Attempt: s.Attempt, Artifact: &l})
			legs++
		}
	}
	if legs == 0 {
		iv.unread(s, true, fmt.Sprintf("%s, and no original leg of it remains", reason))
		return
	}
	iv.Record.Superseded = append(iv.Record.Superseded, supersededReport{Artifact: identityOf(*s.Artifact),
		Reason: fmt.Sprintf("%s: its run's %d leg(s) are read from their originals", reason, legs)})
}

// reconcile holds each part of the report to GitHub's API and to its own inventory: its run is the
// API's run of the artifact (repository, head, ref, event, workflow), its attempt is no later than
// the one the artifact's name gives, nor that the run's last; each source it declares is an
// artifact of the run with the same name and digest, or one that a later attempt replaced; and each
// row is of a declared source, of that source's job and of one of its invocations. It returns the
// API's identity of each declared source.
func reconcile(parts map[string]*reportPart, a gh.Artifact, attempt int, inv runInventory) (map[int64]artifactIdentity, error) {
	run := inv.run
	head := ""
	if run.HeadRepository != nil {
		head = run.HeadRepository.FullName
	}
	ids := map[int64]artifactIdentity{}
	for _, dir := range slices.Sorted(maps.Keys(parts)) {
		p := parts[dir]
		if p.report == nil || !p.hasRow {
			return nil, fmt.Errorf("%s holds no pair of %s and %s", strings.TrimSuffix(dir, "/"), reportFile, rowsFile)
		}
		r := p.report
		if r.Schema != reportSchema {
			return nil, fmt.Errorf("%sreport schema %d, and this reader reads %d", dir, r.Schema, reportSchema)
		}
		if a.WorkflowRun.ID != run.ID || r.Run.ID != run.ID || r.Run.Repository != run.Repository.FullName || r.Run.HeadRepository != head ||
			r.Run.HeadSHA != run.HeadSHA || r.Run.HeadBranch != run.HeadBranch || r.Run.Event != run.Event || r.Run.Workflow != run.Path ||
			r.Run.Workflow != workflowCI || r.Run.Attempt < 1 || r.Run.Attempt > attempt || attempt > run.RunAttempt {
			return nil, fmt.Errorf("%sthe report names run %d attempt %d (%s, %s at %s of %s, %s), and GitHub's API names run %d to attempt %d (%s, %s at %s of %s, %s) for %s",
				dir, r.Run.ID, r.Run.Attempt, r.Run.Event, r.Run.HeadBranch, r.Run.HeadSHA, r.Run.HeadRepository, r.Run.Workflow,
				run.ID, run.RunAttempt, run.Event, run.HeadBranch, run.HeadSHA, head, run.Path, a.Name)
		}
		if len(p.rows) > 0 && len(r.Sources) == 0 {
			return nil, fmt.Errorf("%sthe report holds %d row(s) and declares no source", dir, len(p.rows))
		}
		sources := map[int64]reportSource{}
		for _, src := range r.Sources {
			id, err := reconcileArtifact(src.Artifact, a.CreatedAt, inv)
			if err != nil {
				return nil, fmt.Errorf("%s%w", dir, err)
			}
			ids[src.Artifact.ID], sources[src.Artifact.ID] = id, src
		}
		for _, row := range p.rows {
			src, ok := sources[row.Artifact.ID]
			switch {
			case !ok:
				return nil, fmt.Errorf("%sa row of %s is of artifact %d, which the report declares no source of", dir, row.Target, row.Artifact.ID)
			case row.Run != r.Run:
				return nil, fmt.Errorf("%sa row of %s names run %d attempt %d, another than its report's", dir, row.Target, row.Run.ID, row.Run.Attempt)
			case row.Artifact != src.Artifact || !reflect.DeepEqual(row.Job, src.Job):
				return nil, fmt.Errorf("%sa row of %s names artifact %s and job %s, and its source declares %s and %s", dir, row.Target, row.Artifact.Name, row.Job.Token, src.Artifact.Name, src.Job.Token)
			case !slices.ContainsFunc(src.Invocations, func(i invocationIdentity) bool { return reflect.DeepEqual(i, row.Invocation) }):
				return nil, fmt.Errorf("%sa row of %s is of invocation %s %s, which its source %s does not declare", dir, row.Target, row.Invocation.Run, row.Invocation.UUID, src.Artifact.Name)
			}
		}
	}
	return ids, nil
}

// reconcileArtifact is the API's identity of a source a report declares: the run's artifact of
// that id, with the same name and digest. One the run no longer holds keeps the report's identity
// only where a later attempt replaced it (an artifact of its name published after the report) and
// the report says it was published before itself.
func reconcileArtifact(recorded artifactIdentity, reportCreated time.Time, inv runInventory) (artifactIdentity, error) {
	if i := slices.IndexFunc(inv.artifacts, func(o gh.Artifact) bool { return o.ID == recorded.ID }); i >= 0 {
		api := inv.artifacts[i]
		if api.Name != recorded.Name || api.Digest != recorded.Digest {
			return artifactIdentity{}, fmt.Errorf("the report's source %s (%d, %s) is %s (%s) in GitHub's API", recorded.Name, recorded.ID, recorded.Digest, api.Name, api.Digest)
		}
		return identityOf(api), nil
	}
	replaced := slices.ContainsFunc(inv.artifacts, func(o gh.Artifact) bool { return o.Name == recorded.Name && o.CreatedAt.After(reportCreated) })
	if replaced && !recorded.CreatedAt.IsZero() && !recorded.CreatedAt.After(reportCreated) {
		return recorded, nil
	}
	return artifactIdentity{}, fmt.Errorf("the report's source %s (%d) is not an artifact of its run, nor one a later attempt replaced", recorded.Name, recorded.ID)
}

// legMetadata is what buildReport needs of the run to read one of its legs: the run's last attempt
// and its jobs.
func (co *collector) legMetadata(ctx context.Context, inv runInventory) (reportMetadata, error) {
	run := inv.run
	jobs, ok := co.jobs[run.ID]
	if !ok {
		var err error
		if jobs, err = co.client.Jobs(ctx, run.ID, run.RunAttempt); err != nil {
			return reportMetadata{}, err
		}
		co.jobs[run.ID] = jobs
	}
	head := ""
	if run.HeadRepository != nil {
		head = run.HeadRepository.FullName
	}
	return reportMetadata{Run: runIdentity{ID: run.ID, Attempt: run.RunAttempt, Repository: run.Repository.FullName, HeadRepository: head,
		HeadSHA: run.HeadSHA, HeadBranch: run.HeadBranch, Event: run.Event, Workflow: run.Path}, Artifacts: inv.artifacts, Jobs: jobs}, nil
}

// readLeg reads one leg artifact from its original into the interval, as the run's report job
// would have: its rows, and the invocations it could not read. A leg whose every invocation left
// build events and no compact execution log was made without the producer: it holds no row to
// read, and the run records that.
func (co *collector) readLeg(ctx context.Context, iv *loadedInterval, s catalogSource) {
	inv, err := co.inventory(ctx, s.Run)
	if err != nil {
		iv.unread(s, false, fmt.Sprintf("its run could not be read: %v", err))
		return
	}
	i := slices.IndexFunc(inv.artifacts, func(a gh.Artifact) bool { return a.ID == s.Artifact.ID })
	switch {
	case i < 0:
		iv.unread(s, true, "its run no longer lists the artifact: a later attempt replaced it")
		return
	case inv.artifacts[i].Expired:
		iv.unread(s, true, "the artifact expired")
		return
	}
	a := inv.artifacts[i]
	meta, err := co.legMetadata(ctx, inv)
	if err != nil {
		iv.unread(s, false, fmt.Sprintf("its run's jobs could not be read: %v", err))
		return
	}
	dir, err := os.MkdirTemp(co.scratch, "leg-")
	if err != nil {
		iv.unread(s, false, err.Error())
		return
	}
	defer os.RemoveAll(dir)
	if err := co.withArchive(ctx, a, func(z *zip.Reader) error { return extract(z, filepath.Join(dir, a.Name)) }); err != nil {
		iv.unread(s, false, fmt.Sprintf("the artifact could not be read: %v", err))
		return
	}
	meta.Artifacts = []gh.Artifact{a}
	report, rows, err := buildReport(dir, meta)
	if err != nil {
		iv.unread(s, false, err.Error())
		return
	}
	iv.Record.Legs = append(iv.Record.Legs, identityOf(a))
	if len(report.Sources) == 0 && len(report.Unread) > 0 && !slices.ContainsFunc(report.Unread, func(u unreadSource) bool { return !u.NoLog }) {
		iv.Record.Runs = append(iv.Record.Runs, resolvedRun{Run: s.Run, Attempt: s.Attempt,
			Outcome: fmt.Sprintf("%s holds build events and no compact execution log: made without the producer", a.Name)})
		return
	}
	iv.Record.Unread = append(iv.Record.Unread, report.Unread...)
	for _, r := range rows {
		if kept(r) {
			iv.Rows = append(iv.Rows, r)
		}
	}
}

// kept says the reading keeps the row: every executed row, and every row a remote or disk cache
// served that holds its logged spawn's key, of any event: a served row binds a key to main where
// its run's head is a commit of main, and analyze never takes one as a witness.
func kept(r sourceRow) bool {
	switch r.Source {
	case results.SourceExecuted:
		return true
	case results.SourceRemoteCache:
		return r.Keyed()
	}
	return false
}

// collectCommand is `collect [--since <UTC>] [--until <UTC>] [--run <id>]... [--deadline
// <duration>] [--replay <dir>] --out <dir>`. It reads with GITHUB_TOKEN the repository
// GITHUB_REPOSITORY names, or, with --replay, only the recorded answers of dir. --until is a
// day's start in UTC, no later than now, today's by default, and --since the day before it. A
// re-run attempt (GITHUB_RUN_ATTEMPT above 1) collects nothing. It exits 1 when the collection is
// incomplete, after writing it.
func collectCommand(ctx context.Context, args []string) (int, error) {
	flags := flag.NewFlagSet("collect", flag.ContinueOnError)
	sinceFlag := flags.String("since", "", "the new interval's start, 24 hours before --until (RFC 3339)")
	untilFlag := flags.String("until", "", "the reading's cutoff, a day's start in UTC (RFC 3339)")
	out := flags.String("out", "", "the collection directory to write")
	deadline := flags.Duration("deadline", 0, "how long the reading may read before it stops")
	replayDir := flags.String("replay", "", "read GitHub only from the recorded answers of this directory (github.ReplayName), with no network or token")
	var runs runIDs
	flags.Var(&runs, "run", "a run whose results alone to read, as a diagnosis (repeatable)")
	if err := flags.Parse(args); err != nil {
		return 2, err
	}
	repository := os.Getenv("GITHUB_REPOSITORY")
	if *out == "" || flags.NArg() != 0 || repository == "" {
		return 2, errors.New("collect takes --out, and reads GITHUB_REPOSITORY and GITHUB_TOKEN")
	}
	now := time.Now().UTC()
	until := now.Truncate(24 * time.Hour)
	if *untilFlag != "" {
		t, err := time.Parse(time.RFC3339, *untilFlag)
		if err != nil {
			return 2, fmt.Errorf("--until: %w", err)
		}
		if !t.Equal(t.Truncate(24*time.Hour)) || t.After(now) {
			return 2, fmt.Errorf("--until %s is no day's start in UTC no later than now", *untilFlag)
		}
		until = t.UTC()
	}
	if *sinceFlag != "" {
		t, err := time.Parse(time.RFC3339, *sinceFlag)
		if err != nil || !t.Equal(until.Add(-24*time.Hour)) {
			return 2, fmt.Errorf("--since %s is not 24 hours before the cutoff %s: a reading collects one day", *sinceFlag, until.Format(time.RFC3339))
		}
	}
	rec := collectionRecord{Schema: intervalSchema, Repository: repository, Since: until.Add(-24 * time.Hour), Until: until,
		Commits: []string{}, Own: []string{}, Readings: []gh.RateReading{}, Problems: []string{}}
	rec.Run, _ = strconv.ParseInt(os.Getenv("GITHUB_RUN_ID"), 10, 64)
	rec.Attempt, _ = strconv.Atoi(os.Getenv("GITHUB_RUN_ATTEMPT"))
	if rec.Attempt > 1 {
		rec.Problems = append(rec.Problems, fmt.Sprintf("attempt %d of run %d is a re-run, and only a run's first attempt collects: dispatch .github/workflows/ci-test-daily.yaml on main for a new reading", rec.Attempt, rec.Run))
		if err := writeCollection(*out, &rec, nil); err != nil {
			return 1, err
		}
		fmt.Println("ci-test-results collect:", rec.Problems[0])
		return 1, nil
	}
	if *deadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *deadline)
		defer cancel()
	}
	scratch, err := os.MkdirTemp("", "ci-test-results-collect-")
	if err != nil {
		return 1, err
	}
	defer os.RemoveAll(scratch)
	client := gh.NewClient(gh.DefaultAPI(), repository, os.Getenv("GITHUB_TOKEN"))
	if *replayDir != "" {
		client = gh.NewReplayClient(*replayDir, repository)
	}
	co := newCollector(client, repository, scratch)
	rec, err = co.collect(ctx, rec, runs, *out)
	if err != nil {
		return 1, err
	}
	for _, r := range rec.Readings {
		warning := ""
		if r.Low() {
			warning = "::warning::"
		}
		fmt.Printf("%sci-test-results collect: rate headers, hour %s: lowest remaining %d of %d, %d call(s)\n", warning, r.Hour.Format(time.RFC3339), r.Lowest, r.Limit, r.Calls)
	}
	if !rec.Complete {
		for _, p := range rec.Problems {
			fmt.Println("ci-test-results collect:", p)
		}
		fmt.Println("ci-test-results collect: the collection is incomplete; analyze --incomplete publishes its progress")
		return 1, nil
	}
	return 0, nil
}

type runIDs []int64

func (r *runIDs) String() string { return fmt.Sprint(*r) }

func (r *runIDs) Set(value string) error {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 {
		return fmt.Errorf("%q is no run id", value)
	}
	*r = append(*r, id)
	return nil
}

// publishedReport is a report directory and the time it is taken to have been published.
type publishedReport struct {
	dir       string
	published time.Time
}

// assemble makes a collection offline from report directories, each in the interval of the seven
// ending at until that its publication time falls in, as a report artifact numbered by its place:
// every interval discovered whole, and each its own.
func assemble(until time.Time, repository string, commits []string, reports []publishedReport, out string) error {
	rec := collectionRecord{Schema: intervalSchema, Repository: repository, Since: until.Add(-24 * time.Hour), Until: until, Commits: commits,
		Own: []string{}, Readings: []gh.RateReading{}, Problems: []string{}}
	intervals := make([]loadedInterval, readingDays)
	for k := range intervals {
		to := until.Add(-time.Duration(k) * 24 * time.Hour)
		intervals[k] = newInterval(repository, to.Add(-24*time.Hour), to)
		intervals[k].Catalog.Discovery = true
	}
	for i, p := range reports {
		k := int(until.Sub(p.published) / (24 * time.Hour))
		if !p.published.Before(until) || k >= readingDays {
			return fmt.Errorf("the report %s is published at %s, outside the seven days before %s", p.dir, p.published.Format(time.RFC3339), until.Format(time.RFC3339))
		}
		report, err := readReport(p.dir)
		if err != nil {
			return err
		}
		rows, err := readRows(p.dir)
		if err != nil {
			return err
		}
		a := gh.Artifact{ID: int64(i + 1), Name: reportPrefix + strconv.Itoa(report.Run.Attempt), CreatedAt: p.published}
		a.WorkflowRun.ID, a.WorkflowRun.HeadSHA, a.WorkflowRun.HeadBranch = report.Run.ID, report.Run.HeadSHA, report.Run.HeadBranch
		id := identityOf(a)
		iv := &intervals[k]
		iv.Catalog.add(catalogSource{ID: sourceID(kindReport, a.ID), Kind: kindReport, Run: report.Run.ID, Attempt: report.Run.Attempt, Artifact: &a})
		iv.Record.Reports = append(iv.Record.Reports, id)
		iv.Record.Unread = append(iv.Record.Unread, report.Unread...)
		for _, r := range rows {
			if kept(r) {
				r.Report = &id
				iv.Rows = append(iv.Rows, r)
			}
		}
	}
	for _, iv := range intervals {
		rec.Own = append(rec.Own, stamp(iv.Record.Until))
	}
	rec.Complete = !slices.ContainsFunc(intervals, func(iv loadedInterval) bool { return !iv.complete() })
	return writeCollection(out, &rec, intervals)
}

// assembleCommand is `assemble --until <UTC> --commit <sha>... --report <dir>=<published RFC 3339>...
// --out <dir>`: a collection of reports, read offline.
func assembleCommand(args []string) (int, error) {
	flags := flag.NewFlagSet("assemble", flag.ContinueOnError)
	untilFlag := flags.String("until", "", "the cutoff (RFC 3339)")
	out := flags.String("out", "", "the collection directory to write")
	repository := flags.String("repository", "cybermonklabs/legion", "the repository the reports are of")
	var commits, reports stringValues
	flags.Var(&commits, "commit", "a commit GitHub lists on main (repeatable)")
	flags.Var(&reports, "report", "a report directory and the time it was published, <dir>=<RFC 3339> (repeatable)")
	if err := flags.Parse(args); err != nil {
		return 2, err
	}
	until, err := time.Parse(time.RFC3339, *untilFlag)
	if err != nil || *out == "" || flags.NArg() != 0 {
		return 2, errors.New("assemble takes --until, --out and its --report and --commit values")
	}
	var published []publishedReport
	for _, r := range reports {
		dir, at, ok := strings.Cut(r, "=")
		t, err := time.Parse(time.RFC3339, at)
		if !ok || err != nil {
			return 2, fmt.Errorf("--report %q is no <dir>=<RFC 3339>", r)
		}
		published = append(published, publishedReport{dir: dir, published: t.UTC()})
	}
	if commits == nil {
		commits = stringValues{}
	}
	if err := assemble(until.UTC(), *repository, commits, published, *out); err != nil {
		return 1, err
	}
	return 0, nil
}

type stringValues []string

func (s *stringValues) String() string { return strings.Join(*s, ",") }

func (s *stringValues) Set(value string) error {
	*s = append(*s, value)
	return nil
}
