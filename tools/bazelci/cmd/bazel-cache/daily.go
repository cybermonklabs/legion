package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/bucket"
)

// The daily comparison. A run in the daily audit mode reads no cached result, so every test runs
// again; bazel-cache daily reads the build events and compact execution logs of a job's
// invocations of such a run, through the one reader of an invocation directory
// (bep.ReadInvocation) and the one failure rule (analyze) the upload reads a run's artifacts by.
// For each test spawn it computes the input key K (execlog's), lists the index rows of K, which
// are the executed results of earlier runs on the same inputs, takes each action digest D they
// name, reads the entry the cache holds for D, and compares that entry's status with the status
// the failure rule gives the daily run's spawn. The audit run's spawns record no digest (Bazel
// records none for a spawn that may neither read nor write a cache), so D comes from the index. It
// compares with the entry and not with the newest row: after D fails, the cache refuses each later
// pass for D, so the newest row can be a pass the cache never took.
//
// It prints one line for each comparison, and fails on any line but the first kind:
//
//	same <target> shard <n>: daily <status>, cached <status> for <D>
//	difference <target> shard <n>: daily <status>, cached <status> for <D>
//	missing comparison <target>: no executed row for key <K>
//	missing comparison <target>: no cache entry for <D>
//	missing comparison <target>: no daily result
//	missing comparison <target>: no input key: <why>
//	missing comparison of the invocation <directory>: <why>
//
// A row of the index is no cached pass: a D with no entry is a missing comparison. A build-only
// target has no test spawn and no comparison. It names each object through bucket.Namespace, takes
// D from each row's name (bucket.Namespace.IndexDigest, which takes none that is no SHA-256), and
// writes nothing: the upload reads the same run and records a failure for D where the daily run
// failed and the cache held a pass (upload.go, step 1).

// dailyOptions are the daily comparison's flags.
type dailyOptions struct {
	events   string
	bucket   bucketFlags
	event    string
	branch   string
	deadline time.Duration
	retry    bucket.Retry
	readers  int
}

func newDaily(stdout io.Writer) *cobra.Command {
	o := dailyOptions{retry: bucket.UploadRetry}
	cmd := &cobra.Command{
		Use:   "daily",
		Short: "Compare each test spawn of a daily audit-mode run with the entry the cache holds for its input key",
		Long: "Compare each test spawn of the job's invocations with the entry the cache holds for each action digest the index gives its input key, and fail on a difference or a missing comparison.\n" +
			"EVENTS is the job's results root, which holds one directory for each invocation of the job (each a results directory, bazel-cache bundle's, or the invocation's bep.json and execution-log.binpb.zst as Bazel left them on the runner) beside files such as the job's s3-requests.jsonl, which the comparison does not read; or EVENTS is one invocation's directory itself. " +
			"AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and AWS_SESSION_TOKEN, the reader role's session, which the daily step's own env takes from setup-bazel's outputs, sign the reads, and each request to the bucket is recorded into --request-record, as for upload.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			switch {
			case o.events == "" || o.bucket.missing():
				return usageError{errors.New("--events, --bucket, --region and --request-record are required")}
			case o.readers < 1:
				return usageError{fmt.Errorf("--readers %d: at least 1", o.readers)}
			}
			return o.compare(cmd.Context(), stdout)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.events, "events", "", "the job's results root, one directory for each invocation, each a results directory or an invocation's bep.json and execution-log.binpb.zst; or one invocation's directory")
	o.bucket.register(cmd, "bazel-cache-daily")
	// The namespace follows the run as the upload's does (namespaceOf): the job's own event and
	// branch, which GitHub sets in every job.
	f.StringVar(&o.event, "event", os.Getenv("GITHUB_EVENT_NAME"), "the run's event, which with --branch gives the namespace the comparison reads")
	f.StringVar(&o.branch, "branch", os.Getenv("GITHUB_REF_NAME"), "the run's branch: a dispatched run of a scratch/ branch reads the scratch/ namespace, every other run the shared one")
	f.DurationVar(&o.deadline, "deadline", 15*time.Minute, "the comparison's own time limit for its reads of the bucket")
	f.DurationVar(&o.retry.Initial, "retry-initial", o.retry.Initial, "the wait before a read's second try")
	f.DurationVar(&o.retry.Max, "retry-max", o.retry.Max, "the longest wait between two tries")
	f.DurationVar(&o.retry.TryTimeout, "try-timeout", o.retry.TryTimeout, "the time one try waits for the bucket's answer")
	// As many reads at once as the upload sends writes: a full run has thousands of test spawns,
	// each a list and a read of each entry.
	f.IntVar(&o.readers, "readers", 16, "the requests the comparison sends the bucket at once")
	for _, hidden := range []string{"retry-initial", "retry-max", "try-timeout", "readers"} {
		_ = f.MarkHidden(hidden)
	}
	return cmd
}

