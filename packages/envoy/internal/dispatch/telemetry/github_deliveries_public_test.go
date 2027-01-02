package telemetry_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const namedRepositoryVersion = 20261222123001

const mainGithubDeliveriesPublic = `CREATE OR REPLACE VIEW events.github_deliveries_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.github_deliveries
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories)`

func githubLaneRows(t *testing.T, envelopes ...contracts.Envelope) string {
	t.Helper()
	var rows strings.Builder
	for _, envelope := range envelopes {
		if envelope.Topic == "" || envelope.Payload == "" {
			t.Fatalf("the envelope %q has no topic or no payload, so the listener would publish nothing", envelope.EventID)
		}
		body, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		row, err := json.Marshal(map[string]string{"stream": "ENVOY_NOTIFICATIONS", "subject": envelope.Topic, "body": string(body)})
		if err != nil {
			t.Fatal(err)
		}
		rows.Write(row)
		rows.WriteByte('\n')
	}
	return rows.String()
}

func ciCopyOf(t *testing.T, event, fullName, id string, marked bool) contracts.Envelope {
	t.Helper()
	owner, name, _ := strings.Cut(fullName, "/")
	body := map[string]any{
		"action":     "requested",
		"repository": map[string]any{"name": name, "full_name": fullName, "owner": map[string]any{"login": owner}},
		event:        map[string]any{"id": float64(41), "status": "queued", "head_sha": "SENTINEL_" + id},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	input := contracts.GithubEnvelopeInput{Event: event, Delivery: id, EventID: id, Body: body}
	copied, ok := contracts.GithubCICopy(input, raw)
	if !ok {
		t.Fatalf("GitHub's lane carries no copy of a %s delivery", event)
	}
	if marked {
		return contracts.GithubCICopyMarker(copied, input, 2<<20, "too large to publish whole")
	}
	return copied
}

func installationOf(fullName, id string) contracts.Envelope {
	return contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: "installation", Delivery: id, EventID: id, Body: map[string]any{
		"action":       "deleted",
		"installation": map[string]any{"id": float64(2), "account": map[string]any{"login": "acme"}},
		"repositories": []any{map[string]any{"id": float64(5), "full_name": fullName}},
	}})
}

func pullRequestOf(fullName, id string) contracts.Envelope {
	owner, name, _ := strings.Cut(fullName, "/")
	return contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: "pull_request", Delivery: id, EventID: id, Body: map[string]any{
		"action":       "opened",
		"repository":   map[string]any{"name": name, "full_name": fullName, "owner": map[string]any{"login": owner}},
		"pull_request": map[string]any{"number": float64(7), "title": "a pull request", "state": "open"},
	}})
}

