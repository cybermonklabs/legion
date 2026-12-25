package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testShapeRunsMade(tc *testCampaign) int {
	n := 0
	for _, j := range tc.cluster.jobs {
		if j.role == campaignRoleShape {
			n++
		}
	}
	return n
}

func testCampaignResult(t *testing.T, tc *testCampaign) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func testLoadedDatabases(tc *testCampaign) {
	tc.monitoring.tuples["legion_sandbox"] = map[string][]cloudsqlPoint{"insert": testHourPoints(0, 30)}
	tc.monitoring.tuples["legion_infra"] = map[string][]cloudsqlPoint{"update": testHourPoints(5)}
	for _, metric := range []string{testTransactionsMetric, testStatementsMetric} {
		tc.monitoring.series[metric]["legion_new"] = testHourPoints(40, 30)
	}
}

// The campaign reads each database's transaction_count, statements_executed_count and
// tuples_processed_count of production's instance from Cloud Monitoring over exactly the hour that
// ends at the first dump's snapshot, every page of them, and stores the pages and that window in
// its inputs. It lists each database the newer catalog snapshot names, then each other one the
// series name, and judges each by the profile's idle rule: idle where it wrote no tuple and ran at
// most 1.1 times postgres's statements, no series where it has none, load otherwise; it records
// whether the profile holds series of it in the replayed hour, and whether it is a neighbour
// database (not dispatch or a system database).
func TestCampaignStoresEachDatabasesSeriesOfTheHourToTheFirstSnapshot(t *testing.T) {
	tc := newTestCampaign(t, nil)
	for _, metric := range []string{testTransactionsMetric, testStatementsMetric} {
		tc.monitoring.series[metric]["legion_unlisted"] = testHourPoints(0, 2)
	}
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	dir := filepath.Join(tc.state, "inputs", "instance-load")
	var window map[string]string
	b, err := os.ReadFile(filepath.Join(dir, "fetch.json"))
	if err == nil {
		err = json.Unmarshal(b, &window)
	}
	if err != nil || window["start"] != "2026-12-20T05:00:00Z" || window["end"] != "2026-12-20T06:00:00Z" {
		t.Errorf("fetch.json reads %v (%v), want the hour from 2026-12-20T05:00:00Z to the snapshot 2026-12-20T06:00:00Z", window, err)
	}
	for name, pages := range map[string]int{"database-transaction_count.jsonl": 2, "database-statements_executed_count.jsonl": 2, "database-tuples_processed_count.jsonl": 1} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
		if err != nil || len(lines) != pages || !strings.Contains(lines[0], `"dispatch"`) {
			t.Errorf("%s holds %d lines (%v), want Cloud Monitoring's %d pages as it answered them, one a line:\n%s", name, len(lines), err, pages, b)
		}
	}
	want := []string{testTransactionsMetric, testTransactionsMetric, testStatementsMetric, testStatementsMetric, testTuplesMetric}
	if reads := tc.monitoring.requested(); !slices.Equal(reads, want) {
		t.Errorf("the campaign read %v, want each series' pages once: %v", reads, want)
	}
	l := tc.stateNow().InstanceLoad
	if l == nil || l.Dir != dir || l.ReadAt == nil || l.Baseline != 60 {
		t.Fatalf("the state keeps the load %+v, want it read into %s, beside postgres's 60 statements", l, dir)
	}
	wantDBs := []campaignDatabaseLoad{
		{Name: "dispatch", Load: "load", Transactions: 200, Statements: 200, Tuples: 50},
		{Name: "broker", Load: "no series", Neighbour: true, ReplayedSeries: true},
		{Name: "legion_infra", Load: "idle", Transactions: 3, Statements: 3, Neighbour: true, ReplayedSeries: true},
		{Name: "legion_sandbox", Load: "idle", Neighbour: true},
		{Name: "ledger", Load: "no series", Neighbour: true, ReplayedSeries: true},
		{Name: "postgres", Load: "idle", Transactions: 60, Statements: 60},
		{Name: "legion_unlisted", Load: "idle", Transactions: 2, Statements: 2, OutsidePair: true, Neighbour: true},
	}
	if !slices.Equal(l.Databases, wantDBs) {
		t.Errorf("the state keeps the databases\n%+v\nwant\n%+v", l.Databases, wantDBs)
	}
}

