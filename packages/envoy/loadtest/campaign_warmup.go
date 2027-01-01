package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	campaignMeasuredStep  = "shape"
	campaignMeasuredPath  = "/work/steps/" + campaignMeasuredStep
	campaignWarmupEndFile = campaignMeasuredPath + "/warmup-done"
	campaignMaxWarmup     = 2 * time.Hour
	warmupSettled         = "settled"
	warmupLimit           = "limit"
	warmupByHand          = "by_hand"
)

type warmupMinute struct {
	At          time.Time `json:"at"`
	ReadOpsPerS float64   `json:"read_ops_per_s"`
	CPU         float64   `json:"cpu"`
}

type warmupReading struct {
	At              time.Time            `json:"at"`
	ReadMean        float64              `json:"read_mean"`
	ReadPeak        float64              `json:"read_peak"`
	CPUMean         float64              `json:"cpu_mean"`
	CPUPreviousMean float64              `json:"cpu_previous_mean"`
	Minutes         []warmupMinute       `json:"minutes"`
	ReadMinutes     []cloudsqlGaugePoint `json:"read_minutes"`
}

func (r warmupReading) settled() bool {
	return r.ReadMean < 0.05*r.ReadPeak && math.Abs(r.CPUMean-r.CPUPreviousMean) <= 0.05
}

func (r warmupReading) text() string {
	return fmt.Sprintf("at %s: last 10 minutes' mean disk reads %.3f/s, highest minute %.3f/s; mean CPU %.2f%%, preceding 10 minutes %.2f%%", stampUTC(r.At), r.ReadMean, r.ReadPeak, 100*r.CPUMean, 100*r.CPUPreviousMean)
}

func readWarmupPoints(reads, cpu []cloudsqlPoint, started, at time.Time, minimum time.Duration) (*warmupReading, error) {
	base := started.Truncate(time.Minute)
	if base.Before(started) {
		base = base.Add(time.Minute)
	}
	byRead, byCPU := map[time.Time]float64{}, map[time.Time]float64{}
	for _, p := range reads {
		if !p.At.After(at) {
			byRead[p.At] = p.Value / cloudsqlAlignment.Seconds()
		}
	}
	for _, p := range cpu {
		if !p.At.After(at) {
			byCPU[p.At] = p.Value
		}
	}
	var last *warmupReading
	var missing []string
	peak := 0.0
	var readMinutes []cloudsqlGaugePoint
	for end := base.Add(time.Minute); !end.After(at); end = end.Add(time.Minute) {
		value, read := byRead[end]
		if !read {
			missing = append(missing, stampUTC(end))
			continue
		}
		peak = max(peak, value)
		readMinutes = append(readMinutes, cloudsqlGaugePoint{At: end, Value: value})
		if end.Before(started.Add(max(minimum, 30*time.Minute))) {
			continue
		}
		if len(missing) > 0 {
			continue
		}
		r := &warmupReading{At: end, ReadPeak: peak}
		complete := true
		for n := 19; n >= 0; n-- {
			minute := end.Add(-time.Duration(n) * time.Minute)
			read, haveRead := byRead[minute]
			cpu, haveCPU := byCPU[minute]
			if !haveRead || !haveCPU {
				complete = false
				break
			}
			r.Minutes = append(r.Minutes, warmupMinute{At: minute, ReadOpsPerS: read, CPU: cpu})
			if n < 10 {
				r.ReadMean += read / 10
				r.CPUMean += cpu / 10
			} else {
				r.CPUPreviousMean += cpu / 10
			}
		}
		if !complete {
			continue
		}
		last = r
		last.ReadMinutes = readMinutes
		if r.settled() {
			return r, nil
		}
	}
	if last != nil {
		return last, nil
	}
	return nil, fmt.Errorf("Cloud Monitoring has no complete warm-up reading by %s; disk-read minutes missing: %s; both CPU ten-minute windows must also be complete", stampUTC(at), strings.Join(missing, ", "))
}

type campaignWarmup struct {
	SettledAt *time.Time     `json:"settled_at,omitempty"`
	EndedAt   *time.Time     `json:"ended_at,omitempty"`
	EndedBy   string         `json:"ended_by,omitempty"`
	Reading   *warmupReading `json:"reading,omitempty"`
	Unread    string         `json:"unread,omitempty"`
}

func (w *campaignWarmup) end(at time.Time, by string) {
	w.EndedAt = &at
	switch {
	case by == warmupEndedByBound:
		w.EndedBy = warmupLimit
	case w.SettledAt != nil:
		w.EndedBy = warmupSettled
	default:
		w.EndedBy = warmupByHand
	}
}

