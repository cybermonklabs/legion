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

func TestCampaignStoresEachDatabasesSeriesOfTheHourToTheFirstSnapshot(t *testing.T) {
	t.Parallel()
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

func TestCampaignHoldsItsRunsNotItsCopiesUntilTheLoadIsRead(t *testing.T) {
	t.Parallel()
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

func TestCampaignReadsTheLoadOnceCloudMonitoringHoldsTheHour(t *testing.T) {
	t.Parallel()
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

func TestCampaignHoldsItsCountedRunsUntilTheRulingOnALoadTheReplayedHourDidNotHave(t *testing.T) {
	t.Parallel()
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

func TestCampaignHoldsItsCountedRunsWhileTheProfileHoldsADatabaseUntilTheRuling(t *testing.T) {
	t.Parallel()
	const (
		ruling = "dispatch://example/comment/load-ruling"
		why    = "not readable in the newer catalog snapshot (no_connect) and not idle in the replayed hour"
	)
	held := func(tc *testCampaign) {
		p := testNeighbourProfile(testCatalogPairRefs(t, argAfter(tc.start, "-catalog-snapshots")))
		ledger := &p.Databases[slices.IndexFunc(p.Databases, func(d neighbourDatabase) bool { return d.Name == "ledger" })]
		ledger.Source, ledger.Load, ledger.SizeSource, ledger.IdleSeries, ledger.Held = neighbourSourceFitted, true, neighbourSizeUnreadable, nil, why
		writeTestNeighbourProfile(t, argAfter(tc.start, "-neighbour-profile"), p)
	}
	tc := newTestCampaign(t, nil)
	held(tc)
	err := tc.run(tc.start...)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "-load-ruling") || testShapeRunsMade(tc) != 0 || len(tc.cluster.creates) == 0 {
		t.Fatalf("with ledger held the campaign ended with %v and made %v, want its copies made, no run, and a wait for -load-ruling; it printed:\n%s", err, tc.cluster.creates, &tc.out)
	}
	line := ""
	for l := range strings.Lines(tc.out.String()) {
		if strings.Contains(l, "FOR INFRA-7170'S ARCHITECT:") {
			line = l
		}
	}
	if !strings.Contains(line, "ledger") || !strings.Contains(line, why) || !strings.Contains(line, "-load-ruling") {
		t.Errorf("the line for INFRA-7170's architect %q does not name ledger with %q and the ruling it waits for; it printed:\n%s", line, why, &tc.out)
	}
	if result := testCampaignResult(t, tc); !strings.Contains(result, "ledger") || !strings.Contains(result, why) {
		t.Errorf("the result does not post ledger, held, with its reason:\n%s", result)
	}
	if err := tc.run("-state", tc.state, "-resume", "-load-ruling", ruling); err != nil || testShapeRunsMade(tc) == 0 {
		t.Fatalf("with the ruling the campaign ended with %v and made %v, want its runs made; it printed:\n%s", err, tc.cluster.creates, &tc.out)
	}
	if l := tc.stateNow().InstanceLoad; l == nil || l.Ruling != ruling || !slices.Equal(l.Ruled, []string{"ledger"}) {
		t.Errorf("the state keeps %+v, want the ruling %s covering ledger", l, ruling)
	}
	if result := testCampaignResult(t, tc); !strings.Contains(result, ruling) || !strings.Contains(result, why) {
		t.Errorf("the result does not post the ruling %s on ledger, held:\n%s", ruling, result)
	}
	dry := newTestCampaign(t, nil)
	held(dry)
	if err := dry.run(testDryRunStart(dry.start)...); err != nil || testShapeRunsMade(dry) == 0 {
		t.Errorf("the dry run on a profile that holds ledger ended with %v and made %v, want it held by nothing; it printed:\n%s", err, dry.cluster.creates, &dry.out)
	}
}

func TestCampaignKeepsItsPairOnResumeHoweverOldItIs(t *testing.T) {
	t.Parallel()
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