// A read of Cloud Monitoring that fails holds the counted runs but not the copies; each later
// advance reads again and says why each read failed, and the read that holds stores its pages once.
func TestCampaignHoldsItsRunsNotItsCopiesUntilTheLoadIsRead(t *testing.T) {
	tc := newTestCampaign(t, nil)
	tc.monitoring.fails[testStatementsMetric] = 6
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	l := st.InstanceLoad
	if l == nil || l.ReadAt == nil || len(st.Decisions) == 0 || !st.Decisions[0].At.Before(*l.ReadAt) {
		t.Fatalf("the state keeps the load %+v and the decisions %+v, want the load read after the first wave was planned", l, st.Decisions)
	}
	copied := false
	for _, name := range tc.cluster.creates {
		switch j := jobOfName(st, name); {
		case j.Role == campaignRolePrepare && j.CreatedAt.Before(*l.ReadAt):
			copied = true
		case j.Role == campaignRoleShape && j.CreatedAt.Before(*l.ReadAt):
			t.Errorf("the run %s was made at %s, before the load was read at %s", name, stampUTC(j.CreatedAt), stampUTC(*l.ReadAt))
		}
	}
	if !copied {
		t.Errorf("no copy was made before the load was read at %s: copies wait for no read", stampUTC(*l.ReadAt))
	}
	if failed := strings.Count(tc.out.String(), "answered 500"); failed != 6 {
		t.Errorf("the campaign said why a read failed %d times, want each of the 6 failed reads; it printed:\n%s", failed, &tc.out)
	}
	if reads := slices.DeleteFunc(tc.monitoring.requested(), func(m string) bool { return m != testStatementsMetric }); len(reads) != 8 {
		t.Errorf("the campaign read statements_executed_count %d times, want the 6 that failed and the read's two pages", len(reads))
	}
	for _, name := range []string{"database-transaction_count.jsonl", "database-statements_executed_count.jsonl"} {
		b, err := os.ReadFile(filepath.Join(tc.state, "inputs", "instance-load", name))
		if pages := strings.Count(string(b), "\n"); err != nil || pages != 2 {
			t.Errorf("%s holds %d pages (%v), want the two pages of the read that held, each once", name, pages, err)
		}
	}
}

// A campaign that starts within 165 s of the first dump's snapshot, before Cloud Monitoring shows
// the hour's last points, reads nothing until then and reads the hour once after it.
func TestCampaignReadsTheLoadOnceCloudMonitoringHoldsTheHour(t *testing.T) {
	tc := newTestCampaign(t, nil)
	tc.clock.at = testCampaignSnapshot.Add(time.Minute)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if l := tc.stateNow().InstanceLoad; l == nil || l.ReadAt == nil || l.ReadAt.Before(testCampaignSnapshot.Add(165*time.Second)) {
		t.Errorf("the state keeps the load %+v, want it read no sooner than 2026-12-20T06:02:45Z, 165 s after the snapshot", l)
	}
	if reads := tc.monitoring.requested(); len(reads) != 5 {
		t.Errorf("the campaign read %v, want each series' pages once", reads)
	}
}