func (w *campaignWarmup) text() string {
	how := map[string]string{warmupSettled: ", settled", warmupLimit: " at its limit, not settled", warmupByHand: ", by a file that no campaign touched"}
	reading := "no campaign read its disk reads and CPU"
	if w.Reading != nil {
		reading = w.Reading.text()
	}
	if w.Unread != "" {
		reading += "; unread: " + w.Unread
	}
	return "its warm-up ended " + stampUTC(*w.EndedAt) + how[w.EndedBy] + ": " + reading
}

func warmupOf(kept *campaignWarmup, replay warmupRecord) *campaignWarmup {
	if kept == nil {
		kept = &campaignWarmup{}
	}
	if kept.EndedAt == nil && !replay.End.IsZero() {
		kept.end(replay.End, replay.EndedBy)
	}
	return kept
}

func (r shapeRun) warmupText() string {
	w := r.Record.Warmup
	if w == nil || w.EndedAt == nil {
		return "absent"
	}
	if w.EndedBy == warmupLimit {
		return "**" + w.text() + "**"
	}
	return w.text()
}

func (r shapeRun) dataCacheText() string {
	if r.Instance.DataCacheEnabled {
		return "yes"
	}
	return "no"
}

type campaignWarmupLook struct {
	Step      string
	Instance  string
	StartedAt time.Time
	EndFile   bool
	EndedAt   time.Time
	EndedBy   string
}

// campaignStartSlack is the wait for room in the cluster that the life of a run's instance is reckoned
// with, beside its planned clone. The life counts from the Job's creation, so a longer wait takes the
// margin of the run's later steps.
const campaignStartSlack = 45 * time.Minute

func (c *campaign) saySlowStart(j *campaignJob, started time.Time) error {
	if started.IsZero() {
		started = c.now()
	}
	clone, used := time.Duration(c.st.Config.Clone), started.Sub(j.CreatedAt)
	if j.SlowStart || used <= clone+campaignStartSlack {
		return nil
	}
	j.SlowStart = true
	c.say("SLOW START: the run %s (%s) used %s of its instance's life before its warm-up, over the %s planned for its clone and the %s of waiting for room that its life is reckoned with: its margin shrinks, and the instance is deleted at %s",
		j.Name, j.what(), used.Round(time.Minute), clone, campaignStartSlack, argAfterFlag(j.Args, "--delete-after"))
	return c.save()
}

func (c *campaign) followWarmup(ctx context.Context, j *campaignJob) (unrecorded bool, err error) {
	if j.Warmup != nil && j.Warmup.EndedAt != nil {
		return false, nil
	}
	look, err := c.kube.Warmup(ctx, j.Name)
	if err == nil && (look.StartedAt.IsZero() || look.Step == campaignMeasuredStep) {
		err = c.saySlowStart(j, look.StartedAt)
	}
	if err != nil || look.StartedAt.IsZero() {
		return false, err
	}
	if !look.EndedAt.IsZero() && !c.now().Before(look.EndedAt) {
		return c.recordWarmup(ctx, j, look)
	}
	if look.Step != campaignMeasuredStep {
		return false, nil
	}
	return false, c.settleWarmup(ctx, j, look)
}

func (c *campaign) settleWarmup(ctx context.Context, j *campaignJob, look campaignWarmupLook) error {
	now := c.now()
	if look.EndFile || now.Before(look.StartedAt.Add(time.Duration(c.st.Config.Warmup))) {
		return nil
	}
	if j.Warmup != nil && j.Warmup.SettledAt != nil {
		return c.kube.EndWarmup(ctx, j.Name)
	}
	r, err := c.readWarmup(ctx, look, now)
	if j.Warmup == nil {
		j.Warmup = &campaignWarmup{}
	}
	if err != nil {
		j.Warmup.Unread = strings.Join(strings.Fields(err.Error()), " ")
		return nil
	}
	j.Warmup.Reading, j.Warmup.Unread = r, ""
	if !r.settled() {
		return nil
	}
	j.Warmup.SettledAt = &r.At
	c.say("the run %s (%s) ends its warm-up: %s", j.Name, j.what(), r.text())
	if err := c.save(); err != nil {
		return err
	}
	return c.kube.EndWarmup(ctx, j.Name)
}

func (c *campaign) recordWarmup(ctx context.Context, j *campaignJob, look campaignWarmupLook) (unrecorded bool, err error) {
	if j.Warmup == nil {
		j.Warmup = &campaignWarmup{}
	}
	if j.Warmup.Reading == nil {
		r, err := c.readWarmup(ctx, look, look.EndedAt)
		if err == nil {
			j.Warmup.Reading = r
		} else {
			j.Warmup.Unread = strings.Join(strings.Fields(err.Error()), " ")
		}
	}
	if c.googleLater {
		c.leaveReading(campaignLeftReading{Job: j.Name, Reading: leftWarmup, Instance: look.Instance, From: look.StartedAt, To: look.EndedAt})
	}
	j.Warmup.end(look.EndedAt, look.EndedBy)
	c.say("the run %s (%s): %s", j.Name, j.what(), j.Warmup.text())
	return false, c.save()
}

