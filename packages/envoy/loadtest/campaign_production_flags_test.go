package main

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// Each Job that makes an instance carries production's flags as the campaign read them for its create, and
// state.json keeps every reading. The result says whether production changed between two of them. The table
// is three shapes on one copy, as a whole campaign is long.
func TestCampaignHoldsEachInstanceToProductionsFlagsOfItsCreate(t *testing.T) {
	t.Parallel()
	for name, changes := range map[string]bool{"production stays as it is": false, "production changes": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			const stays = 2
			reads := 0
			tc.tools.flags = func() (map[string]string, error) {
				reads++
				flags := map[string]string{"max_wal_size": "8192", "wal_compression": "lz4"}
				if changes && reads > stays {
					flags["max_wal_size"] = "16384"
				}
				return flags, nil
			}
			table := testShapeTable()
			table["shapes"] = table["shapes"].([]any)[:3]
			start := dropFlags(tc.start, "-aprime-sql")
			start[slices.Index(start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
			err := tc.run(start...)
			var status exitStatusError
			if err != nil && !(errors.As(err, &status) && status.status == campaignExitNextDump) {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			var made []string
			for _, job := range tc.cluster.creates {
				j := tc.cluster.jobs[job]
				file := argAfter(j.args, "--production-flags")
				if j.role != campaignRolePrepare && j.role != campaignRoleDerive && j.role != campaignRoleShape {
					if file != "" {
						t.Errorf("the %s Job %s is given %s, though it makes no instance", j.role, job, file)
					}
					continue
				}
				made = append(made, job)
				var carried productionFlags
				if b, err := os.ReadFile(file); err != nil {
					t.Errorf("the %s Job %s carries no reading of production's flags: %v", j.role, job, err)
				} else if err := json.Unmarshal(b, &carried); err != nil || carried.Instance != "example-production" || !carried.ReadAt.Equal(j.createdAt) || carried.Flags["wal_compression"] != "lz4" {
					t.Errorf("the %s Job %s, made at %s, carries %s (%v), want example-production's flags as read then", j.role, job, j.createdAt, b, err)
				}
			}
			if len(made) <= stays {
				t.Fatalf("the campaign made the instances of %q alone, too few for a change after %d", made, stays)
			}
			var kept []string
			for _, r := range tc.stateNow().ProductionFlags {
				kept = append(kept, r.Job)
				if want := map[bool]string{true: "16384", false: "8192"}[changes && len(kept) > stays]; r.Flags["max_wal_size"] != want || r.ReadAt.IsZero() {
					t.Errorf("reading %d, for %s, is kept as %+v, want max_wal_size %s and its time", len(kept), r.Job, r, want)
				}
			}
			if !slices.Equal(kept, made) {
				t.Errorf("the state keeps the readings of %q, want one for each of %q", kept, made)
			}
			said := func(text string) bool {
				return slices.ContainsFunc(strings.Split(text, "\n"), func(l string) bool {
					return strings.Contains(l, made[stays]) && strings.Contains(l, "max_wal_size") && strings.Contains(l, "8192") && strings.Contains(l, "16384")
				})
			}
			if result, stdout := said(testCampaignResult(t, tc)), said(tc.out.String()); result != changes || stdout != changes {
				t.Errorf("production changed: %t; the result says so: %t, stdout: %t", changes, result, stdout)
			}
		})
	}
}

func TestCampaignMakesNoInstanceWithoutProductionsFlags(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.tools.flags = func() (map[string]string, error) { return nil, errors.New("example-production lists no flag") }
	if err := tc.run(tc.start...); err == nil || !strings.Contains(err.Error(), "example-production lists no flag") {
		t.Errorf("the campaign ended with %v, want the failed reading's error", err)
	}
	if len(tc.cluster.creates) != 0 {
		t.Errorf("the campaign made %q with no reading of production's flags", tc.cluster.creates)
	}
}

func TestProductionFlagsNamesEachChangeSinceAnEarlierReading(t *testing.T) {
	t.Parallel()
	before := productionFlags{Tier: "db-custom-32-212992", Edition: "ENTERPRISE", DatabaseVersion: "POSTGRES_18", ReadAt: time.Unix(1, 0),
		Flags: map[string]string{"max_connections": "2000", "wal_compression": "lz4", "log_temp_files": "8"}}
	after := before
	after.ReadAt, after.Flags = time.Unix(2, 0), maps.Clone(before.Flags)
	if got := after.changes(before); len(got) != 0 {
		t.Errorf("two readings that differ in their time alone give %q, want no change", got)
	}
	after.Tier = "db-custom-64-425984"
	delete(after.Flags, "log_temp_files")
	after.Flags["work_mem"], after.Flags["wal_compression"] = "4096", "off"
	got := after.changes(before)
	want := [][]string{{"db-custom-32-212992", "db-custom-64-425984"}, {"log_temp_files", "8", "none"}, {"wal_compression", "lz4", "off"}, {"work_mem", "none", "4096"}}
	if len(got) != len(want) {
		t.Fatalf("the changes are %q, want %d", got, len(want))
	}
	for i := range want {
		if slices.ContainsFunc(want[i], func(w string) bool { return !strings.Contains(got[i], w) }) {
			t.Errorf("change %d is %q, want it to hold %q", i, got[i], want[i])
		}
	}
}
