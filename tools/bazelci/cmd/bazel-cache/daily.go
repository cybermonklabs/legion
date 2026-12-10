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
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/bucket"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// The daily comparison. A run in the daily audit mode reads no cached result, so every test runs
// again; bazel-cache daily reads the build events and compact execution logs of a job's
// invocations of such a run, through the one reader of an invocation directory
// (bep.ReadInvocation) and the one failure rule (analyze) the upload reads a run's artifacts by.
// For each test spawn of a cache-eligible target (all but an external one, below) it computes the
// input key K (execlog's), lists the index rows of K, which are the executed results of earlier
// runs on the same inputs, takes each action digest D they name, reads the entry the cache holds
// for D, and compares that entry's status with the status the failure rule gives the daily run's
// spawn. The audit run's spawns record no digest (Bazel records none for a spawn that may neither
// read nor write a cache), so D comes from the index. It compares with the entry and not with the
// newest row: after D fails, the cache refuses each later pass for D, so the newest row can be a
// pass the cache never took.
//
// It prints one line for each comparison and for each test spawn of an external target (below),
// and fails on any line but the first two kinds:
//
//	same <target> shard <n>: daily <status>, cached <status> for <D>
//	external <target> shard <n> run <r>: daily <status>, not compared: tagged external
//	difference <target> shard <n>: daily <status>, cached <status> for <D>
//	missing comparison <target>: no executed row for key <K>
//	missing comparison <target>: no cache entry for <D>
//	missing comparison <target>: no daily result
//	missing comparison <target>: no input key: <why>
//	missing comparison <target>: tagged external, and a cache served shard <n> run <r>[ attempt <a>] (<how>)
//	missing comparison <target>: incomplete evidence for configuration <configuration>: <why>
//	missing comparison of the invocation <directory>: <why>
//
// A row of the index is no cached pass: a D with no entry is a missing comparison. A build-only
// target has no test spawn and no comparison. It names each object through bucket.Namespace, takes
// D from each row's name (bucket.Namespace.IndexDigest, which takes none that is no SHA-256), and
// writes nothing: the upload reads the same run and records a failure for D where the daily run
// failed and the cache held a pass (upload.go, step 1).
//
// A target whose own TargetConfigured event carries the native external tag must run on every
// invocation rather than reuse a cached test result. test_tags in bazel/sh/defs.bzl adds the tag
// to tests tagged no-sandbox or requires-network. The comparison lists each executed test spawn
// of an external target with its daily status instead of requiring an index row or cache entry.
// This classification uses only that invocation's native tag, not a label, another tag, a spawn's
// cache flags, or metadata from another invocation. A cache-served external result fails the
// audit even when analyze skipped its cache-hit spawn. Missing results, missing executed tries,
// and incomplete native evidence remain missing comparisons for external and eligible tests.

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
	name string
	// tests are the executed test spawns the comparison compares: those of each target its
	// build events do not tag external.
	tests []*testGroup
	// external are the executed test spawns of each target its build events tag external, which
	// the comparison lists and does not compare.
	external []*testGroup
	// served are the results of its external targets that a cache served.
	served []dailyServed
	// untested holds the native identities with no uncached executed try. One sibling's result
	// does not account for another configuration, run, shard or attempt.
	untested []bep.ResultID
	// incomplete records evidence whose required identities cannot all be established.
	incomplete []dailyEvidence
	// problem says why the invocation cannot be read; it then has no test.
	problem string
}

// dailyServed is a cache-served external result. Its native identity is retained when the events
// identify the spawn unambiguously; configuration is empty for an unmatched compact-log hit.
type dailyServed struct {
	id  bep.ResultID
	how string
}

func (s dailyServed) describe() string {
	if s.id.Attempt == 0 {
		return fmt.Sprintf("shard %d run %d (%s)", s.id.Shard, s.id.Run, s.how)
	}
	return fmt.Sprintf("shard %d run %d attempt %d (%s)", s.id.Shard, s.id.Run, s.id.Attempt, s.how)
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
// included, is a failure here too. It sets apart the test spawns and served results of each
// target the invocation's own build events tag external.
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
	required, targets, err := dailyRequirements(a)
	if err != nil {
		inv.problem = err.Error()
		return inv
	}
	external := externalTargets(a.Stream)
	groups := analyze(a).tests
	for _, g := range groups {
		if external[g.label] {
			inv.external = append(inv.external, g)
		} else {
			inv.tests = append(inv.tests, g)
		}
	}
	byIdentity := func(x, y *testGroup) int {
		return cmp.Or(cmp.Compare(x.label, y.label), cmp.Compare(x.shard, y.shard), cmp.Compare(x.bazelRun, y.bazelRun))
	}
	slices.SortFunc(inv.tests, byIdentity)
	slices.SortFunc(inv.external, byIdentity)
	spawns := dailyResultSpawns(a, required)
	inv.served = servedExternal(a, external, spawns)
	inv.untested, inv.incomplete = dailyMissingEvidence(a, required, targets, spawns, groups, inv.served, external)
	return inv
}