func (c *campaign) readWarmup(ctx context.Context, look campaignWarmupLook, at time.Time) (*warmupReading, error) {
	tokens, err := c.tokens(ctx)
	if err != nil {
		return nil, err
	}
	project := c.st.Config.Project
	from, to := look.StartedAt.Truncate(time.Minute), at.Truncate(time.Minute)
	read := func(metric, aligner string) ([]cloudsqlPoint, error) {
		return readCloudSQLSeries(ctx, shortClient, c.monitoring, tokens, project, metric, aligner, cloudsqlDatabaseID(project, look.Instance), from, to)
	}
	reads, err := read(cloudsqlDiskReadOpsMetric, cloudsqlAlignSum)
	if err != nil {
		return nil, err
	}
	cpu, err := read(cloudsqlCPUMetric, cloudsqlAlignMean)
	if err != nil {
		return nil, err
	}
	if limit := look.StartedAt.Add(campaignMaxWarmup); limit.Before(to) {
		to = limit
	}
	return readWarmupPoints(reads, cpu, look.StartedAt, to, time.Duration(c.st.Config.Warmup))
}

const campaignWarmupScript = `printf 'step %s\n' "$(cat /work/steps/current 2>/dev/null)"
[ ! -e ` + campaignWarmupEndFile + ` ] || echo 'end file'
grep -E ' loadgen run: (warm-up: |window .*: the warm-up ended )' ` + campaignMeasuredPath + `/run.log 2>/dev/null
echo instance
cat ` + campaignMeasuredPath + "/" + shapeInstanceFile + ` 2>/dev/null
true`

// Warmup reads the measured step's warm-up from its runner.
func (k kubeCampaignCluster) Warmup(ctx context.Context, name string) (campaignWarmupLook, error) {
	pod, err := k.runner(ctx, name)
	if errors.Is(err, errCampaignNoRunner) {
		return campaignWarmupLook{}, nil
	}
	if err != nil {
		return campaignWarmupLook{}, err
	}
	out, err := k.kubectl(ctx, "exec", pod, "-c", "runner", "--", "sh", "-c", campaignWarmupScript)
	if err != nil {
		return campaignWarmupLook{}, err
	}
	look, err := parseWarmupLook(out)
	if err != nil {
		return campaignWarmupLook{}, fmt.Errorf("the run %s's warm-up, read in runner %s: %w", name, pod, err)
	}
	return look, nil
}

func parseWarmupLook(out string) (campaignWarmupLook, error) {
	var look campaignWarmupLook
	head, instance, _ := strings.Cut(out, "\ninstance")
	for line := range strings.Lines(head) {
		line = strings.TrimSpace(line)
		if step, ok := strings.CutPrefix(line, "step"); ok {
			look.Step = strings.TrimSpace(step)
			continue
		}
		if line == "end file" {
			look.EndFile = true
			continue
		}
		stamp, said, _ := strings.Cut(line, " loadgen run: ")
		var err error
		if window, ok := strings.CutPrefix(said, "window "); ok {
			opened, _, _ := strings.Cut(window, " ")
			look.EndedBy = said[strings.LastIndex(said, " ")+1:]
			look.EndedAt, err = time.Parse(time.RFC3339, opened)
		} else {
			look.StartedAt, err = time.Parse(logTimeLayout, stamp)
		}
		if err != nil {
			return campaignWarmupLook{}, fmt.Errorf("the line %q of its run.log: %w", line, err)
		}
	}
	if instance = strings.TrimSpace(instance); instance != "" {
		var inst campaignInstance
		if err := json.Unmarshal([]byte(instance), &inst); err != nil {
			return campaignWarmupLook{}, fmt.Errorf("its %s: %w", shapeInstanceFile, err)
		}
		look.Instance = inst.Name
	}
	return look, nil
}

// EndWarmup preserves the end file's time, which both drivers use for their window.
func (k kubeCampaignCluster) EndWarmup(ctx context.Context, name string) error {
	pod, err := k.runner(ctx, name)
	if err != nil {
		return err
	}
	_, err = k.kubectl(ctx, "exec", pod, "-c", "runner", "--", "sh", "-c", "[ -e "+campaignWarmupEndFile+" ] || touch "+campaignWarmupEndFile)
	return err
}
