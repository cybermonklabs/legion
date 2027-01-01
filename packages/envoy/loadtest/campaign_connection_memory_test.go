package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// memoryCampaignTools answers connection-memory in place of Cloud Monitoring, and keeps for each run whether
// the split's states were there at each read.
type memoryCampaignTools struct {
	*fakeCampaignTools
	t     *testing.T
	fails bool
	reads map[string][]bool
}

func (m *memoryCampaignTools) Loadgen(ctx context.Context, args []string) (int, error) {
	if args[0] != "connection-memory" {
		return m.fakeCampaignTools.Loadgen(ctx, args)
	}
	dir := argAfter(args, "-step")
	if argAfter(args, "-project") != "example-project" || !strings.HasPrefix(argAfter(args, "-instance"), "example-scratch-") {
		m.t.Errorf("connection-memory %v names not the run's project and instance", args)
	}
	_, err := os.Stat(filepath.Join(dir, "connection-memory-states-memory.json"))
	m.reads[dir] = append(m.reads[dir], err == nil)
	if m.fails {
		return 1, nil
	}
	return 0, os.WriteFile(filepath.Join(dir, "connection-memory.json"), []byte("{}\n"), 0o644)
}

func runMemoryCampaign(t *testing.T, fails bool, extra ...string) (*testCampaign, *memoryCampaignTools) {
	t.Helper()
	tc := newTestCampaign(t, nil)
	tools := &memoryCampaignTools{fakeCampaignTools: tc.tools, t: t, fails: fails, reads: map[string][]bool{}}
	kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, fetched: func(name, dir string) {
		j := tc.cluster.jobs[name]
		if j.role != campaignRoleShape {
			return
		}
		files := []string{"connection-memory-states.json"}
		if j.ended && slices.Contains(j.args, "--connection-memory-split") {
			files = append(files, "connection-memory-states-memory.json")
		}
		for _, file := range files {
			if _, err := os.Stat(filepath.Join(dir, shapeInstanceFile)); err != nil {
				return
			}
			if err := os.WriteFile(filepath.Join(dir, file), []byte(`{"states": []}`), 0o644); err != nil {
				t.Error(err)
			}
		}
	}}
	if err := tc.runOn(kube, tools, append(tc.start, extra...)...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	return tc, tools
}

func TestCampaignReadsEachRunsSessionMemoryAndGoesOnWithoutIt(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		tc, tools := runMemoryCampaign(t, fails)
		st := tc.stateNow()
		if st.Outcome == nil || st.Outcome.Named == "" {
			t.Fatalf("with connection-memory failing %v the campaign named no shape: %+v", fails, st.Outcome)
		}
		judged := 0
		for _, j := range st.Jobs {
			if j.Role != campaignRoleShape || !j.Judged {
				continue
			}
			judged++
			if len(tools.reads[j.Dir]) == 0 {
				t.Errorf("no connection-memory read %s's %s run", j.Shape, j.Kind)
			}
			if said := strings.Contains(tc.out.String(), "loadgen connection-memory -step "+j.Dir); said != fails {
				t.Errorf("with connection-memory failing %v, the campaign says how to read %s again: %v", fails, j.Name, said)
			}
		}
		if judged == 0 {
			t.Fatal("the campaign judged no run")
		}
	}
}

// The split runs in one run alone, and its minutes and bytes are in that run's length and stores and in no
// other's.
func TestCampaignGivesTheMemorySplitToOneShapesFirstRunAlone(t *testing.T) {
	t.Parallel()
	const flag, shape = "--connection-memory-split", "large-48"
	plain, _ := runMemoryCampaign(t, false)
	split, tools := runMemoryCampaign(t, false, "-connection-memory-split", shape)
	number := func(tc *testCampaign, name string, kind shapeRunKind, arg string) (time.Duration, int64) {
		args := tc.cluster.jobs[jobOfState(tc.stateNow(), name, kind).Name].args
		d, _ := time.ParseDuration(argAfter(args, arg))
		n, _ := strconv.ParseInt(argAfter(args, arg), 10, 64)
		return d, n
	}
	for _, j := range split.stateNow().Jobs {
		if j.Role != campaignRoleShape {
			continue
		}
		mine := j.Shape == shape && j.Kind == shapeKindFirst
		args := split.cluster.jobs[j.Name].args
		if slices.Contains(args, flag) != mine {
			t.Errorf("%s's %s run took %s: %v, want %v", j.Shape, j.Kind, flag, !mine, mine)
		}
		if mine && argAfter(args, "--headroom-duration") != "900s" {
			t.Errorf("the run with the split took --headroom-duration %q, want 900s, its step's length", argAfter(args, "--headroom-duration"))
		}
		if mine && !slices.Contains(tools.reads[j.Dir], true) {
			t.Errorf("the split was never read once its run had ended: %v", tools.reads[j.Dir])
		}
	}
	const added = campaignReplayLists + 30*time.Minute + 15*time.Minute + 15*time.Minute
	before, _ := number(plain, shape, shapeKindFirst, "--pause-max")
	after, _ := number(split, shape, shapeKindFirst, "--pause-max")
	if before > 0 && before-after != added {
		t.Errorf("%s's first run may pause %s with the split and %s without, want %s less: its lists, a warm-up, the step and its three states", shape, after, before, added)
	}
	_, storeBefore := number(plain, shape, shapeKindFirst, "--hub-claim-bytes")
	_, storeAfter := number(split, shape, shapeKindFirst, "--hub-claim-bytes")
	_, otherBefore := number(plain, "prod-32", shapeKindFirst, "--hub-claim-bytes")
	_, otherAfter := number(split, "prod-32", shapeKindFirst, "--hub-claim-bytes")
	if storeAfter <= storeBefore || otherAfter != otherBefore {
		t.Errorf("the hub's claims of %s went from %d to %d and prod-32's from %d to %d, want the split's bytes in the first alone", shape, storeBefore, storeAfter, otherBefore, otherAfter)
	}
	planned := 0
	for _, args := range split.tools.plans {
		holds := strings.Contains(argAfter(args, "-wave"), shape+":first")
		if got := argAfter(args, "-connection-memory-split"); (got == shape+"=1h0m0s") != holds {
			t.Errorf("campaign-plan of %s was given -connection-memory-split %q", argAfter(args, "-wave"), got)
		}
		if holds {
			planned++
		}
	}
	if planned == 0 {
		t.Error("no plan held the run with the split")
	}
}

func TestCampaignRefusesAMemorySplitOfNoShape(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	err := tc.run(append(tc.start, "-connection-memory-split", "no-such-shape")...)
	if err == nil || !strings.Contains(err.Error(), "-connection-memory-split no-such-shape is no shape of the table") || len(tc.cluster.creates) != 0 {
		t.Errorf("a split of a shape the table does not hold ended with %v and %d creates, want it refused before any", err, len(tc.cluster.creates))
	}
}