// dailyTarget keeps configurations separate even when their labels and test coordinates agree.
type dailyTarget struct {
	label, configuration string
}

type dailyEvidence struct {
	target dailyTarget
	why    string
}

func compareDailyID(x, y bep.ResultID) int {
	return cmp.Or(cmp.Compare(x.Label, y.Label), cmp.Compare(x.Configuration, y.Configuration),
		cmp.Compare(x.Run, y.Run), cmp.Compare(x.Shard, y.Shard), cmp.Compare(x.Attempt, y.Attempt))
}

// dailyRequirements uses the shared reader's native child-completeness check before taking
// observed identities. A completed test target also needs its own summary; neither a sibling's
// summary nor a successful BuildFinished establishes that its tests ran.
func dailyRequirements(a *bep.Artifact) (map[bep.ResultID]*bep.TestResult, map[dailyTarget]bool, error) {
	if err := a.Stream.Complete(); err != nil {
		return nil, nil, err
	}
	if len(a.Stream.Configured)+len(a.Stream.Completed)+len(a.Stream.TestResults)+len(a.Stream.TestSummaries) == 0 {
		return nil, nil, errors.New("bep.json has no target or test population evidence")
	}
	required := map[bep.ResultID]*bep.TestResult{}
	targets := map[dailyTarget]bool{}
	tests := map[string]bool{}
	for _, c := range a.Stream.Configured {
		if c.Aspect == "" && c.TestSize != "" {
			tests[c.Label] = true
		}
	}
	for i := range a.Stream.TestResults {
		r := &a.Stream.TestResults[i]
		id := r.ID
		if id.Label == "" || id.Configuration == "" || id.Run < 1 || id.Shard < 1 || id.Attempt < 1 {
			return nil, nil, fmt.Errorf("bep.json has an incomplete test identity: %+v", id)
		}
		required[id] = r
		tests[id.Label] = true
		targets[dailyTarget{id.Label, id.Configuration}] = true
	}
	for _, s := range a.Stream.TestSummaries {
		targets[dailyTarget{s.Label, s.Configuration}] = true
		tests[s.Label] = true
	}
	for _, c := range a.Stream.Completed {
		if c.Aspect == "" && tests[c.Label] {
			targets[dailyTarget{c.Label, c.Configuration}] = true
		}
	}
	known := map[string]bool{}
	for t := range targets {
		known[t.label] = true
	}
	for label := range tests {
		if !known[label] {
			targets[dailyTarget{label: label}] = true
		}
	}
	return required, targets, nil
}

// dailyResultSpawns associates one native identity with one test try. The compact log has no
// opaque BEP configuration id: ambiguous matches account for neither configuration, rather than
// letting a shared label/run/shard/attempt claim both.
func dailyResultSpawns(a *bep.Artifact, required map[bep.ResultID]*bep.TestResult) map[bep.ResultID]*execlog.Spawn {
	type candidate struct {
		id    bep.ResultID
		count int
	}
	type execution struct {
		spawn *execlog.Spawn
		count int
	}
	ids := map[resultKey]candidate{}
	for id := range required {
		k := resultKey{id.Label, id.Run, id.Shard, id.Attempt}
		c := ids[k]
		c.id, c.count = id, c.count+1
		ids[k] = c
	}
	tries := map[resultKey]execution{}
	attempts := map[string]int32{}
	for i := range a.Log.Spawns {
		s := &a.Log.Spawns[i]
		if s.Mnemonic != execlog.TestRunnerMnemonic || s.IsTestXMLGeneration() {
			continue
		}
		dir := testDir(s)
		if dir == "" {
			continue // no native test directory establishes this spawn's run and shard.
		}
		where := s.TargetLabel + "\x00" + dir
		attempts[where]++
		run, shard := coordinates(dir)
		k := resultKey{s.TargetLabel, run, shard, attempts[where]}
		e := tries[k]
		e.spawn, e.count = s, e.count+1
		tries[k] = e
	}
	matched := map[bep.ResultID]*execlog.Spawn{}
	for k, c := range ids {
		if e := tries[k]; c.count == 1 && e.count == 1 {
			matched[c.id] = e.spawn
		}
	}
	return matched
}

