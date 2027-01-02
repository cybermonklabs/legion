package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const (
	campaignExitGoogle   = 6
	campaignExitHandOver = 7

	campaignFlagsConfigMap   = "-production-flags"
	campaignHandOverFlagsAge = 24 * time.Hour

	leftCopyMemory = "the copy's peak memory"
	leftWarmup     = "the warm-up's disk reads and CPU"
	leftVerdict    = "the run's files, and with them its verdict, its search times and its neighbours' CPU"
)

var (
	errCampaignGoogle   = errors.New("this process reads nothing at Google, and the campaign goes on only with such a reading")
	errCampaignHandOver = errors.New("the campaign needs no reading at Google until a Job of it ends")
)

type campaignHandOver struct {
	At              time.Time       `json:"at"`
	ProductionFlags productionFlags `json:"production_flags"`
}

// campaignLeftReading is a reading at Google that a process with no identity there left to a later
// one, with the times it covers. InstanceMayGo is true of each kind so far: Cloud Monitoring keeps an
// instance's series for 6 weeks and Cloud Logging a pod's lines for 30 days.
type campaignLeftReading struct {
	Job           string     `json:"job"`
	Reading       string     `json:"reading"`
	Step          string     `json:"step,omitempty"`
	Instance      string     `json:"instance,omitempty"`
	InstanceMayGo bool       `json:"instance_may_go"`
	From          time.Time  `json:"from"`
	To            time.Time  `json:"to"`
	ReadAt        *time.Time `json:"read_at,omitempty"`
	Unread        string     `json:"unread,omitempty"`
}

func (r campaignLeftReading) text() string {
	step, on := "", ""
	if r.Step != "" {
		step = " in its step " + r.Step
	}
	if r.Instance != "" {
		on = " on " + r.Instance
	}
	return fmt.Sprintf("%s of %s%s%s, from %s to %s", r.Reading, r.Job, step, on, stampUTC(r.From), stampUTC(r.To))
}

func (c *campaign) leaveReading(r campaignLeftReading) {
	if !slices.ContainsFunc(c.st.LeftReadings, func(o campaignLeftReading) bool { return o.Job == r.Job && o.Reading == r.Reading && o.Step == r.Step }) {
		r.InstanceMayGo = true
		c.st.LeftReadings = append(c.st.LeftReadings, r)
	}
}

func (c *campaign) leaveStepMemory(j *campaignJob, cp *campaignCopy, steps []campaignTimedStep) error {
	for _, s := range steps {
		if s.EndedAt.After(s.StartedAt) {
			c.leaveReading(campaignLeftReading{Job: j.Name, Reading: leftCopyMemory, Step: s.Step, Instance: cp.Instance, From: s.StartedAt, To: s.EndedAt})
		}
	}
	return c.save()
}

func (c *campaign) madeReadings(job string) {
	at := c.now()
	for i, r := range c.st.LeftReadings {
		if r.Job == job && r.ReadAt == nil {
			c.st.LeftReadings[i].ReadAt = &at
		}
	}
}

func (c *campaign) unread() []string {
	var out []string
	for _, r := range c.st.LeftReadings {
		if r.ReadAt == nil {
			out = append(out, r.text())
		}
	}
	return out
}

func (c *campaign) needsGoogle(format string, args ...any) error {
	why := fmt.Sprintf(format, args...)
	if left := c.unread(); len(left) > 0 {
		why += "; not read yet: " + strings.Join(left, "; ")
	}
	return fmt.Errorf("%w: %s", errCampaignGoogle, why)
}

func (c *campaign) checkHandOver() error {
	h := c.st.HandOver
	if h == nil {
		return c.needsGoogle("no process with a Google identity handed it over: take it up there with -resume -hand-over first")
	}
	if age := c.now().Sub(h.ProductionFlags.ReadAt); age > campaignHandOverFlagsAge {
		return c.needsGoogle("production's database flags, to which each new instance is held, were read at %s, over %s ago: write them again into the ConfigMap %s, or take it up with -resume -hand-over, where they can be read",
			stampUTC(h.ProductionFlags.ReadAt), campaignHandOverFlagsAge, c.st.ID+campaignFlagsConfigMap)
	}
	return nil
}

