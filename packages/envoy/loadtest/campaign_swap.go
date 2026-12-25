package main

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	campaignSwapShape = "n4-48-inrow"
	campaignSwapStep  = "swap-index"
	campaignSwapFile  = "swap-index.json"
	// campaignSwapBound runs from the start of putting main's index back to the replay's stop.
	campaignSwapBound = 2 * time.Hour
	// campaignSwapStart is the servers' start's own bound, cluster.sh's READY_SECONDS, which comes
	// before the swap's bound.
	campaignSwapStart = 15 * time.Minute
	swapModeSwap      = "swap"
	swapModeFirst     = "first-commands"
	swapGo            = "go"
	swapSkip          = "skip"
	swapEndedFirst    = "first_commands"
	swapEndedBuilt    = "built"
	swapEndedFailed   = "build_failed"
)

type campaignSwap struct {
	Mode   string     `json:"mode"`
	Answer string     `json:"answer,omitempty"`
	Why    string     `json:"why,omitempty"`
	At     *time.Time `json:"at,omitempty"`
	Ended  string     `json:"ended,omitempty"`
	Again  string     `json:"again,omitempty"`
}

type swapLine struct {
	At   *time.Time `json:"at"`
	Line string     `json:"line"`
}

type swapIndexBack struct {
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	PsqlTimes []string   `json:"psql_times"`
	Read      string     `json:"read"`
	OK        bool       `json:"ok"`
}

type swapIndexRecord struct {
	Mode             string         `json:"mode"`
	NotRun           string         `json:"not_run,omitempty"`
	ScaleUpAt        *time.Time     `json:"scale_up_at,omitempty"`
	IndexBack        *swapIndexBack `json:"index_back,omitempty"`
	BoundEnd         *time.Time     `json:"bound_end,omitempty"`
	BuildStart       *swapLine      `json:"build_start,omitempty"`
	BuildEnd         *swapLine      `json:"build_end,omitempty"`
	BuildFailure     *swapLine      `json:"build_failure,omitempty"`
	StoppedAt        *time.Time     `json:"replay_stopped_at,omitempty"`
	Definition       string         `json:"search_items_search"`
	Next             bool           `json:"search_items_search_next"`
	Old              bool           `json:"search_items_search_old"`
	Ended            string         `json:"ended"`
	EndedAt          *time.Time     `json:"ended_at,omitempty"`
	Why              string         `json:"why,omitempty"`
	Cut              bool           `json:"cut"`
	BuildLowerBoundS *float64       `json:"build_lower_bound_s,omitempty"`
}

func (j *campaignJob) swapping() bool {
	return j.Swap != nil && j.Swap.Answer == swapGo && j.Swap.Ended == ""
}

// freesItsPlace: a run told to end its step 4 or its swap ends soon, but not one whose swap goes on
// after its step 4 ended.
func (j *campaignJob) freesItsPlace() bool {
	return (j.Yielded != "" && !j.swapping()) || (j.Swap != nil && j.Swap.Ended != "")
}

func (c *campaign) swapsStarted() []*campaignJob {
	var started []*campaignJob
	for _, j := range c.st.Jobs {
		if j.Swap != nil && j.Swap.Answer == swapGo {
			started = append(started, j)
		}
	}
	return started
}

func (c *campaign) swapOwed() bool {
	return len(c.swapsStarted()) < 1+len(c.st.SwapAgain)
}

func (c *campaign) swapMode(r campaignPlannedRun) string {
	if r.Shape != campaignSwapShape || (r.Kind != shapeKindFirst && r.Kind != shapeKindSecond) || !c.swapOwed() {
		return ""
	}
	if c.st.Config.DryRun {
		return swapModeFirst
	}
	return swapModeSwap
}

func (c *campaign) swapArgs(r campaignPlannedRun, s *campaignRunStore) []string {
	switch mode := c.swapMode(r); {
	case mode == swapModeFirst:
		return []string{"--swap-index", mode}
	case mode == swapModeSwap && s != nil && s.SwapS > 0:
		return []string{"--swap-index", mode, "--swap-index-bytes", strconv.FormatInt(int64(math.Round(s.SwapBytes)), 10)}
	}
	return nil
}

