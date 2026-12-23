package events

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The spec the write's statement is read over: largeSpecVersions versions, each crediting three
// of specCreditPool sessions and a person, as a spec that many sessions rewrote over a long life
// is credited.
const (
	largeSpecVersions = 3000
	specCreditPool    = 60
)

// seedLargeSpec writes the primary document of issue, one of seedEventOwners' issues, with
// largeSpecVersions versions, and answers its id. A test seeds PP-2's beside PP-1's, so a read
// that loses its index to a scan of artifact_versions whole reads twice the versions.
func seedLargeSpec(t *testing.T, database *store.Store, issue string) string {
	t.Helper()
	ctx := context.Background()
	var spec string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'PP', 'spec', 'spec.md', 'doc', true, '{"kind":"session","id":"spec-writer-0"}')
		returning id::text
	`, issue).Scan(&spec); err != nil {
		t.Fatalf("create %s's spec: %v", issue, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select $1::uuid, v, '# Spec' || chr(10) || chr(10) || 'Version ' || v || '.' || chr(10),
		       jsonb_build_array(
		           jsonb_build_object('kind', 'session', 'id', 'spec-writer-' || (3 * v) % $3),
		           jsonb_build_object('kind', 'session', 'id', 'spec-writer-' || (3 * v + 1) % $3),
		           jsonb_build_object('kind', 'session', 'id', 'spec-writer-' || (3 * v + 2) % $3),
		           jsonb_build_object('kind', 'user', 'id', 'alice'))
		from generate_series(1, $2::integer) v
	`, spec, largeSpecVersions, specCreditPool); err != nil {
		t.Fatalf("write the %d versions of %s's spec: %v", largeSpecVersions, issue, err)
	}
	return spec
}

