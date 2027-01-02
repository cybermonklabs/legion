package store

import (
	"slices"
	"strings"
	"testing"
)

const (
	commitReadingVersion   = 20270102114500
	commitReadingFirstPart = 20270102114503
	commitReadingSwitch    = 20270102114523
	commitReadingGone      = 20270102124001
)

const commitReadingOfItem = `select format('%s %s %s %s %s', i.commit_reading_head, i.commit_reading_base, i.commit_reading_version,
		pull_request_item_reading_list(i.commit_reading_head, i.commit_reading_keys, i.own_inputs, 'CommitKeys'),
		pull_request_item_reading_list(i.commit_reading_head, i.commit_reading_trailer_keys, i.own_inputs, 'CommitTrailerKeys'))
		|| case when i.commit_reading_keys is null then ' from own_inputs' else '' end
	from pull_request_items i where i.commit_reading_head is not null and i.number = $1`

const claimsOfPull = `select format('%s unread %s', array(select unnest(c.issue_keys) order by 1), c.unread)
	from pull_request_item_current_claims('acme/w', $1) c`

const wholeReadOfTheWords = `update pull_request_items i set own_words_owed_head = null, item_claims_gone_since = null,
		own_issue_keys = '{}', own_inputs = jsonb_build_object('version', 1, 'head_sha', h.head_sha, 'base_ref', h.base_ref,
		'head_ref', h.head_ref, 'title', h.title, 'read_inputs_digest', h.read_inputs_digest, 'url', h.url, 'inputs', jsonb_build_object(
			'TitleKeys', '[]'::jsonb, 'CitedIssues', '[]'::jsonb, 'BranchKeys', '[]'::jsonb, 'CommitKeys', to_jsonb($2::text[]),
			'BodyTrailerKeys', '[]'::jsonb, 'CommitTrailerKeys', to_jsonb($3::text[]), 'TitleOnlyKeys', '[]'::jsonb, 'HeadRepo', h.repo))
	from pull_request_heads h where h.number = $1 and i.repo = 'acme/w' and i.number = h.number`

func storePullWithRead(t *testing.T, db *Store, number int, head string) {
	t.Helper()
	execFixture(t, t.Context(), db, "store the head", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, event_at, attribution_complete, read_inputs_digest)
		values ('acme/w', $1, $2, 'branch', 'main', 'open', 'A change', 'https://github.com/acme/w/pull/' || $1::int, '2027-01-02T00:00:00Z', true, 'digest')
		on conflict (lower(repo), number) do update set head_sha = excluded.head_sha`, number, head)
}

func storeReadingAsTheReleaseBefore(t *testing.T, db *Store, number int, head string, keys, trailerKeys []string) {
	t.Helper()
	execFixture(t, t.Context(), db, "store the reading as the release before", `
		update pull_request_heads set commit_keys_head = $3, commit_keys_base = $4, commit_keys = $5, commit_trailer_keys = $6, commit_keys_version = $7
		where repo = $1 and number = $2 and head_sha = $3 and base_ref = $4`, "acme/w", number, head, "main", keys, trailerKeys, 1)
}

func storeIssuesNamed(t *testing.T, db *Store, count int) {
	t.Helper()
	execFixture(t, t.Context(), db, "store the project", `insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice')`)
	execFixture(t, t.Context(), db, "store the issues", `insert into issues (key, project_key, number, title, created_by, rank)
		select 'ACME-' || n, 'ACME', n, 'The work', '{"kind":"user","id":"alice"}', 'r' || n from generate_series(1, $1::int) n`, count)
}

func requireLines(t *testing.T, db *Store, when, what, sql string, number int, want ...string) {
	t.Helper()
	if got := readLines(t, db, what, sql, number); !slices.Equal(got, want) {
		t.Errorf("%s, %s of #%d: %q, want %q", when, what, number, got, want)
	}
}