// dailyMissingEvidence checks every required try, then checks that the identities agree with the
// summary's totals and run/shard dimensions. A zero shardCount is Bazel's unsharded case, not zero
// required tests; absent run/attempt/total counts cannot establish completeness.
func dailyMissingEvidence(a *bep.Artifact, required map[bep.ResultID]*bep.TestResult, targets map[dailyTarget]bool, spawns map[bep.ResultID]*execlog.Spawn, groups []*testGroup, served []dailyServed, external map[string]bool) ([]bep.ResultID, []dailyEvidence) {
	var incomplete []dailyEvidence
	judged := map[*execlog.Spawn]*testGroup{}
	for _, g := range groups {
		if g.unjudged && g.result() != "" {
			incomplete = append(incomplete, dailyEvidence{
				target: dailyTarget{label: g.label},
				why:    "an executed failed group has a try without exactly one native TestResult",
			})
		}
		for _, s := range g.tries {
			judged[s] = g
		}
	}
	servedIDs := map[bep.ResultID]bool{}
	cached := map[dailyTarget]int{}
	for _, s := range served {
		servedIDs[s.id] = true
		cached[dailyTarget{s.id.Label, s.id.Configuration}]++
	}
	type slot struct {
		count, last int32
	}
	type shape struct {
		count int
		slots map[[2]int32]slot
	}
	shapes := map[dailyTarget]*shape{}
	var missing []bep.ResultID
	for id, r := range required {
		t := dailyTarget{id.Label, id.Configuration}
		if shapes[t] == nil {
			shapes[t] = &shape{slots: map[[2]int32]slot{}}
		}
		v := shapes[t]
		v.count++
		k := [2]int32{id.Run, id.Shard}
		s := v.slots[k]
		s.count++
		s.last = max(s.last, id.Attempt)
		v.slots[k] = s
		if servedIDs[id] {
			continue // report already fails this exact external identity.
		}
		spawn := spawns[id]
		if spawn != nil && !spawn.CacheHit {
			if g := judged[spawn]; g != nil && g.result() == "" {
				continue // the existing no-daily-result line already fails this group.
			}
			if !r.CachedLocally && !r.ExecutionInfo.CachedRemotely {
				continue
			}
		}
		missing = append(missing, id)
	}
	summaries := map[dailyTarget]*bep.TestSummary{}
	duplicates := map[dailyTarget]bool{}
	for i := range a.Stream.TestSummaries {
		s := &a.Stream.TestSummaries[i]
		t := dailyTarget{s.Label, s.Configuration}
		_, duplicates[t] = summaries[t]
		summaries[t] = s
	}
	for t := range targets {
		s, posted := summaries[t]
		v := shapes[t]
		why := ""
		switch {
		case !posted:
			why = "no TestSummary for this configuration"
		case duplicates[t]:
			why = "more than one TestSummary for this configuration"
		case t.configuration == "" || s.RunCount < 1 || s.AttemptCount < 1 || s.TotalRunCount < 1 || s.ShardCount < 0 || s.OverallStatus == "":
			why = "TestSummary does not establish test counts and configuration"
		case v == nil || int64(v.count) != int64(s.TotalRunCount):
			why = "native test identities do not account for TestSummary.totalRunCount"
		case int64(len(v.slots)) != int64(s.RunCount)*int64(max(1, s.ShardCount)):
			why = "native test identities do not account for every summarized run and shard"
		case s.TotalNumCached < 0 || s.TotalNumCached > s.TotalRunCount:
			why = "TestSummary has inconsistent cached-result counts"
		case external[t.label] && int64(cached[t]) < int64(s.TotalNumCached):
			why = "TestSummary records cache-served external results without complete served identities"
		default:
			// Bazel sums attempts across runs for each shard, then reports the largest
			// shard total as attemptCount (TestSummary.getNumAttempts in Bazel 8.9.0).
			byShard := map[int32]int64{}
			last := int64(0)
			for k, slot := range v.slots {
				if k[0] > s.RunCount || k[1] > max(1, s.ShardCount) || slot.last != slot.count {
					why = "native test identities have a missing attempt or inconsistent run/shard coordinates"
				}
				byShard[k[1]] += int64(slot.last)
				last = max(last, byShard[k[1]])
			}
			if last != int64(s.AttemptCount) {
				why = "native test identities do not account for TestSummary.attemptCount"
			}
		}
		if why != "" {
			incomplete = append(incomplete, dailyEvidence{target: t, why: why})
		}
	}
	slices.SortFunc(missing, compareDailyID)
	slices.SortFunc(incomplete, func(x, y dailyEvidence) int {
		return cmp.Or(cmp.Compare(x.target.label, y.target.label), cmp.Compare(x.target.configuration, y.target.configuration))
	})
	return missing, incomplete
}

