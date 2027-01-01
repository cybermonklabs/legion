package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const campaignNeighbourReleases = "neighbour-releases.json"

func keepNeighbourReleases(src, inputs string) (string, error) {
	if src == "" {
		return "", nil
	}
	if _, err := readNeighbourReleases(src); err != nil {
		return "", fmt.Errorf("-neighbour-releases: %w", err)
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return "", err
	}
	dst := filepath.Join(inputs, campaignNeighbourReleases)
	return dst, os.WriteFile(dst, b, 0o644)
}

// A rehearsal counts for nothing, so it may go without the releases and then reads no hour. The dry run's
// own shared run is no rehearsal: what it measures stands beside the counted runs.
func (c *campaign) readsNeighbourHours(j *campaignJob) bool {
	return j.Case == shapeShared && (c.st.Config.Rehearsal == "" || c.st.Config.NeighbourReleases != "")
}

func (c *campaign) readNeighbourHours(ctx context.Context, j *campaignJob, name string, at time.Time) (neighbourHoursFile, error) {
	cfg := c.st.Config
	file := filepath.Join(j.Dir, name)
	if err := os.MkdirAll(j.Dir, 0o755); err != nil {
		return neighbourHoursFile{}, err
	}
	args := []string{"neighbour-hours", "-profile", cfg.NeighbourProfile, "-project", cfg.Project, "-instance", cfg.ProdInstance,
		"-releases", cfg.NeighbourReleases, "-at", stampUTC(at), "-out", file}
	if cfg.NeighbourTier != "" {
		args = append(args, "-tier", cfg.NeighbourTier)
	}
	code, err := c.tools.Loadgen(ctx, args)
	if code == neighbourHoursNotHeld {
		code = 0
	}
	if err := commandFailed("neighbour-hours of "+j.Name, code, err); err != nil {
		return neighbourHoursFile{}, fmt.Errorf("the hours of the other databases' load at %s, which the shared run %s (%s) stands on, were not read: %w", stampUTC(at), j.Name, j.what(), err)
	}
	f, found, err := readWrittenFile[neighbourHoursFile](file, "a neighbour-hours output")
	if err == nil && !found {
		err = fmt.Errorf("neighbour-hours of %s wrote no %s", j.Name, file)
	}
	return f, err
}

// neighbourHoursLetStart is the reading before a shared run's Job, which costs nothing yet. It is made
// once in each process: a run it refuses stays queued until a resume, which may bring a later release.
func (c *campaign) neighbourHoursLetStart(ctx context.Context, j *campaignJob) (bool, error) {
	if !c.readsNeighbourHours(j) {
		return true, nil
	}
	if c.heldForNeighbourHours(j) {
		return false, nil
	}
	f, err := c.readNeighbourHours(ctx, j, neighbourHoursGateFileName, c.now())
	if err != nil || f.Holds {
		return err == nil, err
	}
	if c.hoursRefused == nil {
		c.hoursRefused = map[string]string{}
	}
	c.hoursRefused[j.Name] = f.Why
	c.say("%s's %s run %s is not made: the calibrated hour does not stand for the other databases' load at %s: %s", j.Shape, j.Kind, j.Name, stampUTC(f.At), f.Why)
	return false, nil
}

func (c *campaign) heldForNeighbourHours(j *campaignJob) bool {
	return j.State == jobQueued && c.hoursRefused[j.Name] != ""
}

func (c *campaign) heldForInput(j *campaignJob) bool {
	return c.heldForSearchIndex(j) || c.heldForWalkDepth(j) || c.heldForNeighbourHours(j)
}

func (c *campaign) inputWaits() []string {
	waits := c.searchIndexWaits()
	if slices.ContainsFunc(c.st.Jobs, c.heldForWalkDepth) {
		waits = append(waits, fmt.Sprintf("no run is made (%s): the word on the campaign's one depth of the graph walk, %s", c.st.WalkDepth.Breaks, campaignWalkDepthWait))
	}
	for _, j := range c.st.Jobs {
		if c.heldForNeighbourHours(j) {
			waits = append(waits, fmt.Sprintf("%s's %s run %s is not made, since the calibrated hour does not stand for the other databases' load (%s): -resume reads the hours again, with -neighbour-releases FILE where a release came; a new calibration needs a new campaign",
				j.Shape, j.Kind, j.Name, c.hoursRefused[j.Name]))
		}
	}
	return waits
}

// recordNeighbourHours is the reading a shared run is judged by, as of its replay's own start: hours pass
// between the Job's create and that start, and a release in them is one the first reading could not hold.
// Cloud Monitoring keeps the past, so it is made when the run is judged, and again on a resume where it
// failed.
func (c *campaign) recordNeighbourHours(ctx context.Context, j *campaignJob) error {
	if !c.readsNeighbourHours(j) {
		return nil
	}
	path := filepath.Join(j.Dir, shapeRunRecordFile)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) && j.Measured {
		path = filepath.Join(j.Dir, campaignMeasuredFile)
	}
	rec, _, err := readStepFile[struct {
		ReplayStart *time.Time `json:"replay_start"`
	}](path, "run record", "a run record", false)
	if err != nil || rec.ReplayStart == nil {
		return err
	}
	f, err := c.readNeighbourHours(ctx, j, neighbourHoursFileName, *rec.ReplayStart)
	if err != nil {
		return err
	}
	if !f.Holds {
		c.say("%s's %s run %s is void: at its replay's start, %s, the calibrated hour did not stand for the other databases' load: %s", j.Shape, j.Kind, j.Name, stampUTC(f.At), f.Why)
	}
	return nil
}

func (c *campaign) neighbourHoursText() string {
	var b strings.Builder
	for _, j := range c.st.Jobs {
		if c.heldForNeighbourHours(j) {
			fmt.Fprintf(&b, "- %s's %s run %s: %s.\n", j.Shape, j.Kind, j.Name, c.hoursRefused[j.Name])
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "\n## The shared runs that the hour of the other databases' load holds\n\nThe calibrated hour does not stand for that load now, so these runs are not made:\n\n" + b.String()
}