// settleStatistics vacuums and analyzes every table the write's statement reads, so the planner
// plans it for the rows the seed wrote, and no autovacuum pass changes the statistics or a
// visibility map between two readings.
func settleStatistics(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		vacuum analyze issues, artifacts, artifact_versions, comments, comment_thread_follows, comment_mentions, events
	`); err != nil {
		t.Fatalf("vacuum and analyze the seeded tables: %v", err)
	}
}

// writeOfEvent is the statements Broker.QueueAppend sends for event, as it builds and binds them,
// none of them run (explaintest.BatchedBy): the statements that put the event in place, and last
// the write's statement of its static recipients (recipients.Statement), which reads the event
// they appended as store.LatestEventID.
func writeOfEvent(t *testing.T, event model.Event) (before []explaintest.Statement, statement explaintest.Statement) {
	t.Helper()
	broker := NewBroker()
	sent := explaintest.BatchedBy(t, func(tx pgx.Tx) error {
		return store.RunWrite(context.Background(), tx, func(batch *store.WriteBatch) error {
			return broker.QueueAppend(batch, event, func(model.Event) {})
		})
	})
	last := len(sent) - 1
	if last < 0 || !strings.Contains(sent[last].SQL, "insert into event_recipients") {
		t.Fatalf("the append of %s sent %d statements, the last no write of its static recipients", event.Type, len(sent))
	}
	return sent[:last], sent[last]
}

// explainAfterTheEvent explains statement under mode (explaintest.ExplainBuffered) in one
// transaction it rolls back, after setup and before, the statements that put the event in place.
func explainAfterTheEvent(
	t *testing.T, database *store.Store, setup func(pgx.Tx), before []explaintest.Statement, statement explaintest.Statement, mode string,
) json.RawMessage {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	setup(tx)
	for _, earlier := range before {
		if _, err := tx.Exec(ctx, earlier.SQL, earlier.Args...); err != nil {
			t.Fatalf("run a statement the append sends before the write's statement: %v", err)
		}
	}
	return explaintest.ExplainBuffered(t, ctx, tx, statement, mode, "json")
}

// readsOf is every read of relation in plan, a Bitmap Index Scan of one of its indexes among them
// (explaintest.ScanReads), each named with the times it ran and the rows it read, and the rows
// they read together.
func readsOf(t *testing.T, plan json.RawMessage, relation string) ([]string, float64) {
	t.Helper()
	var reads []string
	var rows float64
	for _, read := range explaintest.ScanReads(t, plan) {
		if read.Relation == relation {
			reads = append(reads, fmt.Sprintf("%s ran %.0f time(s) and read %.0f rows", read.Node, read.Node.Loops, read.RowsRead))
			rows += read.RowsRead
		}
	}
	return reads, rows
}

// A person's comment on an issue that is routed, or that a session claims, reaches the route or
// the claimant in place of the sessions the issue's spec credits (recipients.ReachesSpecCredits),
// so the write's statement reads none of the spec's versions for it, as the outbox's lookup path
// reads none (takesPrimaryAuthors). The statement is the one Broker.QueueAppend builds for a
// person's comment.created on PP-1, whose spec holds largeSpecVersions versions, explained after
// the event's insert under each plan-cache mode, since pgx prepares the statement and a connection
// runs its generic plan from the sixth time on. Routed to a session, routed to a role, and claimed
// by a session with no route, no read of artifact_versions in the plan reads a row, whether it ran
// or not. With neither, the reads of artifact_versions read every version: the check sees the read
// where it runs.
func TestTheWritesStatementReadsNoSpecCreditForARoutedOrClaimedIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	seedLargeSpec(t, database, "PP-1")
	seedLargeSpec(t, database, "PP-2")
	settleStatistics(t, database)
	before, statement := writeOfEvent(t, model.Event{
		IssueKey: new("PP-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{"id": "00000000-0000-4000-8000-0000000073e1", "body": "Who reads this?"},
	})

	for _, routing := range []struct {
		name, route, claimant string
		readsCredits          bool
	}{
		{name: "routed to a session", route: "session:session-routed"},
		{name: "routed to a role", route: "role:reviewer"},
		{name: "claimed by a session with no route", claimant: "session-claimant"},
		{name: "with no route and no claimant", readsCredits: true},
	} {
		setup := func(tx pgx.Tx) {
			if _, err := tx.Exec(context.Background(), `
				update issues
				set route = nullif($1, ''),
				    claimed_by = case when $2 = '' then null else jsonb_build_object('kind', 'session', 'id', $2::text) end,
				    claimed_at = case when $2 = '' then null else now() end
				where key = 'PP-1'
			`, routing.route, routing.claimant); err != nil {
				t.Fatalf("set PP-1 %s: %v", routing.name, err)
			}
		}
		for _, mode := range explaintest.PlanCacheModes {
			plan := explainAfterTheEvent(t, database, setup, before, statement, mode)
			reads, rows := readsOf(t, plan, "artifact_versions")
			if len(reads) == 0 {
				t.Fatalf("the write's statement on PP-1 %s under %s holds no read of artifact_versions, so it holds no credits read to check:\n%s",
					routing.name, mode, explaintest.Outline(t, plan))
			}
			switch {
			case !routing.readsCredits && rows > 0:
				t.Errorf("the write's statement on PP-1 %s under %s reads %.0f rows of artifact_versions, want none: %s\n%s",
					routing.name, mode, rows, strings.Join(reads, "; "), explaintest.Outline(t, plan))
			case routing.readsCredits && rows < largeSpecVersions:
				t.Errorf("the write's statement on PP-1 %s under %s reads %.0f rows of artifact_versions, want each of the spec's %d versions: %s\n%s",
					routing.name, mode, rows, largeSpecVersions, strings.Join(reads, "; "), explaintest.Outline(t, plan))
			default:
				t.Logf("the write's statement on PP-1 %s under %s reads %.0f rows of artifact_versions: %s", routing.name, mode, rows, strings.Join(reads, "; "))
			}
		}
	}
}