func (c *campaign) swapRefusal(j *campaignJob, jobs []*campaignJob) string {
	if started := c.swapsStarted(); len(started) >= 1+len(c.st.SwapAgain) {
		last := started[len(started)-1]
		return fmt.Sprintf("the swap ran on %s (%s), and INFRA-7302's architect asked for no other (-swap-again)", last.Name, last.what())
	}
	if n := c.waitingForPlace(jobs); n > 0 {
		return fmt.Sprintf("a run waits for a place (%d of them), which this run frees by ending", n)
	}
	d := c.st.Dumps[j.Dump-1]
	cp, _ := c.copyOf(d, j.Shape)
	if rc := cp.Recall; rc != nil {
		for _, a := range rc.Attempts {
			if a.Host == j.Name && a.Job != "" {
				if rj := c.job(a.Job); rj != nil && !rj.Fetched {
					return fmt.Sprintf("its copy %s's recall check (%s) on this run's instance is not done", cp.Key, a.Job)
				}
			}
		}
		switch {
		case rc.WaitHost == j.Name:
			return fmt.Sprintf("its copy %s's recall check waits on this run's kept instance for its version's dry run", cp.Key)
		// A dry run's checks gate no verdict, so nothing in it waits for that fix or decision.
		case !c.st.Config.DryRun && (waitsForFix(rc) || rc.FixWaits != ""):
			return fmt.Sprintf("a recall result of its copy %s waits for INFRA-7302's fix or decision, whose check keeps the time of the instance's life", cp.Key)
		}
	}
	deleteAfter, err := time.Parse(time.RFC3339, argAfterFlag(j.Args, "--delete-after"))
	if need := c.now().Add(campaignSwapStart + campaignSwapBound); err != nil || deleteAfter.Add(-campaignLifeMargin).Before(need) {
		return fmt.Sprintf("its instance's life, --delete-after %q less the hour every run keeps, does not hold the servers' start's own bound (%s) and the swap's %s from putting main's index back, to %s",
			argAfterFlag(j.Args, "--delete-after"), campaignSwapStart, campaignSwapBound, stampUTC(need))
	}
	return ""
}

// answerSwap answers run j's ask for the swap after its last step, once: go where the swap may start
// now, else skip with why, which sends the swap to the next such run. A recorded answer is sent again
// where the run still asks, as after the campaign's pod was replaced.
func (c *campaign) answerSwap(ctx context.Context, j *campaignJob, jobs []*campaignJob) error {
	asked, err := c.kube.SwapAsked(ctx, j.Name)
	if err != nil || !asked {
		return err
	}
	if j.Swap.Answer == "" {
		at := c.now()
		j.Swap.At = &at
		if why := c.swapRefusal(j, jobs); why != "" {
			j.Swap.Answer, j.Swap.Why = swapSkip, why
			c.say("the run %s (%s) runs no index swap after its last step: %s; the swap goes to the next first or second run of %s at the head's build", j.Name, j.what(), why, campaignSwapShape)
		} else {
			j.Swap.Answer = swapGo
			if n := len(c.swapsStarted()); n > 1 {
				j.Swap.Again = c.st.SwapAgain[n-2]
			}
			c.say("the run %s (%s) runs the index swap (%s) after its last step", j.Name, j.what(), j.Swap.Mode)
		}
		if err := c.save(); err != nil {
			return err
		}
	}
	answer := j.Swap.Answer
	if j.Swap.Why != "" {
		answer += ": " + j.Swap.Why
	}
	return c.kube.SwapAnswer(ctx, j.Name, answer)
}

// swapDryRunEnd fails a dry run that ended with no host having run the swap's first commands, which
// c-dry-run posts, naming each host's refusal or end.
func (c *campaign) swapDryRunEnd() error {
	if !c.st.Config.DryRun {
		return nil
	}
	var hosts []string
	for _, j := range c.st.Jobs {
		if j.Role != campaignRoleShape || j.Swap == nil {
			continue
		}
		if j.Swap.Answer == swapGo {
			if rec, found, err := readStepFile[swapIndexRecord](filepath.Join(j.Dir, campaignSwapFile), "the index swap", "a "+campaignSwapFile, true); err == nil && found && rec.Ended == swapEndedFirst {
				return nil
			}
		}
		hosts = append(hosts, fmt.Sprintf("%s (%s): %s", j.Name, j.what(), c.swapRunText(j)))
	}
	if len(hosts) == 0 {
		hosts = append(hosts, fmt.Sprintf("no first or second run of %s at the head's build was given --swap-index %s", campaignSwapShape, swapModeFirst))
	}
	return fmt.Errorf("the dry run fails: no run ran the index swap's first commands with no replay, which c-dry-run posts: %s", strings.Join(hosts, "; "))
}

var swapEndedTexts = map[string]string{
	swapEndedBuilt:      "at the build's end line",
	swapEndedFailed:     "at the build's failure line",
	"bound":             "at its bound, 2 hours from the start of putting main's index back",
	"yield":             "for a run that came to wait for its place",
	"fix_room":          "for a named fix of the recall check, which the instance's life must hold",
	"hub_store":         "with the run's message store about to fill",
	"replay_end":        "at its replay's end",
	"server_not_ready":  "before its bound: a server was not ready within the start's own bound",
	"server_built":      "before its bound: a server logged a build",
	"servers_failed":    "before its bound: the servers' start failed",
	"index_back_failed": "at putting main's index back, whose run or read was not main's",
	swapEndedFirst:      "after its first commands, with no replay",
}

func (c *campaign) swapText() string {
	var b strings.Builder
	b.WriteString("\n## The index swap under load\n\nNone of it changes a run's verdict or the named shape.\n\n")
	hosts := 0
	for _, j := range c.st.Jobs {
		if j.Role == campaignRoleShape && j.Swap != nil {
			hosts++
			fmt.Fprintf(&b, "- %s (%s): %s\n", j.Name, j.what(), c.swapRunText(j))
		}
	}
	if hosts == 0 {
		fmt.Fprintf(&b, "- The swap did not run: no first or second run of %s at the head's build took its bytes beside its full store.\n", campaignSwapShape)
	} else if len(c.swapsStarted()) == 0 {
		b.WriteString("- The swap did not run: each run above that could host it says why.\n")
	}
	return b.String()
}

