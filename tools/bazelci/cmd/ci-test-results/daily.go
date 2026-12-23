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
	// reportAttempts is the last run attempt whose ci-results-<attempt> report discovery lists by
	// name. It rests on an operating contract: GitHub's Actions limits page says "A workflow run can
	// be re-run a maximum of 50 times", so a run has at most 51 attempts. GitHub Support can raise
	// that limit, so a discovered run of a later attempt leaves its day incomplete (admitRun).
	reportAttempts = 51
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
// schedule, the merge bot's staging push, and a dispatch of main, of a merge bot's staging or
// merge-group ref, or of the train.
func inPopulation(r gh.Run) bool {
	switch r.Event {
	case "pull_request", "merge_group", "schedule":
		return true
	case "push":
		return strings.HasPrefix(r.HeadBranch, "automation/merge-bot/")
	case "workflow_dispatch":
		return r.HeadBranch == "main" || strings.HasPrefix(r.HeadBranch, "automation/merge-bot/") ||
			strings.HasPrefix(r.HeadBranch, "gh-readonly-queue/main/") || strings.HasPrefix(r.HeadBranch, "force-march/")
	}
	return false
}

// fork says the artifact's run came from another repository than the one it ran in.
func fork(a gh.Artifact) bool { return a.WorkflowRun.HeadRepositoryID != a.WorkflowRun.RepositoryID }

// runInventory is a run as GitHub's API names it now: every artifact it holds and the jobs of every
// attempt, each list held to GitHub's count.
type runInventory struct {
	run       *gh.Run
	artifacts []gh.Artifact
	jobs      []gh.Job
}

// legJob is the job that uploaded the leg artifact: the job of its name (bazel-bep-<job>-<leg> is
// uploaded by "<job> (<leg>)") whose time on its runner holds the artifact's publication.
func (inv runInventory) legJob(a gh.Artifact) (gh.Job, bool) {
	name := jobName(strings.TrimPrefix(a.Name, legPrefix))
	for _, j := range inv.jobs {
		if j.Name == name && !a.CreatedAt.Before(j.StartedAt) && (j.CompletedAt.IsZero() || !a.CreatedAt.After(j.CompletedAt)) {
			return j, true
		}
	}
	return gh.Job{}, false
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
}

func newCollector(client *gh.Client, repository, scratch string) *collector {
	return &collector{client: client, repository: repository, scratch: scratch, producer: producerStart, inventories: map[int64]runInventory{}}
}

