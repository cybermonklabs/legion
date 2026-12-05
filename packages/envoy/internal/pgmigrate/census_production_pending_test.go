package pgmigrate

import (
	"context"
	"testing"
)

// TestCensusAdmitsTheTextTreesRetireBehindProductionsPendingMigrations is the deploy production
// takes: at 2026-12-04T11:20Z production's /healthz named commit 27e1d7d4 and schema_version
// 20261202061244, so main's 20261202010918_pull_request_link_reads (a create sequence, a create
// table and a create index) is pending before this change's text_trees retire. The census must
// still admit the retire and the drop over a text_trees above the limit, or it refuses the deploy.
func TestCensusAdmitsTheTextTreesRetireBehindProductionsPendingMigrations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := renameCensusDatabase(t, ctx, textTreesFixture)
	const linkReads = `set local lock_timeout = '500ms';
create sequence pull_request_link_read_generations;
create table pull_request_link_reads (
    repo text not null,
    number integer not null,
    due_at timestamptz not null,
    generation bigint not null default nextval('pull_request_link_read_generations'),
    primary key (repo, number)
);
create index pull_request_link_reads_due on pull_request_link_reads (repo, due_at);`
	const renameAndCreate = `set local lock_timeout = '500ms';
alter table text_trees rename to text_trees_retired;
create table text_trees (
    sum bytea not null,
    mode smallint not null,
    version integer not null,
    tree bytea not null,
    created_at timestamptz not null default now(),
    constraint text_trees_version_mode_sum primary key (version, mode, sum)
);`
	const drop = "set local lock_timeout = '60s';\ndrop table text_trees_retired;"
	pending := censusOf(t, ctx, conn, []string{linkReads, renameAndCreate, drop})
	for i, want := range []string{"set and rename table and create table", "set and drop table"} {
		entry := pending[i+1]
		if entry.TableSizeExemption != want || len(entry.Refusals) != 0 {
			t.Errorf("%s: exemption %q, refusals %q; want exempt as %q and no refusal", entry.Migration.Name, entry.TableSizeExemption, entry.Refusals, want)
		}
	}
}
