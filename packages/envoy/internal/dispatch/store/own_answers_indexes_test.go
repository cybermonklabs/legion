package store

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	asksDeclinedByIndexVersion             = 20270102120432
	reviewsCarriedUnderRequestIndexVersion = 20270102120433
)

func TestTheBuildsOfTheIndexesOfOwnAnswersHoldOffNoWrite(t *testing.T) {
	t.Parallel()
	const request = "00000000-0000-4000-8000-000000000009"
	declined := func(question int) string {
		return fmt.Sprintf(`insert into asks (issue_key, author, question, state, resolution)
			values ('OWN-1', '{"kind":"session","id":"ses_asker"}', 'Question %d?', 'resolved',
			        '{"kind":"declined","reason":"","at":"2027-01-01T00:00:00Z","actor":{"kind":"user","id":"alice"}}')`, question)
	}
	carried := func(document int) string {
		return fmt.Sprintf(`insert into artifact_reviews (artifact_id, version, state, kind, actor, ask_id, carries_version)
			values ('00000000-0000-4000-8000-%012d', 2, 'approved', 'person', '{"kind":"user","id":"alice"}', '%s', 1)`, document, request)
	}
	const project = `insert into projects (key, name, default_assignee) values ('OWN', 'Own answers', 'alice')`
	for _, build := range []concurrentBuild{{
		version: asksDeclinedByIndexVersion, index: "asks_declined_by", table: "asks",
		seed: []string{
			project,
			`insert into issues (key, project_key, number, title, created_by, rank) values ('OWN-1', 'OWN', 1, 'Declined', '{"kind":"user","id":"alice"}', 'a0')`,
			declined(1),
		},
		older:  []string{declined(2)},
		beside: declined(3),
	}, {
		version: reviewsCarriedUnderRequestIndexVersion, index: "artifact_reviews_carried_under_request", table: "artifact_reviews",
		seed: []string{
			project,
			`insert into artifacts (id, project_key, slug, name, kind, created_by)
			 select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, 'OWN', 'spec-' || n, 'spec-' || n || '.md', 'doc', '{"kind":"user","id":"alice"}'
			 from generate_series(1, 3) n`,
			fmt.Sprintf(`insert into asks (id, artifact_id, author, question) values ('%s', '00000000-0000-4000-8000-000000000001', '{"kind":"session","id":"ses_asker"}', 'Is it right?')`, request),
			carried(1),
		},
		older:  []string{carried(2)},
		beside: carried(3),
	}} {
		t.Run(build.index, func(t *testing.T) {
			t.Parallel()
			requireTheConcurrentBuildHoldsOffNoWrite(t, build)
		})
	}
}

// The tables' owner searches each index by login. A request may compare the login only after the row policy, so it reads
// each row of the partial index, and no other row of the table.
func TestAPersonsDeclinesAndCarriedApprovalsAreReadByTheirIndexesAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	for _, seed := range []string{
		`insert into projects (key, name, default_assignee) values ('OWN', 'Own answers', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('OWN-1', 'OWN', 1, 'Answered', '{"kind":"user","id":"alice"}', 'a0')`,
		`insert into artifacts (id, project_key, slug, name, kind, created_by)
			values ('00000000-0000-4000-8000-000000000001', 'OWN', 'spec', 'spec.md', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into asks (id, artifact_id, author, question)
			values ('00000000-0000-4000-8000-000000000009', '00000000-0000-4000-8000-000000000001', '{"kind":"session","id":"ses_asker"}', 'Is it right?')`,
		`insert into asks (issue_key, author, question) select 'OWN-1', '{"kind":"session","id":"ses_asker"}', 'Open question ' || n || '?' from generate_series(1, 400) n`,
		`insert into asks (issue_key, author, question, state, resolution)
			select 'OWN-1', '{"kind":"session","id":"ses_asker"}', 'Ended question ' || n || '?', 'resolved',
			       jsonb_build_object('kind', given.kind, 'reason', '', 'at', '2027-01-01T00:00:00Z', 'actor', jsonb_build_object('kind', given.by, 'id', given.id))
			from (values (1, 'declined', 'user', 'alice'), (2, 'declined', 'user', ' Alice '), (3, 'declined', 'user', 'bob'),
			             (4, 'retracted', 'user', 'alice'), (5, 'retracted', 'session', 'ses_asker')) given (n, kind, by, id)`,
		`insert into artifact_reviews (artifact_id, version, state, kind, actor)
			select '00000000-0000-4000-8000-000000000001', 1, 'approved', 'person', '{"kind":"user","id":"alice"}' from generate_series(1, 400) n`,
		`insert into artifact_reviews (artifact_id, version, state, kind, actor, ask_id, carries_version)
			select '00000000-0000-4000-8000-000000000001', 1 + given.n, 'approved', 'person', jsonb_build_object('kind', 'user', 'id', given.id),
			       '00000000-0000-4000-8000-000000000009', given.carries
			from (values (1, 'alice', 1), (2, ' Alice ', 2), (3, 'bob', 3), (4, 'alice', null)) given (n, id, carries)`,
	} {
		execFixture(t, ctx, database, "seed the answers of two people", seed)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze asks, artifact_reviews`); err != nil {
		t.Fatalf("analyze the answers: %v", err)
	}

	asRequest := []explaintest.Statement{
		{SQL: `select ` + viewerSettingsSQL, Args: []any{"OWN", "alice", "", "", "false"}},
		{SQL: `set local role dispatch_app`},
	}
	for _, read := range []struct {
		name, table, index, statement string
		asOwner, asRequest, without   float64
	}{{
		name: "declines", table: "asks", index: "asks_declined_by",
		statement: `select id from asks where resolution ->> 'kind' = 'declined' and resolution -> 'actor' ->> 'kind' = 'user'
			and user_threads_login(resolution -> 'actor' ->> 'id') = (select $1::text)`,
		asOwner: 2, asRequest: 3, without: 406,
	}, {
		name: "carried approvals", table: "artifact_reviews", index: "artifact_reviews_carried_under_request",
		statement: `select id from artifact_reviews where ask_id is not null and carries_version is not null
			and kind = 'person' and actor ->> 'kind' = 'user' and user_threads_login(actor ->> 'id') = (select $1::text)`,
		asOwner: 2, asRequest: 3, without: 404,
	}} {
		for _, reader := range []struct {
			name   string
			before []explaintest.Statement
			index  string
			rows   float64
		}{
			{name: "the owner", index: read.index, rows: read.asOwner},
			{name: "a request", before: asRequest, index: read.index, rows: read.asRequest},
			{name: "a request without the index", before: append([]explaintest.Statement{{SQL: `drop index ` + read.index}}, asRequest...), rows: read.without},
		} {
			for _, mode := range explaintest.PlanCacheModes {
				t.Run(read.name+" by "+reader.name+" under "+mode, func(t *testing.T) {
					plan := explaintest.ExplainAfter(t, ctx, database.Pool, reader.before, explaintest.Statement{SQL: read.statement, Args: []any{"alice"}}, mode, "json")
					var scans []explaintest.ScanRead
					for _, scan := range explaintest.ScanReads(t, plan) {
						if scan.Relation == read.table {
							scans = append(scans, scan)
						}
					}
					if len(scans) != 1 || scans[0].Node.Index != reader.index || scans[0].RowsRead != reader.rows || scans[0].Node.Rows != 2 {
						t.Errorf("%s reads alice's %s by %+v, want her two of %.0f rows read, by the index %q alone:\n%s",
							reader.name, read.name, scans, reader.rows, reader.index, explaintest.Outline(t, plan))
					}
				})
			}
		}
	}
}
