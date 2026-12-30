package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCampaignHoldsNoRunForAnIdleDatabaseOrOneTheReplayedHourHad(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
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

func TestCampaignRefusesTheHoursReadingWithNoStatementOfPostgres(t *testing.T) {
	t.Parallel()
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

func TestCampaignPostsThePairAndWhatTheProfileTookFromItWithNoCatalogText(t *testing.T) {
	t.Parallel()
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

func TestCampaignReadsNoLoadInTheDryRunOrARehearsal(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func([]string) []string{
		"the dry run": testDryRunStart,
		"a rehearsal": func(start []string) []string {
			return append(dropFlags(testDryRunStart(start), "-schedule", "-schedule-full-count"), "-rehearsal", "no schedule yet")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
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
