package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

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
	ctx := context.Background()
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
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('LNK', 'Links', 'alice@d.example')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `with named as (select key, url, place from unnest($1::text[], $2::text[]) with ordinality link(key, url, place)
		), issue as (
			insert into issues (key, project_key, number, title, created_by, rank)
			select key, 'LNK', place, key, '{"kind":"user","id":"alice"}', lpad(place::text, 8, '0') from named
		)
		insert into issue_external_links (issue_key, url, kind) select key, url, 'link' from named`, issues, urls); err != nil {
		t.Fatal(err)
	}
	read := func(query, repository, number string) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, query, repository, number)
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
	for _, repository := range []string{"acme/widget", "acme/widget.git", "acme/widget-two", "other/widget", "other/acme", "acme/", "acme/widget#1", "Acme/Widget", ""} {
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
	plan := explaintest.GenericPlan(t, ctx, database.Pool, "links_of_item", byItem, []string{"text", "text"}, []string{"null", "null"}, "set local enable_seqscan = off")
	if scans := explaintest.IndexScans(t, plan); len(scans) != 1 || scans[0].Index != "issue_external_links_item" || scans[0].Cond == "" {
		t.Errorf("the search by item reads %+v, want one search of issue_external_links_item", scans)
	}
}