func requireNoReadingApart(t *testing.T, db *Store, when string) {
	t.Helper()
	if got := readLines(t, db, "what the two places say", `select a::text from pull_request_commit_readings_apart() a`); len(got) != 0 {
		t.Errorf("%s, the head row and the item say different readings of %q", when, got)
	}
}

func TestTheReadingOfTheCommitsMovesToTheItem(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, migrationBefore(t, commitReadingVersion))
	storeIssuesNamed(t, db, 9)
	none := []string{}
	for _, number := range []int{1, 2, 3, 4, 20} {
		storePullWithRead(t, db, number, "now")
	}
	for number, key := range map[int]string{1: "ACME-1", 2: "ACME-2", 3: "ACME-3", 20: "ACME-4"} {
		storeReadingAsTheReleaseBefore(t, db, number, "now", []string{key}, none)
	}
	execFixture(t, ctx, db, "leave three pull requests without an item", `delete from pull_request_items where number in (1, 4, 20)`)
	execFixture(t, ctx, db, "make the items of the others", `insert into pull_request_items (repo, number) values ('acme/w', 2), ('acme/w', 3) on conflict do nothing`)
	execFixture(t, ctx, db, "store the same read in the item", wholeReadOfTheWords, 2, []string{"ACME-2"}, none)
	execFixture(t, ctx, db, "store the read of an earlier commit in the item", wholeReadOfTheWords, 3, []string{"ACME-5"}, none)
	execFixture(t, ctx, db, "name that commit", `update pull_request_items set own_inputs = own_inputs || '{"head_sha": "earlier"}' where number = 3`)
	settle := func() {
		t.Helper()
		if err := db.SettleItemClaimMarks(ctx, ""); err != nil {
			t.Fatal(err)
		}
	}
	execFixture(t, ctx, db, "leave no mark", `delete from pull_request_item_claim_marks`)
	before := map[int][]string{}
	for _, number := range []int{1, 2, 3, 4, 20} {
		before[number] = readLines(t, db, "the claims before", claimsOfPull, number)
	}

	migrateThrough(t, db, commitReadingFirstPart)
	if got := readLines(t, db, "the readings that the first part copied", `select number::text from pull_request_items where commit_reading_head is not null`); !slices.Equal(got, []string{"20"}) {
		t.Fatalf("the first part copied the readings of %q, want that of #20 alone", got)
	}
	if got := readLines(t, db, "what the first part made", `select format('%s %s', i.first_unread_at at time zone 'UTC', exists (select from pull_request_item_claim_marks m where m.repo = i.repo and m.number = i.number))
		from pull_request_items i where i.number = 20`); !slices.Equal(got, []string{"2027-01-02 00:00:00 t"}) {
		t.Errorf("the item that the fill makes has the time and the mark %q, want the time of the last event and a mark", got)
	}
	storeReadingAsTheReleaseBefore(t, db, 20, "now", []string{"ACME-6"}, []string{"ACME-7"})
	migrateThrough(t, db, commitReadingSwitch)
	requireNoReadingApart(t, db, "after the migrations")

	for _, pull := range []struct {
		name    string
		number  int
		reading []string
	}{
		{"a reading and no item", 1, []string{"now main 1 {ACME-1} {}"}},
		{"an item whose words were read with the same commits", 2, []string{"now main 1 {ACME-2} {} from own_inputs"}},
		{"an item whose words were read at an earlier commit", 3, []string{"now main 1 {ACME-3} {}"}},
		{"no reading", 4, nil},
		{"a reading that changed between two parts", 20, []string{"now main 1 {ACME-6} {ACME-7}"}},
	} {
		requireLines(t, db, pull.name, "the reading", commitReadingOfItem, pull.number, pull.reading...)
		if pull.number != 20 {
			requireLines(t, db, pull.name, "the claims", claimsOfPull, pull.number, before[pull.number]...)
		}
	}
	settle()
	for _, number := range []int{1, 2, 3, 4} {
		requireLines(t, db, "once the marks are settled", "the claims", claimsOfPull, number, before[number]...)
	}
	if got := readLines(t, db, "the items", `select number::text from pull_request_items where number = 4`); len(got) != 0 {
		t.Error("the move made an item for a pull request without a reading")
	}
	execFixture(t, ctx, db, "store another reading under a second name of the repository", `insert into pull_request_heads (repo, number, head_sha, head_ref,
			base_ref, state, title, commit_keys_head, commit_keys_base, commit_keys_version, commit_keys, commit_trailer_keys)
		select 'acme/w.git', number, head_sha, head_ref, base_ref, state, title, commit_keys_head, commit_keys_base, commit_keys_version, array['ACME-8'], '{}'
		from pull_request_heads where number = 1`)
	if got := readLines(t, db, "what the two places say", `select a::text from pull_request_commit_readings_apart() a`); !slices.Equal(got, []string{"(acme/w,1)"}) {
		t.Errorf("two names of one repository store two readings of #1, and the comparison finds %q", got)
	}
}

