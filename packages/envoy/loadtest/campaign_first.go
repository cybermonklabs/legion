package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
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

	firstWordStart = "start"
	firstWordHold  = "hold"

	campaignFirstPriority = "ep-32-cache"

	campaignFirstWordConfigMap = "-first-word"
	campaignRunWordConfigMap   = "-run-word"
	campaignFirstWordFile      = "first-word.json"
)

// campaignWordRun is a run that a person's word asks for before any report does: the second run of a shape
// whose first goes on, or the first of a shape that the table starts on a word alone, and then its second too.
type campaignWordRun struct {
	Shape     string       `json:"shape"`
	Kind      shapeRunKind `json:"kind"`
	Reference string       `json:"reference"`
	Decided   bool         `json:"decided"`
}

func (w campaignWordRun) due() bool { return !w.Decided }

func (c *campaign) awaitsWord(shape string) bool {
	s, _ := c.table.shape(shape)
	return s.OnWord && !slices.ContainsFunc(c.st.WordRuns, func(w campaignWordRun) bool { return w.Shape == shape })
}

// moveAwaitsWord is whether each shape of a move still waits for its word: the move holds the prepared copy for
// hours, and the word may wait for a clone of that copy that this campaign does not make.
func (c *campaign) moveAwaitsWord(cp *campaignCopy) bool {
	return !slices.ContainsFunc(cp.Shapes, func(shape string) bool { return !c.awaitsWord(shape) })
}

// takeRunWord takes each shape that the word in the ConfigMap names, as often as it names it and no oftener, since
// the ConfigMap stays after its word is taken. A shape has one second run by word at most.
func (c *campaign) takeRunWord(ctx context.Context) error {
	if len(c.st.Waves) == 0 || c.st.Config.DryRun {
		return nil
	}
	name := c.st.ID + campaignRunWordConfigMap
	word, err := c.kube.FirstWord(ctx, name)
	if err == nil && word == nil {
		return nil
	}
	if err == nil && (strings.TrimSpace(word.Reference) == "" || slices.ContainsFunc(word.Shapes, func(shape string) bool { _, known := c.table.shape(shape); return !known })) {
		err = fmt.Errorf("it has no reference, or the table lacks one of its shapes %q", word.Shapes)
	}
	if err != nil {
		if err.Error() != c.wordRefused {
			c.wordRefused = err.Error()
			c.say("the word in the ConfigMap %s is not taken: %v", name, err)
		}
		return nil
	}
	named := map[string]int{}
	for _, shape := range word.Shapes {
		named[shape]++
		taken, second := 0, false
		for _, w := range c.st.WordRuns {
			if w.Shape == shape {
				taken, second = taken+1, second || w.Kind == shapeKindSecond
			}
		}
		if taken >= named[shape] || second {
			continue
		}
		w := campaignWordRun{Shape: shape, Kind: shapeKindFirst, Reference: word.Reference}
		if taken > 0 || slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleShape && j.Shape == shape }) {
			w.Kind = shapeKindSecond
		}
		c.st.WordRuns = append(c.st.WordRuns, w)
		c.say("the word %s starts %s's %s run", w.Reference, shape, w.Kind)
		if err := c.save(); err != nil {
			return err
		}
	}
	return nil
}

// campaignFirstWord is a person's word, after the first run's measured step and while its later steps go
// on, on whether the other runs start. Word alone decides: Verdict is what the judge found, kept beside it,
// since a machine that missed a limit need not hold the others back. A hold is for a fault that would spend
// the other runs too, so no time ends it: a later start does. The sums name files which only the process
// that brings the word holds.
type campaignFirstWord struct {
	Run          string    `json:"run"`
	Word         string    `json:"word"`
	Verdict      string    `json:"verdict"`
	ReportSHA256 string    `json:"report_sha256"`
	GroupSHA256  string    `json:"group_sha256"`
	Shapes       []string  `json:"shapes"`
	Reference    string    `json:"reference"`
	At           time.Time `json:"at"`
}

func (g *campaignFirstGate) wordHolds() bool { return g.Word != nil && g.Word.Word == firstWordHold }

