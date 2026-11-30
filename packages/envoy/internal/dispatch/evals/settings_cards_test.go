package evals

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
)

// pullRequestReads counts the statements sent on the pool it traces that read
// delivery_pull_requests: the history's pull requests (delivery.ReadPullRequestsMergedBefore) and
// their attribution (readAttribution, the candidates walk among them).
type pullRequestReads struct{ reads atomic.Int64 }

func (c *pullRequestReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "delivery_pull_requests") {
		c.reads.Add(1)
	}
	return ctx
}

func (c *pullRequestReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestACardRenameReadsNoPullRequestAndWritesWhatAWholeWalkWrites (dispatch://INFRA-2918, phase D
// at ten times the rate, rewriteCards): a rename of the staging gate moves the values of the
// cards' rows alone (settingsMoves), and no pull request decides any of them, since each push run
// counts for the projects its stored CI members name. Two databases load one history and walk it
// whole. In the first, the staging gate is renamed to a job no run holds, then back, then to the
// staging deploy's job, which the gate, the card before it, then takes from the staging deploy's
// card; each pass sends no statement that reads delivery_pull_requests (where the rewrite of the
// whole history read every pull request and its attribution: the bound is none, as no card's row
// reads a pull request), and writes rows of the evals the rename moves alone, some of the gate's
// among them; after each, the first holds what the second's whole walk under the same settings
// holds.
func TestACardRenameReadsNoPullRequestAndWritesWhatAWholeWalkWrites(t *testing.T) {
	t.Parallel()
	rewriting, deliveries := newSettingsRig(t, walkBatch)
	walking, _ := newSettingsRig(t, walkBatch)
	reads := &pullRequestReads{}
	rewriting.registry = rewriting.tracedStore(t, reads)
	rewriting.expectSameAsWalk(t, "the first whole walk", walking)
	settings := deliveries.Settings
	for _, rename := range []struct {
		what string
		name *string
	}{
		{"the staging gate renamed to a job no run holds", new("staging-e2e / run-v2")},
		{"the staging gate renamed back", deliveries.Settings.StagingE2EJobName},
		{"the staging gate renamed to the staging deploy's job", deliveries.Settings.StagingApplyJobName},
	} {
		prev := settings
		settings.StagingE2EJobName = rename.name
		slugs, families := settingsMoves(prev, settings)
		if len(families) != 0 || !slices.Contains(slugs, SlugStagingE2E) {
			t.Fatalf("%s moves the families %v and the evals %v, and the check needs the gate's and no family", rename.what, families, slugs)
		}
		rewriting.putSettings(t, settings, alice)
		walking.putSettings(t, settings, alice)
		before := rewriting.dayRows(t)
		reads.reads.Store(0)
		rewriting.pass(t)
		if sent := reads.reads.Load(); sent != 0 {
			t.Errorf("%s: the pass sent %d statements that read delivery_pull_requests, want none", rename.what, sent)
		}
		moved := movedRows(before, rewriting.dayRows(t))
		gate := 0
		for _, row := range moved {
			switch slug := slugOf(row.ProjectKey, row.EvalID); {
			case slug == SlugStagingE2E:
				gate++
			case !slices.Contains(slugs, slug):
				t.Errorf("%s: the pass wrote %s's row of %s, which the rename does not move (it moves %v)", rename.what, row.EvalID, row.Day.Format("2006-01-02"), slugs)
			}
		}
		if gate == 0 {
			t.Errorf("%s: the pass wrote no row of the staging gate, and the check would show nothing", rename.what)
		}
		walking.exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
		walking.settle(t)
		rewriting.expectSameAsWalk(t, rename.what, walking)
		t.Logf("%s: the pass wrote %d rows of %v, %d of them the gate's", rename.what, len(moved), slugs, gate)
	}
}