func TestBothBuildsShareTheReadingOfTheCommits(t *testing.T) {
	t.Parallel()
	byTheFunction := func(t *testing.T, db *Store, number int, head string, keys, trailerKeys []string) {
		t.Helper()
		execFixture(t, t.Context(), db, "store the reading", `select store_pull_request_commit_keys('acme/w', $1, $2, 'main', $3, $4, 1)`, number, head, keys, trailerKeys)
	}
	for _, build := range []struct {
		name   string
		schema int
		store  func(t *testing.T, db *Store, number int, head string, keys, trailerKeys []string)
	}{
		{"the release before the move", commitReadingSwitch, storeReadingAsTheReleaseBefore},
		{"the release with the move", commitReadingSwitch, byTheFunction},
		{"a release after the old columns went", commitReadingGone, byTheFunction},
	} {
		t.Run(build.name, func(t *testing.T) {
			t.Parallel()
			db := openMigratedTestStore(t, build.schema)
			requireNoReadingApart := func(t *testing.T, db *Store, when string) {
				t.Helper()
				if build.schema < commitReadingGone {
					requireNoReadingApart(t, db, when)
				}
			}
			storeIssuesNamed(t, db, 9)
			const number = 7
			none := []string{}
			require := func(when, reading string, claimed ...string) {
				t.Helper()
				if err := db.SettleItemClaimMarks(t.Context(), ""); err != nil {
					t.Fatal(err)
				}
				var want []string
				if reading != "" {
					want = []string{reading}
				}
				requireLines(t, db, when, "the reading", commitReadingOfItem, number, want...)
				claims := readLines(t, db, "the claims", claimsOfPull, number)
				if len(claims) != 1 || !strings.HasPrefix(claims[0], "{"+strings.Join(claimed, ",")+"} ") {
					t.Errorf("%s, the claims of the pull request are %q, want those of %v", when, claims, claimed)
				}
				requireNoReadingApart(t, db, when)
			}
			read := func(what string, keys, trailerKeys []string) {
				t.Helper()
				execFixture(t, t.Context(), db, what, wholeReadOfTheWords, number, keys, trailerKeys)
				execFixture(t, t.Context(), db, "work its claims out", `select refresh_pull_request_item_claims('acme/w', $1)`, number)
			}

			storePullWithRead(t, db, number, "a")
			build.store(t, db, number, "a", []string{"ACME-1"}, []string{"ACME-2"})
			require("after a list that was cut off", "a main 1 {ACME-1} {ACME-2}", "ACME-1", "ACME-2")
			build.store(t, db, number, "a", []string{"ACME-3"}, none)
			require("after another one that lacks both keys", "a main 1 {ACME-3} {}", "ACME-1", "ACME-2", "ACME-3")
			build.store(t, db, number, "a", []string{"ACME-4"}, []string{"ACME-4"})
			read("read every word and commit", []string{"ACME-4"}, []string{"ACME-4"})
			require("after a whole list", "a main 1 {ACME-4} {ACME-4} from own_inputs", "ACME-4")

			storePullWithRead(t, db, number, "b")
			read("read the next commit for an event, which stores no reading", []string{"ACME-5"}, none)
			require("after an event read the next commit", "a main 1 {ACME-4} {ACME-4}", "ACME-5")

			execFixture(t, t.Context(), db, "give the repository another name", `update pull_request_heads set repo = 'acme/renamed' where number = $1`, number)
			if got := readLines(t, db, "the readings", `select repo || ' ' || commit_reading_head from pull_request_items where number = $1 and commit_reading_head is not null`, number); !slices.Equal(got, []string{"acme/renamed a"}) {
				t.Errorf("after the repository got another name the reading stands with %q, want acme/renamed", got)
			}
			execFixture(t, t.Context(), db, "take the name back", `update pull_request_heads set repo = 'acme/w' where number = $1`, number)
			requireNoReadingApart(t, db, "after the repository got its name back")

			storePullWithRead(t, db, number, "c")
			build.store(t, db, number, "c", []string{"ACME-6"}, none)
			execFixture(t, t.Context(), db, "give the number to another pull request", `select store_pull_request_commit_keys('acme/w', $1, null, null, null, null, null)`, number)
			requireLines(t, db, "after another pull request took the number", "the reading", commitReadingOfItem, number)
			if err := db.SettleItemClaimMarks(t.Context(), ""); err != nil {
				t.Fatal(err)
			}
			if got := readLines(t, db, "the kept keys", `select key from pull_request_items cross join lateral unnest(own_issue_keys) key where repo = 'acme/w' and number = $1`, number); !slices.Contains(got, "ACME-6") {
				t.Errorf("after another pull request took the number the item keeps the keys %q, want ACME-6 among them", got)
			}
			requireNoReadingApart(t, db, "after another pull request took the number")

			build.store(t, db, number, "gone", []string{"ACME-7"}, none)
			requireLines(t, db, "after a reading of a commit that the head row does not have", "the reading", commitReadingOfItem, number)
			build.store(t, db, number, "c", []string{"ACME-8"}, none)
			execFixture(t, t.Context(), db, "delete the head row", `delete from pull_request_heads where number = $1`, number)
			requireLines(t, db, "after the head row went", "the reading", commitReadingOfItem, number)
			requireNoReadingApart(t, db, "after the head row went")
		})
	}
}