// dailyInvocation is what the comparison reads of one invocation of the job: each executed test
// spawn (the tries of --flaky_test_attempts are one), judged by the failure rule.
type dailyInvocation struct {
	name  string
	tests []*testGroup
	// untested are the targets its build events name as tested whose test never ran in it: one
	// that failed to build, or that Bazel halted before it ran.
	untested []string
	// problem says why the invocation cannot be read; it then has no test.
	problem string
}

// invocationDirs answers the directory itself where it holds bep.json, and otherwise each
// directory in it, one for each invocation of the job: a job's results root holds them beside its
// request record, a file, which no reader of invocations reads.
func invocationDirs(events string) ([]string, error) {
	if _, err := os.Stat(filepath.Join(events, "bep.json")); err == nil {
		return []string{events}, nil
	}
	entries, err := os.ReadDir(events)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, filepath.Join(events, e.Name()))
		}
	}
	if len(dirs) == 0 {
		return nil, fmt.Errorf("%s holds no bep.json and no directory of an invocation", events)
	}
	return dirs, nil
}

// readDailyInvocation reads one invocation directory through the one reader, which refuses a log
// cut short and a pair of two invocations, and judges each test spawn by the one failure rule, so
// a test the upload records as a failure, a Playwright row that failed and passed on its retry
// included, is a failure here too.
func readDailyInvocation(dir string) *dailyInvocation {
	inv := &dailyInvocation{name: filepath.Base(dir)}
	if _, err := os.Stat(filepath.Join(dir, "bep.json")); errors.Is(err, os.ErrNotExist) {
		inv.problem = "it holds no bep.json"
		return inv
	}
	a, err := bep.ReadInvocation(dir)
	if err != nil {
		inv.problem = err.Error()
		return inv
	}
	inv.tests = analyze(a).tests
	if err := a.Stream.Complete(); err != nil {
		inv.problem = err.Error()
	}
	if a.Stream.Started.Command != "test" {
		// Compiling a test in a build-only group does not request a test verdict.
		return inv
	}
	spawned := map[bep.ResultID]bool{}
	for _, g := range inv.tests {
		for _, id := range g.results {
			spawned[id] = true
		}
	}
	slices.SortFunc(inv.tests, func(a, b *testGroup) int {
		return cmp.Or(cmp.Compare(a.label, b.label), cmp.Compare(a.configuration, b.configuration),
			cmp.Compare(a.shard, b.shard), cmp.Compare(a.bazelRun, b.bazelRun))
	})
	untested := map[string]bool{}
	type configuredTest struct{ label, configuration string }
	results := map[configuredTest][]*bep.TestResult{}
	testLabels := map[string]bool{}
	for _, c := range a.Stream.Configured {
		if c.TestSize != "" {
			testLabels[c.Label] = true
		}
	}
	for i := range a.Stream.TestResults {
		r := &a.Stream.TestResults[i]
		testLabels[r.ID.Label] = true
		id := configuredTest{r.ID.Label, r.ID.Configuration}
		results[id] = append(results[id], r)
		if !spawned[r.ID] {
			untested[r.ID.Label] = true
		}
	}
	summaries := map[configuredTest]bool{}
	var populationErrors []string
	for _, s := range a.Stream.TestSummaries {
		id := configuredTest{s.Label, s.Configuration}
		testLabels[s.Label] = true
		if summaries[id] {
			populationErrors = append(populationErrors, fmt.Sprintf("%s configuration %s has duplicate summaries", s.Label, s.Configuration))
		}
		summaries[id] = true
		rs := results[id]
		if len(rs) == 0 {
			untested[s.Label] = true
		}
		if !verdictRecorded(s.OverallStatus) {
			untested[s.Label] = true
		}
		if len(rs) != int(s.TotalRunCount) {
			populationErrors = append(populationErrors, fmt.Sprintf("%s configuration %s has %d results, summary requires %d", s.Label, s.Configuration, len(rs), s.TotalRunCount))
		}
		runs, shards := max(1, s.RunCount), max(1, s.ShardCount)
		type attempts struct{ maximum, count int32 }
		seen := map[[2]int32]attempts{}
		for _, r := range rs {
			if r.ID.Run < 1 || r.ID.Run > runs || r.ID.Shard < 1 || r.ID.Shard > shards || r.ID.Attempt < 1 {
				populationErrors = append(populationErrors, fmt.Sprintf("%+v is outside its summary's run/shard/attempt population", r.ID))
				continue
			}
			key := [2]int32{r.ID.Run, r.ID.Shard}
			held := seen[key]
			held.maximum = max(held.maximum, r.ID.Attempt)
			held.count++
			seen[key] = held
		}
		if int64(len(seen)) != int64(runs)*int64(shards) {
			populationErrors = append(populationErrors, fmt.Sprintf("%s configuration %s has %d run/shard groups, summary requires %d", s.Label, s.Configuration, len(seen), int64(runs)*int64(shards)))
		}
		perRun := map[int32]int32{}
		for coordinates, tries := range seen {
			if tries.maximum != tries.count {
				populationErrors = append(populationErrors, fmt.Sprintf("%s configuration %s run %d shard %d has a missing retry attempt", s.Label, s.Configuration, coordinates[0], coordinates[1]))
			}
			perRun[coordinates[0]] = max(perRun[coordinates[0]], tries.maximum)
		}
		// Native attemptCount sums, for each run, the highest attempt count across shards.
		var attemptCount int64
		for _, count := range perRun {
			attemptCount += int64(count)
		}
		if attemptCount != int64(s.AttemptCount) {
			populationErrors = append(populationErrors, fmt.Sprintf("%s configuration %s has attempt count %d, summary requires %d", s.Label, s.Configuration, attemptCount, s.AttemptCount))
		}
	}
	for _, c := range a.Stream.Completed {
		if c.Aspect == "" && testLabels[c.Label] {
			id := configuredTest{c.Label, c.Configuration}
			if !c.Success || c.Aborted != nil || !summaries[id] {
				populationErrors = append(populationErrors, fmt.Sprintf("%s configuration %s has no successful completion and summary", c.Label, c.Configuration))
			}
		}
	}
	if len(populationErrors) > 0 {
		slices.Sort(populationErrors)
		if inv.problem != "" {
			populationErrors = append(populationErrors, inv.problem)
		}
		inv.problem = "incomplete configured test population: " + strings.Join(populationErrors, "; ")
	}
	inv.untested = slices.Sorted(maps.Keys(untested))
	return inv
}

