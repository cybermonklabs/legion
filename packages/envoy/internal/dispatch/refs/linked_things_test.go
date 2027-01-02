package refs

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func linkedOrderNamed(t *testing.T, sort string) keyset.Order {
	t.Helper()
	name, backwards := strings.CutPrefix(sort, "-")
	at := slices.IndexFunc(LinkedOrders, func(order keyset.Order) bool { return order.Name == name })
	if at < 0 {
		t.Fatalf("LinkedOrders holds no %s", name)
	}
	if backwards {
		return LinkedOrders[at].Reversed()
	}
	return LinkedOrders[at]
}

func namesOfLinked(things []LinkedThing) []string {
	names := make([]string, len(things))
	for index, thing := range things {
		names[index] = fmt.Sprintf("%s/%s with %d links", thing.Kind, thing.ID, thing.Links())
	}
	return names
}

func walkLinked(t *testing.T, sort string, limit, most int, read func(window keyset.Page, order keyset.Order) ([]LinkedThing, *string)) [][]LinkedThing {
	t.Helper()
	order, query := linkedOrderNamed(t, sort), url.Values{"sort": {sort}}
	var pages [][]LinkedThing
	for range most + 1 {
		window, err := keyset.Open(order, "/references", query, limit)
		if err != nil {
			t.Fatalf("open the page of %v: %v", query, err)
		}
		page, next := read(window, order)
		pages = append(pages, page)
		if next == nil {
			return pages
		}
		address, err := url.Parse(*next)
		if err != nil {
			t.Fatalf("read the address %s: %v", *next, err)
		}
		query = address.Query()
	}
	t.Fatalf("sort=%s: %d pages of %d things, and another follows", sort, len(pages), most)
	return nil
}

func linkedPagesOf(t *testing.T, things []LinkedThing, sort string, limit int) [][]string {
	t.Helper()
	var pages [][]string
	for _, page := range walkLinked(t, sort, limit, len(things), func(window keyset.Page, order keyset.Order) ([]LinkedThing, *string) {
		return LinkedPage(window, order, slices.Clone(things))
	}) {
		ids := make([]string, len(page))
		for index, thing := range page {
			ids[index] = thing.Kind + "/" + thing.ID
		}
		pages = append(pages, ids)
	}
	return pages
}

func TestALinkedPageGoesByTimeThenByKindAndID(t *testing.T) {
	t.Parallel()
	day := func(day int) time.Time { return time.Date(2026, time.March, day, 9, 0, 0, 0, time.UTC) }
	made := func(at time.Time) *time.Time { return &at }
	things := []LinkedThing{
		{Kind: "message", ID: "b", MadeAt: made(day(2)), CitedAt: day(9)},
		{Kind: "component", ID: "CORE/api", CitedAt: day(8)},
		{Kind: "artifact", ID: "c", MadeAt: made(day(3)), CitedAt: day(3)},
		{Kind: "message", ID: "a", MadeAt: made(day(2)), CitedAt: day(4)},
		{Kind: "comment", ID: "d", MadeAt: made(day(2)), CitedAt: day(5)},
	}
	for sort, want := range map[string][]string{
		"-made_at":  {"artifact/c", "message/b", "message/a", "comment/d", "component/CORE/api"},
		"made_at":   {"component/CORE/api", "comment/d", "message/a", "message/b", "artifact/c"},
		"-cited_at": {"message/b", "component/CORE/api", "comment/d", "message/a", "artifact/c"},
	} {
		for _, limit := range []int{1, 2, 5, 50} {
			pages := linkedPagesOf(t, things, sort, limit)
			if got := slices.Concat(pages...); !slices.Equal(got, want) {
				t.Errorf("sort=%s in pages of %d: %v, want %v", sort, limit, got, want)
			}
			if count := (len(things) + limit - 1) / limit; len(pages) != count {
				t.Errorf("sort=%s in pages of %d: %d pages, want %d", sort, limit, len(pages), count)
			}
		}
	}
}

func TestALinkedPageHoldsAtMostItsLinksAndNoPartOfAThing(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		links []int
		pages []int
	}{
		{"up to the bound", []int{2000, 3000, 1}, []int{2, 1}},
		{"past the bound", []int{2000, 3001, 1}, []int{1, 2}},
		{"more than the bound in one thing", []int{5001, 1, 1}, []int{1, 2}},
		{"more than the bound after another", []int{1, 5001, 1}, []int{1, 1, 1}},
	} {
		things := make([]LinkedThing, len(test.links))
		for index, count := range test.links {
			at := time.Date(2026, time.March, 1, 9, 0, 0, 0, time.UTC).Add(-time.Duration(index) * time.Hour)
			things[index] = LinkedThing{Kind: "artifact", ID: string(rune('a' + index)), MadeAt: &at, rows: make([]edgeRow, count)}
		}
		var pages []int
		for _, page := range linkedPagesOf(t, things, "-made_at", 50) {
			pages = append(pages, len(page))
		}
		if !slices.Equal(pages, test.pages) {
			t.Errorf("%s: pages of %v things, want %v", test.name, pages, test.pages)
		}
	}
}

