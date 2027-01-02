package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func readCgroupFile(dir string) (*cgroupFile, error) {
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("step %s: %w", dir, err)
	}
	var cf cgroupFile
	if err := json.Unmarshal(b, &cf); err != nil {
		return nil, fmt.Errorf("step %s: cgroup.json: %w", dir, err)
	}
	return &cf, nil
}

func readFailedKinds(dir string) (kinds []string, failed bool) {
	b, err := os.ReadFile(filepath.Join(dir, "step-failed.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false
	}
	var doc struct {
		Reasons []stepFailedReason `json:"reasons"`
	}
	if err != nil || json.Unmarshal(b, &doc) != nil {
		return []string{"unreadable step-failed.json"}, true
	}
	for _, r := range doc.Reasons {
		if r.Kind != "" && !slices.Contains(kinds, r.Kind) {
			kinds = append(kinds, r.Kind)
		}
	}
	return kinds, true
}

func failedMark(kinds []string) string {
	if len(kinds) == 0 {
		return "(failed)"
	}
	return "(failed: " + strings.Join(kinds, ", ") + ")"
}

const failedKindsText = "`restart`: a container of the copy restarted during the step; " +
	"`loadgen_exit`: loadgen run exited non-zero; " +
	"`copy_back`: the step's files could not be copied back from the runner, so they are missing here; " +
	"`pg_disk`: the Postgres data volume had less free space than the step needs, so the step sent no load or its load was stopped"

func failedNote(md *markdown, marked bool) {
	if marked {
		md.line("\n(failed: <kinds>): the step directory holds step-failed.json, whose `reasons[].kind` say why the step failed ("+failedKindsText+"; `sampler_gap`: loadgen cgroup-merge found a role over %s without a good cgroup sample in the window), so its row, in every table here, does not measure the load.", seconds(cgroupMaxGap))
	}
}

const (
	cgroupFailedMark       = "(cgroup failed)"
	cgroupUnmeasuredPrefix = "(no cgroup cores: "
	cgroupUnmeasuredMark   = cgroupUnmeasuredPrefix + "<roles>)"
	cgroupWorkingSetH      = "Dispatch working set max MiB"
	dispatchListenerCoresH = "dispatch-listener cores"
)

type cgroupResources struct {
	dispatch, postgres, listener, dispatchListener, nats, loadgen, workingSet string
	dispatchCPUS                                                              *float64
	failed                                                                    bool
	unmeasured                                                                []string
}

func (cf *cgroupFile) resources() cgroupResources {
	c := cgroupResources{dispatch: "-", postgres: "-", listener: "-", dispatchListener: "-", nats: "-", loadgen: "-", workingSet: "-"}
	if cf.Failed {
		c.failed = true
		return c
	}
	cores := func(name string, d int) string {
		r, ok := cf.Roles[name]
		if !ok {
			return "-"
		}
		if r.CoresMean == nil {
			c.unmeasured = append(c.unmeasured, name)
			return "-"
		}
		return num(*r.CoresMean, d)
	}
	if d := cores("dispatch", 2); d != "-" {
		c.dispatch = d + " / " + numPtr(cf.Roles["dispatch"].CoresPeak5s, 2)
	}
	if pods := cf.podRoleNames("dispatch"); len(pods) > 0 {
		total, cpuS, all := 0.0, 0.0, true
		for _, name := range pods {
			r := cf.Roles[name]
			if r.CoresMean == nil {
				c.unmeasured = append(c.unmeasured, name)
				all = false
				continue
			}
			total += *r.CoresMean
			cpuS += *r.CPUS
		}
		if all {
			c.dispatch, c.dispatchCPUS = num(total, 2)+" / -", &cpuS
		}
	}
	c.postgres, c.listener, c.dispatchListener, c.loadgen = cores("postgres", 2), cores("listener", 3), cores("dispatch-listener", 3), cores("runner", 2)
	natsRoles := cf.natsRoleNames()
	sum, measured := 0.0, len(natsRoles) > 0
	for _, name := range natsRoles {
		if r := cf.Roles[name]; r.CoresMean != nil {
			sum += *r.CoresMean
			continue
		}
		c.unmeasured = append(c.unmeasured, name)
		measured = false
	}
	if measured {
		c.nats = num(sum, 3)
	}
	if d, ok := cf.Roles["dispatch"]; ok {
		if d.WorkingSetBytesMax != nil {
			c.workingSet = num(mib(float64(*d.WorkingSetBytesMax)), 0)
		}
		c.dispatchCPUS = d.CPUS
	}
	return c
}

func (cf *cgroupFile) rolesNamed(names []string) []cgroupRole {
	out := make([]cgroupRole, len(names))
	for i, name := range names {
		out[i] = cf.Roles[name]
	}
	return out
}

func (cf *cgroupFile) natsRoleNames() []string {
	var names []string
	for name := range cf.Roles {
		if strings.HasPrefix(name, "nats-") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (c cgroupResources) mark() string {
	var m []string
	if c.failed {
		m = append(m, cgroupFailedMark)
	}
	if len(c.unmeasured) > 0 {
		m = append(m, cgroupUnmeasuredPrefix+strings.Join(c.unmeasured, ", ")+")")
	}
	return strings.Join(m, " ")
}

func cgroupNotes(md *markdown, present, failed, unmeasured bool) {
	if present {
		md.line("\nA step whose directory holds cgroup.json (loadgen cgroup-merge of the cluster sampler's cgroup v2 reads) takes its Dispatch (the sum of its pods, with no peak and no working set where several ran at once and each has an entry of its own), Postgres, listener, dispatch-listener, NATS (the sum of the nats-* pods) and loadgen (the runner pod) cores, its %s (memory.current less inactive_file, of the highest pod) and, when summary.json has none, its Dispatch CPU-s per operation from cgroup.json.", cgroupWorkingSetH)
	}
	if failed {
		md.line("\n%s: cgroup.json marks the step failed (`failed`, `failures`: a role went over %s without a good sample in the window, or had none), so every cell taken from cgroup.json shows `-`, not a measured number.", cgroupFailedMark, seconds(cgroupMaxGap))
	}
	if unmeasured {
		md.line("\n%s: cgroup.json has no good sample of those roles at or before window_start, or at or after window_end (`cores_mean` null), so their cores cells show `-`, not 0.", cgroupUnmeasuredMark)
	}
}
