package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// newTestPublicCampaign is a campaign of the table's first shapes, since a whole campaign is long, whose
// operator gives no new reading of the public projects by himself.
func newTestPublicCampaign(t *testing.T, shapes int) *testCampaign {
	t.Helper()
	tc := newTestCampaign(t, nil)
	tc.public = nil
	table := testShapeTable()
	table["shapes"] = table["shapes"].([]any)[:shapes]
	tc.start = dropFlags(tc.start, "-aprime-sql")
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	return tc
}

func (tc *testCampaign) reading(readAt time.Time, keys ...string) string {
	tc.t.Helper()
	path := filepath.Join(tc.t.TempDir(), "reading.json")
	if err := writeIndentedJSON(path, publicProjects{ReadAt: readAt, Keys: keys}); err != nil {
		tc.t.Fatal(err)
	}
	return path
}

func (tc *testCampaign) made(role string) int {
	n := 0
	for _, name := range tc.cluster.creates {
		if tc.cluster.jobs[name].role == role {
			n++
		}
	}
	return n
}

// TestCampaignKeepsAReadingWhoseProjectWasMadeInTheSameSecond gives the campaign a reading with a count
// and times of creation, taken within a second. Each Job reads the kept file, so it must be good too.
func TestCampaignKeepsAReadingWhoseProjectWasMadeInTheSameSecond(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 29, 6, 0, 0, 700_000_000, time.UTC)
	dir, count := t.TempDir(), 1
	src := filepath.Join(dir, "reading.json")
	if err := writeIndentedJSON(src, publicProjects{ReadAt: at, Keys: []string{"ACME"}, Count: &count, CreatedAt: map[string]time.Time{"ACME": at.Add(-time.Millisecond)}}); err != nil {
		t.Fatal(err)
	}
	c := &campaign{now: func() time.Time { return at }, out: io.Discard}
	kept, err := c.keepPublicProjects(src, dir)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := readPublicProjects(kept, at); err != nil || !slices.Equal(r.Keys, []string{"ACME"}) {
		t.Errorf("the kept reading reads as %+v, %v, want ACME", r, err)
	}
}

// TestCampaignMakesNoJobThatAReadingOfThePublicProjectsDoesNotCover starts with a reading that ends
// before the copy's last check, and goes on with one that covers the copy and ends before the last
// window of a run. The campaign waits each time, before it makes the Job, and a newer reading takes it
// on. A reading older than the one it has changes nothing.
func TestCampaignMakesNoJobThatAReadingOfThePublicProjectsDoesNotCover(t *testing.T) {
	t.Parallel()
	tc := newTestPublicCampaign(t, 3)
	waits := func(err error, what string) {
		t.Helper()
		var exit exitStatusError
		if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), what) || !strings.Contains(err.Error(), "-resume -public-projects FILE") {
			t.Fatalf("the campaign ended with %v, want exit %d, %q and the flag that takes it on; it printed:\n%s", err, campaignExitWaits, what, &tc.out)
		}
	}
	keys := append([]string{"LATER"}, testCopyProjects...)
	tc.start[slices.Index(tc.start, "-public-projects")+1] = tc.reading(tc.clock.at.Add(-23*time.Hour), keys...)
	waits(tc.run(tc.start...), "dump 1's copy")
	if len(tc.cluster.creates) != 0 {
		t.Fatalf("the campaign made %q on a reading that ends before the copy's multiply", tc.cluster.creates)
	}

	resume := []string{"-state", tc.state, "-resume", "-public-projects"}
	waits(tc.run(append(resume, tc.reading(tc.clock.at.Add(-20*time.Hour-30*time.Minute), keys...))...), "run is not made")
	if prepares, runs := tc.made(campaignRolePrepare), tc.made(campaignRoleShape); prepares != 1 || runs != 0 {
		t.Fatalf("the campaign made %d copies and %d runs, want the copy alone: the reading ends before a run's last window", prepares, runs)
	}

	if err := tc.run(append(resume, tc.reading(tc.clock.at.Add(-23*time.Hour), keys...))...); err == nil || !strings.Contains(err.Error(), "before the reading of") {
		t.Errorf("a reading older than the campaign's ended with %v, want it refused", err)
	}
	tc.public = func() []string { return keys }
	if err := tc.run(append(resume, tc.reading(tc.clock.at, keys...))...); !testInputTaken(err) || tc.made(campaignRoleShape) == 0 {
		t.Errorf("the campaign with a new reading ended with %v and made %d runs", err, tc.made(campaignRoleShape))
	}
	for _, name := range tc.cluster.creates {
		j := tc.cluster.jobs[name]
		want := ""
		if j.role == campaignRolePrepare || j.role == campaignRoleDerive || j.role == campaignRoleShape {
			want = filepath.Join(tc.state, "inputs", campaignPublicProjectsFile)
		}
		if got := argAfter(j.args, "--public-projects"); got != want {
			t.Errorf("the %s Job %s takes --public-projects %q, want %q", j.role, name, got, want)
		}
	}
	for _, key := range keys {
		if strings.Contains(tc.out.String(), key) {
			t.Errorf("the campaign printed the project %s:\n%s", key, &tc.out)
		}
	}
}

