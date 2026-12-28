package refs

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestTheLinksOfAnItemAreFoundByItsAddress holds the lookup of an item's links to GitHubItemLinkPattern, by which the
// triggers of a link read its address.
func TestTheLinksOfAnItemAreFoundByItsAddress(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `
			set local session_replication_role = replica;
			insert into projects (key, name, default_assignee) values ('LNK', 'Links', 'alice');
			insert into issues (key, project_key, number, title, created_by, rank)
				select 'LNK-' || n, 'LNK', n, 'Issue', '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0') from generate_series(1, 5) n;
			insert into issue_external_links (issue_key, url, kind)
				select 'LNK-' || 1 + row_number() over () % 5, scheme || repo || page || tail, 'url' from
					unnest(array['https://github.com/', ' HTTPS://me@www.GitHub.com:443/', 'https://gitlab.com/', 'see https://github.com/']) scheme,
					unnest(array['acme/a', 'Acme/A.git', 'acme/a-b', 'x/acme/a']) repo,
					unnest(array['', '/pull/7', '/issues/7', '/pull/70', '/pull/07', '/pulls/7', '/pull/7x', '/pull/12345678901']) page,
					unnest(array['', '/files', '?x=/acme/a/pull/7', '#top', ' and words']) tail`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	keys := func(query string, args ...any) []string {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), query, args...)
		if err != nil {
			t.Fatal(err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(found)
		return found
	}
	lookup := GitHubItemLinkIssueKeysSQL("$1::text", "$2::bigint")
	for _, item := range []struct {
		repo   string
		number int64
		linked bool
	}{{"acme/a", 7, true}, {"acme/a", 70, true}, {"acme/a", 12345678901, true}, {"acme/a-b", 7, true}, {"acme/a", 8, false}, {"acme/b", 7, false}} {
		want := keys(`select distinct l.issue_key from issue_external_links l cross join lateral regexp_match(lower(l.url), $3) part
			where regexp_replace(part[1] || '/' || part[2], '\.git$', '') = $1 and part[3] = $2::bigint::text`, item.repo, item.number, GitHubItemLinkPattern)
		if (len(want) != 0) != item.linked {
			t.Errorf("the pattern finds %v for %s#%d, which shows nothing", want, item.repo, item.number)
		}
		if got := keys(lookup, item.repo, item.number); !slices.Equal(got, want) {
			t.Errorf("%s#%d is linked by %v, want %v", item.repo, item.number, got, want)
		}
	}

	if _, err := database.Pool.Exec(t.Context(), `analyze issue_external_links`); err != nil {
		t.Fatal(err)
	}
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	for _, read := range []struct{ name, prepared, statement string }{
		{"one item", "links_of_one", lookup},
		{"an item of an outer row", "links_of_listed", `select exists (` + GitHubItemLinkIssueKeysSQL("listed.repo", "listed.number") + `) from unnest(array[$1::text], array[$2::bigint]) listed (repo, number)`},
	} {
		plan := explaintest.GenericPlan(t, t.Context(), connection.Conn(), read.prepared, read.statement,
			[]string{"text", "bigint"}, []string{"'acme/a'", "7"})
		if !slices.ContainsFunc(explaintest.IndexScans(t, plan), func(scan explaintest.IndexScan) bool { return scan.Index == "issue_external_links_item" }) {
			t.Errorf("the links of %s are not searched by issue_external_links_item:\n%s", read.name, explaintest.Outline(t, plan))
		}
	}
}

// linkedByReadingEveryLink compares the parts of each address by themselves, which no index serves.
const linkedByReadingEveryLink = `select distinct l.issue_key
	from public.issue_external_links l
	cross join lateral (select regexp_match(lower(l.url), '` + GitHubItemLinkPattern + `') as part offset 0) link
	where strpos(lower(l.url), '/' || $1::text) > 0
		and link.part is not null
		and regexp_replace(link.part[1] || '/' || link.part[2], '\.git$', '') = $1::text
		and link.part[3] = $2::text`

