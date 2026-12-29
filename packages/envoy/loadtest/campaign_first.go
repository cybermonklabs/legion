package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	firstGateReview   = "review"
	firstGatePause    = "pause"
	firstGateDefect   = "defect"
	firstGateReleased = "released"

	firstVerdictPass     = "pass"
	firstVerdictFail     = "fail"
	firstVerdictUnusable = "unusable"

	campaignFirstPriority = "ep-32-cache"
)

type campaignFirstGate struct {
	Kind           string     `json:"kind"`
	Dump           int        `json:"dump,omitempty"`
	Since          time.Time  `json:"since"`
	Reference      string     `json:"reference,omitempty"`
	ComputedCutoff *time.Time `json:"computed_cutoff,omitempty"`
	Cutoff         *time.Time `json:"cutoff,omitempty"`
	FrozenBy       string     `json:"frozen_by,omitempty"`
	ReviewAt       *time.Time `json:"review_at,omitempty"`
	PauseUsed      bool       `json:"pause_used,omitempty"`
	Verdict        string     `json:"verdict,omitempty"`
	ReleasedAt     *time.Time `json:"released_at,omitempty"`
	Reason         string     `json:"reason,omitempty"`
	Priority       string     `json:"priority,omitempty"`
	BlockedShapes  []string   `json:"blocked_shapes,omitempty"`
}

type campaignFirstDecision struct {
	hold, review, priority bool
	why                    string
}

func (c *campaign) firstHolds(shape string) bool { return c.firstDecision(shape).hold }

func (c *campaign) firstDecision(shape string) campaignFirstDecision {
	cfg, g := c.st.Config, c.st.FirstGate
	switch {
	case cfg.FirstAlone == "" || slices.Contains(strings.Split(cfg.FirstAlone, ","), shape):
		return campaignFirstDecision{}
	case !cfg.FirstAuto:
		return campaignFirstDecision{hold: c.st.FirstPassed == ""}
	}
	if why := c.firstSpoiled(shape); why != "" {
		return campaignFirstDecision{hold: true, why: why}
	}
	switch {
	case g != nil && g.Kind == firstGateReleased:
		return campaignFirstDecision{hold: slices.Contains(g.BlockedShapes, shape)}
	case c.st.FirstPassed != "":
		return campaignFirstDecision{why: "the word -first-passed " + c.st.FirstPassed}
	case g == nil || g.Kind == firstGateDefect:
		return campaignFirstDecision{hold: true}
	case g.Kind == firstGatePause:
		due := g.ReviewAt != nil && !c.now().Before(*g.ReviewAt)
		return campaignFirstDecision{hold: !due, review: due, why: "the review of the repair pause " + g.Reference + " is due"}
	case g.Verdict == firstVerdictPass:
		return campaignFirstDecision{why: cfg.FirstAlone + "'s first run passes"}
	case g.Verdict == firstVerdictUnusable:
		return campaignFirstDecision{priority: true, why: cfg.FirstAlone + "'s first run gave no usable result"}
	case g.Cutoff != nil && !c.now().Before(*g.Cutoff):
		return campaignFirstDecision{why: fmt.Sprintf("the review cutoff %s came with %s's first run %s", stampUTC(*g.Cutoff), cfg.FirstAlone,
			map[bool]string{true: "failed", false: "not judged yet"}[g.Verdict == firstVerdictFail])}
	}
	return campaignFirstDecision{hold: true}
}

func (c *campaign) firstSpoiled(shape string) string {
	if len(c.st.Dumps) == 0 || len(c.st.Dumps[len(c.st.Dumps)-1].Copies) == 0 {
		return ""
	}
	serving, source := c.copyOf(c.st.Dumps[len(c.st.Dumps)-1], shape)
	for _, cp := range []*campaignCopy{serving, source} {
		switch rc := cp.Recall; {
		case cp.Dead != "":
			return "its copy " + cp.Key + " is gone: " + cp.Dead
		case rc != nil && rc.Passed != nil && !*rc.Passed:
			return "the recall check of its copy " + cp.Key + " is not a pass" + ruledBy(false, rc.DecidedBy)
		case cp.SearchIndex != nil && cp.SearchIndex.Fix == "":
			return "its copy " + cp.Key + " has an invalid search index: " + cp.SearchIndex.Breaks
		}
	}
	return ""
}

