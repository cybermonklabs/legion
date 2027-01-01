package store

import (
	"context"
	"testing"
	"time"
)

const (
	pullRequestHeadsOweNoReadVersion = 20270101010000
	dropUnreadTablesVersion          = 20270101010001
)

func TestAWriteOfAPullRequestKeepsItsEffectsOnceTheUnreadTablesAreGone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, migrationBefore(t, pullRequestHeadsOweNoReadVersion))
	second := time.Now().UTC().Truncate(time.Second)
	insert := func(number int) {
		t.Helper()
		execFixture(t, ctx, store, "store a read pull request", `
			insert into pull_request_heads (repo, number, head_sha, state, event_at, github_read_at, checked_at, github_read_order, attribution_rule)
			values ('acme/widgets', $1, 'aaaa', 'open', $2, clock_timestamp(), clock_timestamp(), 7, 1)
		`, number, second)
	}
	type effects struct {
		head              string
		read, checked     bool
		rule, rowsWritten int
	}
	writes := []struct {
		name, set string
		want      effects
	}{
		{"a write with no read of GitHub changes the head", `head_sha = 'bbbb'`, effects{head: "bbbb", rowsWritten: 1}},
		{"a read of an older order changes the head", `head_sha = 'bbbb', github_read_at = clock_timestamp(), github_read_order = 6`,
			effects{head: "aaaa", read: true, checked: true, rule: 1}},
		{"a read of a newer order changes the head", `head_sha = 'bbbb', github_read_at = clock_timestamp(), github_read_order = 8`,
			effects{head: "bbbb", read: true, checked: true, rule: 1, rowsWritten: 1}},
	}
	write := func(number int, set string) effects {
		t.Helper()
		tag, err := store.Pool.Exec(ctx, `update pull_request_heads set `+set+` where repo = 'acme/widgets' and number = $1`, number)
		if err != nil {
			t.Fatalf("write #%d: %v", number, err)
		}
		got := effects{rowsWritten: int(tag.RowsAffected())}
		if err := store.Pool.QueryRow(ctx, `
			select head_sha, github_read_at is not null, checked_at is not null, attribution_rule
			from pull_request_heads where repo = 'acme/widgets' and number = $1
		`, number).Scan(&got.head, &got.read, &got.checked, &got.rule); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		return got
	}
	check := func(when string, first int) {
		t.Helper()
		for i, row := range writes {
			insert(first + i)
			if got := write(first+i, row.set); got != row.want {
				t.Errorf("%s, %s: %+v, want %+v", when, row.name, got, row.want)
			}
		}
	}

	check("before", 1)
	var owed int
	if err := store.Pool.QueryRow(ctx, `select count(*) from pull_request_reads_owed`).Scan(&owed); err != nil || owed != len(writes) {
		t.Fatalf("the writes left %d owed reads, %v; want one for each of the %d", owed, err, len(writes))
	}
	if err := store.MigrateThrough(ctx, dropUnreadTablesVersion); err != nil {
		t.Fatalf("migrate through %d: %v", dropUnreadTablesVersion, err)
	}
	for _, table := range []string{"pull_request_attribution_moves", "pull_request_reads_owed", "search_builtin_ranking", "word_records_cursor"} {
		var stands bool
		if err := store.Pool.QueryRow(ctx, `select to_regclass('public.' || $1::text) is not null`, table).Scan(&stands); err != nil || stands {
			t.Errorf("after %d %s stands: %t, %v; want it gone", dropUnreadTablesVersion, table, stands, err)
		}
	}
	check("after", 1+len(writes))
}
