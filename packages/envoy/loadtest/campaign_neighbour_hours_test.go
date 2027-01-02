package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// hoursTestCampaign has two shared shapes and one alone on one copy, since a whole campaign is long.
func hoursTestCampaign(t *testing.T) (*testCampaign, []string) {
	t.Helper()
	tc := newTestCampaign(t, nil)
	table := testShapeTable()
	table["shapes"] = table["shapes"].([]any)[:3]
	start := dropFlags(tc.start, "-aprime-sql")
	start[slices.Index(start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	return tc, start
}

func endedWithoutError(err error) bool {
	var exit exitStatusError
	return err == nil || errors.As(err, &exit) && exit.status == campaignExitNextDump
}

func TestCampaignReadsTheHoursBeforeASharedRunAndAsOfItsReplay(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func([]string) []string{"a counted campaign": slices.Clone[[]string], "the dry run": testDryRunStart} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc, start := hoursTestCampaign(t)
			if err := tc.run(change(start)...); !endedWithoutError(err) {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			read := map[string][]fakeHoursReading{}
			for _, r := range tc.tools.hours {
				read[r.job] = append(read[r.job], r)
			}
			sharedRuns, aloneRuns := 0, 0
			for _, j := range tc.stateNow().Jobs {
				if j.Role != campaignRoleShape || tc.cluster.jobs[j.Name] == nil {
					continue
				}
				readings := read[j.Name]
				if j.Case == shapeAlone {
					if aloneRuns++; len(readings) != 0 {
						t.Errorf("the run alone %s made the readings %+v", j.Name, readings)
					}
					continue
				}
				sharedRuns++
				created := tc.cluster.jobs[j.Name].createdAt
				if len(readings) != 2 || readings[0].file != neighbourHoursGateFileName || !readings[0].at.Equal(created) ||
					readings[1].file != neighbourHoursFileName || !readings[1].at.Equal(created.Add(30*time.Minute)) {
					t.Errorf("the shared run %s, made at %s, made the readings %+v, want one as of that and one as of its replay's start 30 minutes later", j.Name, created, readings)
				}
			}
			if sharedRuns < 2 || aloneRuns == 0 {
				t.Errorf("the campaign made %d shared runs and %d alone, want some of each", sharedRuns, aloneRuns)
			}
			if result := testCampaignResult(t, tc); !strings.Contains(result, "## The hour of the other databases' load") || !strings.Contains(result, "| 1.100 |") {
				t.Errorf("the result does not post the readings:\n%s", result)
			}
		})
	}
}

func TestCampaignMakesNoSharedRunWhileTheCalibratedHourDoesNotStand(t *testing.T) {
	t.Parallel()
	tc, start := hoursTestCampaign(t)
	const newer = `[{"at":"2026-12-20T07:30:00Z","share":0.5,"what":"example-service 1.2"}]`
	tc.tools.hoursHold = func(r fakeHoursReading) bool { return r.releases == newer }
	err := tc.run(start...)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "the example hour does not hold") || !strings.Contains(err.Error(), "-neighbour-releases") {
		t.Fatalf("the campaign ended with %v, want it to wait, naming why and -neighbour-releases; it printed:\n%s", err, &tc.out)
	}
	alone, queued := 0, map[string]int{}
	for _, j := range tc.stateNow().Jobs {
		switch {
		case j.Role != campaignRoleShape:
		case j.Case == shapeShared:
			if queued[j.Name] = 0; j.State != jobQueued || tc.cluster.jobs[j.Name] != nil {
				t.Errorf("the shared run %s is %s, want it queued and not made", j.Name, j.State)
			}
		case tc.cluster.jobs[j.Name] != nil:
			alone++
		}
	}
	for _, r := range tc.tools.hours {
		queued[r.job]++
	}
	if alone == 0 || len(queued) < 2 {
		t.Errorf("the campaign made %d runs alone and holds %d shared ones, want the runs alone made and both shared ones held", alone, len(queued))
	}
	for job, n := range queued {
		if n != 1 {
			t.Errorf("the hours were read %d times for the held run %s, want once before a resume", n, job)
		}
	}
	if result := testCampaignResult(t, tc); !strings.Contains(result, "the example hour does not hold") {
		t.Errorf("the result does not say why the shared runs are not made:\n%s", result)
	}
	file := filepath.Join(t.TempDir(), "newer.json")
	if err := os.WriteFile(file, []byte(newer), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tc.run("-state", tc.state, "-resume", "-neighbour-releases", file); !endedWithoutError(err) {
		t.Fatalf("the resume with a newer list of releases ended with %v; it printed:\n%s", err, &tc.out)
	}
	for job := range queued {
		if tc.cluster.jobs[job] == nil {
			t.Errorf("the resume did not make the held run %s", job)
		}
	}
}

func TestCampaignVoidsASharedRunWhoseHourFellBeforeItsReplay(t *testing.T) {
	t.Parallel()
	tc, start := hoursTestCampaign(t)
	fell := ""
	tc.tools.hoursHold = func(r fakeHoursReading) bool {
		if r.file == neighbourHoursFileName && fell == "" {
			fell = r.job
		}
		return r.file != neighbourHoursFileName || r.job != fell
	}
	if err := tc.run(start...); !endedWithoutError(err) {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	reports := tc.stateNow().Reports
	b, err := os.ReadFile(filepath.Join(reports[len(reports)-1], shapesReportFile))
	if err != nil {
		t.Fatal(err)
	}
	var sum shapesSummary
	if err := json.Unmarshal(b, &sum); err != nil {
		t.Fatal(err)
	}
	voided := 0
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			if is := filepath.Base(r.Dir) == fell; r.Void != is || is && r.VoidClass != voidNeighbourHour {
				t.Errorf("%s's run %s is void %t (%s: %q), want only %s void, for the hour", s.Name, r.Dir, r.Void, r.VoidClass, r.VoidReasons, fell)
			} else if is {
				voided++
			}
		}
	}
	if voided != 1 {
		t.Errorf("the last report holds %d runs void for the hour, want %q alone", voided, fell)
	}
}