func (c *campaign) firstMoveHeld(cp *campaignCopy) bool {
	return !slices.ContainsFunc(cp.Shapes, func(shape string) bool { return !c.firstHolds(shape) })
}

func (c *campaign) firstOrder(jobs []*campaignJob) []*campaignJob {
	g := c.st.FirstGate
	if g == nil || g.Priority == "" {
		return jobs
	}
	ahead, rest := []*campaignJob{}, []*campaignJob{}
	for _, j := range jobs {
		if j.Shape == g.Priority {
			ahead = append(ahead, j)
		} else {
			rest = append(rest, j)
		}
	}
	return append(ahead, rest...)
}

func (c *campaign) firstLatest(ctx context.Context, d *campaignDump) (map[string]time.Time, error) {
	var runs []campaignPlannedRun
	for _, j := range c.st.Jobs {
		if j.Role == campaignRoleShape && j.Dump == d.Index && j.State == jobQueued && j.Shape != c.st.Config.FirstAlone {
			runs = append(runs, *j.Planned)
		}
	}
	latest := map[string]time.Time{}
	if len(runs) == 0 {
		return latest, nil
	}
	now, copyLife := c.now(), c.st.Config.copyLife()
	recallTime := c.st.Config.RecallTime
	if v := c.version(); v != nil {
		recallTime = v.Time
	}
	hostOf := func(shape string) string {
		cp := c.recallHostCopy(d, shape, runs)
		if (!c.recallPinned(d, runs) || cp.Key != tableCopyPrepared || c.recallHostShape(shape)) && c.waitsForHost(d, cp) {
			return cp.Key
		}
		return ""
	}
	extra := append(c.planCopies(d, runs), "-warmup", campaignMaxWarmup.String(), "-places", strconv.Itoa(max(1, c.places(runs)-1)))
	if slices.ContainsFunc(runs, func(r campaignPlannedRun) bool { return hostOf(r.Shape) != "" }) {
		extra = append(extra, "-recall-time", c.recallReserve(recallTime).String())
	}
	plan, err := c.plan(ctx, c.path("dumps", strconv.Itoa(d.Index), "plan-first.json"), d.Snapshot, now, runs, true, hostOf, extra)
	if err != nil {
		return nil, err
	}
	at, err := planIndex(runs, plan.Waves[0].Runs)
	if err != nil {
		return nil, err
	}
	for i, r := range runs {
		shape, err := c.shapeOf(r.Shape)
		if err != nil {
			return nil, err
		}
		t, left := plan.Waves[0].Runs[at[i]], c.checkLife(shape, r)
		serving, source := c.copyOf(d, r.Shape)
		startBy := t.StartBy
		if source.Ready != nil {
			_, startBy = runWindow(*source.Ready)
		}
		end := maxTime(t.End, t.CloneStart.Add(c.st.Config.runLife(shape)-campaignLifeMargin-left)).Add(campaignLifeMargin)
		if hostOf(r.Shape) != "" {
			end = end.Add(c.recallReserve(recallTime))
		}
		slack := startBy.Sub(t.ReplayStart)
		if left <= 0 {
			slack = min(slack, left)
		}
		if c.job(serving.Job) == nil {
			if over := now.Add(copyLife).Sub(end); over < 0 {
				slack = min(slack, over)
			}
			if source != serving {
				deleted, err := c.copyDeleted(source)
				if err != nil {
					return nil, err
				}
				slack = min(slack, deleted.Sub(t.CloneStart))
			}
		} else {
			deleted, err := c.copyDeleted(serving)
			if err != nil {
				return nil, err
			}
			slack = min(slack, deleted.Sub(end))
		}
		if by, ok := latest[r.Shape]; !ok || now.Add(slack).Before(by) {
			latest[r.Shape] = now.Add(slack)
		}
	}
	return latest, nil
}

func (c *campaign) copyDeleted(cp *campaignCopy) (time.Time, error) {
	at, err := time.Parse(time.RFC3339, argAfterFlag(c.job(cp.Job).Args, "--delete-after"))
	if err != nil {
		return at, fmt.Errorf("the copy %s's --delete-after: %w", cp.Key, err)
	}
	return at, nil
}

