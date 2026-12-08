package cijobs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (r *engineRig) reread(o RereadOptions) (Batch, *RereadResult) {
	r.t.Helper()
	for range 200 {
		b, result, err := r.engine.Reread(r.t.Context(), o)
		if err != nil {
			r.t.Fatalf("reread: %v", err)
		}
		if b.Exit == 0 {
			return b, result
		}
		if b.Exit != 10 {
			r.t.Fatalf("reread exit %+v", b)
		}
		if b.NextAt.After(r.now) {
			r.now = b.NextAt
		}
	}
	r.t.Fatal("the re-read did not settle")
	return Batch{}, nil
}

func TestTheRereadComparesOneDayOfTwoRepositories(t *testing.T) {
	t.Parallel()
	r, s := summarized(t, synthWorld())
	day := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	options := func(dir string) RereadOptions {
		return RereadOptions{Collection: Options{Dir: dir, Installation: synthInstallation, BatchSeconds: 170, PartBytes: DefaultPartBytes, Reread: &RereadScope{Day: day, Repositories: []string{"owner-a/repo-0001", "owner-a/repo-0002"}}}, Inventory: filepath.Join(r.dir, InventoryFile), Private: filepath.Join(r.dir, PrivateInventoryFile)}
	}
	ledger := func() requestCharges {
		var c requestCharges
		raw, err := os.ReadFile(filepath.Join(r.dir, "ci-request-charges-"+synthInstallation+".json"))
		if err == nil {
			err = json.Unmarshal(raw, &c)
		}
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	before := ledger()
	calls := len(r.calls)
	_, result := r.reread(options(r.dir))
	if !result.Agree || len(result.Causes) != 0 {
		t.Fatalf("the re-read of the inventory's own day disagrees: %+v", result)
	}
	compared := map[string]RereadComparison{}
	for _, c := range result.Comparisons {
		compared[c.Repository+" "+c.Axis] = c
	}
	for _, row := range []struct {
		repo, axis string
		want       float64
	}{{"owner-a/repo-0001", "workflow_job.queued", 4}, {"owner-a/repo-0001", "workflow_job.completed", 4}, {"owner-a/repo-0001", "workflow_job.waiting", 1}, {"owner-a/repo-0001", "check_run.created", 4}, {"owner-a/repo-0001", "workflow_run.in_progress", 2}, {"owner-a/repo-0002", "workflow_job.queued", 0}} {
		c := compared[s.ids.id("repository", row.repo)+" "+row.axis]
		if c.Reread != row.want || c.Inventory != row.want || !c.Agree {
			t.Errorf("%s %s: %+v, want %g", row.repo, row.axis, c, row.want)
		}
	}
	// One installation ledger: every re-read request is charged where collection charges.
	after := ledger()
	if after.Seq <= before.Seq || after.Pace.OwnCalls < before.Pace.OwnCalls || len(r.calls) == calls {
		t.Fatalf("the re-read did not share the installation's charges: before %+v after %+v", before.Pace, after.Pace)
	}
	for _, call := range r.calls[calls:] {
		if strings.Contains(call, "/check-suites") || strings.Contains(call, "/branches") || strings.Contains(call, "repo-0003") {
			t.Fatalf("the re-read read outside its repositories' record sources: %s", call)
		}
	}
	state, err := LoadState(filepath.Join(r.dir, RereadStateName(synthInstallation)))
	if err != nil || !state.Done || !state.WindowStart.Equal(day) || !state.DiscoveryStart.Equal(day.AddDate(0, 0, -65)) || !strings.HasPrefix(state.Parts[0].Name, "ci-reread-") {
		t.Fatalf("re-read state %+v %v", state.Parts, err)
	}
	t.Run("an archival inventory keeps the numerical reread comparison", func(t *testing.T) {
		dir := copyDir(t, r.dir)
		path := filepath.Join(dir, InventoryFile)
		editJSON(t, path, func(d map[string]any) {
			archivalInventory(d)
			delete(d, "stored_size_distributions")
			delete(d, "framing")
		})
		archive, _, err := ReadInventory(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range CompareReread(archive, day, result.Counts) {
			if !c.Agree {
				t.Fatalf("archival numerical reread disagrees: %+v", c)
			}
		}
		if archive.Evidence.UsedInputs != nil {
			t.Fatal("archival missing provenance became an explicit unused list")
		}
	})

	t.Run("a halved count disagrees past 5%", func(t *testing.T) {
		dir := copyDir(t, r.dir)
		editJSON(t, filepath.Join(dir, InventoryFile), func(d map[string]any) {
			a := repositoryEntry(d, s.ids.id("repository", "owner-a/repo-0001"))["axes"].(map[string]any)["workflow_job.queued"].(map[string]any)
			a["daily"].([]any)[1] = 2.0
		})
		var inv Inventory
		raw, _ := os.ReadFile(filepath.Join(dir, InventoryFile))
		_ = json.Unmarshal(raw, &inv)
		agree := true
		for _, c := range CompareReread(inv, day, result.Counts) {
			agree = agree && c.Agree
		}
		if agree {
			t.Fatal("a halved inventory count agreed with its re-read")
		}
	})
	t.Run("the 5% rule and the zero baseline", func(t *testing.T) {
		id := s.ids.id("repository", "owner-a/repo-0001")
		for _, row := range []struct {
			stored, reread float64
			agree          bool
		}{{0, 0, true}, {0, 1, false}, {100, 105, true}, {100, 106, false}, {100, 95, true}, {100, 94, false}} {
			inv := Inventory{Window: InventoryWindow{Start: day}, Repositories: []RepositoryInventory{{ID: id, Axes: map[string]RepoAxis{"workflow_job.queued": {Daily: []float64{row.stored}, Components: map[string]RepoPart{}}}}}}
			got := CompareReread(inv, day, []RereadCounts{{Repository: id, Axes: map[string]float64{"workflow_job.queued": row.reread}}})
			if got[0].Agree != row.agree {
				t.Errorf("inventory %g, re-read %g: agree %t", row.stored, row.reread, got[0].Agree)
			}
		}
	})
	t.Run("an excluded repository is never re-read", func(t *testing.T) {
		dir := copyDir(t, r.dir)
		o := options(dir)
		o.Collection.Reread = &RereadScope{Day: day, Repositories: []string{"owner-a/repo-excluded"}}
		o.Inventory, o.Private = filepath.Join(dir, InventoryFile), filepath.Join(dir, PrivateInventoryFile)
		if err := os.Remove(filepath.Join(dir, RereadStateName(synthInstallation))); err != nil {
			t.Fatal(err)
		}
		calls := len(r.calls)
		if _, _, err := r.engine.Reread(t.Context(), o); err == nil || !strings.Contains(err.Error(), "excluded") || len(r.calls) != calls {
			t.Fatalf("excluded re-read: %v", err)
		}
	})
	t.Run("an unclean ledger makes the re-read wait for recovery", func(t *testing.T) {
		dir := copyDir(t, r.dir)
		if err := os.Remove(filepath.Join(dir, RereadStateName(synthInstallation))); err != nil {
			t.Fatal(err)
		}
		c := ledger()
		c.Unclean = true
		writeTestJSON(t, filepath.Join(dir, "ci-request-charges-"+synthInstallation+".json"), c)
		o := options(dir)
		o.Inventory, o.Private = filepath.Join(dir, InventoryFile), filepath.Join(dir, PrivateInventoryFile)
		calls := len(r.calls)
		b, _, err := r.engine.Reread(t.Context(), o)
		if err != nil || b.Exit != 10 || len(r.calls) != calls || b.NextAt.Before(r.now.Add(time.Hour)) {
			t.Fatalf("re-read ignored the installation's recovery wait: %+v %v", b, err)
		}
	})
}