func TestAnItemsLinksAreFoundInEverySpelling(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	links := []struct{ issue, url string }{
		{"LNK-1", "https://github.com/acme/widget/pull/12"},
		{"LNK-2", "HTTPS://GitHub.com/Acme/Widget/PULL/12"},
		{"LNK-3", "http://github.com/acme/widget/issues/12"},
		{"LNK-4", "https://www.github.com/acme/widget.git/pull/12"},
		{"LNK-5", "https://github.com/acme/widget/pull/12/"},
		{"LNK-6", "https://github.com/acme/widget/pull/12/files"},
		{"LNK-7", "https://github.com/acme/widget/pull/12#discussion_r1"},
		{"LNK-8", "https://github.com/acme/widget/pull/12?w=1"},
		{"LNK-9", "https://reader@github.com:443/acme/widget/pull/12/files?w=1#top"},
		{"LNK-10", "  https://github.com/acme/widget/pull/12 "},
		{"LNK-11", "https://github.com/acme/widget/pull/12 https://github.com/acme/widget/pull/13"},
		{"LNK-12", "https://github.com/acme/widget/pull/123"},
		{"LNK-13", "https://github.com/acme/widget/pull/1"},
		{"LNK-14", "https://github.com/acme/widget/pull/012"},
		{"LNK-15", "https://github.com/acme/widget/pull/12x"},
		{"LNK-16", "https://github.com/acme/widget-two/pull/12"},
		{"LNK-17", "https://github.com/other/widget/pull/12"},
		{"LNK-18", "https://github.com/other/acme/widget/pull/12"},
		{"LNK-19", "https://github.com/acme/widget.git.git/pull/12"},
		{"LNK-20", "https://github.com/acme/.git/pull/12"},
		{"LNK-21", "https://github.com/acme/widget/tree/12"},
		{"LNK-22", "https://github.com/acme/widget"},
		{"LNK-23", "https://github.example/acme/widget/pull/12"},
		{"LNK-24", "https://github.com.example/acme/widget/pull/12"},
		{"LNK-25", "https://gitlab.com/acme/widget/pull/12"},
		{"LNK-26", "see https://github.com/acme/widget/pull/12"},
		{"LNK-27", "https://github.com/acme/widget#1/pull/12"},
		{"LNK-28", ""},
	}
	issues, urls := make([]string, len(links)), make([]string, len(links))
	for index, link := range links {
		issues[index], urls[index] = link.issue, link.url
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('LNK', 'Links', 'alice@d.example')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into issues (key, project_key, number, title, created_by, rank)
		select key, 'LNK', place, key, '{"kind":"user","id":"alice"}', lpad(place::text, 8, '0')
		from unnest($1::text[]) with ordinality named(key, place)`, issues); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into issue_external_links (issue_key, url, kind)
		select key, url, 'link' from unnest($1::text[], $2::text[]) named(key, url)`, issues, urls); err != nil {
		t.Fatal(err)
	}
	read := func(query, repository, number string) []string {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), query, repository, number)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(keys)
		return keys
	}
	byItem := GitHubItemLinkIssueKeysSQL("$1", "$2")
	for _, repository := range []string{"acme/widget", "acme/widget-two", "other/widget", "other/acme", "acme/", "acme/widget#1", "Acme/Widget", ""} {
		for _, number := range []string{"1", "12", "13", "123", "012", ""} {
			if got, want := read(byItem, repository, number), read(linkedByReadingEveryLink, repository, number); !slices.Equal(got, want) {
				t.Errorf("%q #%s: the search by item finds %v, and reading every link finds %v", repository, number, got, want)
			}
		}
	}
	want := []string{"LNK-1", "LNK-10", "LNK-11", "LNK-2", "LNK-3", "LNK-4", "LNK-5", "LNK-6", "LNK-7", "LNK-8", "LNK-9"}
	if got := read(byItem, "acme/widget", "12"); !slices.Equal(got, want) {
		t.Errorf("acme/widget #12 is linked by %v, want %v", got, want)
	}
}