// TestThePagesOfWhatLinksIntoAnIssueAreThoseOfTheWholeRead: LinkedIntoIssue, which holds only the
// links near its page to the rule of who may read them, answers the pages that LinkedPage cuts of
// every link that the reader may see: the same things with the same links, in each order, forwards
// and backwards, at each limit, for readers who may and may not read a private project. A retired
// document is among them, newer than its issue, which links to the same issue: the document is a
// thing of its own, and stands where it was made and not where its issue was.
func TestThePagesOfWhatLinksIntoAnIssueAreThoseOfTheWholeRead(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, true)
	ctx, pool := context.Background(), fixture.database.Pool
	seed := beginReferencedBySeed(t, fixture.database)
	seed.issue("ACME-90", nil, seed.at(1))
	execFixture(t, seed.tx, "block the issue from ACME-90", `insert into issue_links (issue_key, kind, target_key, created_at) values ('ACME-90', 'blocked_by', $1, $2)`, fixture.issue, seed.at(60))
	retired, retiredKey := seed.document("ACME-90", "retired-md", seed.at(200))
	execFixture(t, seed.tx, "retire the document", `insert into artifact_retirements (artifact_id) values ($1::uuid)`, retired)
	seed.oldBlockLink(retired, retiredKey, "r1", "A retired block.", fixture.issue, seed.at(201))
	seed.oldBlockLink(retired, retiredKey, "r2", "Another retired block.", fixture.issue, seed.at(20))
	seed.commit()
	seen := map[string]int{}
	for _, narrowed := range []struct {
		name   string
		query  Query
		limits []int
	}{
		{"every kind", Query{}, []int{1, 2, 7, 200}},
		{"mentions alone", Query{Kinds: []string{"mentions"}}, []int{1, 7, 200}},
		{"all but mentions", Query{ExcludeKinds: []string{"mentions"}}, []int{1, 7, 200}},
		{"without its own", Query{ExcludeOwn: true}, []int{1, 7, 200}},
	} {
		for _, reader := range []referencedByReader{referencedByAlice, referencedByBob, referencedByUnlistedSession} {
			query := narrowed.query
			query.Origins, query.Direction, query.Kind, query.ID = referencedByOrigins, "in", graphstore.KindIssue, fixture.issue
			whole, err := LinkedThings(ctx, pool, reader.actor(), query)
			if err != nil {
				t.Fatalf("%s: read %s whole: %v", reader.name, narrowed.name, err)
			}
			for _, thing := range whole {
				seen[reader.name+", "+narrowed.name] += thing.Links()
			}
			if narrowed.name == "every kind" {
				for _, want := range []string{"artifact/" + retired + " with 2 links", "issue/ACME-90 with 1 links"} {
					if !slices.Contains(namesOfLinked(whole), want) {
						t.Errorf("%s: the whole read has no %s", reader.name, want)
					}
				}
			}
			for _, sort := range []string{"-made_at", "made_at", "-cited_at"} {
				for _, limit := range narrowed.limits {
					want := walkLinked(t, sort, limit, len(whole), func(window keyset.Page, order keyset.Order) ([]LinkedThing, *string) {
						return LinkedPage(window, order, slices.Clone(whole))
					})
					got := walkLinked(t, sort, limit, len(whole), func(window keyset.Page, order keyset.Order) ([]LinkedThing, *string) {
						page, next, err := LinkedIntoIssue(ctx, pool, reader.actor(), query, window, order)
						if err != nil {
							t.Fatalf("%s: read %s, sort=%s: %v", reader.name, narrowed.name, sort, err)
						}
						return page, next
					})
					for at := range min(len(got), len(want)) {
						if read, wanted := namesOfLinked(got[at]), namesOfLinked(want[at]); !slices.Equal(read, wanted) {
							t.Errorf("%s: %s, sort=%s, page %d of %d things:\n  %v\nwant\n  %v", reader.name, narrowed.name, sort, at+1, limit, read, wanted)
							break
						}
					}
					if len(got) != len(want) {
						t.Errorf("%s: %s, sort=%s: %d pages of %d things, want %d", reader.name, narrowed.name, sort, len(got), limit, len(want))
					}
				}
			}
		}
	}
	every := func(reader referencedByReader) int { return seen[reader.name+", every kind"] }
	if bob := every(referencedByBob); bob <= referencedByFirstChecks || bob >= every(referencedByAlice) {
		t.Errorf("bob sees %d links and alice %d, want more than the %d of the first group of checks, and fewer for bob", bob, every(referencedByAlice), referencedByFirstChecks)
	}
}

