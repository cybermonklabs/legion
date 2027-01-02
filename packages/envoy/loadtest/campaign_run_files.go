package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type runFileLacked struct{ name, notApplicable string }

func restartReports(j *campaignJob) (names []string) {
	nth := map[string]int{}
	for _, item := range strings.Split(argAfterFlag(j.Args, "--prewarm"), ",") {
		kind, _, _ := strings.Cut(item, ":")
		if kind != "stop" && kind != "restart" {
			continue
		}
		if nth[kind]++; nth[kind] > 1 {
			kind = fmt.Sprintf("%s-%d", kind, nth[kind])
		}
		names = append(names, "prewarm-"+kind+".json")
	}
	return names
}

// plannedRecords names the file that each step after a run's measured hour leaves, by the run's own
// arguments, and shape.json, which it writes at its end.
func plannedRecords(j *campaignJob) []string {
	names := []string{shapeRecordFile}
	if argAfterFlag(j.Args, "--after-hour-bound") != "" {
		names = append(names, afterHourFile)
	}
	if factors := argAfterFlag(j.Args, "--headroom"); factors != "" {
		for factor := range strings.SplitSeq(factors, ",") {
			names = append(names, shapeStepFile(summaryFileName, "headroom-"+factor))
		}
	}
	if slices.Contains(j.Args, "--connection-memory-split") {
		names = append(names, connectionMemorySplitStatesFile)
	}
	return append(names, restartReports(j)...)
}

func runHoldsFile(j *campaignJob, name string) bool {
	_, err := os.Stat(filepath.Join(j.Dir, name))
	return !errors.Is(err, os.ErrNotExist)
}

func runFilesLacked(j *campaignJob) []runFileLacked {
	measured, wasMeasured, _ := readStepFile[struct {
		ReplayStart *time.Time `json:"replay_start"`
	}](filepath.Join(j.Dir, campaignMeasuredFile), "measured run", "a "+campaignMeasuredFile, true)
	rec, _, _ := readStepFile[struct {
		VoidStep       string `json:"void_step"`
		PrewarmSkipped bool   `json:"prewarm_skipped"`
		PrewarmSteps   []struct {
			Step       string `json:"step"`
			SkipReason string `json:"skip_reason"`
		} `json:"prewarm_steps"`
		LeftOut []struct {
			Step       string `json:"step"`
			SkipReason string `json:"skip_reason"`
		} `json:"left_out_steps"`
	}](filepath.Join(j.Dir, shapeRecordFile), "run's record", "a "+shapeRecordFile, true)
	noReplay, void, control := "", "", ""
	if wasMeasured && measured.ReplayStart == nil {
		noReplay = "its measured step replayed nothing"
	}
	if rec.VoidStep != "" {
		void = "its step " + rec.VoidStep + " was void for a cold graph"
	}
	if slices.Contains(j.Args, "--base-build") {
		control = "a run on the base's build keeps no line"
	}
	var lacked []runFileLacked
	look := func(notApplicable string, names ...string) {
		for _, name := range names {
			if !runHoldsFile(j, name) {
				lacked = append(lacked, runFileLacked{name: name, notApplicable: notApplicable})
			}
		}
	}
	look("", shapeRunRecordFile, "verbs.json", shapeRecordFile)
	look(noReplay, relatedChecksFile)
	look(cmp.Or(noReplay, void), roundTripAfterFile, serverSpeedFile, networkLimitFile)
	look(cmp.Or(control, noReplay), keptLinesFile, keptLinesGzFile)
	for _, s := range rec.LeftOut {
		look(s.SkipReason, shapeStepFile(summaryFileName, s.Step))
	}
	skipped := map[string]string{}
	for _, s := range rec.PrewarmSteps {
		skipped[s.Step+".json"] = s.SkipReason
	}
	gate := ""
	if rec.PrewarmSkipped {
		gate = "its measured search p95 was above the limit, so it took no restart step"
	}
	for _, name := range restartReports(j) {
		look(cmp.Or(skipped[name], gate, noReplay, void), name)
	}
	return lacked
}

func runFilesLackedText(lacked []runFileLacked) string {
	var missing, notApplicable []string
	for _, f := range lacked {
		if f.notApplicable == "" {
			missing = append(missing, f.name)
		} else {
			notApplicable = append(notApplicable, f.name+" ("+f.notApplicable+")")
		}
	}
	var parts []string
	if len(missing) > 0 {
		parts = append(parts, "missing "+strings.Join(missing, ", "))
	}
	if len(notApplicable) > 0 {
		parts = append(parts, "not applicable "+strings.Join(notApplicable, ", "))
	}
	return strings.Join(parts, "; ")
}

func (c *campaign) runFilesText() string {
	var b strings.Builder
	b.WriteString("\n## The files that a run did not keep\n\n")
	none := true
	for _, j := range c.st.Jobs {
		if j.Role != campaignRoleShape || !j.Fetched {
			continue
		}
		if text := runFilesLackedText(runFilesLacked(j)); text != "" {
			none = false
			fmt.Fprintf(&b, "- %s (%s): %s\n", j.Name, j.what(), text)
		}
	}
	if none {
		b.WriteString("None: each run that ended kept every file of its last steps.\n")
	}
	return b.String()
}

func (c *campaign) restartsDryRunEnd() error {
	if !c.st.Config.DryRun {
		return nil
	}
	whole := map[string]bool{}
	runs := map[string][]string{}
	for _, j := range c.st.Jobs {
		restarts := restartReports(j)
		if j.Role != campaignRoleShape || j.State == jobLate || len(restarts) == 0 {
			continue
		}
		if !slices.ContainsFunc(append(restarts, shapeRunRecordFile, shapeRecordFile), func(name string) bool { return !runHoldsFile(j, name) }) {
			whole[j.Shape] = true
			continue
		}
		text := fmt.Sprintf("%s (%s): %s", j.Name, j.what(), runFilesLackedText(runFilesLacked(j)))
		if j.State == jobFailed {
			text += "; its Job failed: " + j.Failure
		}
		runs[j.Shape] = append(runs[j.Shape], text)
	}
	var lacks []string
	for _, shape := range sortedKeys(runs) {
		if !whole[shape] {
			lacks = append(lacks, "no run of "+shape+" holds its record and the report of every restart step: "+strings.Join(runs[shape], "; "))
		}
	}
	if len(lacks) == 0 {
		return nil
	}
	return fmt.Errorf("the dry run fails: %s", strings.Join(lacks, "; "))
}