type campaignFirstGate struct {
	Kind           string     `json:"kind"`
	Dump           int        `json:"dump"`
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

	Word *campaignFirstWord `json:"word,omitempty"`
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
	if d := c.st.Dumps[len(c.st.Dumps)-1]; len(d.Copies) > 0 {
		serving, source := c.copyOf(d, shape)
		switch {
		case shape != "" && c.copyGone(serving):
			return campaignFirstDecision{}
		case c.missStands(serving) || c.missStands(source):
			return campaignFirstDecision{hold: true}
		}
	}
	switch {
	case g.Kind == firstGateReleased:
		return campaignFirstDecision{hold: slices.Contains(g.BlockedShapes, shape)}
	case c.st.FirstPassed != "":
		return campaignFirstDecision{why: "the word -first-passed " + c.st.FirstPassed}
	case g.Kind == firstGateDefect:
		return campaignFirstDecision{hold: true}
	case g.Kind == firstGatePause:
		due := !c.now().Before(*g.ReviewAt)
		return campaignFirstDecision{hold: !due, review: due, why: "the review of the repair pause " + g.Reference + " is due"}
	case g.Word != nil && g.Word.Word == firstWordStart:
		return campaignFirstDecision{why: fmt.Sprintf("the word %s starts them, with %s's measured step judged %s", g.Word.Reference, cfg.FirstAlone, g.Word.Verdict)}
	case g.wordHolds():
		return campaignFirstDecision{hold: true}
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

func (c *campaign) copyExpired(cp *campaignCopy) (time.Time, bool) {
	made := c.job(cp.Job)
	if cp.Ready == nil || made == nil {
		return time.Time{}, false
	}
	ends, err := c.copyDeleted(cp)
	released, _ := c.deletion(made)
	return ends, err == nil && (released != nil || made.NoInstance || c.now().Add(time.Duration(c.st.Config.Clone)).After(ends))
}

func (c *campaign) copyGone(cp *campaignCopy) bool {
	_, expired := c.copyExpired(cp)
	return cp.Dead != "" || expired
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
		if j.Role != campaignRoleShape || j.Dump != d.Index || j.State != jobQueued || j.Shape == c.st.Config.FirstAlone {
			continue
		}
		if serving, _ := c.copyOf(d, j.Shape); !c.copyGone(serving) {
			runs = append(runs, *j.Planned)
		}
	}
	latest := map[string]time.Time{}
	if len(runs) == 0 {
		return latest, nil
	}
	now := c.now()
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
			life := c.st.Config.copyLife()
			if serving.Role == campaignRoleDerive {
				life = c.st.Config.deriveLife()
			}
			if over := now.Add(life).Sub(end); over < 0 {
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
			// The campaign's own deletion comes after the last start that runWindow gives.
			swept, err := c.copySwept(serving)
			if err != nil {
				return nil, err
			}
			slack = min(slack, swept.Sub(end))
		}
		if by, ok := latest[r.Shape]; !ok || now.Add(slack).Before(by) {
			latest[r.Shape] = now.Add(slack)
		}
	}
	return latest, nil
}

var campaignKeepCopyShape = regexp.MustCompile(`^d[1-9][0-9]*-c[1-9][0-9]*$`)

// keepCopy takes -keep-copy on a -resume. It can name a copy of a dump that comes later.
func (c *campaign) keepCopy(name string) error {
	if c.st.KeepCopy != "" && c.st.KeepCopy != name {
		return fmt.Errorf("-keep-copy %s is refused: the campaign keeps the copy %s, and no more than one stands longer", name, c.st.KeepCopy)
	}
	c.st.KeepCopy = name
	for _, d := range c.st.Dumps {
		for _, cp := range d.Copies {
			if !c.keptCopy(cp) {
				continue
			}
			if err := c.refuseKeptClone(cp); err != nil {
				return err
			}
			if cp.Instance == "" {
				continue
			}
			if _, expired := c.copyExpired(cp); expired {
				return fmt.Errorf("-keep-copy %s names the copy %s, which is deleted or due to be", name, cp.Key)
			}
			if err := c.sayCopyEnds(d, cp); err != nil {
				return err
			}
		}
	}
	return c.save()
}

