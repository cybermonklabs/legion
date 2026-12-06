package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/bucket"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// The daily comparison (dispatch://INFRA-7803 spec, R7; plan, "The daily audit mode and the
// comparison"). A run in the daily audit mode reads no cached result, so every test runs again,
// and each of its jobs that runs Bazel (a shard, a browser job, the lint job) ends with
// bazel-cache daily over its own invocations' build events and compact execution logs. For each
// test spawn it computes the input key K (execlog's), lists the index rows of K, which are the
// executed results of earlier runs on the same inputs, takes each action digest D they name, reads
// the entry the cache holds for D, and compares that entry's status with the status the daily
// run's build events give the same target and shard. The audit run's spawns record no digest
// (Bazel records none for a spawn that may neither read nor write a cache), so D comes from the
// index. It compares with the entry and not with the newest row: after D fails, the cache refuses
// each later pass for D, so the newest row can be a pass the cache never took.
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
// D from each row's own bytes, and writes nothing: the upload job reads the same run and records
// a failure for D where the daily run failed and the cache held a pass (upload.go, step 1).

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
			"EVENTS holds one directory for each invocation of the job, each with its bep.json and execution-log.binpb.zst, or is one invocation's directory itself. " +
			"AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and AWS_SESSION_TOKEN, which aws-actions/configure-aws-credentials sets for the reader role, sign the reads, and each request to the bucket is recorded into --request-record, as for upload.",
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
	f.StringVar(&o.events, "events", "", "the directory of the job's invocations, each holding its bep.json and execution-log.binpb.zst")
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
	// each a list, a read of each row and a read of each entry.
	f.IntVar(&o.readers, "readers", 16, "the requests the comparison sends the bucket at once")
	for _, hidden := range []string{"retry-initial", "retry-max", "try-timeout", "readers"} {
		_ = f.MarkHidden(hidden)
	}
	return cmd
}

// dailyTest is one test spawn of the daily run (the tries of --flaky_test_attempts are one): its
// target, Bazel's run and shard, its input key, and its status from the build events.
type dailyTest struct {
	label      string
	run, shard int32
	key        string
	keyErr     error
	// status is pass or failure, or "" where the build events give it no result.
	status string
}

// dailyInvocation is what the comparison reads of one invocation of the job.
type dailyInvocation struct {
	name  string
	tests []*dailyTest
	// untested are the targets its build events name as tested whose test never ran in it: one
	// that failed to build, or that Bazel halted before it ran.
	untested []string
	// problem says why the invocation cannot be read; it then has no test.
	problem string
}

// dailyStatus is the status a daily run's TestResults of one target, run and shard give it, over
// its tries: PASSED is a pass; FAILED, TIMEOUT, FLAKY, INCOMPLETE and REMOTE_FAILURE on any try
// are a failure, so a pass on a later try is a failure, as the upload takes it; NO_STATUS,
// FAILED_TO_BUILD, TOOL_HALTED_BEFORE_TESTING, a status this reader does not know, and no
// TestResult at all are no result ("").
func dailyStatus(statuses []string) string {
	pass := len(statuses) > 0
	for _, s := range statuses {
		switch s {
		case "FAILED", "TIMEOUT", "FLAKY", "INCOMPLETE", "REMOTE_FAILURE":
			return statusFailure
		case "PASSED":
		default:
			pass = false
		}
	}
	if pass {
		return statusPass
	}
	return ""
}

// invocationDirs answers the events directory itself where it holds bep.json, and otherwise each
// directory in it, one for each invocation of the job (bazel-shards run keeps them so).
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

// readDailyInvocation reads one invocation's build events and compact log. A log cut short, or
// a pair of two invocations, is a problem: its tests would go uncompared, unsaid.
func readDailyInvocation(dir string) *dailyInvocation {
	inv := &dailyInvocation{name: filepath.Base(dir)}
	stream, err := bep.ReadFile(filepath.Join(dir, "bep.json"))
	if errors.Is(err, fs.ErrNotExist) {
		inv.problem = "it holds no bep.json"
		return inv
	}
	if err != nil {
		inv.problem = err.Error()
		return inv
	}
	log, err := execlog.ReadFile(filepath.Join(dir, "execution-log.binpb.zst"))
	switch {
	case err != nil:
		inv.problem = err.Error()
		return inv
	case log.Cut != nil:
		inv.problem = fmt.Sprintf("its compact log is not whole (%v), so the tests after the cut have no comparison", log.Cut)
		return inv
	case stream.Started == nil || log.Invocation == nil || stream.Started.UUID != log.Invocation.ID:
		started, logged := "none", "none"
		if stream.Started != nil {
			started = stream.Started.UUID
		}
		if log.Invocation != nil {
			logged = log.Invocation.ID
		}
		inv.problem = fmt.Sprintf("its bep.json is the invocation %s, and its compact log %s", started, logged)
		return inv
	}
	type at struct {
		label      string
		run, shard int32
	}
	statuses := map[at][]string{}
	tested := map[string]bool{}
	for _, r := range stream.TestResults {
		k := at{r.ID.Label, r.ID.Run, r.ID.Shard}
		statuses[k] = append(statuses[k], r.Status)
		tested[r.ID.Label] = true
	}
	for _, s := range stream.TestSummaries {
		tested[s.Label] = true
	}
	spawned := map[string]bool{}
	tries := map[string]bool{}
	for i := range log.Spawns {
		s := &log.Spawns[i]
		if s.Mnemonic != execlog.TestRunnerMnemonic || s.IsTestXMLGeneration() {
			continue
		}
		spawned[s.TargetLabel] = true
		dir := testDir(s)
		// The tries of --flaky_test_attempts are the same spawn, on the same inputs.
		where := s.TargetLabel + "\x00" + dir
		if tries[where] {
			continue
		}
		tries[where] = true
		t := &dailyTest{label: s.TargetLabel}
		t.run, t.shard = coordinates(dir)
		t.key, t.keyErr = log.InputKey(s)
		t.status = dailyStatus(statuses[at{t.label, t.run, t.shard}])
		inv.tests = append(inv.tests, t)
	}
	slices.SortFunc(inv.tests, func(a, b *dailyTest) int {
		return cmp.Or(cmp.Compare(a.label, b.label), cmp.Compare(a.shard, b.shard), cmp.Compare(a.run, b.run))
	})
	for label := range tested {
		if !spawned[label] {
			inv.untested = append(inv.untested, label)
		}
	}
	slices.Sort(inv.untested)
	return inv
}