// externalTag is Bazel's native requirement to run a test rather than reuse its cached result.
const externalTag = "external"

// externalTargets answers the targets the build events tag external: each label whose every
// TargetConfigured event of the target itself, not of an aspect, holds the tag in the target's
// tags attribute. A label with no such event, or with one that lacks the tag, is no external
// target.
func externalTargets(s *bep.Stream) map[string]bool {
	external := map[string]bool{}
	for _, c := range s.Configured {
		if c.Aspect != "" {
			continue
		}
		tagged := slices.Contains(c.Tags, externalTag)
		if earlier, seen := external[c.Label]; seen {
			tagged = tagged && earlier
		}
		external[c.Label] = tagged
	}
	return external
}

// servedExternal checks both native result flags and raw cache-hit spawns, including spawns that
// analyze skips. Match by full native identity when possible, without letting one hit cover a
// sibling configuration, run, shard or attempt.
func servedExternal(a *bep.Artifact, external map[string]bool, spawns map[bep.ResultID]*execlog.Spawn) []dailyServed {
	var served []dailyServed
	named := map[bep.ResultID]bool{}
	ids := map[*execlog.Spawn]bep.ResultID{}
	for id, s := range spawns {
		ids[s] = id
	}
	for _, r := range a.Stream.TestResults {
		if !external[r.ID.Label] || (!r.CachedLocally && !r.ExecutionInfo.CachedRemotely) {
			continue
		}
		how := "cachedRemotely"
		if r.CachedLocally {
			how = "cachedLocally"
		}
		served = append(served, dailyServed{id: r.ID, how: how})
		named[r.ID] = true
	}
	for i := range a.Log.Spawns {
		s := &a.Log.Spawns[i]
		if !s.CacheHit || !external[s.TargetLabel] || s.Mnemonic != execlog.TestRunnerMnemonic || s.IsTestXMLGeneration() {
			continue
		}
		id, matched := ids[s]
		if !matched {
			run, shard := coordinates(testDir(s))
			id = bep.ResultID{Label: s.TargetLabel, Run: run, Shard: shard}
		}
		if named[id] {
			continue
		}
		served = append(served, dailyServed{id: id, how: "a cache hit in the compact log"})
		named[id] = true
	}
	slices.SortFunc(served, func(x, y dailyServed) int { return compareDailyID(x.id, y.id) })
	return served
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
	// tests are the spawns the comparison compares; spawns counts those and the external ones.
	var tests []*testGroup
	spawns := 0
	for i, dir := range dirs {
		invocations[i] = readDailyInvocation(dir)
		tests = append(tests, invocations[i].tests...)
		spawns += len(invocations[i].tests) + len(invocations[i].external)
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
		return fmt.Errorf("daily comparison of %d test spawns in %d invocations: differences: %d, missing comparisons: %d", spawns, len(invocations), differences, missing)
	}
	d.logf("daily comparison of %d test spawns in %d invocations: no difference", spawns, len(invocations))
	return nil
}

// read lists the index rows of each test's input key, takes the digest each row's name holds, and
// reads the entry of each digest, each step with at most readers requests at once. A test with no
// daily result or no input key has nothing to compare, so it reads nothing, and the tests of an
// external target never reach it. It reads no row's bytes: a row's name is
// index/v1/<K>/<D>/<run>-<attempt>-<invocation>-<shard>.json, and the upload writes each row's
// name and bytes from the one input key and digest (writeRows), so a read of each row would learn
// nothing the listing does not give, at the cost of a GET for each run executed on the key and a
// third phase of reads between the lists and the entries.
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

// report prints the comparisons of one invocation and the test spawns of its external targets,
// and adds its differences and missing comparisons to the counts.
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
	for _, g := range inv.external {
		switch status := g.result(); {
		case status == "":
			d.logf("missing comparison %s: no daily result", g.label)
			missing++
		case g.keyErr != nil:
			d.logf("missing comparison %s: no input key: %v", g.label, g.keyErr)
			missing++
		default:
			d.logf("external %s: daily %s, not compared: tagged external", g.describe(), status)
		}
	}
	for _, s := range inv.served {
		d.logf("missing comparison %s: tagged external, and a cache served %s", s.id.Label, s.describe())
		missing++
	}
	for _, id := range inv.untested {
		d.logf("missing comparison %s: no daily result", id.Label)
		missing++
	}
	for _, e := range inv.incomplete {
		d.logf("missing comparison %s: incomplete evidence for configuration %s: %s", e.target.label, e.target.configuration, e.why)
		missing++
	}
	return differences, missing
}
