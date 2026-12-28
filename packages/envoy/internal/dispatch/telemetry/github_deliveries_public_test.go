package telemetry_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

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

func TestLegionReaderReadsNoCICopyOfAPrivateRepository(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	requirePreparedStore(t, store)
	ctx := t.Context()
	store.GrantReaders(t)
	const named = "SELECT count() FROM system.parts_columns WHERE active AND database = 'events' AND table = 'github_deliveries' AND column = 'named_repository'"
	if parts := store.Query(t, telemetrytest.Admin, named); parts != "0" {
		t.Fatalf("%s stored parts of events.github_deliveries hold named_repository: the rows of testdata/old-rows/github-deliveries.sql are to be stored before the migration that adds it", parts)
	}
	store.StartReader(t)
	after := githubLaneRows(t, ciCopyOf(t, "check_suite", "Acme/Private", "private-copy-after", false), ciCopyOf(t, "check_run", "Acme/Private", "private-marker-after", true),
		ciCopyOf(t, "check_suite", "acme/public", "public-copy-after", false), ciCopyOf(t, "check_run", "acme/public", "public-marker-after", true))
	if err := store.Client(telemetrytest.Connect).Exec(ctx, "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+after); err != nil {
		t.Fatalf("insert the rows as %s: %v", telemetrytest.Connect.User, err)
	}

	rows := store.Query(t, telemetrytest.Admin, "SELECT event_id, repository, named_repository FROM events.github_deliveries FINAL ORDER BY event_id")
	want := strings.Join([]string{
		"installation\t\t",
		"private-copy\t\tacme/private", "private-copy-after\t\tacme/private",
		"private-marker\t\tacme/private", "private-marker-after\t\tacme/private",
		"private-pr\tacme/private\tacme/private",
		"public-copy\t\tacme/public", "public-copy-after\t\tacme/public",
		"public-marker\t\tacme/public", "public-marker-after\t\tacme/public",
		"public-pr\tacme/public\tacme/public",
	}, "\n")
	if rows != want {
		t.Errorf("events.github_deliveries holds (event, repository, named_repository):\n%s\nwant:\n%s", rows, want)
	}
	seen := func() string {
		t.Helper()
		return store.Query(t, telemetrytest.Reader, "SELECT arraySort(groupArray(event_id)) FROM events.github_deliveries_public")
	}
	if got, want := seen(), "['public-copy','public-copy-after','public-marker','public-marker-after','public-pr']"; got != want {
		t.Errorf("legion_reader reads %s, want the public repository's rows alone, %s", got, want)
	}

	if err := store.Client(telemetrytest.Admin).Exec(ctx, mainGithubDeliveriesPublic); err != nil {
		t.Fatalf("control: make events.github_deliveries_public as it was before named_repository: %v", err)
	}
	leaking := seen()
	for _, leaked := range []string{"'private-copy'", "'private-marker'", "'installation'"} {
		if !strings.Contains(leaking, leaked) {
			t.Errorf("control: through the view as it was before named_repository legion_reader reads %s, without %s, so the check cannot fail", leaking, leaked)
		}
	}
	if strings.Contains(leaking, "'private-pr'") {
		t.Errorf("control: through the view as it was before named_repository legion_reader reads the private repository's pull request: %s", leaking)
	}
}
