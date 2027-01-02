package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	leftCommitsVersion   = 20270102081200
	leftCommitsFirstPart = 20270102081202
	leftCommitsSwitch    = 20270102081213
	formerHeadsLeft      = 20270102150001
	formerHeadsCopies    = 20270102150002
	formerHeadsGone      = 20270102150003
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
	migrateThrough(t, db, leftCommitsSwitch)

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

const replacedCommitsOfItems = `select format('#%s %s left at %s by the event of %s', number, head_sha, to_char(left_at at time zone 'UTC', 'DD'), to_char(left_event_at at time zone 'UTC', 'DD'))
	from pull_request_item_heads where left_at is not null order by 1`

func leaveCommit(t *testing.T, db *Store, number int, head string, event, left int) {
	t.Helper()
	execFixture(t, t.Context(), db, "store a replaced commit", `select pull_request_commit_left('acme/w', $1, $2, make_timestamptz(2027, 1, $3, 0, 0, 0, 'UTC'), make_timestamptz(2027, 1, $4, 0, 0, 0, 'UTC'))`, number, head, event, left)
}

func applyOnceThrough(ctx context.Context, t *testing.T, db *Store, version int) error {
	t.Helper()
	return applyAboveWith(ctx, db, shippedMigrations(t), 0, version, func(s *Store, ctx context.Context, migrations []pgmigrate.Migration, migration pgmigrate.Migration) error {
		_, err := s.applyMigrationOnce(ctx, s.locking, migrations, migration, nil, true)
		return err
	})
}

func TestTheOldTableOfReplacedCommitsGoesOnlyWhereTheItemsSayTheSame(t *testing.T) {
	t.Parallel()
	db := openMigratedTestStore(t, migrationBefore(t, formerHeadsLeft))
	for number, head := range map[int]string{1: "a1", 2: "b1", 3: "c1"} {
		storePullWithRead(t, db, number, "now")
		leaveCommit(t, db, number, head, 2, 3)
	}
	execFixture(t, t.Context(), db, "change the old table without its triggers", `
		alter table pull_request_former_heads disable trigger user;
		update pull_request_former_heads set event_at = '2027-01-09T00:00:00Z' where number = 1;
		delete from pull_request_former_heads where number = 2;
		alter table pull_request_former_heads enable trigger user`)
	if err := applyOnceThrough(t.Context(), t, db, formerHeadsGone); err == nil || !strings.Contains(err.Error(), "differ in 2 rows, the first of them: acme/w#1 a1, acme/w#2 b1") {
		t.Fatalf("with two rows that differ the migration answers %v, want a refusal that counts and names them", err)
	}
	if got := readLines(t, db, "the old table", `select format('#%s %s', number, head_sha) from pull_request_former_heads order by 1`); !slices.Equal(got, []string{"#1 a1", "#3 c1"}) {
		t.Errorf("after the refusal the old table holds %q, want what it held", got)
	}
	execFixture(t, t.Context(), db, "make the two tables equal", `
		update pull_request_former_heads set event_at = '2027-01-02T00:00:00Z' where number = 1;
		insert into pull_request_former_heads (repo, number, head_sha, event_at, left_at) values ('acme/w', 2, 'b1', '2027-01-02T00:00:00Z', '2027-01-03T00:00:00Z')`)
	migrateThrough(t, db, formerHeadsGone)
	want := []string{"#1 a1 left at 03 by the event of 02", "#2 b1 left at 03 by the event of 02", "#3 c1 left at 03 by the event of 02"}
	if got := readLines(t, db, "the replaced commits", replacedCommitsOfItems); !slices.Equal(got, want) {
		t.Errorf("after the old table went, the items say %q, want %q", got, want)
	}
}