func (c *campaign) openFirstGate(ctx context.Context, d *campaignDump) error {
	if !c.st.Config.FirstAuto {
		return nil
	}
	if c.st.FirstGate == nil {
		c.st.FirstGate = &campaignFirstGate{Kind: firstGateReview, Since: c.now()}
	}
	g := c.st.FirstGate
	if g.Kind == firstGateReleased || g.ComputedCutoff != nil && g.Dump == d.Index {
		return nil
	}
	latest, err := c.firstLatest(ctx, d)
	if err != nil {
		return fmt.Errorf("the review cutoff of %s's first run: %w", c.st.Config.FirstAlone, err)
	}
	computed, by := c.now(), "no other run waits"
	for i, shape := range slices.Sorted(maps.Keys(latest)) {
		if i == 0 || latest[shape].Before(computed) {
			computed, by = latest[shape], shape+"'s run needs it"
		}
	}
	computed = computed.UTC().Truncate(time.Second)
	g.Dump, g.Verdict, g.ComputedCutoff, g.Cutoff = d.Index, "", &computed, &computed
	if asked := c.st.Config.FirstCutoff; asked != nil && asked.After(computed) {
		c.say("-first-cutoff %s is refused: it is later than the computed cutoff %s, which stands", stampUTC(*asked), stampUTC(computed))
	} else if asked != nil {
		g.Cutoff = asked
	}
	c.say("dump %d: %s's first run goes alone; the other runs start by themselves at the review cutoff %s, or sooner on a pass or on no usable result; the latest cutoff from the copy's actual times is %s, since %s",
		d.Index, c.st.Config.FirstAlone, stampUTC(*g.Cutoff), stampUTC(computed), by)
	return c.save()
}

func (c *campaign) firstFilesLost(j *campaignJob) bool {
	return j.State == jobSucceeded && !j.Fetched && j.Reads >= campaignFetchReads
}

func (c *campaign) firstGoesOn(j *campaignJob) bool {
	g := c.st.FirstGate
	if g == nil || j.Role != campaignRoleShape || c.firstRunOf(c.st.Dumps[j.Dump-1], c.st.Config.FirstAlone) != j {
		return false
	}
	return g.Kind != firstGateReleased || slices.ContainsFunc(c.st.Jobs, func(o *campaignJob) bool {
		return o != j && o.Role == campaignRoleShape && !o.Fetched && o.State != jobLate && !c.firstHolds(o.Shape)
	})
}

func (c *campaign) readFirstVerdict(ctx context.Context, d *campaignDump) error {
	g, j := c.st.FirstGate, c.firstRunOf(d, c.st.Config.FirstAlone)
	if g.Verdict != "" || j == nil {
		return nil
	}
	switch {
	case j.State == jobLate || j.State == jobFailed && j.Fetched && !j.Measured || c.firstFilesLost(j):
		g.Verdict = firstVerdictUnusable
		c.say("%s's first run %s gave no usable result: %s", j.Shape, j.Name, cmp.Or(j.Late, j.Failure, "its files are not whole after its reads"))
		return c.save()
	case !j.Measured && !(j.State == jobSucceeded && j.Fetched):
		return nil
	}
	if !j.Judged {
		if err := c.judge(ctx, j); err != nil {
			return err
		}
		j.Judged, c.st.ReportDue = true, true
	}
	run, _, err := judgeShapeRun(shapeRunArg{Name: j.Shape, Case: j.Case, Dir: j.Dir}, judgeOptions{table: &c.table, sqlProxyVersion: c.st.Config.SQLProxy.Version})
	if err != nil {
		return err
	}
	g.Verdict = firstVerdictFail
	switch {
	case run.Void || run.Late:
		g.Verdict = firstVerdictUnusable
	case run.Passes:
		g.Verdict = firstVerdictPass
	}
	c.say("%s's first run %s is judged %s before its recall check decides whether it counts; its report is %s: %s", j.Shape, j.Name, g.Verdict,
		filepath.Join(j.Dir, reportFile), cmp.Or(strings.Join(append(run.VoidReasons, run.Reasons...), "; "), "no line misses its limit"))
	if err := c.save(); err != nil {
		return err
	}
	return c.reportDue(ctx)
}

func (c *campaign) firstReleased() bool {
	g := c.st.FirstGate
	return g != nil && g.Kind == firstGateReleased && len(g.BlockedShapes) == 0
}