// TestCampaignMakesNoRunOfACopyWithAProjectThatTurnedPrivate closes one of the copy's projects in
// production once the copy is made, where its runs come next and where the move of a fourth shape
// does. The dump makes neither, the campaign names the command that deletes the copy and not the
// project, deletes the copy once the dump is over, and asks for a next dump.
func TestCampaignMakesNoRunOfACopyWithAProjectThatTurnedPrivate(t *testing.T) {
	t.Parallel()
	for name, shapes := range map[string]int{"its runs next": 3, "its move next": 4} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testCampaignClosesACopy(t, newTestPublicCampaign(t, shapes))
		})
	}
}

func testCampaignClosesACopy(t *testing.T, tc *testCampaign) {
	t.Helper()
	closed := testCopyProjects[1]
	tc.public = func() []string {
		if tc.made(campaignRolePrepare) == 0 {
			return testCopyProjects
		}
		return []string{testCopyProjects[0], "LATER"}
	}
	err := tc.run(tc.start...)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the campaign ended with %v, want exit %d for the next dump; it printed:\n%s", err, campaignExitNextDump, &tc.out)
	}
	if n := tc.made(campaignRoleShape) + tc.made(campaignRoleDerive); n != 0 {
		t.Errorf("the campaign made %d runs and moves of a copy with a project that turned private", n)
	}
	st := tc.stateNow()
	var deleted []string
	for _, j := range st.Jobs {
		if j.Role == campaignRoleDelete {
			deleted = append(deleted, j.Copy)
		}
	}
	if want := []string{copyOfState(st, 1, tableCopyPrepared).Instance}; !slices.Equal(deleted, want) {
		t.Errorf("the campaign deleted %q, want the closed copy's instance %q alone", deleted, want)
	}
	for _, cp := range st.Dumps[0].Copies {
		if !cp.Closed || !strings.Contains(cp.Dead, ": 1; delete this copy and take a newer recovery point") ||
			cp.Instance != "" && !strings.HasSuffix(cp.Dead, " delete "+cp.Instance) {
			t.Errorf("the copy %s on %q is gone for %q, want the count and the command that deletes it", cp.Key, cp.Instance, cp.Dead)
		}
	}
	for _, j := range st.Jobs {
		if j.Role == campaignRoleShape && j.State == jobLate && strings.Contains(j.Late, "own steps") {
			t.Errorf("the run %s is late from its own steps, which counts toward a hold of its shape: %s", j.Name, j.Late)
		}
	}
	if strings.Contains(tc.out.String(), closed) {
		t.Errorf("the campaign prints the project that turned private:\n%s", &tc.out)
	}
	for _, name := range []string{campaignStateFile, campaignResultFile, campaignPostDatabase, campaignPostStorage} {
		b, err := os.ReadFile(filepath.Join(tc.state, name))
		if err != nil && (name == campaignStateFile || !errors.Is(err, os.ErrNotExist)) {
			t.Fatal(err)
		}
		if strings.Contains(string(b), closed) {
			t.Errorf("%s names the project that turned private", name)
		}
	}
}

func (tc *testCampaign) accept(reason string, keys ...string) {
	tc.t.Helper()
	tc.start = withCampaignArgs(tc.t, tc.start, "-up-args", "--accept-private-projects", credentialFileAt(tc.t, "accepted", strings.Join(keys, "\n")+"\n"), "--accept-private-reason", reason)
}