// A neighbour database that is not idle in the hour to the first dump's snapshot and had no series
// in the replayed hour, legion_sandbox writing tuples where its profile records no series and
// legion_new, which the profile does not hold, running more than 1.1 times postgres's statements,
// holds every counted run: the copies are made but no run, and the campaign posts each for
// INFRA-7170's architect with its transactions, statements and written tuples beside postgres's
// statements; legion_infra, not idle but with series in the replayed hour, holds none. One
// -resume -load-ruling REFERENCE answers both, the state recording each database it covers and the
// result posting it; a -resume before it reads nothing again, and an empty ruling is refused.
func TestCampaignHoldsItsCountedRunsUntilTheRulingOnALoadTheReplayedHourDidNotHave(t *testing.T) {
	const ruling = "dispatch://example/comment/load-ruling"
	tc := newTestCampaign(t, nil)
	testLoadedDatabases(tc)
	err := tc.run(tc.start...)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "-load-ruling") || testShapeRunsMade(tc) != 0 || len(tc.cluster.creates) == 0 {
		t.Fatalf("with the load the campaign ended with %v and made %v, want its copies made, no run, and a wait for -load-ruling; it printed:\n%s", err, tc.cluster.creates, &tc.out)
	}
	line := ""
	for l := range strings.Lines(tc.out.String()) {
		if strings.Contains(l, "FOR INFRA-7170'S ARCHITECT:") {
			line = l
		}
	}
	for _, want := range []string{"legion_sandbox (0 transactions, 0 statements, 30 tuples written)", "legion_new (70 transactions, 70 statements, 0 tuples written)",
		"postgres's 60 statements", "-load-ruling"} {
		if !strings.Contains(line, want) {
			t.Errorf("the line for INFRA-7170's architect %q does not say %q; it printed:\n%s", line, want, &tc.out)
		}
	}
	if strings.Contains(line, "legion_infra") {
		t.Errorf("the line for INFRA-7170's architect %q names legion_infra, which had series in the replayed hour", line)
	}
	if result := testCampaignResult(t, tc); !strings.Contains(result, "legion_sandbox, legion_new") || !strings.Contains(result, "-load-ruling") {
		t.Errorf("the result does not post the held databases and the wait for their ruling:\n%s", result)
	}
	reads := len(tc.monitoring.requested())
	if err := tc.run("-state", tc.state, "-resume"); !errors.As(err, &exit) || exit.status != campaignExitWaits || testShapeRunsMade(tc) != 0 {
		t.Fatalf("taken up with no ruling, the campaign ended with %v and made %v, want it to wait still", err, tc.cluster.creates)
	}
	if again := tc.monitoring.requested()[reads:]; len(again) != 0 {
		t.Errorf("taken up, the campaign read Cloud Monitoring's %v again", again)
	}
	if err := tc.run("-state", tc.state, "-resume", "-load-ruling", " "); err == nil || !strings.Contains(err.Error(), "-load-ruling") {
		t.Errorf("an empty -load-ruling ended with %v, want its refusal", err)
	}
	if err := tc.run("-state", tc.state, "-resume", "-load-ruling", ruling); err != nil || testShapeRunsMade(tc) == 0 {
		t.Fatalf("with the ruling the campaign ended with %v and made %v, want its runs made; it printed:\n%s", err, tc.cluster.creates, &tc.out)
	}
	if l := tc.stateNow().InstanceLoad; l == nil || l.Ruling != ruling || l.RuledAt == nil || !slices.Equal(l.Ruled, []string{"legion_sandbox", "legion_new"}) {
		t.Errorf("the state keeps %+v, want the ruling %s covering legion_sandbox and legion_new", l, ruling)
	}
	if result := testCampaignResult(t, tc); !strings.Contains(result, ruling) {
		t.Errorf("the result does not post the ruling %s:\n%s", ruling, result)
	}
	if err := tc.run("-state", tc.state, "-resume", "-load-ruling", ruling); err == nil || !strings.Contains(err.Error(), "-load-ruling") {
		t.Errorf("a second -load-ruling ended with %v, want its refusal", err)
	}
}

// -resume keeps the pair the campaign started with, however old it is by then: it reads neither
// the directory nor the store again and refuses nothing for the pair's age.
func TestCampaignKeepsItsPairOnResumeHoweverOldItIs(t *testing.T) {
	tc := newTestCampaign(t, nil)
	testLoadedDatabases(tc)
	var exit exitStatusError
	if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitWaits {
		t.Fatalf("the campaign ended with %v, want it waiting for the load's ruling; it printed:\n%s", err, &tc.out)
	}
	before := tc.stateNow().CatalogPair
	if err := os.RemoveAll(argAfter(tc.start, "-catalog-snapshots")); err != nil {
		t.Fatal(err)
	}
	tc.clock.at = tc.clock.at.Add(8 * 24 * time.Hour)
	err := tc.run("-state", tc.state, "-resume", "-load-ruling", "dispatch://example/comment/load-ruling")
	if !testInputTaken(err) || (err != nil && strings.Contains(err.Error(), "catalog")) {
		t.Fatalf("taken up 8 days later, the campaign ended with %v, want its pair kept; it printed:\n%s", err, &tc.out)
	}
	if after := tc.stateNow().CatalogPair; after == nil || before == nil || !slices.Equal(after.Snapshots, before.Snapshots) || after.Source != before.Source {
		t.Errorf("taken up 8 days later, the state keeps the pair %+v, want %+v", after, before)
	}
}