func (c *campaign) swapRunText(j *campaignJob) string {
	if j.Swap.Answer == swapSkip {
		return "ran no swap: " + j.Swap.Why
	}
	rec, found, err := readStepFile[swapIndexRecord](filepath.Join(j.Dir, campaignSwapFile), "the index swap", "a "+campaignSwapFile, true)
	switch {
	case err != nil:
		return "the swap's record is lost: " + err.Error()
	case !found && !j.Fetched:
		return map[bool]string{true: "runs the swap", false: "has not reached the swap"}[j.Swap.Answer == swapGo]
	case !found:
		return "the swap's record is lost: the run shipped no " + campaignSwapFile
	case rec.NotRun != "":
		return "ran no swap: " + rec.NotRun
	}
	var parts []string
	if rec.Mode == swapModeFirst {
		parts = append(parts, "the swap's first commands with no replay")
	}
	if j.Swap.Again != "" {
		parts = append(parts, "one more swap, which INFRA-7302's architect asked for at "+j.Swap.Again)
	}
	if rec.ScaleUpAt != nil {
		parts = append(parts, "the head's servers started again with no load at "+stampUTC(*rec.ScaleUpAt))
	}
	if ib := rec.IndexBack; ib != nil {
		s := "main's gin (search) put back from " + stampUTC(ib.StartedAt)
		if ib.EndedAt != nil {
			s += " to " + stampUTC(*ib.EndedAt)
		}
		if len(ib.PsqlTimes) > 0 {
			s += " (psql: " + strings.Join(ib.PsqlTimes, "; ") + ")"
		}
		parts = append(parts, s+fmt.Sprintf(", its read %q %s", ib.Read, map[bool]string{true: "main's", false: "not main's"}[ib.OK]))
	}
	if rec.BoundEnd != nil {
		parts = append(parts, "its 2 hours end at "+stampUTC(*rec.BoundEnd))
	}
	for _, l := range []struct {
		what string
		line *swapLine
	}{{"the build's start line", rec.BuildStart}, {"its end line", rec.BuildEnd}, {"its failure line", rec.BuildFailure}} {
		if l.line != nil {
			at := "an unread time"
			if l.line.At != nil {
				at = stampUTC(*l.line.At)
			}
			parts = append(parts, fmt.Sprintf("%s at %s: %s", l.what, at, l.line.Line))
		}
	}
	ended := "it ended " + swapEndedTexts[rec.Ended]
	if ended == "it ended " {
		ended += rec.Ended
	}
	if rec.EndedAt != nil {
		ended += ", " + stampUTC(*rec.EndedAt)
	}
	if rec.Why != "" {
		ended += " (" + rec.Why + ")"
	}
	parts = append(parts, ended)
	if rec.StoppedAt != nil {
		parts = append(parts, "the replay stopped at "+stampUTC(*rec.StoppedAt))
	}
	left := map[bool]string{true: "left", false: "none"}
	parts = append(parts, fmt.Sprintf("pg_get_indexdef(search_items_search) %s; search_items_search_next %s, search_items_search_old %s",
		cmp.Or(rec.Definition, "none"), left[rec.Next], left[rec.Old]))
	switch {
	case rec.Cut && rec.BuildLowerBoundS != nil:
		parts = append(parts, fmt.Sprintf("cut: the build took at least %s s, from its start line to the stop", strconv.FormatFloat(*rec.BuildLowerBoundS, 'f', -1, 64)))
	case rec.Cut:
		parts = append(parts, "cut before the build's start line")
	}
	parts = append(parts, c.swapKeptText(j))
	return strings.Join(parts, "; ")
}

func (c *campaign) swapKeptText(j *campaignJob) string {
	kept, found, err := readStepFile[keptLinesRecord](filepath.Join(j.Dir, keptLinesFile), "item 4", "a "+keptLinesFile, true)
	switch {
	case err != nil:
		return "item 4's lines for the step are lost: " + err.Error()
	case !found:
		return "item 4's lines for the step are lost: the run shipped no " + keptLinesFile
	}
	s := fmt.Sprintf("item 4 kept %d lines for the step", kept.ByPeriod[keptSwapPeriod])
	for _, p := range kept.Pods {
		if p.Period != keptSwapPeriod {
			continue
		}
		cover := "covered"
		if !p.Covers {
			var gaps []string
			for _, g := range p.Gaps {
				gaps = append(gaps, fmt.Sprintf("a gap from %s to %s (%s)", stampUTC(g.From), stampUTC(g.To), g.Why))
			}
			cover = strings.Join(gaps, ", ")
		}
		for _, pl := range p.Planned {
			cover += fmt.Sprintf("; the %s at %s", strings.ReplaceAll(pl.What, "_", " "), stampUTC(pl.At))
		}
		s += fmt.Sprintf(", %s: %s", p.Pod, cover)
	}
	return s
}