// dailyKey is what the index answers for one input key: the digests its rows name.
type dailyKey struct {
	key     string
	digests map[string]bool
}

// dailyEntry is the cache's entry for one digest: its status, and whether the cache holds one.
type dailyEntry struct {
	digest string
	found  bool
	status string
}

// dailyComparison is one comparison's reads of the bucket.
type dailyComparison struct {
	lineLog
	b  bucket.Bucket
	ns bucket.Namespace

	keys    map[string]*dailyKey
	entries map[string]*dailyEntry
}

func (o dailyOptions) compare(ctx context.Context, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, o.deadline)
	defer cancel()
	dirs, err := invocationDirs(o.events)
	if err != nil {
		return fmt.Errorf("daily comparison: %w", err)
	}
	d := &dailyComparison{lineLog: lineLog{out: out}, ns: namespaceOf(o.event, o.branch)}
	d.logf("daily comparison in namespace %s of the %d invocations under %s", d.ns, len(dirs), o.events)
	invocations := make([]*dailyInvocation, len(dirs))
	var tests []*testGroup
	for i, dir := range dirs {
		invocations[i] = readDailyInvocation(dir)
		tests = append(tests, invocations[i].tests...)
	}
	b, closeRecord, err := openBucket(o.bucket)
	if err != nil {
		return fmt.Errorf("daily comparison: %w", err)
	}
	retry := o.retry
	retry.Log = d.logf
	d.b = bucket.WithRetry(b, retry)
	err = d.read(ctx, o.readers, tests)
	if err = errors.Join(err, closeRecord()); err != nil {
		return fmt.Errorf("daily comparison: %w", err)
	}
	differences, missing := 0, 0
	for _, inv := range invocations {
		differences, missing = d.report(inv, differences, missing)
	}
	if differences+missing > 0 {
		return fmt.Errorf("daily comparison of %d test spawns in %d invocations: differences: %d, missing comparisons: %d", len(tests), len(invocations), differences, missing)
	}
	d.logf("daily comparison of %d test spawns in %d invocations: no difference", len(tests), len(invocations))
	return nil
}