func (c *campaign) updateFirstGate(ctx context.Context) error {
	g, d := c.st.FirstGate, c.st.Dumps[len(c.st.Dumps)-1]
	if g == nil || g.Kind == firstGateReleased || g.ComputedCutoff == nil || g.Dump != d.Index {
		return nil
	}
	if err := c.readFirstVerdict(ctx, d); err != nil {
		return err
	}
	decision := c.firstDecision("")
	if decision.hold {
		return nil
	}
	now := c.now()
	if decision.review {
		latest, err := c.firstLatest(ctx, d)
		if err != nil {
			return err
		}
		for _, shape := range slices.Sorted(maps.Keys(latest)) {
			if latest[shape].Before(now) {
				g.BlockedShapes = append(g.BlockedShapes, shape)
				c.say("%s's run no longer fits this dump's copy at its life, by %s: it waits for a new forecast", shape, stampUTC(latest[shape]))
			}
		}
	}
	g.Kind, g.ReleasedAt, g.Reason = firstGateReleased, &now, decision.why
	if decision.priority {
		g.Priority = campaignFirstPriority
	}
	c.say("dump %d: the other runs of this dump's plan start now: %s", d.Index, g.Reason)
	return c.save()
}

func (c *campaign) firstNap() time.Duration {
	g := c.st.FirstGate
	if g == nil || g.Kind == firstGateReleased {
		return c.poll
	}
	due := map[string]*time.Time{firstGateReview: g.Cutoff, firstGatePause: g.ReviewAt}[g.Kind]
	if due == nil || !due.After(c.now()) {
		return c.poll
	}
	return min(c.poll, due.Sub(c.now()))
}

func (c *campaign) reviewFirst(ctx context.Context, jobs []*campaignJob, places int) error {
	if err := c.drive(ctx, jobs, places, func() bool { return !c.firstHolds("") || slices.ContainsFunc(c.st.Jobs, c.settles) }); err != nil || c.st.Outcome != nil {
		return err
	}
	if err := c.settle(ctx); err != nil || c.standingMiss() != "" || !c.firstHolds("") {
		return err
	}
	if slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
		return j.State != jobQueued && j.State != jobLate && !j.Fetched || c.pendingRecall(j) != nil
	}) {
		return nil
	}
	if why := c.firstSpoiled(""); why != "" {
		if err := c.writeResults(); err != nil {
			return err
		}
		return fmt.Errorf("%w: %s. The other runs need a valid copy or its recorded fix", errCampaignWaits, why)
	}
	if g := c.st.FirstGate; g.Kind == firstGateDefect {
		if err := c.writeResults(); err != nil {
			return err
		}
		return fmt.Errorf("%w: the common defect %s holds every other run, its next review %s; no time ends it: -first-passed REFERENCE does, once it is fixed or the runs are shown to count",
			errCampaignWaits, g.Reference, stampUTC(*g.ReviewAt))
	}
	return c.sleep(ctx, c.firstNap())
}

func (c *campaign) firstBlocked() string {
	g := c.st.FirstGate
	if g == nil || g.Kind != firstGateReleased || !slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool { return j.State == jobQueued && c.firstHolds(j.Shape) }) {
		return ""
	}
	return fmt.Sprintf("%s did not fit this dump's copy at the review %s: each needs a new forecast, and -first-passed REFERENCE starts what still can", strings.Join(g.BlockedShapes, ", "), stampUTC(*g.ReleasedAt))
}

func parseFirstTime(flag, value string) (*time.Time, error) {
	if value == "" {
		return nil, nil
	}
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil, fmt.Errorf("-%s %q is not an RFC 3339 time", flag, value)
	}
	return &at, nil
}