// collect writes into out the collection of the reading whose cutoff is until, and returns its
// record. With runs, it reads those runs alone into one interval, a diagnosis. It reads the
// sources of each of its own intervals, then settles each run they admitted, so a run's owed legs
// (settleRun) can be held by a report any interval of the collection read. It writes what it read
// whatever stopped it, so a reading cut at its deadline publishes its progress and names what it
// left unread.
func (co *collector) collect(ctx context.Context, rec collectionRecord, runs []int64, out string) (collectionRecord, error) {
	until := rec.Until
	rec.Schema, rec.Repository, rec.Since, rec.Diagnostic = intervalSchema, co.repository, until.Add(-24*time.Hour), len(runs) > 0
	rec.Commits, rec.Own, rec.Problems = []string{}, []string{}, []string{}
	var intervals []loadedInterval
	var own []int
	if len(runs) > 0 {
		co.diagnostic = true
		iv := newInterval(co.repository, rec.Since, until)
		for _, id := range runs {
			iv.Catalog.add(catalogSource{ID: sourceID(kindRun, id), Kind: kindRun, Run: id})
		}
		iv.Catalog.Discovery = true
		intervals, own = append(intervals, iv), append(own, 0)
	} else {
		earlier, err := co.client.NamedArtifacts(ctx, earlierName, until.Add(-(readingDays+1)*24*time.Hour))
		if err != nil {
			fmt.Fprintf(os.Stderr, "ci-test-results collect: earlier readings could not be listed, so each interval is read from its sources: %v\n", err)
		}
		readings := slices.DeleteFunc(earlier.Artifacts, func(a gh.Artifact) bool { return a.Expired || fork(a) || a.WorkflowRun.HeadBranch != "main" })
		cache := map[int64]map[string]loadedInterval{}
		for k := range readingDays {
			to := until.Add(-time.Duration(k) * 24 * time.Hour)
			from := to.Add(-24 * time.Hour)
			if co.producer.IsZero() || !to.After(co.producer) {
				intervals = append(intervals, beforeProducer(co.repository, from, to))
				continue
			}
			held, ok := co.earlierInterval(ctx, readings, cache, to)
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
			intervals, own = append(intervals, iv), append(own, len(intervals))
		}
	}
	held := func(job int64) bool {
		return slices.ContainsFunc(intervals, func(iv loadedInterval) bool {
			return slices.ContainsFunc(iv.Record.Held, func(h heldSource) bool { return h.Job == job && iv.readHeld(h) })
		})
	}
	// pending is why a run's owed legs cannot be settled yet: a day whose discovery is unfinished
	// may hold a report of it, and a report of it some day left unread may hold one of its legs.
	pending := func(run int64) string {
		for _, iv := range intervals {
			if iv.Catalog != nil && !iv.Catalog.Discovery {
				return fmt.Sprintf("the discovery of the day ending %s is unfinished, and a report it has not found may hold a leg the run owes", stamp(iv.Record.Until))
			}
			if slices.ContainsFunc(iv.Record.Unread, func(u unreadSource) bool {
				return !u.Final && u.Run == run && strings.HasPrefix(u.Source, kindReport+":")
			}) {
				return "a report of its run is unread, so the legs it owes wait for the reading that reads it"
			}
		}
		return ""
	}
	admitted := map[int][]catalogSource{}
	for _, i := range slices.Backward(own) {
		iv := &intervals[i]
		if !iv.Catalog.Discovery {
			co.discover(ctx, iv)
		}
		admitted[i] = co.process(ctx, iv)
	}
	for _, i := range slices.Backward(own) {
		co.settle(ctx, &intervals[i], admitted[i], held, pending)
	}
	for _, i := range own {
		rec.Own = append(rec.Own, stamp(intervals[i].Record.Until))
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
	if first, ok := co.client.First(); ok {
		rec.FirstRate = &first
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

// discover catalogs the interval's sources as the name listings find them: each ci-results report
// and leg artifact of this repository's runs published in the interval, and each run one of them
// names. A listing that fails stops discovery, which the next reading of the interval finishes; the
// sources found stay in the catalog and are read. Listings that saw more disorder than
// github.ListingDisorderLimit leave discovery unfinished too.
func (co *collector) discover(ctx context.Context, iv *loadedInterval) {
	from, to := iv.Record.From, iv.Record.Until
	names := slices.Clone(legNames)
	for attempt := 1; attempt <= reportAttempts; attempt++ {
		names = append(names, reportPrefix+strconv.Itoa(attempt))
	}
	var worst time.Duration
	defer func() { iv.Record.ListingDisorderSeconds = int64((worst + time.Second - 1) / time.Second) }()
	for _, name := range names {
		listed, err := co.client.NamedArtifacts(ctx, name, from)
		worst = max(worst, listed.Disorder)
		if err != nil {
			iv.Record.Unread = append(iv.Record.Unread, unreadSource{Source: discoverySource, Reason: fmt.Sprintf("discovery stopped: %v", err)})
			return
		}
		for _, a := range listed.Artifacts {
			if !fork(a) && !a.CreatedAt.Before(from) && a.CreatedAt.Before(to) {
				iv.catalogArtifact(a)
			}
		}
	}
	if worst > gh.ListingDisorderLimit {
		iv.Record.Unread = append(iv.Record.Unread, unreadSource{Source: discoverySource,
			Reason: fmt.Sprintf("a name listing gave an artifact %s newer than one on an earlier page, more than the %s its margin is held to", worst, gh.ListingDisorderLimit)})
		return
	}
	iv.Catalog.Discovery = true
}

// catalogArtifact catalogs a report or leg artifact, and the run it names.
func (iv *loadedInterval) catalogArtifact(a gh.Artifact) {
	run := a.WorkflowRun.ID
	iv.Catalog.add(catalogSource{ID: sourceID(kindRun, run), Kind: kindRun, Run: run})
	if attempt, ok := reportAttempt(a.Name); ok {
		iv.Catalog.add(catalogSource{ID: sourceID(kindReport, a.ID), Kind: kindReport, Run: run, Attempt: attempt, Artifact: new(observeArtifact(&a))})
	} else if strings.HasPrefix(a.Name, legPrefix) {
		iv.Catalog.add(catalogSource{ID: sourceID(kindLeg, a.ID), Kind: kindLeg, Run: run, Artifact: new(observeArtifact(&a))})
	}
}

// unread names the catalog source unread.
func (iv *loadedInterval) unread(s catalogSource, final bool, reason string) {
	u := unreadSource{Source: s.ID, Run: s.Run, Attempt: s.Attempt, Final: final, Reason: reason}
	if s.Artifact != nil {
		u.Artifact = identityOf(s.Artifact.artifact())
	}
	iv.Record.Unread = append(iv.Record.Unread, u)
}

// ordinaryStep is the step of a test leg that runs its tests: ci.yaml's &ordinary, which
// .github/scripts/ci-leg.test.sh also reads by its name.
const ordinaryStep = "Run this leg's ordinary bazel test"

// owesLeg says the job is a leg of one of ci.yaml's test jobs, of the legs discovery finds, that
// owes a leg artifact: its ordinary step ran, so the leg wrote its evidence, which its upload step
// keeps. A leg owes none when GitHub lists that step as skipped or cancelled, or when the job
// started no step. A job that ran steps but lists no step of that name owes its leg, so a reader
// that does not know a job's steps fails closed.
func owesLeg(j gh.Job) bool {
	if !slices.ContainsFunc(legNames, func(n string) bool { return jobName(strings.TrimPrefix(n, legPrefix)) == j.Name }) {
		return false
	}
	if i := slices.IndexFunc(j.Steps, func(s gh.Step) bool { return s.Name == ordinaryStep }); i >= 0 {
		return j.Steps[i].Conclusion != "skipped" && j.Steps[i].Conclusion != "cancelled"
	}
	return slices.ContainsFunc(j.Steps, func(s gh.Step) bool {
		return s.Status == "in_progress" || (s.Status == "completed" && s.Conclusion != "skipped")
	})
}

// process reads each catalog source the interval has not read, resolved or named unread: first
// each run's inventory (admitRun), which says whether the reading reads its results; then each
// report; then each leg that no report the interval read holds with its id and digest. It returns
// the runs it admitted, which settle resolves once every interval's sources are read. Once ctx
// ends it reads nothing more and names each source left unread.
func (co *collector) process(ctx context.Context, iv *loadedInterval) []catalogSource {
	handled := iv.processed()
	skip := map[int64]string{}
	for _, u := range iv.Record.Unread {
		handled[u.Source] = true
		if strings.HasPrefix(u.Source, kindRun+":") {
			skip[u.Run] = "its run is unread"
		}
	}
	for _, r := range iv.Record.Runs {
		if r.Excluded {
			skip[r.Run] = ""
		}
	}
	stopped := func(s catalogSource) bool { return iv.stopped(ctx, s) }
	var admitted []catalogSource
	for _, s := range slices.Clone(iv.Catalog.Sources) {
		if s.Kind != kindRun || handled[s.ID] {
			continue
		}
		handled[s.ID] = true
		switch {
		case stopped(s):
			skip[s.Run] = "its run is unread"
		case co.admitRun(ctx, iv, s, skip):
			admitted = append(admitted, s)
		}
	}
	for _, kind := range []string{kindReport, kindLeg} {
		for _, s := range iv.Catalog.Sources {
			if s.Kind != kind || handled[s.ID] {
				continue
			}
			handled[s.ID] = true
			if reason, ok := skip[s.Run]; ok {
				if reason != "" {
					iv.unread(s, false, reason)
				}
				continue
			}
			switch {
			case kind == kindLeg && iv.holds(s.Artifact.artifact()):
			case stopped(s):
			case kind == kindReport:
				co.readReport(ctx, iv, s)
			default:
				co.readLeg(ctx, iv, s)
			}
		}
	}
	return admitted
}

// stopped names the source unread when ctx has ended.
func (iv *loadedInterval) stopped(ctx context.Context, s catalogSource) bool {
	if err := ctx.Err(); err != nil {
		iv.unread(s, false, fmt.Sprintf("the reading stopped before it read this source: %v", err))
		return true
	}
	return false
}

// settle resolves each run the interval admitted with the legs it owes (settleRun), after every
// interval of the collection read its sources, so held, a report read in any of them, can hold
// one. A run that pending gives a reason for (an unfinished discovery, or a report of it left
// unread that a later reading can read) is left unread itself: the next reading settles it.
func (co *collector) settle(ctx context.Context, iv *loadedInterval, admitted []catalogSource, held func(job int64) bool, pending func(run int64) string) {
	for _, s := range admitted {
		if iv.stopped(ctx, s) {
			continue
		}
		if reason := pending(s.Run); reason != "" {
			iv.unread(s, false, reason)
			continue
		}
		co.settleRun(iv, s, held)
	}
}

// inventory is the run as GitHub's API names it now, its every artifact and the jobs of its every
// attempt, read once a reading.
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
	jobs, err := co.client.AllJobs(ctx, id)
	if err != nil {
		return runInventory{}, err
	}
	inv := runInventory{run: run, artifacts: artifacts, jobs: jobs}
	co.inventories[id] = inv
	return inv, nil
}

// reportAttempt is the attempt a ci-results-<attempt> artifact's name gives.
func reportAttempt(name string) (int, bool) {
	attempt, err := strconv.Atoi(strings.TrimPrefix(name, reportPrefix))
	return attempt, strings.HasPrefix(name, reportPrefix) && err == nil && attempt > 0
}

// admitRun reads the run's inventory and says whether the interval reads its sources. A run whose
// inventory cannot be read, one still running, and one of an attempt above reportAttempts (whose
// later reports discovery cannot list) are unread, with their sources. One outside the reading's
// population is excluded: none of its sources is read. skip takes the run of each source not read
// and why; an excluded run's has no reason. A diagnosis catalogs each report and leg of the run.
func (co *collector) admitRun(ctx context.Context, iv *loadedInterval, s catalogSource, skip map[int64]string) bool {
	unread := func(final bool, reason string) bool {
		iv.unread(s, final, reason)
		skip[s.Run] = "its run is unread"
		return false
	}
	inv, err := co.inventory(ctx, s.Run)
	if err != nil {
		return unread(false, fmt.Sprintf("its run could not be read: %v", err))
	}
	run := inv.run
	switch {
	case run.Status != "completed":
		return unread(false, fmt.Sprintf("the run is %s", run.Status))
	case !co.diagnostic && (run.Fork() || !inPopulation(*run)):
		// The outcome names no branch: a branch can carry private identifiers, and an excluded run
		// has no row whose witness needs its ref.
		outcome := "not of the reading's population: a " + run.Event + " run"
		if run.Fork() {
			outcome = "not of the reading's population: a fork's " + run.Event + " run"
		}
		iv.Record.Runs = append(iv.Record.Runs, resolvedRun{Run: s.Run, Attempt: run.RunAttempt, Excluded: true, Outcome: outcome})
		skip[s.Run] = ""
		return false
	case run.RunAttempt > reportAttempts:
		return unread(true, fmt.Sprintf("its run_attempt %d is above %d, the attempts GitHub's limit of 50 re-runs allows, so discovery lists none of its reports after ci-results-%d",
			run.RunAttempt, reportAttempts, reportAttempts))
	}
	if co.diagnostic {
		for _, a := range inv.artifacts {
			iv.catalogArtifact(a)
		}
	}
	return true
}

// settleRun resolves an admitted run with the legs its jobs owe: each leg job of any attempt that
// owes a leg (owesLeg) must have uploaded an artifact the run still lists, or one a report read in
// the collection holds. Any other is unread for good: a later attempt's artifact of its name
// replaced its own, or its upload failed, and no report holds its results.
func (co *collector) settleRun(iv *loadedInterval, s catalogSource, held func(job int64) bool) {
	inv := co.inventories[s.Run]
	uploaded := map[int64]bool{}
	for _, a := range inv.artifacts {
		if j, ok := inv.legJob(a); ok && strings.HasPrefix(a.Name, legPrefix) {
			uploaded[j.ID] = true
		}
	}
	owed, missing := 0, 0
	for _, j := range inv.jobs {
		if !owesLeg(j) {
			continue
		}
		owed++
		if uploaded[j.ID] || held(j.ID) {
			continue
		}
		missing++
		iv.Record.Unread = append(iv.Record.Unread, unreadSource{Run: s.Run, Attempt: j.RunAttempt, Final: true,
			Reason: fmt.Sprintf("job %d, %s of attempt %d, owes a leg, and its run lists no artifact it uploaded and no report read holds one", j.ID, j.Name, j.RunAttempt)})
	}
	iv.Record.Runs = append(iv.Record.Runs, resolvedRun{Run: s.Run, Attempt: inv.run.RunAttempt,
		Outcome: fmt.Sprintf("%d leg job(s) of its %d attempt(s) owe a leg; %d of them no listed artifact and no report read holds", owed, inv.run.RunAttempt, missing)})
}

// reportPart is one report.json and rows.jsonl of a ci-results archive: at its root, or in the
// directory of each ci-rows-<job>-<leg> artifact that ci-ok's merge step put in it.
type reportPart struct {
	report *resultReport
	rows   []sourceRow
	hasRow bool
}

// readReport reads one ci-results report into the interval: each source a part declares that is
// the run's artifact of that id and digest, uploaded by the API's job of that id, name and attempt
// (reconcile), is held, and the report's rows that the reading keeps are stamped with the report
// and take their leg's and job's identities from the API. A report that cannot be read whole, or
// that the API contradicts, is set aside and holds nothing, so its legs are read from their
// originals. One that cannot be downloaded now is unread.
func (co *collector) readReport(ctx context.Context, iv *loadedInterval, s catalogSource) {
	a := s.Artifact.artifact()
	setAside := func(reason string) {
		iv.Record.Superseded = append(iv.Record.Superseded, supersededReport{Artifact: identityOf(a), Reason: reason})
	}
	inv, err := co.inventory(ctx, s.Run)
	if err != nil {
		iv.unread(s, false, fmt.Sprintf("its run could not be read: %v", err))
		return
	}
	if a.Expired {
		setAside("the report expired")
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
	var held reconciled
	if corrupt == nil {
		held, corrupt = reconcile(parts, a, s.Attempt, inv)
	}
	if corrupt != nil {
		setAside(corrupt.Error())
		return
	}
	id := identityOf(a)
	iv.Record.Reports = append(iv.Record.Reports, id)
	for _, artifact := range slices.Sorted(maps.Keys(held.artifacts)) {
		iv.Record.Held = append(iv.Record.Held, heldSource{Report: a.ID, Artifact: held.artifacts[artifact], Job: held.jobs[artifact].ID})
	}
	for _, dir := range slices.Sorted(maps.Keys(parts)) {
		p := parts[dir]
		for _, u := range p.report.Unread {
			// A leg the part could not read is no leg it holds: its interval reads it from its
			// original. An invocation it read and could not decode is evidence the reading lacks.
			if !u.Final && u.Artifact.ID != 0 {
				continue
			}
			iv.Record.Unread = append(iv.Record.Unread, u)
		}
		for _, r := range p.rows {
			if kept(r) {
				r.Report, r.Artifact, r.Job = &id, held.artifacts[r.Artifact.ID], held.jobs[r.Artifact.ID]
				iv.Rows = append(iv.Rows, r)
			}
		}
	}
}

// reconciled is what a report's sources are in GitHub's API: each declared leg's identity and its
// job's, by artifact id.
type reconciled struct {
	artifacts map[int64]artifactIdentity
	jobs      map[int64]jobIdentity
}

// reconcile holds each part of the report to GitHub's API. Its run is the API's run of the
// artifact (repository, head, ref, event, workflow), and its attempt no later than the one the
// artifact's name gives, nor than the run's last. Each source it declares names the job token its
// artifact's name gives; its job is the API's job of that id, of that token's name and of the
// part's attempt; and its artifact is the run's artifact of that id, name and digest, published
// while that job ran, or, one the run no longer lists, one a later attempt replaced, published
// while that job ran and before the report. Each row is of a declared source, as the source
// declares it, and of one of its invocations.
func reconcile(parts map[string]*reportPart, a gh.Artifact, attempt int, inv runInventory) (reconciled, error) {
	run := inv.run
	head := ""
	if run.HeadRepository != nil {
		head = run.HeadRepository.FullName
	}
	held := reconciled{artifacts: map[int64]artifactIdentity{}, jobs: map[int64]jobIdentity{}}
	for _, dir := range slices.Sorted(maps.Keys(parts)) {
		p := parts[dir]
		if p.report == nil || !p.hasRow {
			return reconciled{}, fmt.Errorf("%s holds no pair of %s and %s", strings.TrimSuffix(dir, "/"), reportFile, rowsFile)
		}
		r := p.report
		if r.Schema != reportSchema {
			return reconciled{}, fmt.Errorf("%sreport schema %d, and this reader reads %d", dir, r.Schema, reportSchema)
		}
		if a.WorkflowRun.ID != run.ID || r.Run.ID != run.ID || r.Run.Repository != run.Repository.FullName || r.Run.HeadRepository != head ||
			r.Run.HeadSHA != run.HeadSHA || r.Run.HeadBranch != run.HeadBranch || r.Run.Event != run.Event || r.Run.Workflow != run.Path ||
			r.Run.Workflow != workflowCI || r.Run.Attempt < 1 || r.Run.Attempt > attempt || attempt > run.RunAttempt {
			// The reason names no branch: interval.json and the reading's manifest keep it.
			return reconciled{}, fmt.Errorf("%sthe report names run %d attempt %d (%s at %s of %s, %s), and GitHub's API names run %d to attempt %d (%s at %s of %s, %s) for %s",
				dir, r.Run.ID, r.Run.Attempt, r.Run.Event, r.Run.HeadSHA, r.Run.HeadRepository, r.Run.Workflow,
				run.ID, run.RunAttempt, run.Event, run.HeadSHA, head, run.Path, a.Name)
		}
		if len(p.rows) > 0 && len(r.Sources) == 0 {
			return reconciled{}, fmt.Errorf("%sthe report holds %d row(s) and declares no source", dir, len(p.rows))
		}
		sources := map[int64]reportSource{}
		for _, src := range r.Sources {
			token, ok := strings.CutPrefix(src.Artifact.Name, legPrefix)
			if !ok || src.Job.Token != token {
				return reconciled{}, fmt.Errorf("%sthe source %s declares the job token %q, and its name gives %q", dir, src.Artifact.Name, src.Job.Token, token)
			}
			i := slices.IndexFunc(inv.jobs, func(j gh.Job) bool { return j.ID == src.Job.ID })
			if i < 0 || inv.jobs[i].Name != jobName(token) || inv.jobs[i].Name != src.Job.Name || inv.jobs[i].RunAttempt != r.Run.Attempt {
				return reconciled{}, fmt.Errorf("%sthe source %s declares job %d (%s) of attempt %d, which GitHub's API does not name of run %d", dir, src.Artifact.Name, src.Job.ID, src.Job.Name, r.Run.Attempt, run.ID)
			}
			j := inv.jobs[i]
			id, err := reconcileArtifact(src.Artifact, a.CreatedAt, j, inv)
			if err != nil {
				return reconciled{}, fmt.Errorf("%s%w", dir, err)
			}
			held.artifacts[src.Artifact.ID], held.jobs[src.Artifact.ID], sources[src.Artifact.ID] = id,
				jobIdentity{Token: token, ID: j.ID, Name: j.Name, RunnerName: j.RunnerName, Labels: j.Labels}, src
		}
		for _, row := range p.rows {
			src, ok := sources[row.Artifact.ID]
			switch {
			case !ok:
				return reconciled{}, fmt.Errorf("%sa row of %s is of artifact %d, which the report declares no source of", dir, row.Target, row.Artifact.ID)
			case row.Run != r.Run:
				return reconciled{}, fmt.Errorf("%sa row of %s names run %d attempt %d, another than its report's", dir, row.Target, row.Run.ID, row.Run.Attempt)
			case row.Artifact != src.Artifact || !reflect.DeepEqual(row.Job, src.Job):
				return reconciled{}, fmt.Errorf("%sa row of %s names artifact %s and job %s, and its source declares %s and %s", dir, row.Target, row.Artifact.Name, row.Job.Token, src.Artifact.Name, src.Job.Token)
			case !slices.ContainsFunc(src.Invocations, func(i invocationIdentity) bool { return reflect.DeepEqual(i, row.Invocation) }):
				return reconciled{}, fmt.Errorf("%sa row of %s is of invocation %s %s, which its source %s does not declare", dir, row.Target, row.Invocation.Run, row.Invocation.UUID, src.Artifact.Name)
			}
		}
	}
	return held, nil
}

// ranIn says t is in the job's time on its runner.
func ranIn(t time.Time, j gh.Job) bool {
	return !t.Before(j.StartedAt) && (j.CompletedAt.IsZero() || !t.After(j.CompletedAt))
}

// reconcileArtifact is the API's identity of a source a report declares: the run's artifact of
// that id, with the same name and digest, published while its job ran. One the run no longer lists
// keeps the report's identity only where a later attempt replaced it (an artifact of its name
// published after the report) and the report says it was published while its job ran and before
// the report.
func reconcileArtifact(recorded artifactIdentity, reportCreated time.Time, j gh.Job, inv runInventory) (artifactIdentity, error) {
	if i := slices.IndexFunc(inv.artifacts, func(o gh.Artifact) bool { return o.ID == recorded.ID }); i >= 0 {
		api := inv.artifacts[i]
		if api.Name != recorded.Name || api.Digest != recorded.Digest || !ranIn(api.CreatedAt, j) {
			return artifactIdentity{}, fmt.Errorf("the report's source %s (%d, %s) is %s (%s, published %s) in GitHub's API, of job %d",
				recorded.Name, recorded.ID, recorded.Digest, api.Name, api.Digest, api.CreatedAt.Format(time.RFC3339), j.ID)
		}
		return identityOf(api), nil
	}
	replaced := slices.ContainsFunc(inv.artifacts, func(o gh.Artifact) bool { return o.Name == recorded.Name && o.CreatedAt.After(reportCreated) })
	if replaced && ranIn(recorded.CreatedAt, j) && !recorded.CreatedAt.After(reportCreated) {
		return recorded, nil
	}
	return artifactIdentity{}, fmt.Errorf("the report's source %s (%d) is not an artifact of its run, nor one a later attempt replaced", recorded.Name, recorded.ID)
}

// readLeg reads one leg artifact from its original into the interval, as the run's report job
// would have, for the job and attempt that uploaded it: its rows, and every invocation it could not
// read, which leaves the interval incomplete.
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
	j, ok := inv.legJob(a)
	if !ok {
		iv.unread(s, true, fmt.Sprintf("no job %q of its run ran when it was published", jobName(strings.TrimPrefix(a.Name, legPrefix))))
		return
	}
	run := inv.run
	head := ""
	if run.HeadRepository != nil {
		head = run.HeadRepository.FullName
	}
	meta := reportMetadata{Run: runIdentity{ID: run.ID, Attempt: j.RunAttempt, Repository: run.Repository.FullName, HeadRepository: head,
		HeadSHA: run.HeadSHA, HeadBranch: run.HeadBranch, Event: run.Event, Workflow: run.Path}, Artifacts: []gh.Artifact{a}, Jobs: []gh.Job{j}}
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
	report, rows, err := buildReport(dir, meta)
	if err != nil {
		iv.unread(s, false, err.Error())
		return
	}
	iv.Record.Legs = append(iv.Record.Legs, identityOf(a))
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
	if r := rec.FirstRate; r != nil {
		fmt.Printf("ci-test-results collect: the token's first answer, %s: limit %d an hour, %d remaining\n", r.At.Format(time.RFC3339), r.Limit, r.Remaining)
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
		a.WorkflowRun.ID, a.WorkflowRun.HeadSHA = report.Run.ID, report.Run.HeadSHA
		id := identityOf(a)
		iv := &intervals[k]
		iv.Catalog.add(catalogSource{ID: sourceID(kindReport, a.ID), Kind: kindReport, Run: report.Run.ID, Attempt: report.Run.Attempt, Artifact: new(observeArtifact(&a))})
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
