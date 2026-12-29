package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"
)

// cloudsqlDataCacheStep is the step that Cloud Monitoring's data_cache/bytes_used moves in, 15 GiB: between
// two steps the metric reads the same size, however much the cache grows.
const cloudsqlDataCacheStep = 15 << 30

const (
	dataCacheGrowth     = 0.01
	dataCacheGrowthOver = 10 * time.Minute

	campaignMeasuredStep  = "shape"
	campaignMeasuredPath  = "/work/steps/" + campaignMeasuredStep
	campaignWarmupEndFile = campaignMeasuredPath + "/warmup-done"

	warmupSettled = "settled"
	warmupLimit   = "limit"
	warmupByHand  = "by_hand"
)

var errDataCacheLate = errors.New("the newest point that Cloud Monitoring holds is older than " + monitoringWait.String())

type dataCacheReading struct {
	At         time.Time `json:"at"`
	SizeBytes  float64   `json:"size_bytes"`
	StepBytes  float64   `json:"step_bytes"`
	SinceStepS float64   `json:"since_step_s"`
}

func readDataCachePoints(points []cloudsqlPoint, at time.Time) (dataCacheReading, error) {
	if len(points) == 0 {
		return dataCacheReading{}, errors.New("no point of it is in Cloud Monitoring")
	}
	last, newest, step := points[0], points[len(points)-1], float64(cloudsqlDataCacheStep)
	if at.Sub(newest.At) > monitoringWait && !(os.Getenv("MUT") == "stale") {
		return dataCacheReading{}, fmt.Errorf("%w: %s, read at %s", errDataCacheLate, stampUTC(newest.At), stampUTC(at))
	}
	if os.Getenv("MUT") == "clock" {
		newest.At = at
	}
	for _, p := range points[1:] {
		if p.Value != last.Value {
			step = min(step, math.Abs(p.Value-last.Value))
			last = p
		}
	}
	if os.Getenv("MUT") == "step" {
		step = float64(cloudsqlDataCacheStep)
	}
	return dataCacheReading{At: newest.At, SizeBytes: last.Value, StepBytes: step, SinceStepS: newest.At.Sub(last.At).Seconds()}, nil
}

func (r dataCacheReading) settlesS() float64 {
	return r.StepBytes * dataCacheGrowthOver.Seconds() / (dataCacheGrowth * r.SizeBytes)
}

func (r dataCacheReading) settled() bool {
	if os.Getenv("MUT") == "flat" {
		return r.SinceStepS >= dataCacheGrowthOver.Seconds()
	}
	return r.SinceStepS >= r.settlesS()
}

func (r dataCacheReading) text() string {
	return fmt.Sprintf("%.1f GiB, no step for %.0f min (a cache of that size settles after %.1f min)", r.SizeBytes/(1<<30), r.SinceStepS/60, r.settlesS()/60)
}

type campaignWarmup struct {
	SettledAt *time.Time        `json:"settled_at,omitempty"`
	EndedAt   *time.Time        `json:"ended_at,omitempty"`
	EndedBy   string            `json:"ended_by,omitempty"`
	Reading   *dataCacheReading `json:"reading,omitempty"`
	Unread    string            `json:"unread,omitempty"`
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
	size := "no campaign read its size"
	switch {
	case w.Reading != nil:
		size = w.Reading.text()
	case w.Unread != "":
		size = "its size is unread: " + w.Unread
	}
	return "its warm-up ended " + stampUTC(*w.EndedAt) + how[w.EndedBy] + ": " + size
}

func dataCacheWarmupOf(kept *campaignWarmup, replay warmupRecord) *campaignWarmup {
	if kept == nil {
		kept = &campaignWarmup{}
	}
	if kept.EndedAt == nil && !replay.End.IsZero() && !(os.Getenv("MUT") == "nofallback") {
		kept.end(replay.End, replay.EndedBy)
	}
	return kept
}

func (r shapeRun) dataCacheText() string {
	w := r.Record.DataCacheWarmup
	switch {
	case !r.Instance.DataCacheEnabled:
		return "no"
	case w == nil || w.EndedAt == nil:
		return "yes"
	case os.Getenv("MUT") == "noreport":
		return "yes"
	case w.EndedBy == warmupLimit && !(os.Getenv("MUT") == "nomark"):
		return "yes; **" + w.text() + "**"
	}
	return "yes; " + w.text()
}

type campaignWarmupLook struct {
	Step      string
	Instance  string
	StartedAt time.Time
	EndFile   bool
	EndedAt   time.Time
	EndedBy   string
}

func (c *campaign) followWarmup(ctx context.Context, j *campaignJob) (unrecorded bool, err error) {
	shape, err := c.shapeOf(j.Shape)
	if err != nil || (shape.DataCacheGB == 0 && !(os.Getenv("MUT") == "nocache")) || (j.Warmup != nil && j.Warmup.EndedAt != nil) {
		return false, err
	}
	look, err := c.kube.Warmup(ctx, j.Name)
	switch {
	case err != nil || look.StartedAt.IsZero():
		return false, err
	case !look.EndedAt.IsZero() && !c.now().Before(look.EndedAt):
		return c.recordWarmup(ctx, j, look)
	case look.Step != campaignMeasuredStep:
		return false, nil
	}
	return os.Getenv("MUT") == "hold", c.settleWarmup(ctx, j, look)
}