func (c *campaign) refuseKeptClone(cp *campaignCopy) error {
	if !c.keptCopy(cp) || cp.Role == campaignRolePrepare {
		return nil
	}
	return fmt.Errorf("-keep-copy %s names the copy %s, which is made from the prepared one and lives no longer than a clone", c.st.KeepCopy, cp.Key)
}

// copySwept is a copy's instance's delete time.
func (c *campaign) copySwept(cp *campaignCopy) (time.Time, error) {
	at, err := time.Parse(time.RFC3339, argAfterFlag(c.job(cp.Job).Args, "--delete-after"))
	if err != nil {
		return at, fmt.Errorf("the copy %s's --delete-after: %w", cp.Key, err)
	}
	return at, nil
}

// copyDeleted is when a copy is deleted: by the campaign that prepared it, counted from when it was ready,
// or by the sweeper at its instance's delete time, whichever comes first. The sweeper alone deletes the
// copy that -keep-copy names.
func (c *campaign) copyDeleted(cp *campaignCopy) (time.Time, error) {
	at, err := c.copySwept(cp)
	if err != nil || cp.Role != campaignRolePrepare || cp.Ready == nil || c.keptCopy(cp) {
		return at, err
	}
	if own := cp.Ready.Add(campaignCopyStands); own.Before(at) {
		return own, nil
	}
	return at, nil
}

