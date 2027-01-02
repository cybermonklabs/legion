package store

import (
	"math"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	leftCommitsVersion   = 20270102081200
	leftCommitsFirstPart = 20270102081202
)

func readLines(t *testing.T, db *Store, what, sql string, arguments ...any) []string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), sql, arguments...)
	if err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return lines
}

func TestTheEarlierCommitsOfAPullRequestMoveToItsItem(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, migrationBefore(t, leftCommitsVersion))
	seed := func(repo string, number int, state string) {
		t.Helper()
		execFixture(t, ctx, db, "store the pull request", `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, event_at)
			values ($1, $2, 'now', 'branch', 'main', $3, 'A change', 'https://github.com/' || $1 || '/pull/' || $2::int, '2027-01-05T00:00:00Z')`, repo, number, state)
	}
	replaced := func(repo string, number int, head, event, left string) {
		t.Helper()
		execFixture(t, ctx, db, "store a replaced commit", `insert into pull_request_former_heads (repo, number, head_sha, event_at, left_at)
			values ($1, $2, $3, $4::text::timestamptz, $5::text::timestamptz)`, repo, number, head, event, left)
	}
	item := func(repo string, number int) {
		t.Helper()
		execFixture(t, ctx, db, "store the item", `insert into pull_request_items (repo, number) values ($1, $2)`, repo, number)
	}
	seen := func(repo string, number int, head, branch string) {
		t.Helper()
		execFixture(t, ctx, db, "store a commit of the item", `insert into pull_request_item_heads (repo, number, head_sha, head_ref) values ($1, $2, $3, $4)`, repo, number, head, branch)
	}
	const day2, day3, day4 = "2027-01-02T00:00:00Z", "2027-01-03T00:00:00Z", "2027-01-04T00:00:00Z"

	seed("acme/w", 1, "open")
	replaced("acme/w", 1, "a1", day2, day3)
	replaced("acme/w", 1, "a2", day3, day4)
	item("acme/w", 1)
	seed("acme/w", 2, "merged")
	replaced("acme/w", 2, "b1", day2, day3)
	seed("acme/w", 3, "open")
	replaced("acme/w", 3, "c1", day2, day3)
	item("acme/w", 3)
	seen("acme/w", 3, "c1", "branch")
	seed("acme/w", 4, "open")
	item("acme/w", 4)
	seen("acme/w", 4, "d1", "branch")
	seed("Acme/Up.git", 5, "open")
	replaced("Acme/Up.git", 5, "E1", day2, day3)
	seed("acme/w", 8, "merged")
	replaced("acme/w", 8, "f1", day2, day3)

	migrateThrough(t, db, leftCommitsFirstPart)
	if got := readLines(t, db, "the commits that the first part copied", `select number::text from pull_request_item_heads where left_at is not null order by 1`); len(got) != 1 || got[0] != "8" {
		t.Fatalf("the first part copied the commits of %q, want those of pull request 8 alone", got)
	}
	execFixture(t, ctx, db, "rename the repository between two parts", `update pull_request_heads set repo = 'acme/new' where number = 8`)
	migrateThrough(t, db, math.MaxInt)

	for _, pull := range []struct {
		name   string
		number int
		want   []string
	}{
		{"two replaced commits and an item", 1, []string{"acme/w a1 () 02 03", "acme/w a2 () 03 04", "acme/w now (branch) - -"}},
		{"a merged pull request without an item", 2, []string{"acme/w b1 () 02 03"}},
		{"a replaced commit in two rows", 3, []string{"acme/w c1 () 02 03", "acme/w c1 (branch) 02 03", "acme/w now (branch) - -"}},
		{"a commit that no push of this open time replaced", 4, []string{"acme/w d1 (branch) - -", "acme/w now (branch) - -"}},
		{"names in capitals", 5, []string{"acme/up e1 () 02 03"}},
		{"a repository renamed between two parts", 8, []string{"acme/new f1 () 02 03", "acme/w f1 () - -"}},
	} {
		got := readLines(t, db, pull.name, `
			select format('%s %s (%s) %s %s', repo, head_sha, head_ref, coalesce(to_char(left_event_at at time zone 'UTC', 'DD'), '-'), coalesce(to_char(left_at at time zone 'UTC', 'DD'), '-'))
			from pull_request_item_heads where number = $1 order by repo collate "C", head_sha, head_ref`, pull.number)
		if len(got) != len(pull.want) {
			t.Errorf("%s: the item holds %q, want %q", pull.name, got, pull.want)
			continue
		}
		for i := range got {
			if got[i] != pull.want[i] {
				t.Errorf("%s: the item holds %q, want %q", pull.name, got, pull.want)
				break
			}
		}
	}
	if got := readLines(t, db, "the items", `select number::text from pull_request_items where number in (2, 5, 8)`); len(got) != 0 {
		t.Errorf("the move made an item for the pull requests %q, want none", got)
	}
	if got := readLines(t, db, "what the two tables say", `select a::text from pull_request_former_heads_apart() a`); len(got) != 0 {
		t.Errorf("the two tables disagree about %q", got)
	}
}