func TestAHeldTableOnlyPutsOffTheEndOfTheOldOne(t *testing.T) {
	t.Parallel()
	for _, file := range []struct {
		version     int
		table, mode string
	}{
		{formerHeadsLeft, "pull_request_former_heads", "row exclusive"},
		{formerHeadsLeft, "pull_request_item_heads", "row exclusive"},
		{formerHeadsCopies, "pull_request_item_heads", "access share"},
		{formerHeadsGone, "pull_request_heads", "access share"},
		{formerHeadsGone, "pull_request_former_heads", "access share"},
	} {
		t.Run(fmt.Sprintf("%d while another transaction holds %s", file.version, file.table), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := openMigratedTestStore(t, migrationBefore(t, file.version))
			storePullWithRead(t, db, 1, "now")
			leaveCommit(t, db, 1, "a1", 2, 3)
			const schema = `select format('%s %s', tgrelid::regclass, tgname) from pg_trigger where tgrelid::regclass::text like 'pull_request_%heads' and not tgisinternal order by 1`
			before := readLines(t, db, "the triggers", schema)
			holder, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := holder.Exec(ctx, "lock table "+file.table+" in "+file.mode+" mode"); err != nil {
				t.Fatal(err)
			}
			if err := applyOnceThrough(ctx, t, db, file.version); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				t.Fatalf("beside the held table the file answers %v, want that it did not get its lock", err)
			}
			if got := readLines(t, db, "the triggers", schema); !slices.Equal(got, before) {
				t.Errorf("after the refusal the tables have the triggers %q, want those from before %q", got, before)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := applyOnceThrough(ctx, t, db, file.version); err != nil {
				t.Errorf("once the table is free the file answers %v, want none", err)
			}
			if got := readLines(t, db, "the replaced commits", replacedCommitsOfItems); !slices.Equal(got, []string{"#1 a1 left at 03 by the event of 02"}) {
				t.Errorf("after the file, the item says %q, want its one replaced commit", got)
			}
		})
	}
}

func TestAReplacedCommitMarksWhatItMarkedFromTheOldTable(t *testing.T) {
	t.Parallel()
	const marks = `select 'states ' || issue_key from check_states_owed union select 'scope ' || issue_key from check_state_pull_scope_owed order by 1`
	both := []string{"scope ACME-1", "states ACME-1"}
	left := func(head string, event, left int) string {
		return fmt.Sprintf(`select pull_request_commit_left('acme/w', 1, '%s', '2027-01-%02dT00:00:00Z', '2027-01-%02dT00:00:00Z')`, head, event, left)
	}
	writes := []struct {
		name, write string
		want        []string
	}{
		{"a replaced commit in two rows", left("a1", 2, 2), both},
		{"a later event of it", left("a1", 3, 2), both},
		{"the same event again", left("a1", 3, 2), nil},
		{"another time of its write alone", left("a1", 3, 3), nil},
		{"the commit is the head again", `update pull_request_item_heads set left_at = null, left_event_at = null where number = 1`, both},
		{"a commit that no row has", left("b1", 2, 2), both},
		{"a commit that was seen and not replaced", `insert into pull_request_item_heads (repo, number, head_sha) values ('acme/w', 1, 'c1')`, nil},
		{"a replaced commit of a merged pull request", `set local session_replication_role = replica; update pull_request_heads set state = 'merged' where number = 1;
			set local session_replication_role = origin; ` + left("d1", 2, 2), nil},
	}
	for _, schema := range []struct {
		name    string
		version int
	}{
		{"before the old table goes", commitReadingSwitch},
		{"once nothing writes it", formerHeadsLeft},
		{"after it went", formerHeadsGone},
	} {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			db := openMigratedTestStore(t, schema.version)
			storeIssuesNamed(t, db, 1)
			storePullWithRead(t, db, 1, "now")
			execFixture(t, t.Context(), db, "credit the pull request and store two rows of a commit", `
				update pull_request_heads set issue_key = 'ACME-1';
				insert into pull_request_item_heads (repo, number, head_sha, head_ref) values ('acme/w', 1, 'a1', 'branch'), ('acme/w', 1, 'a1', 'renamed')`)
			for _, write := range writes {
				execFixture(t, t.Context(), db, write.name, `delete from check_states_owed; delete from check_state_pull_scope_owed; `+write.write)
				if got := readLines(t, db, "what is owed", marks); !slices.Equal(got, write.want) {
					t.Errorf("%s: the marks are %q, want %q", write.name, got, write.want)
				}
			}
		})
	}
}
