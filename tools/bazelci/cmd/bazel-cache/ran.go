package main

import (
	"bufio"
	"cmp"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// ran retains one state for each configured target of each invocation, and for a test target one
// state for each of its native TestResults (Bazel's run, shard and retry attempt). Service is
// observed in native test/spawn evidence, never inferred from an absent spawn. Only observed
// execution of every configured result, with a successful configured completion, can satisfy
// --compare's changed-target list: no executed shard, run or attempt stands in for another.
// A test target whose results executed only in part is partial; a build-only target ran where
// a spawn its configured outputs name executed.
const (
	statusServed     = "served"
	statusDisk       = "disk"
	statusLocal      = "local"
	statusActionFree = "action-free"
	statusMissing    = "missing"
	statusRan        = "ran"
	statusFailed     = "failed"
	statusPartial    = "partial"
)

type ranIdentity struct {
	label, configuration, invocation string
}

// ranResult is one native TestResult of a configured test target.
type ranResult struct {
	run, shard, attempt int32
}

type ranResultEvidence struct {
	state    string
	executed bool
}

type ranEvidence struct {
	state string
	// executed says the whole configured population executed: every TestResult of a test
	// target, or a spawn its outputs name of a build-only target. someExecuted says any did.
	executed, someExecuted bool
	completed              bool
	results                map[ranResult]*ranResultEvidence
}

var ranStateRank = map[string]int{statusServed: 0, statusDisk: 1, statusLocal: 2, statusPartial: 3, statusRan: 4, statusFailed: 5, statusMissing: 6}

func newRan(stdout io.Writer) *cobra.Command {
	var compare string
	var baseline []string
	cmd := &cobra.Command{
		Use:   "ran [--compare LIST | --diff BASE_DIR ...] DIR...",
		Short: "Read target statuses or compare the input keys of two runs",
		Long: "Each DIR is an invocation directory or a job's results artifact.\n" +
			"Without --diff, print each target's state, configuration and invocation UUID, and for a test target each TestResult's own state with its run, shard and attempt.\n" +
			"With --compare, LIST holds one label a line (# starts a comment): every result of every listed configured target must have observed execution and a successful completion. Missing evidence or an unlisted execution fails.\n" +
			"With repeatable --diff BASE_DIR, each a DIR of the baseline run, compare those baseline invocations with the current DIR invocations. Print each differing argument, environment digest, platform property or typed input with its old/new encoded values. Missing or extra spawns and counts also fail. Unordered sections and invocation order do not affect the comparison.",
		Args: usageArgs(cobra.MinimumNArgs(1)),
		RunE: func(_ *cobra.Command, dirs []string) error {
			if len(baseline) > 0 && compare != "" {
				return usageError{fmt.Errorf("--diff and --compare cannot be used together")}
			}
			var before []string
			var err error
			if len(baseline) > 0 {
				before, err = ranInvocations(baseline)
				if err != nil {
					return err
				}
			}
			invocations, err := ranInvocations(dirs)
			if err != nil {
				return err
			}
			if len(baseline) > 0 {
				return diffRan(stdout, before, invocations)
			}
			status, err := readRan(invocations)
			if err != nil {
				return err
			}
			ids := slices.Collect(maps.Keys(status))
			slices.SortFunc(ids, func(a, b ranIdentity) int {
				return cmp.Or(cmp.Compare(a.label, b.label), cmp.Compare(a.configuration, b.configuration), cmp.Compare(a.invocation, b.invocation))
			})
			for _, id := range ids {
				e := status[id]
				fmt.Fprintf(stdout, "%s %s configuration=%s invocation=%s\n", plain(id.label), e.state, plain(id.configuration), plain(id.invocation))
				results := slices.Collect(maps.Keys(e.results))
				slices.SortFunc(results, func(a, b ranResult) int {
					return cmp.Or(cmp.Compare(a.run, b.run), cmp.Compare(a.shard, b.shard), cmp.Compare(a.attempt, b.attempt))
				})
				for _, r := range results {
					fmt.Fprintf(stdout, "%s %s configuration=%s run=%d shard=%d attempt=%d invocation=%s\n",
						plain(id.label), e.results[r].state, plain(id.configuration), r.run, r.shard, r.attempt, plain(id.invocation))
				}
			}
			if compare == "" {
				return nil
			}
			return compareRan(stdout, status, compare)
		},
	}
	cmd.Flags().StringVar(&compare, "compare", "", "a file of the labels that must run, one a line")
	cmd.Flags().StringArrayVar(&baseline, "diff", nil, "a baseline invocation directory or job's bazel-results-* artifact to compare with DIR (repeat for each)")
	return cmd
}

// readRan answers the status of each target the expanded invocation directories requested.
func readRan(dirs []string) (map[ranIdentity]*ranEvidence, error) {
	status := map[ranIdentity]*ranEvidence{}
	for _, dir := range dirs {
		a, err := bep.ReadInvocation(dir)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		uuid := a.Stream.Started.UUID
		complete := a.Stream.Complete() == nil
		facts := analyze(a)
		// A failed group fails each result it judged, and its configured target.
		failed := map[ranIdentity]bool{}
		failedResults := map[bep.ResultID]bool{}
		for _, g := range facts.tests {
			id := ranIdentity{g.label, g.configuration, uuid}
			failed[id] = failed[id] || g.failed
			for _, r := range g.results {
				failedResults[r] = failedResults[r] || g.failed
			}
		}
		results := nativeResults(a)
		spawns := map[bep.ResultID]*execlog.Spawn{}
		attempts := map[string]int32{}
		for i := range a.Log.Spawns {
			s := &a.Log.Spawns[i]
			if s.Mnemonic != execlog.TestRunnerMnemonic || s.IsTestXMLGeneration() {
				continue
			}
			directory := testDir(s)
			where := s.TargetLabel + "\x00" + directory
			attempts[where]++
			if r := results[resultKey{s.TargetLabel, directory, attempts[where]}]; r != nil {
				spawns[r.ID] = s
			}
		}
		tests := map[ranIdentity]bool{}
		counts := map[ranIdentity]int{}
		for _, r := range a.Stream.TestResults {
			id := ranIdentity{r.ID.Label, r.ID.Configuration, uuid}
			tests[id] = true
			counts[id]++
			e := status[id]
			if e == nil {
				e = &ranEvidence{results: map[ranResult]*ranResultEvidence{}}
				status[id] = e
			}
			result := &ranResultEvidence{state: statusMissing}
			switch s := spawns[r.ID]; {
			case !verdictRecorded(r.Status):
			case r.CachedLocally:
				result.state = statusLocal
			case s != nil && !s.CacheHit:
				result.state, result.executed = statusRan, true
			case s != nil && s.CacheHit:
				result.state = serviceState(s.Runner)
			case r.ExecutionInfo.CachedRemotely:
				result.state = serviceState(r.ExecutionInfo.Strategy)
			}
			if failedResults[r.ID] {
				result.state = statusFailed
			}
			e.results[ranResult{r.ID.Run, r.ID.Shard, r.ID.Attempt}] = result
		}
		for id := range tests {
			e := status[id]
			e.state, e.executed, e.someExecuted = testState(e.results, failed[id])
		}
		summaries := map[ranIdentity]bool{}
		for _, s := range a.Stream.TestSummaries {
			id := ranIdentity{s.Label, s.Configuration, uuid}
			summaries[id] = counts[id] == int(s.TotalRunCount) && counts[id] >= int(max(1, s.RunCount)*max(1, s.ShardCount)) && verdictRecorded(s.OverallStatus)
			if status[id] == nil {
				status[id] = &ranEvidence{state: statusMissing}
				tests[id] = true
			}
		}
		byTarget := map[string][]int{}
		for i := range a.Log.Spawns {
			label := a.Log.Spawns[i].TargetLabel
			byTarget[label] = append(byTarget[label], i)
		}
		buildOwners := map[int]ranIdentity{}
		ambiguous := map[int]bool{}
		for _, c := range a.Stream.Completed {
			if c.Aspect != "" {
				continue
			}
			id := ranIdentity{c.Label, c.Configuration, uuid}
			for _, i := range byTarget[c.Label] {
				s := &a.Log.Spawns[i]
				if completionNamesSpawn(a.Stream.ExecutionRoot, c, s) {
					if previous, ok := buildOwners[i]; ok && previous != id {
						ambiguous[i] = true
					}
					buildOwners[i] = id
				}
			}
		}
		for _, c := range a.Stream.Completed {
			if c.Aspect != "" {
				continue
			}
			id := ranIdentity{c.Label, c.Configuration, uuid}
			e := status[id]
			if e == nil {
				e = &ranEvidence{state: statusActionFree}
				status[id] = e
				if c.MissingOutputs || len(c.Outputs) > 0 {
					e.state = statusMissing
				}
				// The native configured output references are the only bridge from a
				// build spawn's output path to the opaque BEP configuration ID.
				for _, i := range byTarget[c.Label] {
					spawn := &a.Log.Spawns[i]
					if owner, ok := buildOwners[i]; !ok || owner != id || ambiguous[i] {
						continue
					}
					if !spawn.CacheHit {
						e.executed, e.someExecuted = true, true
						e.state = statusRan
						if spawn.ExitCode != 0 || spawn.Status != "" {
							e.state = statusFailed
						}
					} else if !e.executed {
						e.state = serviceState(spawn.Runner)
					}
				}
			}
			e.completed = c.Success && c.Aborted == nil && complete && (!tests[id] || summaries[id])
			if !c.Success || c.Aborted != nil {
				e.state = statusFailed
			} else if !e.completed {
				e.state = statusMissing
			}
		}
		for _, c := range a.Stream.RequestedCompletions {
			id := ranIdentity{c.Label, c.Configuration, uuid}
			if c.Aspect == "" && status[id] == nil {
				status[id] = &ranEvidence{state: statusMissing}
			}
		}
		for _, c := range a.Stream.Configured {
			found := false
			for id := range status {
				found = found || (id.label == c.Label && id.invocation == uuid)
			}
			if c.Aspect == "" && !found {
				status[ranIdentity{c.Label, "", uuid}] = &ranEvidence{state: statusMissing}
			}
		}
	}
	return status, nil
}

func serviceState(strategy string) string {
	switch strategy {
	case "remote cache hit":
		return statusServed
	case "disk cache hit":
		return statusDisk
	}
	return statusMissing
}

// testState is a configured test target's state from each of its results: failed or missing
// where any result is, ran only where every result executed, partial where only some did, and
// otherwise the service that the results observed.
func testState(results map[ranResult]*ranResultEvidence, failed bool) (state string, all, some bool) {
	executed, state := 0, statusServed
	for _, r := range results {
		if r.executed {
			executed++
		}
		if !r.executed || r.state == statusFailed {
			state = worseRanState(state, r.state)
		}
	}
	all, some = executed > 0 && executed == len(results), executed > 0
	switch {
	case failed || state == statusFailed:
		return statusFailed, all, some
	case state == statusMissing:
	case all:
		state = statusRan
	case some:
		state = statusPartial
	}
	return state, all, some
}

func worseRanState(a, b string) string {
	if ranStateRank[b] > ranStateRank[a] {
		return b
	}
	return a
}

func completionNamesSpawn(root string, c bep.Completed, s *execlog.Spawn) bool {
	for _, ref := range c.Outputs {
		p := nativeOutput(root, ref)
		for _, out := range s.Outputs {
			if p != "" && (p == out || strings.HasPrefix(p, out+"/")) {
				return true
			}
		}
	}
	return false
}

// ranInvocations answers the invocation directories that dirs stand for, in order: a directory
// that holds no bep.json, a job's results root, stands for each invocation directory in it
// (invocationDirs), and the root's request record is no invocation.
func ranInvocations(dirs []string) ([]string, error) {
	var invocations []string
	for _, dir := range dirs {
		found, err := invocationDirs(dir)
		if err != nil {
			return nil, err
		}
		invocations = append(invocations, found...)
	}
	return invocations, nil
}

// compareRan requires execution and successful completion of every listed configured target.
func compareRan(out io.Writer, status map[ranIdentity]*ranEvidence, list string) error {
	f, err := os.Open(list)
	if err != nil {
		return err
	}
	defer f.Close()
	listed := map[string]bool{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		if line := strings.TrimSpace(s.Text()); line != "" && !strings.HasPrefix(line, "#") {
			listed[line] = true
		}
	}
	if err := s.Err(); err != nil {
		return err
	}
	var missing, unexpected []string
	for label := range listed {
		found, allExecuted := false, true
		for id, e := range status {
			if id.label == label {
				found = true
				allExecuted = allExecuted && e.executed && e.completed
			}
		}
		if !found || !allExecuted {
			missing = append(missing, label)
		}
	}
	unexpectedSet := map[string]bool{}
	for id, e := range status {
		if e.someExecuted && !listed[id.label] {
			unexpectedSet[id.label] = true
		}
	}
	unexpected = slices.Collect(maps.Keys(unexpectedSet))
	slices.Sort(missing)
	slices.Sort(unexpected)
	for _, label := range missing {
		fmt.Fprintf(out, "missing %s\n", plain(label))
	}
	for _, label := range unexpected {
		fmt.Fprintf(out, "unexpected %s\n", plain(label))
	}
	if len(missing)+len(unexpected) > 0 {
		return fmt.Errorf("the targets that ran differ from the list's %d: %d missing, %d unexpected", len(listed), len(missing), len(unexpected))
	}
	fmt.Fprintf(out, "the targets that ran are the list's %d\n", len(listed))
	return nil
}
