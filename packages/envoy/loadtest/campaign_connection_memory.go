package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// campaignMemorySplitStates is the split's three states, each at most a partial minute, three whole ones and a
// minute for the sessions to go.
const campaignMemorySplitStates = 3 * 5 * time.Minute

func (c *campaign) splitsMemory(r campaignPlannedRun) bool {
	return r.Shape == c.st.Config.MemorySplit && r.Kind == shapeKindFirst && r.Steps == nil
}

func (c *campaign) memorySplitTime() time.Duration {
	return time.Duration(c.st.Config.Warmup+c.st.Config.HeadroomDuration) + campaignMemorySplitStates
}

func (c *campaign) readConnectionMemory(ctx context.Context, j *campaignJob, instance string) {
	if _, err := os.Stat(filepath.Join(j.Dir, connectionMemoryStatesFile)); err != nil && !splitRecorded(j) {
		return
	}
	read := []string{"connection-memory", "-step", j.Dir, "-project", c.st.Config.Project, "-instance", instance}
	code, err := c.tools.Loadgen(ctx, read)
	if err := commandFailed("connection-memory of "+j.Name, code, err); err != nil {
		c.say("the run %s has no whole %s, which no verdict reads: %v. Cloud Monitoring keeps its samples for 6 weeks: loadgen %s", j.Name, connectionMemoryFile, err, strings.Join(read, " "))
	}
}

func splitRecorded(j *campaignJob) bool {
	_, err := os.Stat(filepath.Join(j.Dir, connectionMemorySplitStatesFile))
	return err == nil
}

// readMemorySplit reads a judged run's memory again once the run has ended: its judge read it when its measured
// step ended, before the split's step.
func (c *campaign) readMemorySplit(ctx context.Context, j *campaignJob) error {
	if !splitRecorded(j) {
		return nil
	}
	inst, err := readCampaignInstance(j.Dir)
	if err != nil {
		return err
	}
	c.readConnectionMemory(ctx, j, inst.Name)
	c.st.ReportDue = true
	return nil
}