func TestLegionReaderReadsNoCICopyOfAPrivateRepository(t *testing.T) {
	p0 := time.Now()
	mark := func(label string) { t.Logf("PROBE %s %.3fs", label, time.Since(p0).Seconds()); p0 = time.Now() }
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	mark("start")
	ctx := t.Context()
	applied, err := telemetrytest.MigrateBefore(ctx, store.Client(telemetrytest.Schema), namedRepositoryVersion)
	if err != nil {
		t.Fatalf("apply the migrations before %d: %v", namedRepositoryVersion, err)
	}
	mark("MigrateBefore")
	t.Logf("the store before the fix: migrations %v", applied)
	store.GrantReaders(t)
	mark("GrantReaders")
	if err := store.Client(telemetrytest.Admin).Exec(ctx, mainGithubDeliveriesPublic); err != nil {
		t.Fatalf("control: make events.github_deliveries_public as main made it: %v", err)
	}
	if err := telemetry.StoreSnapshot(ctx, store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PV", Visibility: model.ProjectPrivate, EventID: 2, Repositories: []string{"acme/private"}},
		{Project: "PB", Visibility: model.ProjectPublic, EventID: 1, Repositories: []string{"acme/public"}},
	}); err != nil {
		t.Fatalf("store the snapshot of PV and PB: %v", err)
	}
	insert := func(login eventstoreaccess.Login, envelopes ...contracts.Envelope) {
		t.Helper()
		if err := store.Client(login).Exec(ctx, "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+githubLaneRows(t, envelopes...)); err != nil {
			t.Fatalf("insert the rows as %s: %v", login.User, err)
		}
	}
	insert(telemetrytest.Admin, ciCopyOf(t, "check_suite", "Acme/Private", "private-copy", false), ciCopyOf(t, "check_run", "Acme/Private", "private-marker", true),
		pullRequestOf("Acme/Private", "private-pr"),
		ciCopyOf(t, "check_suite", "acme/public", "public-copy", false), ciCopyOf(t, "check_run", "acme/public", "public-marker", true),
		pullRequestOf("acme/public", "public-pr"), installationOf("Acme/Private", "installation"))
	seen := func() string {
		t.Helper()
		return store.Query(t, telemetrytest.Reader, "SELECT arraySort(groupArray(event_id)) FROM events.github_deliveries_public")
	}

	mark("view+snapshot+insert")
	before := seen()
	mark("seen before")
	for _, leaked := range []string{"'private-copy'", "'private-marker'", "'installation'"} {
		if !strings.Contains(before, leaked) {
			t.Errorf("control: before the fix legion_reader reads %s, without %s, so the check cannot fail", before, leaked)
		}
	}
	if strings.Contains(before, "'private-pr'") {
		t.Errorf("control: before the fix legion_reader reads the private repository's pull request: %s", before)
	}
	t.Logf("control: before the fix legion_reader reads %s", before)

	if applied := migrateThrough(t, store, namedRepositoryVersion); !slices.Equal(applied, []int{namedRepositoryVersion}) {
		t.Fatalf("the fix's run applied %v, want %d alone", applied, namedRepositoryVersion)
	}
	mark("migrateThrough")
	t.Cleanup(func() { mark("cleanup reader stop") })
	store.StartReader(t)
	mark("StartReader")
	t.Cleanup(func() { mark("body end") })
	insert(telemetrytest.Connect, ciCopyOf(t, "check_suite", "Acme/Private", "private-copy-after", false), ciCopyOf(t, "check_run", "Acme/Private", "private-marker-after", true),
		ciCopyOf(t, "check_suite", "acme/public", "public-copy-after", false), ciCopyOf(t, "check_run", "acme/public", "public-marker-after", true))

	mark("insert after")
	named := store.Query(t, telemetrytest.Admin, "SELECT event_id, repository, named_repository FROM events.github_deliveries FINAL ORDER BY event_id")
	mark("named query")
	want := strings.Join([]string{
		"installation\t\t",
		"private-copy\t\tacme/private", "private-copy-after\t\tacme/private",
		"private-marker\t\tacme/private", "private-marker-after\t\tacme/private",
		"private-pr\tacme/private\tacme/private",
		"public-copy\t\tacme/public", "public-copy-after\t\tacme/public",
		"public-marker\t\tacme/public", "public-marker-after\t\tacme/public",
		"public-pr\tacme/public\tacme/public",
	}, "\n")
	if named != want {
		t.Errorf("events.github_deliveries holds (event, repository, named_repository):\n%s\nwant:\n%s", named, want)
	}
	if after, want := seen(), "['public-copy','public-copy-after','public-marker','public-marker-after','public-pr']"; after != want {
		t.Errorf("after the fix legion_reader reads %s, want the public repository's rows alone, %s", after, want)
	}
}

const secondMigration = 20261219034609

