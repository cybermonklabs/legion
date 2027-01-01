package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const campaignPublicProjectsFile = "public-projects.json"

// keepPublicProjects takes a reading into inputs, in the place of the one before it. cluster.sh reads its
// time in whole seconds alone, and a created_at within that second would then be after it: the kept file
// holds the time and the keys alone.
func (c *campaign) keepPublicProjects(src, inputs string) (string, error) {
	r, err := readPublicProjects(src, c.now())
	if err != nil {
		return "", err
	}
	r = publicProjects{ReadAt: r.ReadAt.UTC().Truncate(time.Second), Keys: r.Keys}
	kept := filepath.Join(inputs, campaignPublicProjectsFile)
	before, _, err := readStepFile[publicProjects](kept, "public projects", "a reading of the public projects", true)
	if err != nil {
		return "", err
	}
	if before.ReadAt.After(r.ReadAt) {
		return "", fmt.Errorf("-public-projects %s was read at %s, before the reading of %s that the campaign has", src, stampUTC(r.ReadAt), stampUTC(before.ReadAt))
	}
	c.say("the projects that are public in production are taken as read at %s, for each Job made until %s", stampUTC(r.ReadAt), stampUTC(r.end()))
	return kept, writeIndentedJSON(kept, r)
}

// copyChecked is when a copy's Job checks its copy's projects for the last time, as planned. A
// preparation does so before its multiply, which no plan times: a reading that ends within the first
// half of its own life or of -copy-time could end before that.
func (c *campaign) copyChecked(cp *campaignCopy) time.Time {
	if cp.Role == campaignRoleDerive {
		return c.now().Add(time.Duration(c.st.Config.Clone))
	}
	return c.now().Add(min(time.Duration(c.st.Config.CopyTime), publicProjectsLife/2))
}

// lastWindowEnd is when a run made now with args ends its last window, as planned: each window checks
// the copy's projects at its start, and one that a reading's end stops costs the whole run.
func (c *campaign) lastWindowEnd(shape tableShape, r campaignPlannedRun, args []string) time.Time {
	cfg := c.st.Config
	planned := campaignReplayLists + time.Duration(cfg.Clone+cfg.Warmup+cfg.Window) + c.laterSteps(shape, r) + c.searchReadWait(r)
	if slices.Contains(args, "--pause-after-measured") {
		planned += c.readyMax() + campaignRecallStart + c.recallBound()
	}
	if argAfterFlag(args, "--swap-index") == swapModeSwap {
		planned += campaignSwapStart + campaignSwapBound
	}
	return c.now().Add(planned)
}

// publicProjectsLet tells whether a Job on dump d's copies may be made. The campaign waits for a newer
// reading where the one it has ends before until. A copy with a project that production has closed, and
// that -up-args does not list as accepted, can serve no more, and neither can the dump's other copies,
// which hold the same projects.
func (c *campaign) publicProjectsLet(d *campaignDump, what string, until time.Time) (bool, error) {
	if d.SeedManifest != "" {
		return true, nil
	}
	r, err := readPublicProjects(c.st.Config.PublicProjects, c.now())
	if err == nil && r.end().Before(until) {
		err = fmt.Errorf("the public projects were read at %s, which holds until %s, and the Job checks its copy until %s as planned", stampUTC(r.ReadAt), stampUTC(r.end()), stampUTC(until))
	}
	if err != nil {
		return false, fmt.Errorf("%w: %s is not made: %v: a new reading of the public projects, -resume -public-projects FILE", errCampaignWaits, what, err)
	}
	var accepted *acceptedPrivateProjects
	file, reason := argAfterFlag(c.st.Config.UpArgs, "--"+acceptPrivateFlag), argAfterFlag(c.st.Config.UpArgs, "--"+acceptPrivateReasonFlag)
	if file != "" || reason != "" {
		if accepted, err = readAcceptedPrivate(file, reason); err != nil {
			return false, fmt.Errorf("-up-args: %w", err)
		}
	}
	for _, cp := range d.Copies {
		rec, found, err := readStepFile[copyRecord](c.path("dumps", strconv.Itoa(d.Index), "copies", cp.Key, copyRecordFile), "copy", "a copy's copy.json", true)
		if err != nil {
			return false, err
		}
		if !found {
			continue
		}
		_, left, err := accepted.takeFrom(rec.productionProjects(), r)
		if err != nil {
			return false, fmt.Errorf("-up-args: %w", err)
		}
		if closed := r.requireAll(left); closed != nil {
			return false, c.closeCopies(d, closed)
		}
	}
	return true, nil
}

func (c *campaign) closeCopies(d *campaignDump, closed error) error {
	for _, cp := range d.Copies {
		if cp.Dead != "" {
			continue
		}
		why := closed.Error()
		if cp.Instance != "" {
			why += ": cluster.sh " + strings.Join(c.deleteInstanceArgs(cp.Instance), " ")
		}
		cp.Closed = true
		if err := c.copyDied(d, cp, why); err != nil {
			return err
		}
	}
	return nil
}
