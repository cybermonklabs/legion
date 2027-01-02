package store

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	specSourcesDropVersion        = 20270102032001
	componentFactsComparedVersion = 20270102032002
	sourcesEnabledDropVersion     = 20270102032005
)

// Each drop fails while the database holds a value that only the dropped table or column has. After the drops a component
// has the times and the digest that it had before, and can be added, changed and deleted.
func TestTheArchitectureDropsRefuseAValueThatWouldBeLost(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, migrationBefore(t, specSourcesDropVersion))
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice@d.example')`,
		`insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('CORE', 'acme/core', 'main', 1, '{"kind":"user","id":"alice"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (900, 'CORE', 'c1', '{}')`,
		`insert into components (project_key, id, title, prose, snapshot_id, source_id, made_at, changed_at, digest)
			select 'CORE', 'api', 'API', '', 900, id, '2026-03-01Z', '2026-04-01Z', 'first' from architecture_sources`,
	} {
		changeRow(t, database, statement)
	}

	for _, drop := range []struct {
		version       int
		lost, settled []string
		refusal       string
	}{{
		version: specSourcesDropVersion,
		lost: []string{`insert into spec_sources (project_key, repo, branch, created_by)
			values ('CORE', 'acme/specs', 'main', '{"kind":"user","id":"alice"}')`},
		refusal: "spec_sources holds rows",
		settled: []string{`delete from spec_sources`},
	}, {
		version: componentFactsComparedVersion,
		lost: []string{
			`alter table component_facts disable trigger component_facts_mirror`,
			`update component_facts set digest = 'another'`,
			`alter table component_facts enable trigger component_facts_mirror`,
		},
		refusal: "components and component_facts differ in 1 of 1 rows",
		settled: []string{`update component_facts set digest = 'first'`},
	}, {
		version: sourcesEnabledDropVersion,
		lost:    []string{`update architecture_sources set enabled = false`},
		refusal: "architecture_sources holds a source that is turned off",
		settled: []string{`update architecture_sources set enabled = true`},
	}} {
		for _, statement := range drop.lost {
			changeRow(t, database, statement)
		}
		if err := database.MigrateThrough(ctx, drop.version); err == nil || !strings.Contains(err.Error(), drop.refusal) {
			t.Fatalf("migration %d ended with %v, want the refusal %q", drop.version, err, drop.refusal)
		}
		for _, statement := range drop.settled {
			changeRow(t, database, statement)
		}
		if err := database.MigrateThrough(ctx, drop.version); err != nil {
			t.Fatalf("migration %d: %v", drop.version, err)
		}
	}

	var kept bool
	if err := database.Pool.QueryRow(ctx, `select (made_at, changed_at, digest) = ('2026-03-01Z'::timestamptz, '2026-04-01Z'::timestamptz, 'first')
		from components where project_key = 'CORE' and id = 'api'`).Scan(&kept); err != nil || !kept {
		t.Fatalf("the component keeps its times and its digest: %t (%v)", kept, err)
	}
	for _, statement := range []string{
		`update components set changed_at = now(), digest = 'second'`,
		`delete from components`,
		`insert into components (project_key, id, title, prose, snapshot_id, source_id)
			select 'CORE', 'api', 'API', '', 900, id from architecture_sources`,
	} {
		changeRow(t, database, statement)
	}
}