// A copy prepare made, the prepared copy or the A' copy, whose search index build breaks the rule
// (the build failed, search_items_search is not the head's USING gin (project_key, kind, search)
// WITH (fastupdate=off), or search_items_search_next or search_items_search_old is left) makes no
// clone: no derive and no run of it is made, while the other copy, which keeps the rule, is cloned
// with its own prepare.json alone. The campaign posts the copy with its read for INFRA-7302's and
// INFRA-7170's architects, in its output and its result, and waits for -resume -search-index-fix
// COPY@SNAPSHOT=REFERENCE, which comes with -resume alone and names a copy that waits; with the fix
// its derive and its runs clone it, each given its prepare.json and the fix.
func TestCampaignMakesNoCloneOfACopyWhoseSearchIndexBuildBreaksTheRule(t *testing.T) {
	const fix = "dispatch://example/comment/search-index-fix"
	for _, c := range []struct{ copy, shape, outcome, breaks string }{
		{tableCopyPrepared, "prod-32", "search-build-failed", "dispatch-fill's search index build failed: " + testSearchFailedLine},
		{tableCopyPrepared, "prod-32", "search-index-main", "search_items_search is " + testMainSearchIndex + ", not one ending with the head's USING gin (project_key, kind, search) WITH (fastupdate=off)"},
		{tableCopyPrepared, "prod-32", "search-index-next", "search_items_search_next is left"},
		{tableCopyPrepared, "prod-32", "search-index-old", "search_items_search_old is left"},
		{tableCopyAPrime, "n4-48-inrow", "search-index-next", "search_items_search_next is left"},
	} {
		t.Run(c.copy+"/"+c.outcome, func(t *testing.T) {
			tc := newTestCampaign(t, map[string][]string{c.copy: {c.outcome}})
			err := tc.run(tc.start...)
			st := tc.stateNow()
			kept := map[string]string{tableCopyPrepared: tableCopyAPrime, tableCopyAPrime: tableCopyPrepared}[c.copy]
			held, other := copyOfState(st, 1, c.copy), copyOfState(st, 1, kept)
			key := held.Instance + "@" + stampUTC(testCampaignSnapshot)
			var exit exitStatusError
			if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "-search-index-fix "+key+"=REFERENCE") ||
				len(testClonesOf(tc, held.Instance)) != 0 {
				t.Fatalf("the campaign ended with %v and cloned the copy in %v, want no clone of it and a wait for -search-index-fix %s=REFERENCE; it printed:\n%s",
					err, testClonesOf(tc, held.Instance), key, &tc.out)
			}
			if j := jobOfState(st, c.shape, shapeKindFirst); j == nil || j.State != jobQueued {
				t.Errorf("%s's first run is %+v, want it queued, held for INFRA-7302's fix", c.shape, j)
			}
			if h := held.SearchIndex; h == nil || h.Breaks != c.breaks || h.Fix != "" || other.SearchIndex != nil {
				t.Errorf("the state keeps the copy's hold %+v and the other copy's %+v, want the copy breaking the rule as %q, with no fix, and the other held to nothing",
					h, other.SearchIndex, c.breaks)
			}
			out := tc.out.String()
			if !strings.Contains(out, "FOR INFRA-7302'S ARCHITECT AND INFRA-7170'S ARCHITECT: dump 1's copy "+c.copy+" on "+held.Instance+" makes no clone: "+c.breaks+".") ||
				!strings.Contains(out, "Its read before the freeze: search_items_search ") {
				t.Errorf("the campaign did not post the copy, its read and why it makes no clone for INFRA-7302's and INFRA-7170's architects; it printed:\n%s", out)
			}
			if result := testCampaignResult(t, tc); !strings.Contains(result, "for INFRA-7302's architect and INFRA-7170's architect") || !strings.Contains(result, c.breaks) ||
				!strings.Contains(result, "-search-index-fix "+key+"=REFERENCE") {
				t.Errorf("the result does not post the copy, why it makes no clone and the wait for INFRA-7302's fix:\n%s", result)
			}
			own := testClonesOf(tc, other.Instance)
			if !slices.ContainsFunc(own, func(name string) bool { return tc.cluster.jobs[name].role == campaignRoleShape }) {
				t.Errorf("the copy %s, which keeps the rule, was cloned in %v, want its runs made", kept, own)
			}
			for _, name := range own {
				if a := tc.cluster.jobs[name].args; argAfter(a, "--prepare-record") != filepath.Join(tc.state, "dumps", "1", "copies", kept, "prepare.json") || slices.Contains(a, "--search-index-fix") {
					t.Errorf("the clone %s of the copy %s takes --prepare-record %q and --search-index-fix %q, want its own prepare.json alone", name, kept, argAfter(a, "--prepare-record"), argAfter(a, "--search-index-fix"))
				}
			}
			if err := tc.run(append(slices.Clone(tc.start), "-search-index-fix", key+"="+fix)...); err == nil || !strings.Contains(err.Error(), "comes with -resume") {
				t.Errorf("-search-index-fix without -resume ended with %v, want its refusal", err)
			}
			for _, refused := range []string{"example-scratch-none@" + stampUTC(testCampaignSnapshot) + "=" + fix, other.Instance + "@" + stampUTC(testCampaignSnapshot) + "=" + fix, key + "= "} {
				if err := tc.run("-state", tc.state, "-resume", "-search-index-fix", refused); err == nil || !strings.Contains(err.Error(), "-search-index-fix") {
					t.Errorf("-search-index-fix %s ended with %v, want its refusal", refused, err)
				}
			}
			if len(testClonesOf(tc, held.Instance)) != 0 {
				t.Fatalf("a refused -search-index-fix cloned the copy: %v", testClonesOf(tc, held.Instance))
			}
			_ = tc.run("-state", tc.state, "-resume", "-search-index-fix", key+"="+fix)
			if h := copyOfState(tc.stateNow(), 1, c.copy).SearchIndex; h == nil || h.Fix != fix || h.FixedAt == nil {
				t.Errorf("the state keeps the copy's hold %+v, want INFRA-7302's fix %s with its time", h, fix)
			}
			clones, record := testClonesOf(tc, held.Instance), filepath.Join(tc.state, "dumps", "1", "copies", c.copy, "prepare.json")
			if !slices.ContainsFunc(clones, func(name string) bool { return tc.cluster.jobs[name].role == campaignRoleShape }) ||
				(c.copy == tableCopyPrepared && !slices.ContainsFunc(clones, func(name string) bool { return tc.cluster.jobs[name].role == campaignRoleDerive })) {
				t.Fatalf("with INFRA-7302's fix the campaign cloned the copy in %v, want its runs, and the prepared copy's derive; it printed:\n%s", clones, &tc.out)
			}
			for _, name := range clones {
				if a := tc.cluster.jobs[name].args; argAfter(a, "--prepare-record") != record || argAfter(a, "--search-index-fix") != fix {
					t.Errorf("the clone %s takes --prepare-record %q and --search-index-fix %q, want %s and %s", name, argAfter(a, "--prepare-record"), argAfter(a, "--search-index-fix"), record, fix)
				}
			}
			if err := tc.run("-state", tc.state, "-resume", "-search-index-fix", key+"="+fix); err == nil || !strings.Contains(err.Error(), "-search-index-fix") {
				t.Errorf("a second -search-index-fix of the fixed copy ended with %v, want its refusal", err)
			}
		})
	}
}