// On a store with every migration, legion_reader reads a public repository's deliveries alone: no CI
// copy of a private repository, and no installation, which names the private repository only in its
// body. Control: the admin login reads each row that the view hides.
func TestLegionReaderReadsAPublicRepositorysDeliveriesAlone(t *testing.T) {
	store := migratedStore(t)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PV", Visibility: model.ProjectPrivate, EventID: 2, Repositories: []string{"acme/private"}},
		{Project: "PB", Visibility: model.ProjectPublic, EventID: 1, Repositories: []string{"acme/public"}},
	}); err != nil {
		t.Fatalf("store the snapshot of PV and PB: %v", err)
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+
		githubLaneRows(t, ciCopyOf(t, "check_suite", "Acme/Private", "private-copy", false), ciCopyOf(t, "check_run", "Acme/Private", "private-marker", true),
			pullRequestOf("Acme/Private", "private-pr"), installationOf("Acme/Private", "installation"),
			ciCopyOf(t, "check_suite", "acme/public", "public-copy", false), ciCopyOf(t, "check_run", "acme/public", "public-marker", true),
			pullRequestOf("acme/public", "public-pr"))); err != nil {
		t.Fatalf("insert the deliveries: %v", err)
	}
	for _, read := range []struct {
		login       eventstoreaccess.Login
		table, want string
	}{
		{telemetrytest.Admin, "github_deliveries", "['installation','private-copy','private-marker','private-pr','public-copy','public-marker','public-pr']"},
		{telemetrytest.Reader, "github_deliveries_public", "['public-copy','public-marker','public-pr']"},
	} {
		if got := store.Query(t, read.login, "SELECT arraySort(groupArray(event_id)) FROM events."+read.table); got != read.want {
			t.Errorf("%s reads %s from events.%s, want %s", read.login.User, got, read.table, read.want)
		}
	}
}

// The first snapshot row opens the public views, and their first form shows the CI copies of a
// private repository.
func TestAStoreWithoutASnapshotShowsNoPrivateRowWhileItsMigrationsWait(t *testing.T) {
	p0 := time.Now()
	mark := func(label string) { t.Logf("PROBE %s %.3fs", label, time.Since(p0).Seconds()); p0 = time.Now() }
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	mark("start")
	ctx := t.Context()
	if applied, err := telemetrytest.MigrateBefore(ctx, store.Client(telemetrytest.Schema), secondMigration); err != nil || len(applied) != 1 {
		t.Fatalf("a new store whose second migration waits applied %v, %v; want the first migration alone", applied, err)
	}
	store.GrantReaders(t)
	if err := store.Client(telemetrytest.Admin).Exec(ctx, "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+githubLaneRows(t,
		ciCopyOf(t, "check_suite", "Acme/Private", "private-copy", false), ciCopyOf(t, "check_run", "Acme/Private", "private-marker", true),
		pullRequestOf("Acme/Private", "private-pr"), pullRequestOf("acme/public", "public-pr"))); err != nil {
		t.Fatalf("insert the rows: %v", err)
	}
	snapshot := telemetry.NewSnapshot(telemetry.Config{URL: store.URL, Schema: telemetrytest.Schema})
	pass := func(when string, open bool, want int) {
		t.Helper()
		stored, err := snapshot.Update(ctx, func(context.Context) ([]telemetry.Visibility, error) {
			return []telemetry.Visibility{{Project: "PV", Visibility: model.ProjectPrivate, EventID: 2, Repositories: []string{"acme/private"}}}, nil
		}, open)
		if err != nil || stored != want {
			t.Fatalf("a pass %s stored %d projects, %v; want %d", when, stored, err, want)
		}
	}
	seen := func() string {
		t.Helper()
		return store.Query(t, telemetrytest.Reader, "SELECT arraySort(groupArray(event_id)) FROM events.github_deliveries_public")
	}

	mark("first migration+grant+insert")
	pass("while the second migration waits", false, 0)
	mark("pass 1")
	if got := seen(); got != "[]" {
		t.Errorf("after a pass while the second migration waits, legion_reader reads %s, want no row", got)
	}
	pass("that opens the views in their first form", true, 1)
	if got := seen(); !strings.Contains(got, "'private-copy'") || !strings.Contains(got, "'private-marker'") {
		t.Errorf("control: with the views open in their first form legion_reader reads %s, without the private repository's CI copies, so the check cannot fail", got)
	}
	mark("seen+pass 2+seen")
	migrateThrough(t, store, namedRepositoryVersion)
	mark("migrateThrough")
	pass("on a store that holds a snapshot", false, 0)
	mark("pass 3")
	if got := seen(); got != "['public-pr']" {
		t.Errorf("after the migrations legion_reader reads %s, want the public repository's row alone", got)
	}
}
