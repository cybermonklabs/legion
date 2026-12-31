package telemetry_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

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

func pullRequestOf(fullName, id string) contracts.Envelope {
	owner, name, _ := strings.Cut(fullName, "/")
	return contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: "pull_request", Delivery: id, EventID: id, Body: map[string]any{
		"action":       "opened",
		"repository":   map[string]any{"name": name, "full_name": fullName, "owner": map[string]any{"login": owner}},
		"pull_request": map[string]any{"number": float64(7), "title": "a pull request", "state": "open"},
	}})
}

func TestLegionReaderReadsNoCICopyOfAPrivateRepository(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	ctx := t.Context()
	applied, err := telemetry.MigrateBefore(ctx, store.Client(telemetrytest.Schema), 20261219034609)
	if err != nil {
		t.Fatalf("apply the first migration alone: %v", err)
	}
	t.Logf("a new store whose second migration waits: migrations %v", applied)
	store.GrantReaders(t)
	if err := store.Client(telemetrytest.Admin).Exec(ctx, "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+githubLaneRows(t,
		ciCopyOf(t, "check_suite", "Acme/Private", "private-copy", false), ciCopyOf(t, "check_run", "Acme/Private", "private-marker", true),
		pullRequestOf("Acme/Private", "private-pr"))); err != nil {
		t.Fatalf("insert the rows: %v", err)
	}
	seen := func() string {
		t.Helper()
		return store.Query(t, telemetrytest.Reader, "SELECT arraySort(groupArray((event_id, position(payload, 'SENTINEL') > 0))) FROM events.github_deliveries_public")
	}
	before := seen()
	t.Logf("before the pass legion_reader reads %s", before)
	if before != "[]" {
		t.Errorf("before the pass legion_reader reads %s, want no row", before)
	}
	changed, err := telemetry.NewSnapshot(telemetry.Config{URL: store.URL, Schema: telemetrytest.Schema}).Update(ctx, func(context.Context) ([]telemetry.Visibility, error) {
		return []telemetry.Visibility{{Project: "PV", Visibility: model.ProjectPrivate, EventID: 2, Repositories: []string{"acme/private"}}}, nil
	})
	if err != nil {
		t.Fatalf("one pass over the projects: %v", err)
	}
	after := seen()
	t.Logf("the pass stored %d projects; after it legion_reader reads %s", changed, after)
	if after != "[]" {
		t.Errorf("after the pass legion_reader reads %s, want no row of the private repository", after)
	}
}