func testClonesOf(tc *testCampaign, instance string) []string {
	var out []string
	for name, j := range tc.cluster.jobs {
		if argAfter(j.args, "--prepared") == instance {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// No run waits for a ruling where each neighbour database that is not idle in the hour had series
// in the replayed hour: legion_sandbox idle by the rule at 66 statements beside postgres's 60 and no
// tuple, or writing tuples where its profile records series in the replayed hour. -load-ruling then
// answers no wait.
func TestCampaignHoldsNoRunForAnIdleDatabaseOrOneTheReplayedHourHad(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*testCampaign)
	}{
		{"idle at 1.1 times postgres's statements", func(tc *testCampaign) {
			for _, metric := range []string{testTransactionsMetric, testStatementsMetric} {
				tc.monitoring.series[metric]["legion_sandbox"] = testHourPoints(33, 33)
			}
		}},
		{"writing, with series in the replayed hour", func(tc *testCampaign) {
			tc.monitoring.tuples["legion_sandbox"] = map[string][]cloudsqlPoint{"delete": testHourPoints(30)}
			path := argAfter(tc.start, "-neighbour-profile")
			p, _, err := readNeighbourProfile(path)
			if err != nil {
				t.Fatal(err)
			}
			p.Databases[slices.IndexFunc(p.Databases, func(d neighbourDatabase) bool { return d.Name == "legion_sandbox" })].ReplayedSeries = true
			writeTestNeighbourProfile(t, path, p)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tc := newTestCampaign(t, nil)
			c.change(tc)
			if err := tc.run(tc.start...); err != nil || testShapeRunsMade(tc) == 0 {
				t.Fatalf("the campaign ended with %v and made %v, want its runs made; it printed:\n%s", err, tc.cluster.creates, &tc.out)
			}
			l := tc.stateNow().InstanceLoad
			if i := slices.IndexFunc(l.Databases, func(d campaignDatabaseLoad) bool { return d.Name == "legion_sandbox" }); i < 0 || l.Databases[i].Holds {
				t.Errorf("the state keeps the databases %+v, want legion_sandbox holding nothing", l.Databases)
			}
			if strings.Contains(tc.out.String(), "FOR INFRA-7170'S ARCHITECT") {
				t.Errorf("the campaign posted a load for INFRA-7170's architect; it printed:\n%s", &tc.out)
			}
			if err := tc.run("-state", tc.state, "-resume", "-load-ruling", "dispatch://example/comment/load"); err == nil || !strings.Contains(err.Error(), "-load-ruling") {
				t.Errorf("-load-ruling with no load waiting for it ended with %v, want its refusal", err)
			}
		})
	}
}

// The hour's databases are judged idle against postgres's statements, so a reading whose series
// hold no statement of postgres is refused as the profile refuses it: no database is judged, the
// campaign says why, no counted run starts, and each advance reads again.
func TestCampaignRefusesTheHoursReadingWithNoStatementOfPostgres(t *testing.T) {
	tc := newTestCampaign(t, nil)
	delete(tc.monitoring.series[testStatementsMetric], "postgres")
	_ = tc.run(tc.start...)
	if made := testShapeRunsMade(tc); made != 0 {
		t.Errorf("the campaign made %d runs on a reading with no statement of postgres", made)
	}
	l := tc.stateNow().InstanceLoad
	if l == nil || l.ReadAt != nil || len(l.Databases) != 0 || !strings.Contains(l.Unread, "postgres") {
		t.Errorf("the state keeps the load %+v, want it unread, naming postgres", l)
	}
	if reads := slices.DeleteFunc(tc.monitoring.requested(), func(m string) bool { return m != testStatementsMetric }); len(reads) <= 2 {
		t.Errorf("the campaign read statements_executed_count %d times, want it read again after the refused reading", len(reads))
	}
	if !strings.Contains(tc.out.String(), "postgres") {
		t.Errorf("the campaign did not say why the reading was refused; it printed:\n%s", &tc.out)
	}
}

// The result posts the pair (its source, each snapshot's time, completeness and hash, and each
// database the newer names with its state and reason), what the profile took from it (each
// database's bytes with their source and each operation's per-table shares), each idle database
// with its series over the replayed hour, and each database at the first dump's hour with its load
// and whether it is idle; production's databases and the neighbour comparison wait for no listing,
// post-database.md names the pages to attach, and no column, index or constraint definition of the
// catalog is posted.
func TestCampaignPostsThePairAndWhatTheProfileTookFromItWithNoCatalogText(t *testing.T) {
	tc := newTestCampaign(t, nil)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	older, newer := testCatalogPairRefs(t, argAfter(tc.start, "-catalog-snapshots"))
	dir := filepath.Join(tc.state, "inputs", "instance-load")
	attach := []string{filepath.Join(dir, "database-transaction_count.jsonl"), filepath.Join(dir, "database-statements_executed_count.jsonl"),
		filepath.Join(dir, "database-tuples_processed_count.jsonl"), filepath.Join(dir, "fetch.json")}
	result := testCampaignResult(t, tc)
	for _, want := range append([]string{"## The catalog snapshot pair", "From " + argAfter(tc.start, "-catalog-snapshots"),
		"| newer | 2026-12-20T05:30:00Z | complete | " + newer.SHA256 + " |",
		"| older | 2026-12-20T04:30:00Z | complete | " + older.SHA256 + " |",
		"| broker | read | - |", "| ledger | not_readable | no_connect |",
		"| broker | measured | 24576 |", "| ledger | empty | 0 |", "| broker | INSERT | requests | 30 | 1 |",
		"| ledger | idle: no tuple written and 720 statements, at most 1.1 times postgres's 733 | 0 | 720 | 0 | 0 |",
		"| dispatch | yes | load | 200 | 200 | 50 | not a neighbour | no |", "| legion_infra | yes | idle | 3 | 3 | 0 | yes | no |",
		"| legion_sandbox | yes | idle | 0 | 0 | 0 | no | no |", "| postgres | yes | idle | 60 | 60 | 0 | not a neighbour | no |",
		"## The neighbour load beside its targets"}, attach...) {
		if !strings.Contains(result, want) {
			t.Errorf("the result does not post %q:\n%s", want, result)
		}
	}
	for _, text := range []string{testCatalogColumn, testCatalogIndex, testCatalogConstraint, "hidden_literal", "requests_hidden_idx"} {
		if strings.Contains(result, text) {
			t.Errorf("the result posts the catalog's %q", text)
		}
	}
	b, err := os.ReadFile(filepath.Join(tc.state, campaignPostDatabase))
	for _, path := range attach {
		if err != nil || !strings.Contains(string(b), path) {
			t.Errorf("%s does not name %s to attach (%v):\n%s", campaignPostDatabase, path, err, b)
		}
	}
}

// The dry run and a rehearsal start no counted run, so neither reads Cloud Monitoring for
// production's databases or holds a run for them.
func TestCampaignReadsNoLoadInTheDryRunOrARehearsal(t *testing.T) {
	for name, change := range map[string]func([]string) []string{
		"the dry run": testDryRunStart,
		"a rehearsal": func(start []string) []string {
			return append(dropFlags(testDryRunStart(start), "-schedule", "-schedule-full-count"), "-rehearsal", "no schedule yet")
		},
	} {
		t.Run(name, func(t *testing.T) {
			tc := newTestCampaign(t, nil)
			testLoadedDatabases(tc)
			if err := tc.run(change(tc.start)...); err != nil || testShapeRunsMade(tc) == 0 {
				t.Fatalf("%s ended with %v and made %v, want its runs made; it printed:\n%s", name, err, tc.cluster.creates, &tc.out)
			}
			if reads := tc.monitoring.requested(); len(reads) != 0 {
				t.Errorf("%s read Cloud Monitoring's %v", name, reads)
			}
			if _, err := os.Stat(filepath.Join(tc.state, campaignPostDatabase)); err != nil {
				t.Errorf("%s wrote no %s: %v", name, campaignPostDatabase, err)
			}
		})
	}
}

// A held shape's window sent to the window's ruling takes its basis at ten times from
// -ten-times-steps' record where given, beside the dry run's at multiple 1, and posts each step's
// start and end beside the question.
func TestCampaignPostsTheWindowsQuestionWithItsStepsAtOneAndTenTimes(t *testing.T) {
	tenTimes := []campaignStep{{Step: "restore", StartedAt: "2026-12-10T06:00:00Z", EndedAt: "2026-12-10T14:00:00Z"},
		{Step: "graph_build", StartedAt: "2026-12-10T14:00:00Z", EndedAt: "2026-12-11T02:00:00Z"}}
	b, err := json.Marshal(map[string]any{"steps": tenTimes})
	path := filepath.Join(t.TempDir(), "ten-times-prepare.json")
	if err == nil {
		err = os.WriteFile(path, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	c := testHeldCampaign(t, func(c *testCampaign) { c.start = append(c.start, "-ten-times-steps", path) })
	if err := c.run("-state", c.state, "-resume", "-held-ruling", "large-48=window:dispatch://example/comment/1"); !testInputTaken(err) {
		t.Fatalf("the held shape's window sent to the window's ruling ended with %v; it printed:\n%s", err, &c.out)
	}
	st := c.stateNow()
	if len(st.WindowQuestions) != 1 {
		t.Fatalf("the campaign posted the questions %+v for the window's ruling, want one", st.WindowQuestions)
	}
	if q := st.WindowQuestions[0]; q.Shape != "large-48" || !slices.Equal(q.DryRun, testDryRunSteps) || q.DryRunFrom != st.Config.DryRunSteps ||
		!slices.Equal(q.TenTimes, tenTimes) || q.TenTimesFrom != st.Config.TenTimesSteps {
		t.Errorf("the window's question is %+v, want large-48's with the dry run's steps %v and the ten-times steps %v from %s", q, testDryRunSteps, tenTimes, st.Config.TenTimesSteps)
	}
	for _, s := range slices.Concat(testDryRunSteps, tenTimes) {
		if !strings.Contains(c.out.String(), s.Step+" "+s.StartedAt+" to "+s.EndedAt) {
			t.Errorf("the campaign did not post the step %+v beside the window's question; it printed:\n%s", s, &c.out)
		}
	}
}

// The database owner sends a held shape's window to the window's ruling: the question is posted
// with its basis, and -window-ruling answers it, one for each hold sent there; a window sent for a
// shape the last report holds not, a window's ruling with no hold waiting for it, and a person's
// answer are refused, and none of them is kept.
func TestCampaignSendsAHeldShapesWindowToTheWindowsRuling(t *testing.T) {
	tc := testHeldCampaign(t, nil)
	resume := func(args ...string) error { return tc.run(append([]string{"-state", tc.state, "-resume"}, args...)...) }
	for _, refused := range []struct {
		args  []string
		names string
	}{
		{[]string{"-held-ruling", "prod-32=window:dispatch://example/comment/1"}, "prod-32"},
		{[]string{"-window-ruling", "large-48=stop:dispatch://example/comment/2"}, "large-48"},
		{[]string{"-held-ruling", "large-48=person:dispatch://example/comment/1"}, "-held-ruling"},
	} {
		if err := resume(refused.args...); err == nil || !strings.Contains(err.Error(), refused.names) {
			t.Errorf("-resume %v ended with %v, want a refusal naming %s", refused.args, err, refused.names)
		}
	}
	if st := tc.stateNow(); len(st.HeldRulings) != 0 || len(st.WindowRulings) != 0 || len(st.WindowQuestions) != 0 {
		t.Fatalf("the state keeps refused rulings %v and %v and questions %+v", st.HeldRulings, st.WindowRulings, st.WindowQuestions)
	}
	sent := "large-48=window:dispatch://example/comment/1"
	if err := resume("-held-ruling", sent); !testInputTaken(err) {
		t.Fatalf("-resume -held-ruling %s ended with %v; it printed:\n%s", sent, err, &tc.out)
	}
	st := tc.stateNow()
	prepared, err := readCampaignSteps(filepath.Join(tc.state, "dumps", strconv.Itoa(len(st.Dumps)), "copies", tableCopyPrepared, "prepare.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(st.WindowQuestions) != 1 || st.WindowQuestions[0].Shape != "large-48" || !slices.Equal(st.WindowQuestions[0].DryRun, testDryRunSteps) ||
		!slices.Equal(st.WindowQuestions[0].TenTimes, prepared) {
		t.Fatalf("the questions for the window's ruling are %+v, want large-48's with the dry run's steps %v and the prepared copy's %v", st.WindowQuestions, testDryRunSteps, prepared)
	}
	ruled := "large-48=stop:dispatch://example/comment/2"
	if err := resume("-window-ruling", ruled); !testInputTaken(err) {
		t.Fatalf("-resume -window-ruling %s ended with %v", ruled, err)
	}
	if err := resume("-window-ruling", "large-48=first:dispatch://example/comment/3"); err == nil || !strings.Contains(err.Error(), "large-48") {
		t.Errorf("a second -window-ruling on large-48's one hold sent there ended with %v, want its refusal", err)
	}
	if st := tc.stateNow(); !slices.Equal(st.HeldRulings, []string{sent}) || !slices.Equal(st.WindowRulings, []string{ruled}) {
		t.Errorf("the state keeps the rulings %v and the window's %v, want %s and %s", st.HeldRulings, st.WindowRulings, sent, ruled)
	}
}

// A real hold, large-48 late from its own steps on two dumps in a row, sent by the database owner to
// the window's ruling, then ruled first there: shapes-report takes both rulings, and the report owes
// large-48's run to the next dump first.
func TestCampaignCarriesAHeldShapesWindowRulingThroughShapesReport(t *testing.T) {
	tc := testHeldCampaign(t, nil)
	const held, window = "large-48=window:dispatch://example/comment/to-the-window", "large-48=first:dispatch://example/comment/window-first"
	for _, args := range [][]string{{"-held-ruling", held}, {"-window-ruling", window}} {
		if err := tc.run(append([]string{"-state", tc.state, "-resume"}, args...)...); !testInputTaken(err) {
			t.Fatalf("-resume %v ended with %v; it printed:\n%s", args, err, &tc.out)
		}
	}
	last := tc.tools.reports[len(tc.tools.reports)-1]
	if argAfter(last, "-held-ruling") != held || argAfter(last, "-window-ruling") != window {
		t.Errorf("the last shapes-report took %v, want -held-ruling %s and -window-ruling %s", last, held, window)
	}
	rep, err := (&campaign{st: tc.stateNow()}).latestReport()
	if err != nil || len(rep.NextDump) == 0 || rep.NextDump[0].Shape != "large-48" {
		t.Errorf("the last report owes the next dump %+v (%v), want large-48's run first", rep.NextDump, err)
	}
}

// A run that shape stopped past its start-by, before any load, is a late run: shapes-report takes it
// with its run directory, never as a Job that ended after its measured step, and its failed Job counts
// toward no stop.
func TestCampaignTakesARunStoppedPastItsStartByAsLate(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"alone-32/first": {"late-at-start"}})
	err := tc.run(tc.start...)
	st := tc.stateNow()
	j := jobOfState(st, "alone-32", shapeKindFirst)
	if j == nil || j.State != jobFailed || !j.Judged || !testShapeStoppedLate(t, j) {
		t.Fatalf("alone-32's first run is %+v, want its failed Job read, its shape.json late; the campaign ended with %v and printed:\n%s", j, err, &tc.out)
	}
	for _, args := range tc.tools.reports {
		if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, j.Dir+"=") }) {
			t.Errorf("shapes-report took %v, want alone-32's late run not named a Job that ended", args)
		}
	}
	if st.FailureStops["alone-32"] != "" {
		t.Errorf("alone-32 was stopped (%s) for a run late from its own steps", st.FailureStops["alone-32"])
	}
}