// read lists the index rows of each test's input key, takes the digest each row's name holds, and
// reads the entry of each digest, each step with at most readers requests at once. A test with no
// daily result or no input key has nothing to compare, so it reads nothing. It reads no row's
// bytes: a row's name is index/v1/<K>/<D>/<run>-<attempt>-<invocation>-<shard>.json, and the
// upload writes each row's name and bytes from the one input key and digest (writeRows), so a read
// of each row would learn nothing the listing does not give, at the cost of a GET for each run
// executed on the key and a third phase of reads between the lists and the entries.
func (d *dailyComparison) read(ctx context.Context, readers int, tests []*testGroup) error {
	d.keys = map[string]*dailyKey{}
	for _, t := range tests {
		if t.result() != "" && t.keyErr == nil && d.keys[t.key] == nil {
			d.keys[t.key] = &dailyKey{key: t.key, digests: map[string]bool{}}
		}
	}
	keys := slices.Collect(maps.Values(d.keys))
	err := parallel(ctx, readers, keys, func(ctx context.Context, k *dailyKey) error {
		list, err := d.b.List(ctx, d.ns.IndexKey(k.key))
		for _, a := range list {
			if digest, ok := d.ns.IndexDigest(k.key, a.Name); ok {
				k.digests[digest] = true
			}
		}
		return err
	})
	if err != nil {
		return err
	}
	d.entries = map[string]*dailyEntry{}
	for _, k := range keys {
		for digest := range k.digests {
			d.entries[digest] = &dailyEntry{digest: digest}
		}
	}
	return parallel(ctx, readers, slices.Collect(maps.Values(d.entries)), func(ctx context.Context, e *dailyEntry) error {
		name := d.ns.AC(e.digest)
		data, err := d.b.Read(ctx, name)
		if errors.Is(err, bucket.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		a, err := bucket.ParseActionResult(data)
		if err != nil {
			return fmt.Errorf("the entry %s: %w", name, err)
		}
		e.found = true
		// An entry with exit code 0 is a pass; a failure entry, and any other exit code, a failure.
		e.status = statusPass
		if a.ExitCode != 0 {
			e.status = statusFailure
		}
		return nil
	})
}

// report prints the comparisons of one invocation, and adds its differences and missing
// comparisons to the counts.
func (d *dailyComparison) report(inv *dailyInvocation, differences, missing int) (int, int) {
	if inv.problem != "" {
		d.logf("missing comparison of the invocation %s: %s", inv.name, inv.problem)
		missing++
	}
	for _, t := range inv.tests {
		status := t.result()
		switch k := d.keys[t.key]; {
		case status == "":
			d.logf("missing comparison %s: no daily result", t.label)
			missing++
		case t.keyErr != nil:
			d.logf("missing comparison %s: no input key: %v", t.label, t.keyErr)
			missing++
		case len(k.digests) == 0:
			d.logf("missing comparison %s: no executed row for key %s", t.label, t.key)
			missing++
		default:
			for _, digest := range slices.Sorted(maps.Keys(k.digests)) {
				switch e := d.entries[digest]; {
				case !e.found:
					d.logf("missing comparison %s: no cache entry for %s", t.label, digest)
					missing++
				case e.status != status:
					d.logf("difference %s shard %d: daily %s, cached %s for %s", t.label, t.shard, status, e.status, digest)
					differences++
				default:
					d.logf("same %s shard %d: daily %s, cached %s for %s", t.label, t.shard, status, e.status, digest)
				}
			}
		}
	}
	for _, label := range inv.untested {
		d.logf("missing comparison %s: no daily result", label)
		missing++
	}
	return differences, missing
}