// TestAnIssuesOwnItemsAreLeftOutWhereTheQueryAsks: ExcludeOwn leaves out the issue's own ask,
// comment and message, and nothing else.
func TestAnIssuesOwnItemsAreLeftOutWhereTheQueryAsks(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, false)
	ctx, pool := context.Background(), fixture.database.Pool
	query := Query{Origins: referencedByOrigins, Direction: "in", Kind: graphstore.KindIssue, ID: fixture.issue}
	every, err := LinkedThings(ctx, pool, referencedByBob.actor(), query)
	if err != nil {
		t.Fatal(err)
	}
	query.ExcludeOwn = true
	others, err := LinkedThings(ctx, pool, referencedByBob.actor(), query)
	if err != nil {
		t.Fatal(err)
	}
	var own []string
	kept := namesOfLinked(others)
	for _, thing := range every {
		if name := namesOfLinked([]LinkedThing{thing})[0]; !slices.Contains(kept, name) {
			var issue string
			if err := pool.QueryRow(ctx, `
				select issue_key from asks where id::text = $1 union all select issue_key from comments where id::text = $1
				union all select issue_key from messages where id::text = $1`, thing.ID).Scan(&issue); err != nil || issue != fixture.issue {
				t.Errorf("ExcludeOwn leaves out %s, of the issue %q (%v)", name, issue, err)
			}
			own = append(own, thing.Kind)
		}
	}
	slices.Sort(own)
	if want := []string{graphstore.KindAsk, graphstore.KindComment, graphstore.KindMessage}; !slices.Equal(own, want) || len(every) != len(others)+len(want) {
		t.Errorf("ExcludeOwn leaves out %v of %d things and keeps %d, want %v left out", own, len(every), len(others), want)
	}
}

// TestAPageOfWhatLinksIntoALargeIssueChecksOnlyTheLinksNearIt: a page of LinkedIntoIssue holds to
// the rule of who may read a link the links of its own things, those of the thing behind them, and
// at most as many again that its last group took along. cited_at is no case of it: a thing's newest
// link that its reader may see can be any of its links, so that order checks them all.
func TestAPageOfWhatLinksIntoALargeIssueChecksOnlyTheLinksNearIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeFirstPageSeed(t, database.Pool)
	query := Query{Origins: referencedByOrigins, Direction: "in", Kind: graphstore.KindIssue, ID: "ACME-1", Kinds: []string{"mentions"}}
	if _, err := database.Pool.Exec(ctx, `
		update artifacts a set created_at = timestamptz '2026-01-01' + n * interval '1 hour'
		from (select id, row_number() over (order by id) as n from artifacts) numbered where numbered.id = a.id`); err != nil {
		t.Fatalf("date the documents: %v", err)
	}
	const limit = 5
	for _, sort := range []string{"-made_at", "made_at", "-cited_at"} {
		order := linkedOrderNamed(t, sort)
		window, err := keyset.Open(order, "/references", url.Values{"sort": {sort}}, limit)
		if err != nil {
			t.Fatal(err)
		}
		recorder := &statementRecorder{Queryer: database.Pool}
		started := time.Now()
		page, next, err := LinkedIntoIssue(ctx, recorder, referencedByBob.actor(), query, window, order)
		if err != nil {
			t.Fatalf("read the page in the order %s: %v", sort, err)
		}
		elapsed, checked := time.Since(started), 0
		for _, statement := range recorder.statements {
			if len(statement.args) > 0 && strings.Contains(statement.sql, "from graph_edges g where g.to_kind = 'issue'") {
				named, _ := statement.args[len(statement.args)-1].([]string)
				checked += len(named)
			}
		}
		t.Logf("a page of %d things in the order %s: %s, %d statements, %d of %d links checked", len(page), sort, elapsed, len(recorder.statements), checked, firstPageDocuments*firstPageBlocks)
		if len(page) != limit || next == nil {
			t.Fatalf("the page in the order %s holds %d things and names the next %v, want %d and another page", sort, len(page), next, limit)
		}
		if most := 2*(limit+1)*(firstPageBlocks+1) + referencedByFirstChecks; checked == 0 || checked > most {
			t.Errorf("the page in the order %s checked %d links, want 1 to %d", sort, checked, most)
		}
	}
}
