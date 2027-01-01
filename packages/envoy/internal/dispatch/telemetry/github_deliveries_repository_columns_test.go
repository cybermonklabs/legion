package telemetry_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A part of events.github_deliveries written before the migration that adds the three repository
// columns, one Compact and one Wide, whose mutations write their files in different ways, stores
// them once 20261227035900_github_deliveries_repository_columns_stored has run. Its
// statement answers while the table's mutations are held, so the runner, which sends it the same
// way, does not wait for the mutation; until the mutation runs the part holds none of the three
// (the control) and a read computes them. After it, the part holds all three with the values the
// read computed, and the statement run again changes neither.
func TestAPartOlderThanTheRepositoryColumnsStoresThem(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	ctx := t.Context()
	schema, admin := store.Client(telemetrytest.Schema), store.Client(telemetrytest.Admin)
	apply := func(migration string) {
		t.Helper()
		text, err := telemetry.SchemaFiles.ReadFile("schema/" + migration + ".up.sql")
		if err != nil {
			t.Fatal(err)
		}
		statements, err := telemetry.Statements(string(text))
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range statements {
			if err := schema.Exec(ctx, statement); err != nil {
				t.Fatalf("apply %s: %v", migration, err)
			}
		}
	}
	mutations := func(action string) {
		t.Helper()
		if err := admin.Exec(ctx, "SYSTEM "+action+" MERGES events.github_deliveries"); err != nil {
			t.Fatalf("%s events.github_deliveries' merges and mutations: %v", action, err)
		}
	}
	mutated := func(what string) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			pending := store.Query(t, telemetrytest.Admin, "SELECT command, parts_to_do, latest_fail_reason FROM system.mutations "+
				"WHERE database = 'events' AND table = 'github_deliveries' AND NOT is_done")
			return pending, pending == ""
		})
	}
	eachPartHolds := func(when string, columns int) {
		t.Helper()
		parts := store.Query(t, telemetrytest.Admin, "SELECT name, countIf(column IN ('named_repository', 'repository_id', 'repository_node_id')) "+
			"FROM system.parts_columns WHERE database = 'events' AND table = 'github_deliveries' AND active GROUP BY name ORDER BY name")
		if slices.ContainsFunc(strings.Split(parts, "\n"), func(part string) bool { return !strings.HasSuffix(part, fmt.Sprintf("\t%d", columns)) }) {
			t.Fatalf("%s the parts hold (part, repository columns):\n%s\nwant %d of the columns in each", when, parts, columns)
		}
	}
	repository := githubRepository{owner: "acme", name: "widgets", id: 1296269, node: "MDEwOlJlcG9zaXRvcnkxMjk2MjY5"}
	var rows []string
	for _, part := range []string{"compact", "wide"} {
		for _, event := range []string{"check_run", "ci-check_run", "ci-check_suite", "pull_request", "pull_request_review"} {
			rows = append(rows, fmt.Sprintf("%s-%s\tacme/widgets\t%d\t%s", part, event, repository.id, repository.node))
		}
	}
	eachRowReads := func(when string) {
		t.Helper()
		got := store.Query(t, telemetrytest.Admin, "SELECT event_id, named_repository, repository_id, repository_node_id FROM events.github_deliveries ORDER BY event_id")
		if want := strings.Join(rows, "\n"); got != want {
			t.Fatalf("%s the rows read (event, named_repository, repository_id, repository_node_id):\n%s\nwant:\n%s", when, got, want)
		}
	}
	const stored = "20261227035900_github_deliveries_repository_columns_stored"

	apply("20261217065554_events_store")
	mutations("STOP")
	for _, part := range []string{"compact", "wide"} {
		if part == "wide" {
			if err := admin.Exec(ctx, "ALTER TABLE events.github_deliveries MODIFY SETTING min_bytes_for_wide_part = 0, min_rows_for_wide_part = 0"); err != nil {
				t.Fatalf("make the next part Wide: %v", err)
			}
		}
		if err := admin.Exec(ctx, "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+
			busRows(t, append(pullRequestDeliveries(t, repository, part), ciCopies(t, repository, part+"-ci")...))); err != nil {
			t.Fatalf("insert the %s part's deliveries: %v", part, err)
		}
	}
	if types := store.Query(t, telemetrytest.Admin, "SELECT arraySort(groupUniqArray(toString(part_type))) FROM system.parts "+
		"WHERE database = 'events' AND table = 'github_deliveries' AND active"); types != "['Compact','Wide']" {
		t.Fatalf("the old parts are %s, want ['Compact','Wide']", types)
	}
	apply("20261222101353_github_repository_ids")
	apply("20261222150031_github_deliveries_by_kind_time")
	apply(stored)
	eachPartHolds("control: with the mutation held,", 0)
	eachRowReads("with the mutation held,")

	mutations("START")
	mutated("the migration's mutation to finish")
	eachPartHolds("after the mutation", 3)
	eachRowReads("after the mutation")

	apply(stored)
	mutated("the second run's mutation to finish")
	eachPartHolds("after a second run", 3)
	eachRowReads("after a second run")
}