func TestTheOldReadingOfTheCommitsGoesOnlyWhereTheItemSaysTheSame(t *testing.T) {
	t.Parallel()
	db := openMigratedTestStore(t, migrationBefore(t, commitReadingGone))
	storePullWithRead(t, db, 7, "a")
	storeReadingAsTheReleaseBefore(t, db, 7, "a", []string{"ACME-1"}, []string{})
	execFixture(t, t.Context(), db, "give the item another reading", `update pull_request_items set commit_reading_keys = array['ACME-2'] where number = 7`)
	if err := applyAboveWith(t.Context(), db, shippedMigrations(t), 0, commitReadingGone, (*Store).applyMigration); err == nil || !strings.Contains(err.Error(), "different readings of the commits: acme/w#7") {
		t.Fatalf("with two different readings the migration answers %v, want a refusal that names acme/w#7", err)
	}
	if got := readLines(t, db, "the old reading", `select commit_keys::text from pull_request_heads where number = 7`); !slices.Equal(got, []string{"{ACME-1}"}) {
		t.Errorf("after the refusal the head row holds %q, want its reading", got)
	}
	execFixture(t, t.Context(), db, "give the item the same reading", `update pull_request_items set commit_reading_keys = array['ACME-1'] where number = 7`)
	migrateThrough(t, db, commitReadingGone)
	requireLines(t, db, "after the old columns went", "the reading", commitReadingOfItem, 7, "a main 1 {ACME-1} {}")
}
