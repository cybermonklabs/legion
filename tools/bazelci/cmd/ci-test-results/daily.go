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
	// reportAttempts are the run attempts whose ci-results-<attempt> reports a reading lists.
	reportAttempts = 5
	// memberLimit bounds one member read from a downloaded archive.
	memberLimit = 2 << 30
)

// legNames are the leg artifacts by which a reading finds a run whose report it did not list:
// every tested run of ci.yaml has a first leg of one of its three test jobs.
var legNames = []string{"bazel-bep-test-arm64-1", "bazel-bep-test-x86_64-1", "bazel-bep-test-browser-1"}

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

// collector reads intervals of ci.yaml's results through the REST API. A diagnosis reads named
// runs whatever their event, and all their legs.
type collector struct {
	client     *gh.Client
	repository string
	scratch    string
	diagnostic bool
	metadata   map[int64]reportMetadata
}

func newCollector(client *gh.Client, repository, scratch string) *collector {
	return &collector{client: client, repository: repository, scratch: scratch, metadata: map[int64]reportMetadata{}}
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
		co.discoverRuns(ctx, &iv, runs)
		co.process(ctx, &iv, time.Time{})
		intervals = append(intervals, iv)
		rec.Own = append(rec.Own, stamp(until))
	} else if producer, err := co.producerStart(ctx, until); err != nil {
		rec.Problems = append(rec.Problems, fmt.Sprintf("discovery is unknown: the first %s1 report could not be listed: %v", reportPrefix, err))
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
			if !to.After(producer) {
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
				co.discover(ctx, &iv, producer)
			}
			co.process(ctx, &iv, producer)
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

// producerStart is when the repository's oldest ci-results-1 report was published: no run before
// it published a report. With none, it is the cutoff.
func (co *collector) producerStart(ctx context.Context, until time.Time) (time.Time, error) {
	a, ok, err := co.client.OldestNamedArtifact(ctx, reportPrefix+"1")
	if err != nil || !ok {
		return until, err
	}
	return a.CreatedAt, nil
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

// discover lists the interval's sources into its catalog: each ci-results report published in it,
// and each run that published a first leg in it and no report since. A listing that fails stops
// discovery, which the next reading of the interval finishes.
func (co *collector) discover(ctx context.Context, iv *loadedInterval, producer time.Time) {
	from, to := iv.Record.From, iv.Record.Until
	stop := func(err error) {
		iv.Record.Unread = append(iv.Record.Unread, unreadSource{Source: discoverySource, Reason: fmt.Sprintf("discovery stopped: %v", err)})
	}
	newestReport := map[int64]time.Time{}
	for attempt := 1; attempt <= reportAttempts; attempt++ {
		listed, err := co.client.NamedArtifacts(ctx, reportPrefix+strconv.Itoa(attempt), from)
		if err != nil {
			stop(err)
			return
		}
		for _, a := range listed {
			if fork(a) {
				continue
			}
			if a.CreatedAt.After(newestReport[a.WorkflowRun.ID]) {
				newestReport[a.WorkflowRun.ID] = a.CreatedAt
			}
			if !a.CreatedAt.Before(from) && a.CreatedAt.Before(to) {
				iv.Catalog.add(catalogSource{ID: sourceID(kindReport, a.ID), Kind: kindReport, Run: a.WorkflowRun.ID, Attempt: attempt, Artifact: &a})
			}
		}
	}
	newestLeg := map[int64]time.Time{}
	for _, name := range legNames {
		listed, err := co.client.NamedArtifacts(ctx, name, from)
		if err != nil {
			stop(err)
			return
		}
		for _, a := range listed {
			if fork(a) || a.CreatedAt.Before(from) || !a.CreatedAt.Before(to) || a.CreatedAt.Before(producer) {
				continue
			}
			if a.CreatedAt.After(newestLeg[a.WorkflowRun.ID]) {
				newestLeg[a.WorkflowRun.ID] = a.CreatedAt
			}
		}
	}
	for _, run := range slices.Sorted(maps.Keys(newestLeg)) {
		// A report published after the run's newest first leg is of the attempt that made it.
		if newestReport[run].Before(newestLeg[run]) {
			iv.Catalog.add(catalogSource{ID: sourceID(kindRun, run), Kind: kindRun, Run: run})
		}
	}
	iv.Catalog.Discovery = true
}

// discoverRuns catalogs the named runs' reports, and each named run that holds none.
func (co *collector) discoverRuns(ctx context.Context, iv *loadedInterval, runs []int64) {
	for _, id := range runs {
		listed, err := co.client.Artifacts(ctx, id)
		if err != nil {
			iv.Record.Unread = append(iv.Record.Unread, unreadSource{Source: discoverySource, Run: id, Reason: fmt.Sprintf("discovery stopped: %v", err)})
			return
		}
		found := false
		for _, a := range listed {
			attempt, err := strconv.Atoi(strings.TrimPrefix(a.Name, reportPrefix))
			if !strings.HasPrefix(a.Name, reportPrefix) || err != nil || fork(a) {
				continue
			}
			iv.Catalog.add(catalogSource{ID: sourceID(kindReport, a.ID), Kind: kindReport, Run: id, Attempt: attempt, Artifact: &a})
			found = true
		}
		if !found {
			iv.Catalog.add(catalogSource{ID: sourceID(kindRun, id), Kind: kindRun, Run: id})
		}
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

// process reads each catalog source the interval has not read, resolved or named unread. Reading a
// report or a run can catalog leg artifacts, which it then reads. Once ctx ends it reads nothing
// more and names each source left unread.
func (co *collector) process(ctx context.Context, iv *loadedInterval, producer time.Time) {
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
		case kindReport:
			co.readReport(ctx, iv, s)
		case kindLeg:
			co.readLeg(ctx, iv, s)
		case kindRun:
			co.resolveRun(ctx, iv, s, producer)
		}
	}
}

// reportPart is one report.json and rows.jsonl of a ci-results archive: at its root, or in the
// directory of each ci-rows-<job>-<leg> artifact that ci-ok's merge step put in it.
type reportPart struct {
	report *resultReport
	rows   []sourceRow
	hasRow bool
}

// readReport reads one ci-results report into the interval: each part's rows that the reading
// keeps, stamped with the report, and its unread sources, of which each leg artifact it could still
// read it catalogs to read from its original. A report it cannot decode, or that GitHub's listing
// contradicts, is unread, and its run's legs are read from their originals instead.
func (co *collector) readReport(ctx context.Context, iv *loadedInterval, s catalogSource) {
	a := *s.Artifact
	if a.Expired {
		iv.unread(s, true, "the report expired")
		return
	}
	parts := map[string]*reportPart{}
	var corrupt error
	err := co.withArchive(ctx, a, func(z *zip.Reader) error {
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
	for _, dir := range slices.Sorted(maps.Keys(parts)) {
		if p := parts[dir]; corrupt == nil && (p.report == nil || !p.hasRow) {
			corrupt = fmt.Errorf("%s holds no pair of %s and %s", strings.TrimSuffix(dir, "/"), reportFile, rowsFile)
		} else if corrupt == nil {
			corrupt = co.checkReport(*p.report, p.rows, a, s.Attempt)
		}
	}
	if corrupt != nil {
		if err := co.catalogLegs(ctx, iv, s.Run, s.Attempt, func(l gh.Artifact) bool { return !l.CreatedAt.After(a.CreatedAt) }); err != nil {
			iv.unread(s, false, fmt.Sprintf("the report is not read (%v), and its run's legs could not be listed: %v", corrupt, err))
			return
		}
		iv.unread(s, true, fmt.Sprintf("the report is not read, so its run's legs are read from their originals: %v", corrupt))
		return
	}
	id := identityOf(a)
	iv.Record.Reports = append(iv.Record.Reports, id)
	for _, dir := range slices.Sorted(maps.Keys(parts)) {
		p := parts[dir]
		for _, u := range p.report.Unread {
			if !u.Final && u.Artifact.ID != 0 {
				iv.Catalog.add(catalogSource{ID: sourceID(kindLeg, u.Artifact.ID), Kind: kindLeg, Run: u.Run, Attempt: u.Attempt,
					Artifact: &gh.Artifact{ID: u.Artifact.ID, Name: u.Artifact.Name, Digest: u.Artifact.Digest, CreatedAt: u.Artifact.CreatedAt}})
				continue
			}
			iv.Record.Unread = append(iv.Record.Unread, u)
		}
		for _, r := range p.rows {
			if kept(r) {
				r.Report = &id
				iv.Rows = append(iv.Rows, r)
			}
		}
	}
}

// catalogLegs catalogs, to read from their originals, the run's leg artifacts that keep admits.
func (co *collector) catalogLegs(ctx context.Context, iv *loadedInterval, run int64, attempt int, keep func(gh.Artifact) bool) error {
	listed, err := co.client.Artifacts(ctx, run)
	if err != nil {
		return err
	}
	for _, l := range listed {
		if strings.HasPrefix(l.Name, legPrefix) && keep(l) {
			iv.Catalog.add(catalogSource{ID: sourceID(kindLeg, l.ID), Kind: kindLeg, Run: run, Attempt: attempt, Artifact: &l})
		}
	}
	return nil
}

// resolveRun resolves a run whose legs published results in the interval and whose report the
// listings did not show: one still running is unread; one outside the reading's population, or
// made before the producer, has no results to read; one whose last attempt published a report is
// read with that report; and the legs of one whose last attempt published none are read from
// their originals.
func (co *collector) resolveRun(ctx context.Context, iv *loadedInterval, s catalogSource, producer time.Time) {
	run, err := co.client.Run(ctx, s.Run)
	if err != nil {
		iv.unread(s, false, fmt.Sprintf("its run could not be read: %v", err))
		return
	}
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
	case !co.diagnostic && run.CreatedAt.Before(producer):
		resolved("made before the producer's merge, so its legs hold no compact execution log")
		return
	}
	listed, err := co.client.Artifacts(ctx, s.Run)
	if err != nil {
		iv.unread(s, false, fmt.Sprintf("its artifacts could not be listed: %v", err))
		return
	}
	name := reportPrefix + strconv.Itoa(run.RunAttempt)
	if slices.ContainsFunc(listed, func(a gh.Artifact) bool { return a.Name == name }) {
		resolved(fmt.Sprintf("its last attempt's report %s is read in the interval it was published in", name))
		return
	}
	for _, l := range listed {
		if strings.HasPrefix(l.Name, legPrefix) && (co.diagnostic || (!l.CreatedAt.Before(iv.Record.From) && l.CreatedAt.Before(iv.Record.Until))) {
			iv.Catalog.add(catalogSource{ID: sourceID(kindLeg, l.ID), Kind: kindLeg, Run: s.Run, Attempt: run.RunAttempt, Artifact: &l})
		}
	}
	resolved(fmt.Sprintf("its attempt %d published no report (it concluded %s), so its legs are read from their originals", run.RunAttempt, run.Conclusion))
}

// runMetadata is the run's last attempt as the API names it, with its artifacts and jobs.
func (co *collector) runMetadata(ctx context.Context, id int64) (reportMetadata, error) {
	if meta, ok := co.metadata[id]; ok {
		return meta, nil
	}
	run, err := co.client.Run(ctx, id)
	if err != nil {
		return reportMetadata{}, err
	}
	meta, err := fetchMetadata(ctx, co.client, co.repository, id, run.RunAttempt)
	if err != nil {
		return reportMetadata{}, err
	}
	co.metadata[id] = meta
	return meta, nil
}

// readLeg reads one leg artifact from its original into the interval, as the run's report job
// would have: its rows, of the run's last attempt, and the invocations it could not read.
func (co *collector) readLeg(ctx context.Context, iv *loadedInterval, s catalogSource) {
	meta, err := co.runMetadata(ctx, s.Run)
	if err != nil {
		iv.unread(s, false, fmt.Sprintf("its run could not be read: %v", err))
		return
	}
	i := slices.IndexFunc(meta.Artifacts, func(a gh.Artifact) bool { return a.ID == s.Artifact.ID })
	switch {
	case i < 0:
		iv.unread(s, true, "its run no longer lists the artifact: a later attempt replaced it")
		return
	case meta.Artifacts[i].Expired:
		iv.unread(s, true, "the artifact expired")
		return
	}
	a := meta.Artifacts[i]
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
	one := meta
	one.Artifacts = []gh.Artifact{a}
	report, rows, err := buildReport(dir, one)
	if err != nil {
		iv.unread(s, false, err.Error())
		return
	}
	iv.Record.Legs = append(iv.Record.Legs, identityOf(a))
	for _, u := range report.Unread {
		u.Final = true
		iv.Record.Unread = append(iv.Record.Unread, u)
	}
	for _, r := range rows {
		if kept(r) {
			iv.Rows = append(iv.Rows, r)
		}
	}
}

// checkReport holds a report part to GitHub's API: its run is the artifact's, of this repository
// and of ci.yaml, its attempt is no later than the one the artifact's name gives (a leg that a
// re-run did not run again keeps its earlier attempt's rows), and each row names that run.
func (co *collector) checkReport(r resultReport, rows []sourceRow, a gh.Artifact, attempt int) error {
	if r.Schema != reportSchema {
		return fmt.Errorf("report schema %d, and this reader reads %d", r.Schema, reportSchema)
	}
	if r.Run.ID != a.WorkflowRun.ID || r.Run.HeadSHA != a.WorkflowRun.HeadSHA || r.Run.Attempt < 1 || r.Run.Attempt > attempt || r.Run.Repository != co.repository ||
		r.Run.HeadRepository != co.repository || r.Run.Workflow != workflowCI {
		return fmt.Errorf("the report names run %d attempt %d of %s at %s (%s), and GitHub lists the artifact for run %d attempt %d at %s",
			r.Run.ID, r.Run.Attempt, r.Run.Repository, r.Run.HeadSHA, r.Run.Workflow, a.WorkflowRun.ID, attempt, a.WorkflowRun.HeadSHA)
	}
	for _, row := range rows {
		if row.Run != r.Run {
			return fmt.Errorf("a row of %s names run %d attempt %d, another than its report's", row.Target, row.Run.ID, row.Run.Attempt)
		}
	}
	return nil
}

// kept says the reading keeps the row: every executed row, and a row a remote or disk cache served
// that holds its key, of a run that is no pull request's, whose head can be a commit of main.
func kept(r sourceRow) bool {
	switch r.Source {
	case results.SourceExecuted:
		return true
	case results.SourceRemoteCache:
		return r.Keyed() && r.Run.Event != pullRequestHead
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