func (c *campaign) resumeFirst(given map[string]bool, cutoff, pause, defect, review string) error {
	if !given["first-cutoff"] && !given["first-pause"] && !given["first-defect"] && !given["first-review"] {
		return nil
	}
	if !c.st.Config.FirstAuto {
		return errors.New("-first-cutoff, -first-pause, -first-defect and -first-review belong to a campaign started with -first-auto")
	}
	if c.st.FirstGate == nil {
		c.st.FirstGate = &campaignFirstGate{Kind: firstGateReview, Since: c.now()}
	}
	g := c.st.FirstGate
	if g.Kind == firstGateReleased {
		return fmt.Errorf("the other runs were released at %s (%s): nothing is left to hold", stampUTC(*g.ReleasedAt), g.Reason)
	}
	if given["first-cutoff"] {
		at, err := parseFirstTime("first-cutoff", cutoff)
		switch j := c.firstRunOf(c.st.Dumps[len(c.st.Dumps)-1], c.st.Config.FirstAlone); {
		case err != nil:
			return err
		case at == nil:
			return errors.New("-first-cutoff is an RFC 3339 time, not empty")
		case g.FrozenBy != "":
			return fmt.Errorf("-first-cutoff %s is refused: the cutoff %s was frozen by the first run's Job %s", cutoff, stampUTC(*g.Cutoff), g.FrozenBy)
		case j != nil && j.State != jobQueued:
			return fmt.Errorf("-first-cutoff %s is refused: the cutoff %s is frozen because the first run's Job %s is made", cutoff, stampUTC(*g.Cutoff), j.Name)
		case g.Cutoff != nil && at.After(*g.Cutoff):
			return fmt.Errorf("-first-cutoff %s is refused: it is later than the cutoff %s (computed %s)", cutoff, stampUTC(*g.Cutoff), stampUTC(*g.ComputedCutoff))
		}
		c.st.Config.FirstCutoff = at
		if g.Cutoff != nil {
			g.Cutoff = at
		}
		c.say("the review cutoff of %s's first run is %s", c.st.Config.FirstAlone, stampUTC(*at))
	}
	if !given["first-pause"] && !given["first-defect"] && !given["first-review"] {
		return nil
	}
	at, err := parseFirstTime("first-review", review)
	reference := strings.TrimSpace(pause + defect)
	switch {
	case err != nil:
		return err
	case given["first-pause"] == given["first-defect"] || reference == "" || at == nil || !at.After(c.now()):
		return errors.New("give -first-pause REFERENCE or -first-defect REFERENCE, one of the two, with -first-review, an RFC 3339 time to come")
	case given["first-pause"] && g.PauseUsed:
		return fmt.Errorf("-first-pause is refused: the pause %s holds one review time, %s, which cannot be moved", g.Reference, stampUTC(*g.ReviewAt))
	case given["first-pause"] && g.Kind == firstGateDefect:
		return fmt.Errorf("-first-pause is refused: the common defect %s holds the runs until -first-passed", g.Reference)
	case given["first-pause"] && g.Cutoff != nil && !c.now().Before(*g.Cutoff):
		return fmt.Errorf("-first-pause is refused: the review cutoff %s has come", stampUTC(*g.Cutoff))
	}
	g.Kind, g.Since, g.Reference, g.ReviewAt = firstGateDefect, c.now(), reference, at
	if given["first-pause"] {
		g.Kind, g.PauseUsed = firstGatePause, true
	}
	c.say("the %s %s holds every run but %s's first, its review %s", g.Kind, reference, c.st.Config.FirstAlone, stampUTC(*at))
	return nil
}

func (c *campaign) firstGateText() string {
	g := c.st.FirstGate
	if g == nil {
		return ""
	}
	at := func(t *time.Time) string {
		if t == nil {
			return "none"
		}
		return stampUTC(*t)
	}
	text := fmt.Sprintf("%s's first run goes alone. Its verdict: %s. Review cutoff: %s, the latest from the copy's times %s. ", c.st.Config.FirstAlone, cmp.Or(g.Verdict, "none yet"), at(g.Cutoff), at(g.ComputedCutoff))
	if g.FrozenBy != "" {
		text += "The cutoff was frozen by the first Job " + g.FrozenBy + ". "
	}
	switch g.Kind {
	case firstGateReleased:
		text += fmt.Sprintf("The other runs were released at %s: %s.", at(g.ReleasedAt), g.Reason)
	case firstGateReview:
		text += "The other runs wait for that review."
	default:
		text += fmt.Sprintf("The %s %s holds the other runs, its review %s.", g.Kind, g.Reference, at(g.ReviewAt))
	}
	if len(g.BlockedShapes) > 0 {
		text += " A new forecast is needed for " + strings.Join(g.BlockedShapes, ", ") + "."
	}
	return "## The first run alone\n\n" + text + "\n\n"
}