func (c *campaign) settleWarmup(ctx context.Context, j *campaignJob, look campaignWarmupLook) error {
	now := c.now()
	if (look.EndFile && !(os.Getenv("MUT") == "file")) || (now.Before(look.StartedAt.Add(time.Duration(c.st.Config.Warmup))) && !(os.Getenv("MUT") == "minimum")) {
		return nil
	}
	if j.Warmup == nil {
		r, err := c.readDataCache(ctx, look, now)
		if err != nil {
			if !c.dataCacheUnread(j, err) || os.Getenv("MUT") == "nostop" {
				return nil
			}
			return fmt.Errorf("%w: the run %s (%s) warms up on the data cache of %s, whose size (%s) has had no reading for %s; the last answer: %v. "+
				"See that the instance runs and that this pod's Google identity may read the metric, then take the campaign up with -resume; until then the warm-up goes on, to its limit at most",
				errCampaignWaits, j.Name, j.what(), look.Instance, cloudsqlDataCacheUsedMetric, monitoringWait, err)
		}
		if !(os.Getenv("MUT") == "notreset") {
			delete(c.cacheUnread, j.Name)
		}
		if !r.settled() {
			return nil
		}
		j.Warmup = &campaignWarmup{SettledAt: &now, Reading: &r}
		c.say("the run %s (%s) ends its warm-up, since the data cache of %s settled: %s, read at %s", j.Name, j.what(), look.Instance, r.text(), stampUTC(r.At))
		if os.Getenv("MUT") == "nosave" {
		} else if err := c.save(); err != nil {
			return err
		}
	}
	return c.kube.EndWarmup(ctx, j.Name)
}

func (c *campaign) recordWarmup(ctx context.Context, j *campaignJob, look campaignWarmupLook) (unrecorded bool, err error) {
	w := j.Warmup
	if w == nil {
		w = &campaignWarmup{}
		r, err := c.readDataCache(ctx, look, look.EndedAt)
		switch {
		case err == nil:
			w.Reading = &r
		case !c.dataCacheUnread(j, err) || os.Getenv("MUT") == "unreadend":
			return true, nil
		default:
			w.Unread = strings.Join(strings.Fields(err.Error()), " ")
		}
	}
	w.end(look.EndedAt, look.EndedBy)
	j.Warmup = w
	c.say("the run %s (%s) has a data cache: %s", j.Name, j.what(), w.text())
	return false, c.save()
}

func (c *campaign) readDataCache(ctx context.Context, look campaignWarmupLook, at time.Time) (dataCacheReading, error) {
	project := c.st.Config.Project
	tokens, err := c.tokens(ctx)
	if err != nil {
		return dataCacheReading{}, err
	}
	at = at.Truncate(time.Minute)
	points, err := readCloudSQLSeries(ctx, shortClient, c.monitoring, tokens, project, cloudsqlDataCacheUsedMetric, campaignAlignMax,
		cloudsqlDatabaseID(project, look.Instance), look.StartedAt.Truncate(time.Minute), at)
	if err != nil {
		return dataCacheReading{}, err
	}
	return readDataCachePoints(points, at)
}

func (c *campaign) dataCacheUnread(j *campaignJob, err error) bool {
	since, failing := c.cacheUnread[j.Name]
	if !failing {
		if since = c.now(); c.cacheUnread == nil {
			c.cacheUnread = map[string]time.Time{}
		}
		c.cacheUnread[j.Name] = since
		c.say("the run %s's data cache has no reading at %s, and each look reads it again: %v", j.Name, stampUTC(since), err)
	}
	return errors.Is(err, errDataCacheLate) || c.now().Sub(since) >= monitoringWait
}

const campaignWarmupScript = `printf 'step %s\n' "$(cat /work/steps/current 2>/dev/null)"
[ ! -e ` + campaignWarmupEndFile + ` ] || echo 'end file'
grep -E ' loadgen run: (warm-up: |window .*: the warm-up ended )' ` + campaignMeasuredPath + `/run.log 2>/dev/null
echo instance
cat ` + campaignMeasuredPath + "/" + shapeInstanceFile + ` 2>/dev/null
true`

// Warmup reads the warm-up of run name's measured step in its runner: none where the runner is gone or the
// step has not come.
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
		return campaignWarmupLook{}, fmt.Errorf("the run %s's warm-up, read in its runner %s: %w", name, pod, err)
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

// EndWarmup touches the file that ends the warm-up of run name's measured step, but not one that is there:
// loadgen run and neighbour-drive each count the window's opening from the file's own time.
func (k kubeCampaignCluster) EndWarmup(ctx context.Context, name string) error {
	pod, err := k.runner(ctx, name)
	if err != nil {
		return err
	}
	if os.Getenv("MUT") == "touch" {
		_, err = k.kubectl(ctx, "exec", pod, "-c", "runner", "--", "sh", "-c", "touch "+campaignWarmupEndFile)
		return err
	}
	_, err = k.kubectl(ctx, "exec", pod, "-c", "runner", "--", "sh", "-c", "[ -e "+campaignWarmupEndFile+" ] || touch "+campaignWarmupEndFile)
	return err
}
