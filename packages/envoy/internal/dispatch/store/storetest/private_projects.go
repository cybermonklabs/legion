package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SeedPrivateProjects is the bucket's seed: PUB public; PRIV private, naming C0PRIV0001, listing carol and
// the group crew, whose member is dave; OTHER private, listing bob; olga owns each; bob and lena
// are limited members, and the rest full. It is shared by the access writer and invitation
// regressions so their seeds stay the same.
func SeedPrivateProjects(t testing.TB, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into people (email, member_kind) values
			('olga@example.com', 'full'), ('carol@example.com', 'full'), ('dave@example.com', 'full'),
			('erin@example.com', 'full'), ('bob@other.example', 'restricted'), ('lena@example.com', 'restricted');
		insert into projects (key, name, default_assignee, visibility) values
			('PUB', 'Public', 'olga@example.com', 'public'),
			('PRIV', 'Private', 'olga@example.com', 'private'),
			('OTHER', 'Other', 'olga@example.com', 'private');
		update projects set slack_channels = '{C0PRIV0001}' where key = 'PRIV';
		insert into access_groups (name, owner) values ('crew', 'olga@example.com');
		insert into access_group_members (group_name, person) values ('crew', 'dave@example.com');
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('PRIV', 'person', 'carol@example.com', '{"kind":"user","id":"olga@example.com"}'),
			('PRIV', 'group', 'crew', '{"kind":"user","id":"olga@example.com"}'),
			('OTHER', 'person', 'bob@other.example', '{"kind":"user","id":"olga@example.com"}');
	`); err != nil {
		t.Fatalf("seed the bucket's tables: %v", err)
	}
}

// PrivateProjectsTables is everything the bucket's values are computed from, as one text: the
// projects, the lists, the groups and their members, and the people with their kinds. The access
// writer and invitation regressions share it so their rollback assertions cover the same tables.
func PrivateProjectsTables(t testing.TB, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	var state string
	if err := pool.QueryRow(ctx, `select concat_ws(' | ',
		(select string_agg(key || ':' || coalesce(owner, '') || ':' || visibility || ':' || (closing_since is not null)::text || ':' || coalesce(private_since::text, '') || ':' || array_to_string(slack_channels, ','), ' ' order by key) from projects),
		(select string_agg(project_key || ':' || principal_kind || ':' || principal, ' ' order by project_key, principal_kind, principal) from project_access),
		(select string_agg(name || ':' || owner, ' ' order by name) from access_groups),
		(select string_agg(group_name || ':' || person, ' ' order by group_name, person) from access_group_members),
		(select string_agg(email || ':' || member_kind, ' ' order by email) from people))`).Scan(&state); err != nil {
		t.Fatalf("read the tables: %v", err)
	}
	return state
}