// dailyKey is what the index answers for one input key: the rows listed under it, and the
// digests they name.
type dailyKey struct {
	key     string
	rows    []string
	digests map[string]bool
}

// dailyRow is one index row to read, and the digest it names.
type dailyRow struct {
	key    *dailyKey
	name   string
	digest string
}

// dailyEntry is the cache's entry for one digest: its status, and whether the cache holds one.
type dailyEntry struct {
	digest string
	found  bool
	status string
}

// dailyComparison is one comparison's reads of the bucket.
type dailyComparison struct {
	b     bucket.Bucket
	ns    bucket.Namespace
	out   io.Writer
	logMu sync.Mutex

	keys    map[string]*dailyKey
	entries map[string]*dailyEntry
}

func (d *dailyComparison) logf(format string, args ...any) {
	d.logMu.Lock()
	defer d.logMu.Unlock()
	fmt.Fprintf(d.out, format+"\n", args...)
}

func (o dailyOptions) compare(ctx context.Context, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, o.deadline)
	defer cancel()
	dirs, err := invocationDirs(o.events)
	if err != nil {
		return fmt.Errorf("daily comparison: %w", err)
	}
	d := &dailyComparison{ns: namespaceOf(o.event, o.branch), out: out}
	d.logf("daily comparison in namespace %s of the %d invocations under %s", d.ns, len(dirs), o.events)
	invocations := make([]*dailyInvocation, len(dirs))
	var tests []*dailyTest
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

// read lists the index rows of each test's input key, reads each row for the digest it names, and
// reads the entry of each digest, each step with at most readers requests at once. A test with no
// daily result or no input key has nothing to compare, so it reads nothing.
func (d *dailyComparison) read(ctx context.Context, readers int, tests []*dailyTest) error {
	d.keys = map[string]*dailyKey{}
	for _, t := range tests {
		if t.status != "" && t.keyErr == nil && d.keys[t.key] == nil {
			d.keys[t.key] = &dailyKey{key: t.key, digests: map[string]bool{}}
		}
	}
	keys := slices.Collect(maps.Values(d.keys))
	err := parallel(ctx, readers, keys, func(ctx context.Context, k *dailyKey) error {
		list, err := d.b.List(ctx, d.ns.IndexKey(k.key))
		for _, a := range list {
			k.rows = append(k.rows, a.Name)
		}
		return err
	})
	if err != nil {
		return err
	}
	var rows []*dailyRow
	for _, k := range keys {
		for _, name := range k.rows {
			rows = append(rows, &dailyRow{key: k, name: name})
		}
	}
	err = parallel(ctx, readers, rows, func(ctx context.Context, r *dailyRow) error {
		data, err := d.b.Read(ctx, r.name)
		if errors.Is(err, bucket.ErrNotExist) {
			// The lifecycle rule deleted it between the list and the read.
			return nil
		}
		if err != nil {
			return err
		}
		row, err := decodeRow(data)
		if err != nil {
			return fmt.Errorf("%s: %w", r.name, err)
		}
		if row.InputKey != r.key.key {
			return fmt.Errorf("the index row %s holds the input key %s, and is listed under %s", r.name, row.InputKey, r.key.key)
		}
		r.digest = row.Digest
		return nil
	})
	if err != nil {
		return err
	}
	d.entries = map[string]*dailyEntry{}
	for _, r := range rows {
		if r.digest != "" {
			r.key.digests[r.digest] = true
			d.entries[r.digest] = &dailyEntry{digest: r.digest}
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
		switch k := d.keys[t.key]; {
		case t.status == "":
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
				case e.status != t.status:
					d.logf("difference %s shard %d: daily %s, cached %s for %s", t.label, t.shard, t.status, e.status, digest)
					differences++
				default:
					d.logf("same %s shard %d: daily %s, cached %s for %s", t.label, t.shard, t.status, e.status, digest)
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
