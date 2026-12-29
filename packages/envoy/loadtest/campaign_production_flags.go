package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type campaignFlagsReading struct {
	Job string `json:"job"`
	productionFlags
}

func (podCampaignTools) ProductionFlags(ctx context.Context, project, instance string, at time.Time) (productionFlags, error) {
	tokens, err := googleTokenSource(ctx)
	if err != nil {
		return productionFlags{}, err
	}
	return readProductionFlags(ctx, campaignSQLAdmin, tokens, project, instance, at)
}

// The reading and the Job's arguments are saved before the create, so a campaign taken up after a
// crash knows what the Job's instance was held to.
func (c *campaign) giveProductionFlags(ctx context.Context, j *campaignJob) error {
	if j.Role != campaignRolePrepare && j.Role != campaignRoleDerive && j.Role != campaignRoleShape {
		return nil
	}
	read, err := c.tools.ProductionFlags(ctx, c.st.Config.Project, c.st.Config.ProdInstance, c.now())
	if err != nil {
		return fmt.Errorf("reading production's database flags, to which the instance of the Job %s (%s) is held: %w", j.Name, j.what(), err)
	}
	if err := os.MkdirAll(j.Dir, 0o755); err != nil {
		return err
	}
	file := filepath.Join(j.Dir, productionFlagsFile)
	if err := writeIndentedJSON(file, read); err != nil {
		return err
	}
	if i := slices.Index(j.Args, "--production-flags"); i >= 0 {
		j.Args[i+1] = file
	} else {
		j.Args = slices.Concat(j.Args, []string{"--production-flags", file})
	}
	c.st.ProductionFlags = append(c.st.ProductionFlags, campaignFlagsReading{Job: j.Name, productionFlags: read})
	if changed := c.productionFlagChanges(len(c.st.ProductionFlags) - 1); changed != "" {
		c.say("%s", changed)
	}
	return c.save()
}

func (c *campaign) productionFlagChanges(n int) string {
	if n == 0 {
		return ""
	}
	before, read := c.st.ProductionFlags[n-1], c.st.ProductionFlags[n]
	changed := read.changes(before.productionFlags)
	if len(changed) == 0 {
		return ""
	}
	return fmt.Sprintf("production changed between %s (the Job %s) and %s (the Job %s): %s",
		stampUTC(before.ReadAt), before.Job, stampUTC(read.ReadAt), read.Job, strings.Join(changed, "; "))
}

func (c *campaign) productionFlagsText() string {
	readings := c.st.ProductionFlags
	if len(readings) == 0 {
		return ""
	}
	var b strings.Builder
	last := readings[len(readings)-1]
	fmt.Fprintf(&b, "\n## Production's database flags\n\nRead before the create of each Job that makes an instance, which holds its instance to them: %s, from %s to %s (state.json's production_flags). ",
		plural(len(readings), "reading"), stampUTC(readings[0].ReadAt), stampUTC(last.ReadAt))
	var changes []string
	for n := range readings {
		if changed := c.productionFlagChanges(n); changed != "" {
			changes = append(changes, "- "+changed+".\n")
		}
	}
	if len(changes) == 0 {
		fmt.Fprintf(&b, "All give the same machine and flags: %s, %s, %s; %s.\n", last.Tier, last.Edition, last.DatabaseVersion, last.list())
		return b.String()
	}
	fmt.Fprintf(&b, "**They differ: production changed during the campaign.** An instance is held to the reading of its own Job.\n\n%s\nThe last gives %s, %s, %s; %s.\n",
		strings.Join(changes, ""), last.Tier, last.Edition, last.DatabaseVersion, last.list())
	return b.String()
}