// TestCampaignGoesOnWithACopyWhoseClosedProjectIsListed closes one of the copy's projects in production
// once the copy is made, with that project and one that is public still listed in -up-args. The campaign
// makes the copy's runs and its move, hands each Job the list and the reason, and names no project.
func TestCampaignGoesOnWithACopyWhoseClosedProjectIsListed(t *testing.T) {
	t.Parallel()
	const reason = "a test keeps them"
	tc := newTestPublicCampaign(t, 4)
	tc.accept(reason, testCopyProjects...)
	tc.public = func() []string {
		if tc.made(campaignRolePrepare) == 0 {
			return testCopyProjects
		}
		return []string{testCopyProjects[0], "LATER"}
	}
	if err := tc.run(tc.start...); !testInputTaken(err) || tc.made(campaignRoleShape) == 0 || tc.made(campaignRoleDerive) == 0 {
		t.Fatalf("the campaign ended with %v after %d runs and %d moves, want some of each; it printed:\n%s", err, tc.made(campaignRoleShape), tc.made(campaignRoleDerive), &tc.out)
	}
	for _, d := range tc.stateNow().Dumps {
		for _, cp := range d.Copies {
			if cp.Closed {
				t.Errorf("the copy %s is closed for %q, with its private project listed", cp.Key, cp.Dead)
			}
		}
	}
	for _, name := range tc.cluster.creates {
		j := tc.cluster.jobs[name]
		if j.role != campaignRolePrepare && j.role != campaignRoleDerive && j.role != campaignRoleShape {
			continue
		}
		want := filepath.Join(tc.state, "inputs", "up-args", acceptPrivateFlag, "accepted")
		if file, why := argAfter(j.args, "--"+acceptPrivateFlag), argAfter(j.args, "--"+acceptPrivateReasonFlag); file != want || why != reason {
			t.Errorf("the %s Job %s takes the list %q for %q, want %q for %q", j.role, name, file, why, want, reason)
		}
	}
	state, err := os.ReadFile(filepath.Join(tc.state, campaignStateFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range testCopyProjects {
		if strings.Contains(tc.out.String(), key) || strings.Contains(string(state), key) {
			t.Errorf("the campaign's output or %s names the listed project %s", campaignStateFile, key)
		}
	}
}

// TestCampaignClosesACopyWhoseClosedProjectIsNotListed lists the project that is public still, and not
// the one that turned private.
func TestCampaignClosesACopyWhoseClosedProjectIsNotListed(t *testing.T) {
	t.Parallel()
	tc := newTestPublicCampaign(t, 3)
	tc.accept("a test keeps it", testCopyProjects[0])
	testCampaignClosesACopy(t, tc)
}

// TestCampaignClosesNoCopyForABadList gives a list with a key that no copy holds, which is found once
// the copy is made, and a list whose reason names a project, which is found before.
func TestCampaignClosesNoCopyForABadList(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		reason, says string
		keys         []string
		copies       int
	}{
		"a key that the copy lacks": {"a test keeps it", "does not hold under their own keys: 1", []string{testCopyProjects[0], "SEED9"}, 1},
		"a reason with a key":       {"for " + testCopyProjects[0], "holds a key", testCopyProjects, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc := newTestPublicCampaign(t, 3)
			tc.accept(tt.reason, tt.keys...)
			tc.public = func() []string { return testCopyProjects }
			err := tc.run(tc.start...)
			if err == nil || !strings.Contains(err.Error(), "-up-args: ") || !strings.Contains(err.Error(), tt.says) {
				t.Fatalf("the campaign ended with %v, want a refusal of -up-args that says %q; it printed:\n%s", err, tt.says, &tc.out)
			}
			if prepares, runs := tc.made(campaignRolePrepare), tc.made(campaignRoleShape); prepares != tt.copies || runs != 0 {
				t.Errorf("the campaign made %d copies and %d runs, want %d and none", prepares, runs, tt.copies)
			}
			for _, d := range tc.stateNow().Dumps {
				for _, cp := range d.Copies {
					if cp.Closed || cp.Dead != "" {
						t.Errorf("the copy %s is gone for %q, want it kept: the list is what is wrong", cp.Key, cp.Dead)
					}
				}
			}
			for _, key := range tt.keys {
				if strings.Contains(err.Error(), key) || strings.Contains(tc.out.String(), key) {
					t.Errorf("the campaign prints the listed project %s: %v", key, err)
				}
			}
		})
	}
}
