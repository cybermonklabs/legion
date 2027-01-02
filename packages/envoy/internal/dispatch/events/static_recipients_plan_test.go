package events

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	largeSpecVersions = 3000
	specCreditPool    = 60
	specSessionLists  = specCreditPool / 3
)

// A test seeds PP-2's beside PP-1's, so a read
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

func seedOneVersionDocuments(t *testing.T, database *store.Store, documents int) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(context.Background(), `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select gen_random_uuid(), 1, 'Text.', jsonb_build_array(jsonb_build_object('kind', 'session', 'id', gen_random_uuid()::text))
			from generate_series(1, $1::integer)
		`, documents)
		return err
	}); err != nil {
		t.Fatalf("write %d documents of one version: %v", documents, err)
	}
}

// settleStatistics vacuums and analyzes every table the write's statement reads, so the planner
// plans it for the rows the seed wrote, and no autovacuum pass changes the statistics or a
// visibility map between two readings.
func settleStatistics(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		vacuum analyze issues, artifacts, artifact_versions, comments, graph_tuples, comment_mentions, events
	`); err != nil {
		t.Fatalf("vacuum and analyze the seeded tables: %v", err)
	}
}

type recordedWrite struct{ *explaintest.RecordedTx }

func (w recordedWrite) Unwrapped() pgx.Tx { return w.Tx }

func writeOfEvent(t *testing.T, database *store.Store, event model.Event) (before []explaintest.Statement, statement explaintest.Statement) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the append whose statements are recorded: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	recorded := &explaintest.RecordedTx{Tx: tx}
	broker := NewBroker()
	if err := store.RunWrite(ctx, recordedWrite{recorded}, func(batch *store.WriteBatch) error {
		return broker.QueueAppend(batch, event, func(model.Event) {})
	}); err != nil {
		t.Fatalf("append %s: %v", event.Type, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("take the recorded append of %s back: %v", event.Type, err)
	}
	settleStatistics(t, database)
	sent := recorded.Sent
	last := len(sent) - 1
	if last < 0 || !strings.Contains(sent[last].SQL, "insert into event_recipients") {
		t.Fatalf("the append of %s sent %d statements, the last no write of its static recipients", event.Type, len(sent))
	}
	return sent[:last], sent[last]
}

func explainAfterTheEvent(
	t *testing.T, ctx context.Context, writes *store.Store, setup func(pgx.Tx), before []explaintest.Statement, statement explaintest.Statement, mode string,
) json.RawMessage {
	t.Helper()
	tx, err := writes.Pool.Begin(ctx)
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

// pgx prepares the statement and a connection
// runs its generic plan from the sixth time on.
func TestTheWritesStatementReadsNoSpecCreditForARoutedOrClaimedIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	seedLargeSpec(t, database, "PP-1")
	seedLargeSpec(t, database, "PP-2")
	seedOneVersionDocuments(t, database, 30000)
	before, statement := writeOfEvent(t, database, model.Event{
		IssueKey: new("PP-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-4000-8000-0000000073e1", Body: "Who reads this?"}},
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
			plan := explainAfterTheEvent(t, context.Background(), database, setup, before, statement, mode)
			reads, rows := readsOf(t, plan, "artifact_versions")
			if len(reads) == 0 {
				t.Fatalf("the write's statement on PP-1 %s under %s holds no read of artifact_versions, so it holds no credits read to check:\n%s",
					routing.name, mode, explaintest.Outline(t, plan))
			}
			switch {
			case !routing.readsCredits && rows > 0:
				t.Errorf("the write's statement on PP-1 %s under %s reads %.0f rows of artifact_versions, want none: %s\n%s",
					routing.name, mode, rows, strings.Join(reads, "; "), explaintest.Outline(t, plan))
			case routing.readsCredits && rows != specSessionLists:
				t.Errorf("the write's statement on PP-1 %s under %s reads %.0f rows of artifact_versions, want one for each of the %d session lists of the spec's %d versions: %s\n%s",
					routing.name, mode, rows, specSessionLists, largeSpecVersions, strings.Join(reads, "; "), explaintest.Outline(t, plan))
			default:
				t.Logf("the write's statement on PP-1 %s under %s reads %.0f rows of artifact_versions: %s", routing.name, mode, rows, strings.Join(reads, "; "))
			}
		}
	}
}

func TestTheSessionsOfADocumentAreReadWithoutTheListsIndexUnderTheRowPolicies(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	spec := seedLargeSpec(t, database, "PP-1")
	seedOneVersionDocuments(t, database, 30000)
	settleStatistics(t, database)
	read := explaintest.Statement{SQL: recipients.DocumentSessionAuthors("$1::uuid[]"), Args: []any{[]string{spec}}}
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"PP"}})

	var asOwner []string
	for _, reader := range []struct {
		name     string
		pool     *store.Pool
		versions float64
	}{
		{"the tables' owner", database.Pool, specSessionLists},
		{"a request", storetest.Request(t, database).Pool, largeSpecVersions},
	} {
		rows, err := reader.pool.Query(ctx, read.SQL, read.Args...)
		if err != nil {
			t.Fatalf("read the spec's sessions as %s: %v", reader.name, err)
		}
		sessions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (session string, err error) {
			return session, row.Scan(nil, &session)
		})
		if err != nil {
			t.Fatalf("read the spec's sessions as %s: %v", reader.name, err)
		}
		if asOwner == nil {
			asOwner = sessions
		}
		if len(sessions) != specCreditPool || !slices.Equal(sessions, asOwner) {
			t.Errorf("%s reads the sessions %v, want the %d that the owner reads: %v", reader.name, sessions, specCreditPool, asOwner)
		}
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, ctx, reader.pool, read, mode, "json")
			if reads, versions := readsOf(t, plan, "artifact_versions"); versions != reader.versions {
				t.Errorf("%s under %s reads %.0f rows of artifact_versions, want %.0f: %s\n%s",
					reader.name, mode, versions, reader.versions, strings.Join(reads, "; "), explaintest.Outline(t, plan))
			}
		}
	}
}

// TestAnEventReachesTheSameSessionsWhenARequestStoresIt stores one event as the tables' owner and one in a request. Each records
// every session that the issue's spec credits, in the same order. The request's statement finds each version by its document.
// The owner's, planned in a request, does not: that shows that the plan would tell.
func TestAnEventReachesTheSameSessionsWhenARequestStoresIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	seedLargeSpec(t, database, "PP-1")
	seedOneVersionDocuments(t, database, 30000)
	const comment = "00000000-0000-4000-8000-0000000073e2"
	if _, err := database.Pool.Exec(t.Context(), `
		insert into comments (id, issue_key, author, body) values ($1, 'PP-1', '{"kind":"user","id":"alice"}', 'Who reads this?')`, comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	settleStatistics(t, database)
	requests := storetest.Request(t, database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"PP"}})
	appendAs := func(name string, writes *store.Store) (sessions []string, sent []explaintest.Statement) {
		t.Helper()
		tx, err := writes.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the write of %s: %v", name, err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		recorded := &explaintest.RecordedTx{Tx: tx}
		event, err := NewBroker().Append(ctx, recordedWrite{recorded}, model.Event{
			IssueKey: new("PP-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: comment, Body: "Who reads this?"}},
		})
		if err != nil {
			t.Fatalf("append the event as %s: %v", name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the write of %s: %v", name, err)
		}
		intents, _ := readStaticIntents(t, database.Pool, event.ID, "after the write of "+name)
		for _, intent := range intents {
			sessions = append(sessions, intent.addressee)
		}
		return sessions, recorded.Sent
	}
	wholeReads := func(before []explaintest.Statement, statement explaintest.Statement, mode string) (whole []string) {
		t.Helper()
		plan := explainAfterTheEvent(t, ctx, requests, func(pgx.Tx) {}, before, statement, mode)
		for _, read := range explaintest.ScanReads(t, plan) {
			if read.Relation == "artifact_versions" && !strings.Contains(read.Node.IndexCond+read.Node.RecheckCond, "artifact_id") {
				whole = append(whole, read.String())
			}
		}
		return whole
	}

	owners, ownersSent := appendAs("the tables' owner", database)
	requested, requestSent := appendAs("a request", requests)
	if len(owners) != specCreditPool || !slices.Equal(requested, owners) {
		t.Errorf("the event of a request reaches %v, want the %d sessions that the owner's reaches: %v", requested, specCreditPool, owners)
	}
	last := len(requestSent) - 1
	for _, mode := range explaintest.PlanCacheModes {
		if whole := wholeReads(requestSent[:last], requestSent[last], mode); len(whole) > 0 {
			t.Errorf("the request's statement under %s reads versions of every document: %s", mode, strings.Join(whole, "; "))
		}
		if whole := wholeReads(requestSent[:last], ownersSent[len(ownersSent)-1], mode); len(whole) == 0 {
			t.Errorf("control: the owner's statement, planned in a request under %s, reads no versions of every document", mode)
		}
	}
}
