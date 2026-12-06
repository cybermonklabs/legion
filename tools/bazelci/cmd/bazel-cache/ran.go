package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// ran is the drills' reader of a run's build events and compact execution logs (dispatch://INFRA-7803
// spec, "The six input drills"): for each target an invocation requested it prints ran, served or
// local. A test target was served when its TestResult has cachedRemotely, as the spec reads a
// served target; it is local when Bazel's persistent action cache served it (cachedLocally), which
// a CI job's caches, empty at its start, never should, so the reader names it apart and the
// comparison counts it as no served target; and it ran otherwise. A build-only target ran when a
// spawn of it in the compact log executed (cache_hit false), and was served otherwise. In a run of
// several invocations a target ran where it ran in one, else is local where it was local in one.

// The statuses ran prints, in the order one invocation's outranks another's.
const (
	statusServed = "served"
	statusLocal  = "local"
	statusRan    = "ran"
)

var rank = map[string]int{statusServed: 0, statusLocal: 1, statusRan: 2}

func newRan(stdout io.Writer) *cobra.Command {
	var compare string
	cmd := &cobra.Command{
		Use:   "ran [--compare LIST] DIR...",
		Short: "Print, for each target the invocations requested, whether it ran, was served or was a local cache hit; compare the targets that were not served with a list",
		Long: "Each DIR holds one invocation's bep.json and execution-log.binpb.zst: a bazel-results-* artifact.\n" +
			"With --compare, LIST holds one label a line (# starts a comment): each listed target that was served or not requested is printed as missing, each target that was not served (ran or local) and is not listed as unexpected, and either fails.",
		Args: usageArgs(cobra.MinimumNArgs(1)),
		RunE: func(_ *cobra.Command, dirs []string) error {
			status, err := readRan(dirs)
			if err != nil {
				return err
			}
			labels := make([]string, 0, len(status))
			for label := range status {
				labels = append(labels, label)
			}
			sort.Strings(labels)
			for _, label := range labels {
				fmt.Fprintf(stdout, "%s %s\n", label, status[label])
			}
			if compare == "" {
				return nil
			}
			return compareRan(stdout, status, compare)
		},
	}
	cmd.Flags().StringVar(&compare, "compare", "", "a file of the labels that must run, one a line")
	return cmd
}

// readRan answers the status of each target the invocations of dirs requested.
func readRan(dirs []string) (map[string]string, error) {
	status := map[string]string{}
	note := func(label, s string) {
		if have, ok := status[label]; !ok || rank[s] > rank[have] {
			status[label] = s
		}
	}
	for _, dir := range dirs {
		stream, err := bep.ReadFile(filepath.Join(dir, "bep.json"))
		if err != nil {
			return nil, err
		}
		log, err := execlog.ReadFile(filepath.Join(dir, "execution-log.binpb.zst"))
		if err != nil {
			return nil, err
		}
		tests := map[string]bool{}
		for _, r := range stream.TestResults {
			tests[r.ID.Label] = true
			switch {
			case r.ExecutionInfo.CachedRemotely:
				note(r.ID.Label, statusServed)
			case r.CachedLocally:
				note(r.ID.Label, statusLocal)
			default:
				note(r.ID.Label, statusRan)
			}
		}
		executed := map[string]bool{}
		for i := range log.Spawns {
			if !log.Spawns[i].CacheHit {
				executed[log.Spawns[i].TargetLabel] = true
			}
		}
		for _, c := range stream.Completed {
			if c.Aspect != "" || tests[c.Label] {
				continue
			}
			if executed[c.Label] {
				note(c.Label, statusRan)
			} else {
				note(c.Label, statusServed)
			}
		}
	}
	return status, nil
}

// compareRan prints the difference between the targets that were not served and the list, and
// fails on one.
func compareRan(out io.Writer, status map[string]string, list string) error {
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
		if s, ok := status[label]; !ok || s == statusServed {
			missing = append(missing, label)
		}
	}
	for label, s := range status {
		if s != statusServed && !listed[label] {
			unexpected = append(unexpected, label)
		}
	}
	sort.Strings(missing)
	sort.Strings(unexpected)
	for _, label := range missing {
		fmt.Fprintf(out, "missing %s\n", label)
	}
	for _, label := range unexpected {
		fmt.Fprintf(out, "unexpected %s\n", label)
	}
	if len(missing)+len(unexpected) > 0 {
		return fmt.Errorf("the targets that ran differ from the list's %d: %d missing, %d unexpected", len(listed), len(missing), len(unexpected))
	}
	fmt.Fprintf(out, "the targets that ran are the list's %d\n", len(listed))
	return nil
}