// takeGivenFlags takes the flags that a process with a Google identity reads again beside this one, so that
// a campaign longer than the hand-over's flags may be old still holds each new instance to fresh ones.
func (c *campaign) takeGivenFlags(ctx context.Context) error {
	h := c.st.HandOver
	if h == nil {
		return nil
	}
	name := c.st.ID + campaignFlagsConfigMap
	given, err := c.kube.GivenFlags(ctx, name)
	switch {
	case err != nil:
	case given == nil || !given.ReadAt.After(h.ProductionFlags.ReadAt):
		return nil
	case given.ReadAt.After(c.now()):
		err = fmt.Errorf("they were read at %s, which is still to come", stampUTC(given.ReadAt))
	case given.Instance != h.ProductionFlags.Instance:
		err = fmt.Errorf("they are of the instance %s, not %s", given.Instance, h.ProductionFlags.Instance)
	default:
		h.ProductionFlags = *given
		return c.save()
	}
	c.say("production's database flags in the ConfigMap %s are not taken, and those read at %s stay: %v", name, stampUTC(h.ProductionFlags.ReadAt), err)
	return nil
}

func (c *campaign) readProductionFlags(ctx context.Context) (productionFlags, error) {
	if !c.googleLater {
		return c.tools.ProductionFlags(ctx, c.st.Config.Project, c.st.Config.ProdInstance, c.now())
	}
	if err := c.takeGivenFlags(ctx); err != nil {
		return productionFlags{}, err
	}
	if err := c.checkHandOver(); err != nil {
		return productionFlags{}, err
	}
	return c.st.HandOver.ProductionFlags, nil
}

// handOver ends a process given -hand-over where only the cluster is waited for: the seed's parts are
// in their copy's pod, no recall check runs, no paused run waits for one, and each ended Job is read.
// A decided campaign whose last Jobs are deletes goes on here, since its end lists the instances at Google.
func (c *campaign) handOver(ctx context.Context) error {
	if !c.handsOver {
		return nil
	}
	if l := c.st.InstanceLoad; !c.st.Config.DryRun && (l == nil || l.ReadAt == nil) {
		return nil
	}
	for name, done := range c.carriers {
		select {
		case <-done:
		default:
			return nil
		}
		if j := c.job(name); c.carrierFailure(c.st.Dumps[j.Dump-1], j) != "" {
			return nil
		}
	}
	if slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
		running := j.State == jobRunning && (j.Role == campaignRoleRecall || (j.PausedAt != nil && !j.Resumed))
		return running || c.settles(j) || (!j.Fetched && (j.State == jobSucceeded || j.State == jobFailed))
	}) {
		return nil
	}
	if c.st.Outcome != nil && !slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
		return j.Role != campaignRoleDelete && (j.State == jobCreating || j.State == jobRunning)
	}) {
		return nil
	}
	flags, err := c.tools.ProductionFlags(ctx, c.st.Config.Project, c.st.Config.ProdInstance, c.now())
	if err != nil {
		return fmt.Errorf("reading production's database flags for the hand-over: %w", err)
	}
	c.st.HandOver = &campaignHandOver{At: c.now(), ProductionFlags: flags}
	return errCampaignHandOver
}

// asksForVerdict stops the process where a running run waits for an answer that its own files decide.
func (c *campaign) asksForVerdict(ctx context.Context, j *campaignJob) error {
	if !c.googleLater || j.Role != campaignRoleShape {
		return nil
	}
	if slices.Contains(j.Args, "--pause-after-measured") && !j.Resumed {
		if paused, err := c.kube.Paused(ctx, j.Name); err != nil {
			return err
		} else if paused {
			return c.needsGoogle("the run %s (%s) is paused after its measured step for its copy's recall check", j.Name, j.what())
		}
	}
	if j.Swap != nil && j.Swap.Answer == "" {
		if asked, err := c.kube.SwapAsked(ctx, j.Name); err != nil {
			return err
		} else if asked {
			return c.needsGoogle("the run %s (%s) asks for its index swap", j.Name, j.what())
		}
	}
	return nil
}

func (c *campaign) leavesFiles(j *campaignJob) (left bool, err error) {
	copied := (j.Role == campaignRolePrepare || j.Role == campaignRoleDerive) && j.State == jobSucceeded
	switch {
	case !c.googleLater || copied || j.Role == campaignRoleDelete:
		return false, nil
	case j.Role != campaignRoleShape:
		return false, c.needsGoogle("the Job %s (%s) ended %s, and Cloud Logging holds its files", j.Name, j.what(), j.State)
	}
	instance := ""
	for _, r := range c.st.LeftReadings {
		if r.Job == j.Name && r.Instance != "" {
			instance = r.Instance
		}
	}
	c.leaveReading(campaignLeftReading{Job: j.Name, Reading: leftVerdict, Instance: instance, From: j.CreatedAt, To: *j.EndedAt})
	return true, nil
}

