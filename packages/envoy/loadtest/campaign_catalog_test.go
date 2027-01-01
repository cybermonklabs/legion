package main

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCampaignReadsTheCatalogPairFromTheStore(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	failedAt, partialAt, badAt, fellAt, oldestAt := testCatalogNewer.Add(10*time.Minute), testCatalogNewer.Add(-20*time.Minute), testCatalogNewer.Add(-40*time.Minute),
		testCatalogNewer.Add(-55*time.Minute), testCatalogNewer.Add(-2*time.Hour)
	failed := testCatalogSnapshotAt(failedAt, 50)
	failed.Complete = false
	partial := testCatalogSnapshotAt(partialAt, 30)
	partial.Complete = false
	missed := catalogTestMissed("legion_infra", "read_failed")
	missed.SQLState, missed.ExitStatus = "55P03", new(1)
	partial.Databases[2] = missed
	tc.store.put(t, "catalog/", append(testCatalogPair(), failed, partial, testCatalogSnapshotAt(fellAt, 45), testCatalogSnapshotAt(oldestAt, 5))...)
	object := func(at time.Time) string { return "catalog/snapshots/" + catalogTestFileName(at) }
	tc.store.objects[object(badAt)] = []byte(`{"started_at":"` + badAt.Format(time.RFC3339) + `"}`)
	tc.store.objects["catalog/notes.json"] = []byte("{}")
	tc.store.objects["catalog/snapshots/old/2026-12-21T00:00:00Z.json"] = []byte("{}")
	tc.start = append(dropFlags(tc.start, "-catalog-snapshots"), "-catalog-store", "gs://example-bucket/catalog")
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if got, want := tc.store.downloaded(), []string{object(failedAt), object(testCatalogNewer), object(partialAt), object(badAt), object(fellAt), object(testCatalogOlder)}; !slices.Equal(got, want) {
		t.Errorf("the campaign downloaded %v, want %v: from the newest backwards until the pair is read, and none older", got, want)
	}
	for _, bearer := range tc.store.bearers {
		if bearer != "Bearer "+cloudsqlTestToken {
			t.Errorf("a read of the store carried %q, not the pod's own token", bearer)
		}
	}
	p, dir := tc.stateNow().CatalogPair, filepath.Join(tc.state, "inputs", "catalog-snapshots")
	if p == nil || p.Source != "gs://example-bucket/catalog" || p.Dir != dir || len(p.Snapshots) != 2 {
		t.Fatalf("the state keeps the pair %+v, want the store's two snapshots kept in %s", p, dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("%s holds %v (%v), want the pair's two files alone", dir, entries, err)
	}
	for i, at := range []time.Time{testCatalogNewer, testCatalogOlder} {
		b, err := os.ReadFile(filepath.Join(dir, catalogTestFileName(at)))
		if err != nil || string(b) != string(tc.store.objects[object(at)]) {
			t.Errorf("the kept %s is %q (%v), want the store's bytes", catalogTestFileName(at), b, err)
		}
		got, sum := p.Snapshots[i], tc.store.sha256(object(at))
		if got.Role != []string{"newer", "older"}[i] || !got.StartedAt.Equal(at) || !got.Complete || got.SHA256 != sum {
			t.Errorf("the state keeps snapshot %+v, want the %s one started %s, complete, sha256 %s", got, []string{"newer", "older"}[i], at, sum)
		}
	}
	for _, skipped := range []string{catalogTestFileName(failedAt) + ": not complete", catalogTestFileName(partialAt) + ": not complete, legion_infra missed (read_failed, sqlstate 55P03, exit status 1)",
		catalogTestFileName(badAt) + `: does not decode: json: unknown field "started_at"`,
		catalogTestFileName(testCatalogNewer) + " after " + catalogTestFileName(fellAt) + ": broker's requests inserts fell from 45 to 40"} {
		if !strings.Contains(p.Chosen, skipped) {
			t.Errorf("the state's choice %q does not name %q", p.Chosen, skipped)
		}
	}
}

func TestTheStoreReadTakesThePairADirectoryOfTheSameSnapshotsGives(t *testing.T) {
	t.Parallel()
	at := func(ago int) time.Time { return testCatalogNewer.Add(-time.Duration(ago) * time.Minute) }
	snapshots := []catalogSnapshot{testCatalogSnapshotAt(at(10), 30), testCatalogSnapshotAt(at(20), 40), testCatalogSnapshotAt(at(75), 35),
		testCatalogSnapshotAt(at(78), 10), testCatalogSnapshotAt(at(200), 5)}
	store := &fakeCatalogStore{objects: map[string][]byte{}}
	srv := httptest.NewServer(store)
	t.Cleanup(srv.Close)
	store.put(t, "catalog/", snapshots...)
	tokens, err := cloudsqlTestTokens(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	now := testCatalogNewer.Add(time.Hour)
	pair, _, err := readCatalogStore(context.Background(), srv.Client(), srv.URL, tokens, catalogStore{bucket: "example-bucket", prefix: "catalog"}, now)
	if err != nil {
		t.Fatal(err)
	}
	want, err := chooseCatalogPair(writeCatalogTestSnapshots(t, "", snapshots...), now)
	if err != nil {
		t.Fatal(err)
	}
	if pair.newer.name() != want.newer.name() || pair.older.name() != want.older.name() || want.newer.name() != catalogTestFileName(at(10)) || want.older.name() != catalogTestFileName(at(78)) {
		t.Errorf("the store read took %s and %s, and a directory of the same snapshots %s and %s; want both %s and %s", pair.newer.name(), pair.older.name(),
			want.newer.name(), want.older.name(), catalogTestFileName(at(10)), catalogTestFileName(at(78)))
	}
	object := func(ago int) string { return "catalog/snapshots/" + catalogTestFileName(at(ago)) }
	if got, want := store.downloaded(), []string{object(10), object(20), object(75), object(78)}; !slices.Equal(got, want) {
		t.Errorf("the store read downloaded %v, want %v", got, want)
	}
}

func TestCampaignStartsNoCountedWaveWithoutAUsablePair(t *testing.T) {
	t.Parallel()
	failed := testCatalogSnapshotAt(testCatalogNewer, 40)
	failed.Complete = false
	partial := testCatalogSnapshotAt(testCatalogOlder, 10)
	partial.Complete, partial.Databases[2] = false, catalogTestMissed("legion_infra", "read_failed")
	agedAt := testCampaignSnapshot.Add(time.Hour - 7*24*time.Hour + 30*time.Minute)
	agedOlderAt := agedAt.Add(-time.Hour)
	store := func(tc *testCampaign) {
		tc.start = append(dropFlags(tc.start, "-catalog-snapshots"), "-catalog-store", "gs://example-bucket/catalog")
	}
	for _, c := range []struct {
		name   string
		change func(*testCampaign)
		says   []string
	}{
		{"a directory of a failed and a partial snapshot", func(tc *testCampaign) {
			tc.start[slices.Index(tc.start, "-catalog-snapshots")+1] = writeCatalogTestSnapshots(t, "", failed, partial)
		}, []string{"no usable catalog snapshot", catalogTestFileName(testCatalogNewer) + ": not complete", catalogTestFileName(testCatalogOlder) + ": not complete, legion_infra missed (read_failed)"}},
		{"an empty store", store, []string{"gs://example-bucket/catalog", "holds no catalog snapshot"}},
		{"a store with none 50 to 70 minutes before its newest usable snapshot", func(tc *testCampaign) {
			tc.store.put(t, "catalog/", testCatalogSnapshotAt(testCatalogNewer, 40), testCatalogSnapshotAt(testCatalogNewer.Add(-2*time.Hour), 10))
			store(tc)
		}, []string{"gs://example-bucket/catalog", "50 to 70 minutes before"}},
		{"a pair whose older snapshot is 7 days and a second old", func(tc *testCampaign) {
			tc.start[slices.Index(tc.start, "-catalog-snapshots")+1] = writeCatalogTestSnapshots(t, "", testCatalogSnapshotAt(agedAt, 40), testCatalogSnapshotAt(agedOlderAt, 10))
		}, []string{catalogTestFileName(agedOlderAt), "more than 7 days"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			c.change(tc)
			err := tc.run(tc.start...)
			if err == nil || len(tc.cluster.creates) != 0 {
				t.Fatalf("the campaign ended with %v and made %v, want a refusal and nothing made; it printed:\n%s", err, tc.cluster.creates, &tc.out)
			}
			line := ""
			for l := range strings.Lines(tc.out.String()) {
				if strings.Contains(l, "FOR INFRA-9502'S ARCHITECT:") {
					line = l
				}
			}
			for _, want := range c.says {
				if !strings.Contains(line, want) {
					t.Errorf("the line for this issue's architect %q does not say %q; it printed:\n%s", line, want, &tc.out)
				}
			}
			if _, err := os.Stat(filepath.Join(tc.state, campaignStateFile)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the refused campaign kept a state (%v)", err)
			}
		})
	}
}

func TestCampaignDryRunWithNoUsablePairRunsOnSeedSizes(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	failed := testCatalogSnapshotAt(testCatalogNewer, 40)
	failed.Complete = false
	dir := writeCatalogTestSnapshots(t, "", failed)
	tc.start[slices.Index(tc.start, "-catalog-snapshots")+1] = dir
	writeTestNeighbourProfile(t, argAfter(tc.start, "-neighbour-profile"), testNeighbourProfile(nil, nil))
	if err := tc.run(testDryRunStart(tc.start)...); err != nil {
		t.Fatalf("the dry run with no usable pair ended with %v; it printed:\n%s", err, &tc.out)
	}
	if p := tc.stateNow().CatalogPair; p == nil || p.Source != dir || len(p.Snapshots) != 0 || !strings.Contains(p.None, catalogTestFileName(testCatalogNewer)+": not complete") {
		t.Errorf("the state keeps the pair %+v, want none kept from %s, said why", p, dir)
	}
	if _, err := os.Stat(filepath.Join(tc.state, "inputs", "catalog-snapshots")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the dry run with no usable pair kept snapshots (%v)", err)
	}
	if len(tc.tools.schemas) != 1 || slices.Contains(tc.tools.schemas[0], "-catalog-snapshots") {
		t.Errorf("neighbour-schema ran as %v, want it once with no snapshots", tc.tools.schemas)
	}
	if result := testCampaignResult(t, tc); !strings.Contains(result, "The dry run runs on the neighbour profile's seed sizes") || !strings.Contains(result, catalogTestFileName(testCatalogNewer)+": not complete") {
		t.Errorf("the result does not say the dry run runs on seed sizes and why:\n%s", result)
	}
	withPair := newTestCampaign(t, nil)
	if err := withPair.run(testDryRunStart(withPair.start)...); err != nil {
		t.Fatalf("the dry run with a usable pair ended with %v; it printed:\n%s", err, &withPair.out)
	}
	kept := filepath.Join(withPair.state, "inputs", "catalog-snapshots")
	if p := withPair.stateNow().CatalogPair; p == nil || p.Dir != kept || len(p.Snapshots) != 2 || len(withPair.tools.schemas) != 1 ||
		argAfter(withPair.tools.schemas[0], "-catalog-snapshots") != kept {
		t.Errorf("the dry run with a usable pair keeps %+v and ran neighbour-schema as %v, want the pair kept in %s and given to it", p, withPair.tools.schemas, kept)
	}
}

func TestCampaignRefusesAProfileMadeFromAnotherPair(t *testing.T) {
	t.Parallel()
	other := &neighbourSnapshotRef{StartedAt: testCatalogNewer.Add(-3 * time.Hour), SHA256: strings.Repeat("e", 64)}
	for _, c := range []struct {
		name    string
		profile func(older, newer *neighbourSnapshotRef) neighbourProfile
		dryRun  bool
		noPair  bool
		names   func(older, newer *neighbourSnapshotRef) []string
	}{
		{"another pair", func(older, _ *neighbourSnapshotRef) neighbourProfile { return testNeighbourProfile(older, other) }, false, false,
			func(older, newer *neighbourSnapshotRef) []string {
				return []string{other.SHA256, older.SHA256, newer.SHA256, "neighbour-profile"}
			}},
		{"seed sizes beside a usable pair", func(_, _ *neighbourSnapshotRef) neighbourProfile { return testNeighbourProfile(nil, nil) }, false, false,
			func(older, newer *neighbourSnapshotRef) []string {
				return []string{"seed sizes", older.SHA256, newer.SHA256}
			}},
		{"a pair in a dry run with none", testNeighbourProfile, true, true,
			func(_, newer *neighbourSnapshotRef) []string {
				return []string{newer.SHA256, "no usable catalog snapshot"}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			older, newer := testCatalogPairRefs(t, argAfter(tc.start, "-catalog-snapshots"))
			writeTestNeighbourProfile(t, argAfter(tc.start, "-neighbour-profile"), c.profile(older, newer))
			if c.noPair {
				tc.start[slices.Index(tc.start, "-catalog-snapshots")+1] = t.TempDir()
			}
			start := tc.start
			if c.dryRun {
				start = testDryRunStart(start)
			}
			err := tc.run(start...)
			for _, want := range c.names(older, newer) {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("the campaign ended with %v, want a refusal naming %s", err, want)
				}
			}
			if len(tc.cluster.creates) != 0 {
				t.Errorf("the refused campaign made %v", tc.cluster.creates)
			}
		})
	}
}

func TestCampaignKeepsThePairOutOfEveryJobAndTheFilesToAttach(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.store.put(t, "catalog/", testCatalogPair()...)
	tc.start = append(dropFlags(tc.start, "-catalog-snapshots"), "-catalog-store", "gs://example-bucket/catalog")
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	kept := filepath.Join(tc.state, "inputs", "catalog-snapshots")
	if len(tc.tools.schemas) != 1 || argAfter(tc.tools.schemas[0], "-catalog-snapshots") != kept {
		t.Errorf("neighbour-schema ran as %v, want it once on the pair kept in %s", tc.tools.schemas, kept)
	}
	pairText := []string{kept, "gs://", "example-bucket", cloudsqlTestToken, catalogTestFileName(testCatalogNewer), catalogTestFileName(testCatalogOlder), testCatalogColumn, testCatalogIndex, testCatalogConstraint}
	schemaTaken := false
	for name, j := range tc.cluster.jobs {
		for _, a := range j.args {
			for _, text := range pairText {
				if strings.Contains(a, text) {
					t.Errorf("the Job %s takes %q, which names %q", name, a, text)
				}
			}
			if j.role == campaignRoleShape && strings.Contains(a, "neighbour-schema") {
				t.Errorf("the shape Job %s takes %q, the neighbour schema built from the pair", name, a)
			}
		}
		if j.role == campaignRolePrepare && slices.Contains(j.args, "--neighbour-schema") {
			schemaTaken = argAfter(j.args, "--neighbour-schema") == st.NeighbourSchema
		}
	}
	if !schemaTaken || st.NeighbourSchema == "" {
		t.Errorf("no prepare Job takes the neighbour schema %q", st.NeighbourSchema)
	}
	post, err := os.ReadFile(filepath.Join(tc.state, campaignPostDatabase))
	if err != nil {
		t.Fatal(err)
	}
	_, attach, found := strings.Cut(testCampaignResult(t, tc), "## Files to attach")
	if !found {
		t.Fatalf("the result names no files to attach")
	}
	attach, _, _ = strings.Cut(attach, "\n## ")
	for what, text := range map[string]string{"the result's files to attach": attach, campaignPostDatabase: string(post)} {
		for _, name := range append(pairText, st.NeighbourSchema) {
			if strings.Contains(text, name) {
				t.Errorf("%s names %q:\n%s", what, name, text)
			}
		}
	}
}

func TestCampaignTakesAnAgedPairOnlyForTheSeedRunOfShapesAlone(t *testing.T) {
	t.Parallel()
	agedAt := testCampaignSnapshot.Add(time.Hour - 8*24*time.Hour)
	start := func(t *testing.T, tc *testCampaign) []string {
		dir := writeCatalogTestSnapshots(t, "", testCatalogSnapshotAt(agedAt, 40), testCatalogSnapshotAt(agedAt.Add(-time.Hour), 10))
		tc.start[slices.Index(tc.start, "-catalog-snapshots")+1] = dir
		writeTestNeighbourProfile(t, argAfter(tc.start, "-neighbour-profile"), testNeighbourProfile(testCatalogPairRefs(t, dir)))
		return append(testSeedAloneStart(t, tc), "-no-controls")
	}
	for _, test := range []struct {
		name  string
		start func(t *testing.T, tc *testCampaign) []string
	}{
		{"ep-32-cache", start},
		{"a rehearsal of ep-32-cache", func(t *testing.T, tc *testCampaign) []string {
			return append(start(t, tc), "-rehearsal", "a first try")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			if err := tc.run(test.start(t, tc)...); err != nil {
				t.Fatalf("the seed run of ep-32-cache beside an aged pair ended with %v; it printed:\n%s", err, &tc.out)
			}
			if p := tc.stateNow().CatalogPair; p == nil || p.None != "" || len(p.Snapshots) != 2 {
				t.Errorf("the state keeps the pair %+v, want the aged pair", p)
			}
			result := testCampaignResult(t, tc)
			for _, want := range []string{catalogTestFileName(agedAt) + " was 192h0m0s old", catalogTestFileName(agedAt.Add(-time.Hour)) + " was 193h0m0s old"} {
				if !strings.Contains(result, want) {
					t.Errorf("the result does not say %q:\n%s", want, result)
				}
			}
		})
	}
	for _, test := range []struct {
		name  string
		start func(t *testing.T, tc *testCampaign) []string
	}{
		{"a shared shape", func(t *testing.T, tc *testCampaign) []string {
			return append(start(t, tc), testShapesNamed(t, "prod-32")...)
		}},
		{"a shared shape beside ep-32-cache", func(t *testing.T, tc *testCampaign) []string {
			return append(start(t, tc), testShapesNamed(t, "ep-32-cache", "prod-32")...)
		}},
		{"ep-32-cache at ten times", func(t *testing.T, tc *testCampaign) []string { return append(start(t, tc), "-floors", floorsTenfold) }},
		{"ep-32-cache on a dump", func(t *testing.T, tc *testCampaign) []string { return testOnTheDump(tc, start(t, tc)) }},
		{"a counted start of ep-32-cache", func(t *testing.T, tc *testCampaign) []string {
			start(t, tc)
			return append(tc.start, testShapesNamed(t, "ep-32-cache")...)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			if err := tc.run(test.start(t, tc)...); err == nil || !strings.Contains(err.Error(), "no usable catalog snapshot") || len(tc.cluster.creates) != 0 {
				t.Errorf("the start beside an aged pair ended with %v and made %v, want it refused for its pair", err, tc.cluster.creates)
			}
		})
	}
}