func (c *campaign) firstCounted() (bool, error) {
	rep, err := c.latestReport()
	if err != nil || rep == nil {
		return false, err
	}
	for _, s := range rep.Shapes {
		for _, r := range s.Runs {
			if s.Name == c.st.Config.FirstAlone && r.Counted && slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
				return j.Dir == r.Dir && c.st.Dumps[j.Dump-1].ServerCommit == c.st.Config.ServerCommit
			}) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (c *campaign) turnFirstGate(d *campaignDump) error {
	g := c.st.FirstGate
	if !c.st.Config.FirstAuto || g.Dump == d.Index {
		return nil
	}
	counted, err := c.firstCounted()
	if err != nil {
		return err
	}
	next := &campaignFirstGate{Kind: firstGateReview, Dump: d.Index, Since: c.now()}
	switch {
	case g.Kind == firstGateReleased:
		next.Kind, next.Since, next.ReleasedAt, next.Reason = g.Kind, g.Since, g.ReleasedAt, g.Reason
	case g.Kind == firstGateDefect:
		next.Kind, next.Since, next.Reference, next.ReviewAt = g.Kind, g.Since, g.Reference, g.ReviewAt
	case counted:
		next.Kind, next.ReleasedAt, next.Reason = firstGateReleased, &next.Since, c.st.Config.FirstAlone+"'s run on an earlier dump counts"
	}
	c.st.FirstGate, c.st.Config.FirstCutoff = next, nil
	return c.save()
}

func (c *campaign) openFirstGate(ctx context.Context, d *campaignDump) error {
	g := c.st.FirstGate
	if !c.st.Config.FirstAuto || g.Kind == firstGateReleased || g.ComputedCutoff != nil {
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
	g.ComputedCutoff, g.Cutoff = &computed, &computed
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
	}
	spread, err := readReplaySpread(c.st.Config.Schedule, c.st.Config.ScheduleStart)
	if err != nil {
		return err
	}
	run, _, err := judgeShapeRun(shapeRunArg{Name: j.Shape, Case: j.Case, Dir: j.Dir}, judgeOptions{table: &c.table, sqlProxyVersion: c.st.Config.SQLProxy.Version, spread: spread, rehearsal: c.st.Config.Rehearsal != "", running: !j.Fetched})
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
	c.say("%s's first run %s is judged %s; its report is %s: %s", j.Shape, j.Name, g.Verdict,
		filepath.Join(j.Dir, reportFile), cmp.Or(strings.Join(append(run.VoidReasons, run.Reasons...), "; "), "no line misses its limit"))
	return c.save()
}

func (w campaignFirstWord) check(first *campaignJob, waiting []string, now time.Time) error {
	isSum := func(s string) bool {
		b, err := hex.DecodeString(s)
		return err == nil && len(b) == sha256.Size
	}
	shapes := slices.Clone(w.Shapes)
	slices.Sort(shapes)
	switch {
	case w.Run != first.Name:
		return fmt.Errorf("it is on the run %q, not on %s", w.Run, first.Name)
	case w.Word != firstWordStart && w.Word != firstWordHold:
		return fmt.Errorf("its word is %q, neither %s nor %s", w.Word, firstWordStart, firstWordHold)
	case !slices.Contains([]string{firstVerdictPass, firstVerdictFail, firstVerdictUnusable}, w.Verdict):
		return fmt.Errorf("its verdict is %q, not %s, %s or %s", w.Verdict, firstVerdictPass, firstVerdictFail, firstVerdictUnusable)
	case !isSum(w.ReportSHA256) || !isSum(w.GroupSHA256):
		return fmt.Errorf("its report_sha256 %q and group_sha256 %q are not two SHA-256 sums", w.ReportSHA256, w.GroupSHA256)
	case strings.TrimSpace(w.Reference) == "":
		return errors.New("it names no reference")
	case w.At.Before(first.CreatedAt) || w.At.After(now):
		return fmt.Errorf("it was given at %s, which is not between the creation of %s and now", stampUTC(w.At), first.Name)
	case !slices.Equal(shapes, waiting):
		return fmt.Errorf("it is for %s, and %s wait", strings.Join(shapes, ","), strings.Join(waiting, ","))
	}
	return nil
}

// takeFirstWord gives the gate the word that a process with a Google identity brings, since this one reads
// no run before its end, and after a hold the start that ends it. It touches the gate alone, never the first run.
func (c *campaign) takeFirstWord(ctx context.Context, d *campaignDump) error {
	g, first := c.st.FirstGate, c.firstRunOf(d, c.st.Config.FirstAlone)
	held := g.wordHolds()
	if !c.googleLater || first == nil || !held && (g.Word != nil || g.Verdict != "" || first.State != jobRunning) {
		return nil
	}
	var waiting []string
	for _, j := range c.st.Jobs {
		if j.Role == campaignRoleShape && j.State == jobQueued && c.firstHolds(j.Shape) {
			waiting = append(waiting, j.Shape)
		}
	}
	slices.Sort(waiting)
	waiting = slices.Compact(waiting)
	name := c.st.ID + campaignFirstWordConfigMap
	if awaited := fmt.Sprintf("run=%s shapes=%s", first.Name, strings.Join(waiting, ",")); awaited != c.wordAwaited {
		c.wordAwaited = awaited
		c.say("FIRST WORD AWAITED in the ConfigMap %s: %s", name, awaited)
	}
	word, err := c.kube.FirstWord(ctx, name)
	if err == nil && (word == nil || held && word.Word == firstWordHold) {
		return nil
	}
	if err == nil {
		err = word.check(first, waiting, c.now())
	}
	if err != nil {
		if err.Error() != c.wordRefused {
			c.wordRefused = err.Error()
			c.say("the word in the ConfigMap %s is not taken, and the other runs wait on: %v", name, err)
		}
		return nil
	}
	g.Word = word
	c.say("the word %s is %s for the other runs; %s's measured step is judged %s, its report %s, and the run %s goes on as it was",
		word.Reference, word.Word, first.Shape, word.Verdict, word.ReportSHA256, first.Name)
	return c.save()
}

// keepsItsSteps is true of the first run that a word came for while it went on. The word is for the other
// runs and changes nothing of that one, so none that waits for its place cuts its later steps.
func (c *campaign) keepsItsSteps(j *campaignJob) bool {
	g := c.st.FirstGate
	return g != nil && g.Word != nil && g.Word.Run == j.Name
}

// endHeldRuns makes each run late that a hold kept until its clone could no longer be made in time for its
// last start.
func (c *campaign) endHeldRuns(d *campaignDump) error {
	for _, j := range c.st.Jobs {
		if j.Role != campaignRoleShape || j.Dump != d.Index || j.State != jobQueued || !c.firstHolds(j.Shape) {
			continue
		}
		_, from := c.copyOf(d, j.Shape)
		if from.Ready == nil {
			continue
		}
		_, startBy := runWindow(*from.Ready)
		if !c.now().Add(time.Duration(c.st.Config.Clone)).After(startBy) {
			continue
		}
		if err := c.late(j, runLateForHold, false, fmt.Sprintf("the word %s held it, and no word to start came in time for its clone to be made and patched before its start by %s, 24 hours after its copy %s was ready",
			c.st.FirstGate.Word.Reference, stampUTC(startBy), from.Key)); err != nil {
			return err
		}
	}
	return nil
}

func (c *campaign) firstReleased() bool {
	g := c.st.FirstGate
	return g != nil && g.Kind == firstGateReleased && len(g.BlockedShapes) == 0
}

func (c *campaign) updateFirstGate(ctx context.Context) error {
	g, d := c.st.FirstGate, c.st.Dumps[len(c.st.Dumps)-1]
	if g == nil || g.Kind == firstGateReleased || g.ComputedCutoff == nil || d.Done != "" {
		return nil
	}
	if err := c.takeFirstWord(ctx, d); err != nil {
		return err
	}
	if err := c.readFirstVerdict(ctx, d); err != nil {
		return err
	}
	decision := c.firstDecision("")
	if decision.hold && g.wordHolds() {
		return c.endHeldRuns(d)
	}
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

func (c *campaign) firstWaits(why string) error {
	if err := c.writeResults(); err != nil {
		return err
	}
	return fmt.Errorf("%w: %s", errCampaignWaits, why)
}

func (c *campaign) reviewFirst(ctx context.Context, d *campaignDump, jobs []*campaignJob, places int) error {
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
	if first := c.firstRunOf(d, c.st.Config.FirstAlone); first != nil && first.State == jobQueued {
		if c.rulingWaits() {
			return c.loadRulingWait()
		}
		if waits := c.inputWaits(); len(waits) > 0 {
			return c.firstWaits(strings.Join(waits, "; "))
		}
	}
	if !slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool { return j.State == jobQueued }) {
		why := fmt.Sprintf("every run of dump %d that waited for %s's first run is late, so the next dump owes them", d.Index, c.st.Config.FirstAlone)
		if g := c.st.FirstGate; g.wordHolds() {
			why += ": the word " + g.Word.Reference + " held them, and no word to start came in time"
		}
		return c.endDump(d, why)
	}
	if g := c.st.FirstGate; g.Kind == firstGateDefect {
		return c.firstWaits(fmt.Sprintf("the common defect %s holds every other run, its next review %s; no time ends it: -first-passed REFERENCE does, once it is fixed or the runs are shown to count",
			g.Reference, stampUTC(*g.ReviewAt)))
	}
	if c.st.FirstGate.wordHolds() {
		if err := c.handOver(ctx); err != nil {
			return err
		}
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
	g := c.st.FirstGate
	if g.Kind == firstGateReleased {
		return fmt.Errorf("the other runs were released at %s (%s): nothing is left to hold", stampUTC(*g.ReleasedAt), g.Reason)
	}
	if given["first-cutoff"] {
		at, err := parseFirstTime("first-cutoff", cutoff)
		switch {
		case err != nil:
			return err
		case at == nil:
			return errors.New("-first-cutoff is an RFC 3339 time, not empty")
		case g.FrozenBy != "":
			return fmt.Errorf("-first-cutoff %s is refused: the cutoff %s is frozen since the first run's Job %s was made", cutoff, stampUTC(*g.Cutoff), g.FrozenBy)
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
		text += "The cutoff is frozen since the Job " + g.FrozenBy + " was made. "
	}
	switch g.Kind {
	case firstGateReleased:
		text += fmt.Sprintf("The other runs were released at %s: %s.", at(g.ReleasedAt), g.Reason)
	case firstGateReview:
		if g.wordHolds() {
			text += "The word " + g.Word.Reference + " holds the other runs until a word to start, and no time ends it."
		} else {
			text += "The other runs wait for that review."
		}
	default:
		text += fmt.Sprintf("The %s %s holds the other runs, its review %s.", g.Kind, g.Reference, at(g.ReviewAt))
	}
	if len(g.BlockedShapes) > 0 {
		text += " A new forecast is needed for " + strings.Join(g.BlockedShapes, ", ") + "."
	}
	return "## The first run alone\n\n" + text + "\n\n"
}