func (c *campaign) readFiles(ctx context.Context, j *campaignJob) error {
	switch {
	case !c.googleLater:
		return c.kube.Fetch(ctx, j.Name, j.CreatedAt.Add(-time.Minute), c.now(), j.Dir)
	case j.Role == campaignRoleDelete:
		return nil
	}
	return c.kube.FetchLog(ctx, j.Name, j.Dir)
}

// googleLaterTools refuses the listing that a campaign's end and the delete of a lost run's instance need.
type googleLaterTools struct{ campaignTools }

func (googleLaterTools) ListInstances(context.Context, string, string) ([]json.RawMessage, error) {
	return nil, errCampaignGoogle
}

func (c *campaign) leaveGoogle() {
	c.googleLater, c.tools = true, googleLaterTools{c.tools}
	c.tokens = func(context.Context) (oauth2.TokenSource, error) { return nil, errCampaignGoogle }
}

func (c *campaign) endsWhole() error {
	if c.googleLater {
		return c.needsGoogle("the campaign is at its end, whose record lists the instances that are left")
	}
	if left := c.unread(); len(left) > 0 {
		return fmt.Errorf("the campaign does not end: a process with no Google identity left readings that none has made: %s", strings.Join(left, "; "))
	}
	return nil
}

func (c *campaign) endsForGoogle(err error) error {
	status := campaignExitHandOver
	if errors.Is(err, errCampaignGoogle) {
		status = campaignExitGoogle
	}
	if saveErr := errors.Join(c.writeResults(), c.save()); saveErr != nil {
		return errors.Join(saveErr, err)
	}
	if status == campaignExitHandOver {
		c.say("HANDED OVER, take it up with -resume -google-later within %s where nothing reads at Google: %v", campaignHandOverFlagsAge, err)
	} else {
		c.say("WAITS FOR A READING AT GOOGLE, take it up with -resume where one can be made: %v", err)
	}
	return exitStatusError{status: status, err: err}
}

func (c *campaign) readLeftWarmup(ctx context.Context, j *campaignJob) {
	for i, r := range c.st.LeftReadings {
		if r.Job != j.Name || r.Reading != leftWarmup || r.ReadAt != nil {
			continue
		}
		reading, err := c.readWarmup(ctx, campaignWarmupLook{Instance: r.Instance, StartedAt: r.From}, r.To)
		j.Warmup.Reading, j.Warmup.Unread = reading, ""
		if err != nil {
			j.Warmup.Unread = strings.Join(strings.Fields(err.Error()), " ")
		}
		c.st.LeftReadings[i].Unread = j.Warmup.Unread
	}
}

func (c *campaign) handOverText() string {
	h := c.st.HandOver
	if h == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## Handed over to a process with no Google identity\n\nHanded over at %s, with production's database flags read at %s. "+
		"**That process read nothing at Google, so this campaign does not show that a Job in the cluster can make its own readings there**: "+
		"the files and the verdict of a run, an instance's memory, disk reads and CPU, the list of instances and production's flags. "+
		"Another process makes them afterwards, over the times below; none needs its instance to live.\n\n", stampUTC(h.At), stampUTC(h.ProductionFlags.ReadAt))
	for _, r := range c.st.LeftReadings {
		read := "**not read yet, so nothing of it counts**"
		if r.ReadAt != nil {
			read = "read at " + stampUTC(*r.ReadAt)
			if r.Unread != "" {
				read = "asked for at " + stampUTC(*r.ReadAt) + " without an answer, " + r.Unread
			}
		}
		fmt.Fprintf(&b, "- %s: %s.\n", r.text(), read)
	}
	if len(c.st.LeftReadings) == 0 {
		b.WriteString("None was left.\n")
	}
	return b.String() + "\n"
}

func (k kubeCampaignCluster) Log(ctx context.Context, name string) (string, error) {
	return k.kubectl(ctx, "logs", "job/"+name)
}

// FetchLog reads a Job's files from its pod's own log, for a process that cannot read Cloud Logging.
func (k kubeCampaignCluster) FetchLog(ctx context.Context, name, dir string) error {
	log, err := k.Log(ctx, name)
	if err != nil {
		return err
	}
	if err := jobFilesOfLog(log, name, dir); err != nil {
		return fmt.Errorf("the log of the Job %s as kubectl gives it: %w", name, err)
	}
	return nil
}
